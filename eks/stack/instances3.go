// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/internal/output"
	"github.com/localcloud-io/localcloud-aws/eks/internal/s3sync"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
)

// S3 in a services instance. There is no Pod Identity to issue sessions and
// inject an endpoint, so it works as the instance's RDS IAM and STS do: a pod
// is given the association's static keys (IAMKeysSecret) and the explicit
// endpoint, AWS_ENDPOINT_URL_S3. The real S3 names are not rewritten: clients
// dial them over TLS, and pods do not trust the instance's CA.

// instanceAuth is a services instance's auth config: its admin, every
// association's static keys allowed its grants (read gets and lists, write
// also puts and deletes, each on the buckets named), and, on a kind-aws
// cluster, the agent's sessions.
func instanceAuth(f *config.File, admin podidentity.Keys, keys iamKeys, sessionKey string) ([]byte, error) {
	var ids []s3AuthIdentity
	for _, a := range f.PodIdentity {
		if k, ok := keys[a.Key()]; ok {
			id, err := grantIdentity(serviceName(a), k, a.S3)
			if err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
	}
	return s3Auth(admin, ids, sessionKey)
}

// instanceS3 runs a services instance's S3 stand-in, keeping the admin's keys
// an earlier install made.
func instanceS3(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File, keys iamKeys) error {
	if f.S3 == nil {
		return nil
	}
	admin, found, err := instanceS3Admin(ctx, c, in.Namespace)
	if err != nil {
		return err
	}
	if !found {
		admin = *newS3Admin()
	}
	auth, err := instanceAuth(f, admin, keys, in.SessionKey)
	if err != nil {
		return err
	}
	return applyS3(ctx, w, c, in, f.S3, auth)
}

// seaweedIdentities is the identity config of the S3 stand-in before this
// one (SeaweedFS's), read only for its admin's keys, which an upgrade keeps.
type seaweedIdentities struct {
	Identities []struct {
		Name        string              `json:"name"`
		Credentials []map[string]string `json:"credentials"`
	} `json:"identities"`
}

// seaweedIdentitiesFile is where SeaweedFS's identity config was.
const seaweedIdentitiesFile = "s3.json"

// instanceS3Admin is the admin's keys in an instance's S3 config, and
// whether it has one.
func instanceS3Admin(ctx context.Context, c *kube.Client, ns string) (admin podidentity.Keys, found bool, err error) {
	s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, s3ConfigSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return admin, false, nil
	}
	if err != nil {
		return admin, false, err
	}
	if raw, ok := s.Data[s3AuthFile]; ok {
		var auth s3AuthConfig
		if err := json.Unmarshal(raw, &auth); err != nil {
			return admin, false, fmt.Errorf("the %s/%s Secret's %s: %w", ns, s3ConfigSecret, s3AuthFile, err)
		}
		for _, id := range auth.Identities {
			if id.Name == s3AdminName {
				return podidentity.Keys{AccessKeyID: id.AccessKeyID, SecretAccessKey: id.SecretAccessKey}, true, nil
			}
		}
		return admin, false, fmt.Errorf("the %s/%s Secret has no %s identity", ns, s3ConfigSecret, s3AdminName)
	}
	// An instance SeaweedFS served: its admin's keys carry over.
	var ids seaweedIdentities
	if err := json.Unmarshal(s.Data[seaweedIdentitiesFile], &ids); err != nil {
		return admin, false, fmt.Errorf("the %s/%s Secret's %s: %w", ns, s3ConfigSecret, seaweedIdentitiesFile, err)
	}
	for _, id := range ids.Identities {
		if id.Name == s3AdminName && len(id.Credentials) > 0 {
			return podidentity.Keys{
				AccessKeyID: id.Credentials[0]["accessKey"], SecretAccessKey: id.Credentials[0]["secretKey"],
			}, true, nil
		}
	}
	return admin, false, fmt.Errorf("the %s/%s Secret has no %s identity", ns, s3ConfigSecret, s3AdminName)
}

// createBuckets creates the instance's buckets through the S3 API, with the
// admin's keys, over a port forward to the stand-in: once its S3 checks
// requests against the auth config this install wrote, each missing bucket is
// created (one already there is fine), then all are listed, and each must be
// there.
func createBuckets(ctx context.Context, w io.Writer, c *kube.Client, in Instance, f *config.File) error {
	if f.S3 == nil || len(f.S3.Buckets) == 0 {
		return nil
	}
	admin, _, err := instanceS3Admin(ctx, c, in.Namespace)
	if err != nil {
		return err
	}
	state, err := expectedS3Auth(ctx, c, in.Namespace)
	if err != nil {
		return err
	}
	endpoint, stop, err := forwardToPod(ctx, c, in.Namespace, servicesSelector(componentS3), s3InternalPort)
	if err != nil {
		return err
	}
	defer stop()
	if err := ensureBuckets(ctx, endpoint, state, f.Region, admin, f.S3.Buckets, localawsWait); err != nil {
		return err
	}
	for _, b := range f.S3.Buckets {
		output.Progress(w, "  bucket %s", b)
	}
	return nil
}

// ensureBuckets waits for the S3 at endpoint to check requests against
// state, creates each bucket with the admin's keys, and checks every one is
// listed.
func ensureBuckets(
	ctx context.Context, endpoint, state, region string, admin podidentity.Keys, buckets []string,
	timeout time.Duration,
) error {
	if err := waitS3Auth(ctx, endpoint, state, timeout); err != nil {
		return err
	}
	cl := s3sync.New(endpoint, region, admin.AccessKeyID, admin.SecretAccessKey)
	if err := s3sync.EnsureBuckets(ctx, cl, buckets); err != nil {
		return err
	}
	missing, err := s3sync.MissingBuckets(ctx, cl, buckets)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("the S3 stand-in does not list bucket %s", strings.Join(missing, ", "))
	}
	return nil
}

// expectedS3Auth is the state the S3 serving the instance in ns checks
// requests against once its last install is live: its own auth config's, or
// the localaws add-on's merge.
func expectedS3Auth(ctx context.Context, c *kube.Client, ns string) (string, error) {
	s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, s3ConfigSecret, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	lns, attached := s.Annotations[localawsAnnotation]
	if !attached {
		return authState(s.Data[s3AuthFile]), nil
	}
	la, err := c.CS.CoreV1().Secrets(lns).Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return authState(la.Data[localawsAuth]), nil
}

// detachS3 takes the instance in ns out of the localaws add-on's S3, when
// it is in it.
func detachS3(ctx context.Context, w io.Writer, c *kube.Client, ns string) error {
	s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, s3ConfigSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lns, attached := s.Annotations[localawsAnnotation]
	if !attached {
		return nil
	}
	return (&localAWS{Namespace: lns}).detach(ctx, w, c, ns)
}

// forwardToPod opens a port forward to a ready pod matching selector in ns,
// and returns its URL on this machine, good until stop is called.
func forwardToPod(ctx context.Context, c *kube.Client, ns, selector string, port int) (string, func(), error) {
	pods, err := c.CS.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return "", nil, err
	}
	i := slices.IndexFunc(pods.Items, podReady)
	if i < 0 {
		return "", nil, fmt.Errorf("no ready pod in namespace %s matches %s", ns, selector)
	}
	local, stop, err := c.Forward(ctx, ns, pods.Items[i].Name, port)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("http://127.0.0.1:%d", local), stop, nil
}

// S3Access is admin access to a services instance's S3 stand-in.
type S3Access struct {
	Admin     podidentity.Keys
	Namespace string
	Region    string
	// Port is its Service's port.
	Port int32
}

// InstanceS3 reads how to reach the S3 stand-in of the instance in ns.
func InstanceS3(ctx context.Context, c *kube.Client, ns string) (*S3Access, error) {
	if ns == Namespace {
		return nil, errors.New("namespace " + Namespace + " is a kind-aws cluster's own instance: " +
			"run this without -context and -namespace")
	}
	admin, found, err := instanceS3Admin(ctx, c, ns)
	if err != nil {
		return nil, err
	}
	st, err := c.CS.CoreV1().ConfigMaps(ns).Get(ctx, StateConfigMap, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	port, err := instanceS3Port(ctx, c, ns)
	if err != nil {
		return nil, err
	}
	if !found || port == 0 {
		return nil, fmt.Errorf("the services instance in namespace %s has no S3 stand-in: "+
			"give its file an s3: section and run services install", ns)
	}
	region := st.Data[stateRegion]
	if region == "" {
		region = config.DefaultRegion
	}
	return &S3Access{Admin: admin, Namespace: ns, Region: region, Port: port}, nil
}

// Forward opens a port forward to the stand-in (the gateway, or its forward
// to the localaws add-on's) and returns its URL on this machine, good until
// stop is called. s3sync talks to S3 through it.
func (s *S3Access) Forward(ctx context.Context, c *kube.Client) (endpoint string, stop func(), err error) {
	return forwardToPod(ctx, c, s.Namespace, servicesSelector(componentS3), s3InternalPort)
}

// podReady reports whether a pod is ready and not on its way out.
func podReady(p corev1.Pod) bool {
	if p.DeletionTimestamp != nil {
		return false
	}
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// instanceS3Port is the S3 stand-in's Service port in ns, 0 without one.
func instanceS3Port(ctx context.Context, c *kube.Client, ns string) (int32, error) {
	svcs, err := c.CS.CoreV1().Services(ns).List(ctx, metav1.ListOptions{LabelSelector: servicesSelector(componentS3)})
	if err != nil || len(svcs.Items) == 0 || len(svcs.Items[0].Spec.Ports) == 0 {
		return 0, err
	}
	return svcs.Items[0].Spec.Ports[0].Port, nil
}

// instanceS3Endpoint is the S3 stand-in's in-cluster URL in ns, "" without
// one.
func instanceS3Endpoint(ctx context.Context, c *kube.Client, ns string) (string, error) {
	port, err := instanceS3Port(ctx, c, ns)
	if err != nil || port == 0 {
		return "", err
	}
	return s3Endpoint(Instance{Namespace: ns}, port), nil
}
