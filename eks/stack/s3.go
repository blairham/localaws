// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"runtime/debug"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
)

// The S3 stand-in is localcloud-aws's own gateway, serving S3 only, with
// SigV4 verified and IAM policies evaluated by localiam (the gateway's
// -auth). Its identities and session key are an auth config (s3AuthConfig)
// in the s3-config Secret, which the gateway reads again when it changes: a
// changed grant rolls nothing. On a cluster with the localaws add-on, that
// add-on's gateway serves S3 instead (localaws.go), and the stand-in is a
// forward to it.

const (
	// S3ReleaseImage is where localcloud-aws's releases publish the gateway
	// image that serves S3, tagged with the release's version.
	S3ReleaseImage = "ghcr.io/localcloud-io/localcloud-aws"
	// S3DevImage is what `make image` builds and a development build uses.
	S3DevImage = "localcloud-aws:dev"
)

// modulePath is this module, whose version picks the S3 image.
const modulePath = "github.com/localcloud-io/localcloud-aws/eks"

// DefaultS3Image is the gateway image of the eks module version this program
// was built with, or S3DevImage for a development build.
func DefaultS3Image() string {
	bi, _ := debug.ReadBuildInfo()
	return s3ImageFor(bi)
}

// s3ImageFor picks the S3 image from a program's build information: this
// module, as the main module or a dependency (through any replace), at a
// release version.
func s3ImageFor(bi *debug.BuildInfo) string {
	if bi == nil {
		return S3DevImage
	}
	version := ""
	if bi.Main.Path == modulePath {
		version = bi.Main.Version
	}
	for _, d := range bi.Deps {
		if d.Path == modulePath {
			version = d.Version
			if d.Replace != nil {
				version = d.Replace.Version
			}
		}
	}
	v := strings.TrimPrefix(version, "v")
	if !isRelease(v) {
		return S3DevImage
	}
	return S3ReleaseImage + ":" + v
}

// isRelease reports whether v is X.Y.Z, with no prerelease or build part.
func isRelease(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return false
		}
	}
	return true
}

// s3Image is the S3 image an S3 section runs: its own, or the default. It is
// never moved under an instance's ImageRegistry, which mirrors Docker Hub.
func s3Image(s *config.S3) string {
	if s != nil && s.Image != "" {
		return s.Image
	}
	return DefaultS3Image()
}

const (
	s3Name = "s3"
	// PodIdentitySecret holds the webhook's and agent's shared config,
	// including the session key and the S3 admin's keys.
	PodIdentitySecret = "pod-identity"
	s3ConfigSecret    = "s3-config"
	s3InternalPort    = 8333
	// s3AuthFile is the gateway's auth config in s3ConfigSecret.
	s3AuthFile = "auth.json"
	// s3Container is the stand-in's container, the gateway or its forward.
	s3Container = "s3"
	// s3ConfigDir and s3DataDir are where the gateway reads its auth config
	// and keeps its data: a directory of its own on the claim, beside
	// whatever an earlier S3 stand-in left there.
	s3ConfigDir = "/etc/localcloud-aws"
	s3DataDir   = "/data/localcloud-aws"
	// gatewayUID is the gateway image's user (distroless nonroot).
	gatewayUID = int64(65532)
)

// S3Endpoint is the S3 stand-in's in-cluster URL.
func S3Endpoint(f *config.File) string { return s3Endpoint(DefaultInstance(), f.S3.Port) }

// s3Endpoint is an instance's S3 stand-in's in-cluster URL: what
// AWS_ENDPOINT_URL_S3 is set to.
func s3Endpoint(in Instance, port int32) string {
	return fmt.Sprintf("http://%s:%d", in.host(s3Name), port)
}

// HostS3Endpoint is the S3 stand-in's URL on this machine, through the load
// balancer controller.
func HostS3Endpoint(f *config.File) string {
	return fmt.Sprintf("http://%s:%d", f.LoadBalancer.Address, f.S3.Port)
}

// sharedConfig builds the pod identity config, keeping the session key, the
// admin's keys and the ids already issued, so a re-install does not invalidate
// credentials pods hold.
// f's associations are kind-aws.yml's and the runtime ones together
// (withRuntime); runtime says which are which.
func sharedConfig(
	ctx context.Context, c *kube.Client, f *config.File, runtime []config.Association,
) (*podidentity.Config, error) {
	prev, err := previousConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	cfg := &podidentity.Config{
		Region: f.Region, ClusterName: f.ClusterName(), Runtime: runtime, STSEndpoint: STSEndpoint(Namespace),
		SessionKey: prev.SessionKey,
	}
	if cfg.SessionKey == "" {
		cfg.SessionKey = podidentity.NewSessionKey()
	}
	if f.S3 != nil {
		cfg.S3Endpoint = S3Endpoint(f)
		cfg.Buckets = f.S3.Buckets
		cfg.Admin = prev.Admin
		if cfg.Admin == nil {
			cfg.Admin = newS3Admin()
		}
	}
	isRuntime := map[string]bool{}
	for _, a := range runtime {
		isRuntime[a.Key()] = true
	}
	for _, a := range f.PodIdentity {
		as := podidentity.Association{
			Namespace: a.Namespace, ServiceAccount: a.ServiceAccount, RoleARN: a.RoleARN, Runtime: isRuntime[a.Key()],
			S3:         a.S3,
			S3Endpoint: a.S3Endpoint, STSEndpoint: a.STSEndpoint,
		}
		old, ok := prev.Find(a.Namespace, a.ServiceAccount)
		// A deleted and re-created association is a new one, as on EKS: an
		// id is kept only while the association stays of the same kind.
		if ok && old.ID != "" && old.Runtime == as.Runtime {
			as.ID = old.ID
		} else {
			as.ID = podidentity.NewAssociationID()
		}
		cfg.Associations = append(cfg.Associations, as)
	}
	return cfg, nil
}

// newS3Admin is a fresh key pair for the S3 stand-in's admin.
func newS3Admin() *podidentity.Keys {
	return &podidentity.Keys{AccessKeyID: "KINDAWSADMIN" + randomHex(4), SecretAccessKey: randomHex(20)}
}

// previousConfig is the pod identity config the cluster has now, empty
// before the first install.
func previousConfig(ctx context.Context, c *kube.Client) (*podidentity.Config, error) {
	prev := &podidentity.Config{}
	data, err := existingSecret(ctx, c, PodIdentitySecret)
	if err != nil {
		return nil, err
	}
	if b, ok := data["config.json"]; ok {
		// Unreadable keys are an error, not a reason to issue new ones: new
		// keys would lock out every pod holding the old.
		if err := json.Unmarshal(b, prev); err != nil {
			return nil, fmt.Errorf("the %s Secret's config.json: %w", PodIdentitySecret, err)
		}
	}
	return prev, nil
}

// s3AuthConfig is the gateway's -auth-config document (localcloud-aws's
// internal/s3 AuthConfig; docs/reference/gateway.md).
//
//nolint:govet // fieldalignment: the field order is the document's
type s3AuthConfig struct {
	Identities []s3AuthIdentity `json:"identities"`
	Sessions   *s3AuthSessions  `json:"sessions,omitempty"`
}

// s3AuthIdentity is one static key pair: an admin, or a policy document.
//
//nolint:govet // fieldalignment: the field order is the document's
type s3AuthIdentity struct {
	Name            string          `json:"name"`
	AccessKeyID     string          `json:"accessKeyId"`
	SecretAccessKey string          `json:"secretAccessKey"`
	Admin           bool            `json:"admin,omitempty"`
	Policy          json.RawMessage `json:"policy,omitempty"`
}

// s3AuthSessions verifies the Pod Identity agent's sessions.
//
//nolint:govet // fieldalignment: the field order is the document's
type s3AuthSessions struct {
	Issuer   string                     `json:"issuer"`
	Key      string                     `json:"key"`
	Policies map[string]json.RawMessage `json:"policies"`
}

// s3AdminName is the admin's identity, whose keys create the buckets and
// serve s3 sync and s3 env.
const s3AdminName = "kind-aws-admin"

// basePolicy is podidentity.BasePolicy's document: every S3 action on every
// bucket. Every session names it, and carries its association's grants as
// its session policy, which must allow too; so the config names no
// association and never changes with one. Default deny: a session naming
// no policy reads nothing.
const basePolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],` +
	`"Resource":["arn:aws:s3:::*","arn:aws:s3:::*/*"]}]}`

func adminIdentity(k podidentity.Keys) s3AuthIdentity {
	return s3AuthIdentity{Name: s3AdminName, AccessKeyID: k.AccessKeyID, SecretAccessKey: k.SecretAccessKey, Admin: true}
}

// grantIdentity is a static key pair allowed an association's S3 grants:
// the policy document a session of that association carries
// (podidentity.SessionPolicy), so a key and a session are allowed the same.
// No grants is an explicit deny: the key is known and refused.
func grantIdentity(name string, k podidentity.Keys, grants *config.S3Access) (s3AuthIdentity, error) {
	doc, err := podidentity.SessionPolicy(grants)
	if err != nil {
		return s3AuthIdentity{}, err
	}
	return s3AuthIdentity{
		Name: name, AccessKeyID: k.AccessKeyID, SecretAccessKey: k.SecretAccessKey, Policy: json.RawMessage(doc),
	}, nil
}

// s3Auth is an auth config: the admin, then the static identities, and with
// a session key the agent's sessions under podidentity.BasePolicy.
func s3Auth(admin podidentity.Keys, statics []s3AuthIdentity, sessionKey string) ([]byte, error) {
	c := s3AuthConfig{Identities: append([]s3AuthIdentity{adminIdentity(admin)}, statics...)}
	if sessionKey != "" {
		c.Sessions = &s3AuthSessions{
			Issuer: podidentity.SessionIssuer, Key: sessionKey,
			Policies: map[string]json.RawMessage{podidentity.BasePolicy: json.RawMessage(basePolicy)},
		}
	}
	return json.MarshalIndent(c, "", "  ")
}

// s3 runs a kind-aws cluster's S3 stand-in, published on this machine
// through kind-aws's own load balancer class. Its auth config holds the
// admin and the sessions, never an association (kind-aws#61).
func s3(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, cfg *podidentity.Config) error {
	if f.S3 == nil {
		return nil
	}
	auth, err := s3Auth(*cfg.Admin, nil, cfg.SessionKey)
	if err != nil {
		return err
	}
	return applyS3(ctx, w, c, DefaultInstance(), f.S3, auth)
}

// s3Objects are a kind-aws cluster's S3 objects when it serves S3 itself.
func s3Objects(f *config.File, cfg *podidentity.Config) ([]runtimeObject, error) {
	auth, err := s3Auth(*cfg.Admin, nil, cfg.SessionKey)
	if err != nil {
		return nil, err
	}
	return gatewayObjects(DefaultInstance(), f.S3, auth), nil
}

// applyS3 applies an instance's S3 stand-in with its auth config: the
// gateway, or, when the cluster has the localaws add-on, a forward to that
// add-on's gateway, which is given the auth config to merge.
func applyS3(ctx context.Context, w io.Writer, c *kube.Client, in Instance, s *config.S3, auth []byte) error {
	la, found, err := findLocalAWS(ctx, c, s.LocalAWSNamespace)
	if err != nil {
		return err
	}
	if !found {
		return c.Apply(ctx, w, gatewayObjects(in, s, auth)...)
	}
	if err := c.Apply(ctx, w, forwardObjects(in, s, auth, la)...); err != nil {
		return err
	}
	return la.attach(ctx, w, c, in.Namespace, auth)
}

// s3Labels are the stand-in's labels, and the selector among them.
func s3Labels() (lbl, sel map[string]string) {
	lbl = labels(componentS3)
	sel = map[string]string{appLabel: s3Name}
	for k, v := range sel {
		lbl[k] = v
	}
	return lbl, sel
}

// s3ConfigObject is the instance's auth config. With the localaws add-on it
// is not mounted, but still where the admin's keys are kept, and it names
// the add-on's namespace, for uninstall.
func s3ConfigObject(in Instance, auth []byte, la *localAWS) *corev1.Secret {
	lbl, _ := s3Labels()
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: in.Namespace, Labels: lbl},
		Data:       map[string][]byte{s3AuthFile: auth},
	}
	if la != nil {
		s.Annotations = map[string]string{localawsAnnotation: la.Namespace}
	}
	return s
}

// s3Service is the stand-in's Service: a kind-aws cluster's is published on
// this machine; a services instance has no load balancer controller, and is
// reached in the cluster or through a port forward.
func s3Service(in Instance, s *config.S3) *corev1.Service {
	lbl, sel := s3Labels()
	svc := corev1.ServiceSpec{
		Selector: sel,
		Ports:    []corev1.ServicePort{{Name: "s3", Port: s.Port, TargetPort: intstr.FromInt32(s3InternalPort)}},
	}
	if in.Namespace == Namespace {
		class := config.OwnClass
		svc.Type, svc.LoadBalancerClass = corev1.ServiceTypeLoadBalancer, &class
	}
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: in.Namespace, Labels: lbl}, Spec: svc}
}

// gatewayObjects are the S3 stand-in's objects when it serves S3 itself: its
// auth config, its claim, its Service and the gateway.
func gatewayObjects(in Instance, s *config.S3, auth []byte) []runtimeObject {
	lbl, _ := s3Labels()
	return []runtimeObject{
		s3ConfigObject(in, auth, nil),
		&corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: s3Name + "-data", Namespace: in.Namespace, Labels: lbl},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName: in.storageClass(),
				Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(s.Storage),
				}},
			},
		},
		s3Service(in, s),
		s3Deployment(in, s),
	}
}

// forwardObjects are the S3 stand-in's objects when the localaws add-on's
// gateway serves S3: its auth config, its Service, and a forward to that
// gateway, so every name and port stays as it was. A claim an earlier
// install made stays, unused, until uninstall.
func forwardObjects(in Instance, s *config.S3, auth []byte, la *localAWS) []runtimeObject {
	return []runtimeObject{s3ConfigObject(in, auth, la), s3Service(in, s), forwardDeployment(in, s, la)}
}

// s3Pod is the stand-in's pod: one container, as the gateway image's user.
func s3Pod(in Instance, ct corev1.Container, volumes []corev1.Volume) corev1.PodSpec {
	yes, no, uid := true, false, gatewayUID
	ct.Name = s3Container
	ct.Ports = []corev1.ContainerPort{{Name: "s3", ContainerPort: s3InternalPort}}
	ct.SecurityContext = &corev1.SecurityContext{
		AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
		Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
	p := corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: &yes, RunAsUser: &uid, FSGroup: &uid,
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Containers: []corev1.Container{ct},
		Volumes:    volumes,
	}
	in.pods(&p)
	return p
}

// s3Workload is the stand-in's Deployment around its pod.
func s3Workload(in Instance, pod corev1.PodSpec) *appsv1.Deployment {
	one := int32(1)
	lbl, sel := s3Labels()
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: s3Name, Namespace: in.Namespace, Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			// One pod on the claim at a time.
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl}, Spec: pod},
		},
	}
}

// s3Deployment runs the gateway, serving S3 only, its data on the claim. It
// reads its auth config again when the Secret changes, so nothing here
// changes with an identity or a grant, and nothing rolls for one.
func s3Deployment(in Instance, s *config.S3) *appsv1.Deployment {
	ct := corev1.Container{
		Image: s3Image(s),
		Args: []string{
			"-listen", fmt.Sprintf(":%d", s3InternalPort), "-services", "s3", "-log-format", "json",
			"-data-dir", s3DataDir, "-auth", "sigv4", "-auth-config", s3ConfigDir + "/" + s3AuthFile,
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path: "/_localaws/health", Port: intstr.FromInt32(s3InternalPort),
			}},
			PeriodSeconds: 3,
		},
		VolumeMounts: []corev1.VolumeMount{
			{Name: volData, MountPath: "/data"},
			// The whole directory, never a subPath: the kubelet updates it.
			{Name: volConfig, MountPath: s3ConfigDir, ReadOnly: true},
		},
	}
	return s3Workload(in, s3Pod(in, ct, []corev1.Volume{
		{Name: volData, VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s3Name + "-data"},
		}},
		{Name: volConfig, VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: s3ConfigSecret},
		}},
	}))
}

// forwardDeployment runs the gateway image's TCP forward to the localaws
// add-on's gateway.
func forwardDeployment(in Instance, s *config.S3, la *localAWS) *appsv1.Deployment {
	ct := corev1.Container{
		Image: s3Image(s),
		Args:  []string{"forward", "-listen", fmt.Sprintf(":%d", s3InternalPort), "-to", la.target()},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{
				Port: intstr.FromInt32(s3InternalPort),
			}},
			PeriodSeconds: 3,
		},
	}
	return s3Workload(in, s3Pod(in, ct, nil))
}
