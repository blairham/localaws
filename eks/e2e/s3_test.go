// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kpcluster "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"

	"github.com/localcloud-io/localcloud-aws/eks"
	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

const (
	// gatewayImage is the localcloud-aws gateway the S3 stand-in runs: make
	// image builds it.
	gatewayImage = stack.S3DevImage
	// cliImage is the AWS CLI the pods run their S3 requests with.
	cliImage = "amazon/aws-cli:2.22.0"
	// localawsNS is where the localaws add-on runs.
	localawsNS = stack.DefaultLocalAWSNamespace
	// localawsEndpoint is the add-on's gateway in the cluster.
	localawsEndpoint = "http://gateway." + localawsNS + ".svc.cluster.local:4566"
)

// The S3 stand-in on a plain kind cluster, in both of its shapes.
//
// eks alone: its own gateway serves S3. An associated pod reads and writes
// its bucket with its Pod Identity session and is refused another; a
// read-only role's write is refused; a pod with no association gets no
// credentials; a services instance's static keys read and write their bucket
// and are refused another.
//
// eks with the localaws add-on: the next install moves S3 to the add-on's
// gateway, one store behind the same endpoints. A bucket made through either
// endpoint is seen through the other, the same pods' sessions and keys are
// verified (and refused) there as before, localaws's own clients keep
// working with its keys, and unsigned requests are refused while eks is
// attached. Uninstalling both opens the add-on's S3 again.
func TestS3OnPlainKind(t *testing.T) {
	e := setup(t)
	const name, kubeContext = "scratch-lca-e2e-s3", "kind-scratch-lca-e2e-s3"
	kubeconfig := filepath.Join(e.dir, "s3-kubeconfig")
	t.Cleanup(func() {
		e.run(t, 5*time.Minute, "kind", "delete", "cluster", "--name", name, "--kubeconfig", kubeconfig)
	})
	if code := e.run(t, 10*time.Minute, "kind", "create", "cluster", "--name", name,
		"--kubeconfig", kubeconfig, "--wait", "3m"); code != 0 {
		t.Fatalf("kind create cluster: exit %d", code)
	}
	for _, img := range []string{image, gatewayImage} {
		if code := e.run(t, 5*time.Minute, "kind", "load", "docker-image", img, "--name", name); code != 0 {
			t.Fatalf("kind load docker-image %s: exit %d", img, code)
		}
	}
	cs := client(t, kubeconfig, kubeContext)
	dumpOnFailure(t, cs)
	p, err := existing.New(existing.Options{Kubeconfig: kubeconfig, Context: kubeContext})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	s, err := p.Open(ctx, kpcluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	clusterAddon := eks.Cluster(eks.ClusterOptions{File: parseCluster(t, name+`
s3:
  buckets: [data, other]
podIdentity:
  - namespace: default
    serviceAccount: app
    roleArn: arn:aws:iam::000000000000:role/app
    s3: { write: [data] }
  - namespace: default
    serviceAccount: reader
    roleArn: arn:aws:iam::000000000000:role/reader
    s3: { read: [data] }
`), Image: image})
	servicesAddon := eks.Services(eks.ServicesOptions{Namespace: "team-s3", File: parseServices(t, `
s3:
  buckets: [svc-data, svc-other]
podIdentity:
  - namespace: team-s3
    serviceAccount: worker
    roleArn: arn:aws:iam::000000000000:role/worker
    s3: { write: [svc-data] }
`)})
	install := func(phase string) {
		t.Helper()
		if _, ierr := clusterAddon.Install(ctx, s); ierr != nil {
			t.Fatalf("%s: cluster add-on install: %v", phase, ierr)
		}
		if _, ierr := servicesAddon.Install(ctx, s); ierr != nil {
			t.Fatalf("%s: services add-on install: %v", phase, ierr)
		}
	}

	// eks alone.
	install("eks alone")
	for _, sa := range []string{"app", "reader"} {
		if _, serr := cs.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: sa},
		}, metav1.CreateOptions{}); serr != nil {
			t.Fatal(serr)
		}
	}
	if args := s3Args(ctx, t, cs, stack.Namespace); !strings.Contains(args, "-auth sigv4") {
		t.Errorf("eks alone: the S3 stand-in runs %q, want the gateway", args)
	}
	s3Checks(ctx, t, cs, "eks alone")

	// eks with the localaws add-on.
	localaws(ctx, t, cs)
	runPod(ctx, t, cs, "localaws before eks", "default", "", localawsKeys(), `
aws --endpoint-url `+localawsEndpoint+` s3api create-bucket --bucket from-localaws
aws --endpoint-url `+localawsEndpoint+` s3api put-object --bucket from-localaws --key k --body /etc/hostname`)
	install("eks with localaws")
	if args := s3Args(ctx, t, cs, stack.Namespace); !strings.HasPrefix(args, "forward ") {
		t.Errorf("eks with localaws: the S3 stand-in runs %q, want a forward", args)
	}
	if args := s3Args(ctx, t, cs, "team-s3"); !strings.HasPrefix(args, "forward ") {
		t.Errorf("eks with localaws: team-s3's S3 stand-in runs %q, want a forward", args)
	}
	s3Checks(ctx, t, cs, "eks with localaws")
	// One store: what either endpoint made, the other lists.
	admin := eksAdmin(ctx, t, cs)
	runPod(ctx, t, cs, "eks's endpoint sees localaws's bucket", "default", "", admin, `
aws --endpoint-url http://s3.kind-aws.svc.cluster.local:8333 s3api create-bucket --bucket from-eks
aws --endpoint-url http://s3.kind-aws.svc.cluster.local:8333 s3api list-buckets --query 'Buckets[].Name' --output text \
  | tr '\t' '\n' | grep -x from-localaws
aws --endpoint-url http://s3.team-s3.svc.cluster.local:8333 s3api list-buckets --query 'Buckets[].Name' --output text \
  | tr '\t' '\n' | grep -x from-localaws`)
	runPod(ctx, t, cs, "localaws's clients keep working and see eks's buckets", "default", "", localawsKeys(), `
aws --endpoint-url `+localawsEndpoint+` s3api get-object --bucket from-localaws --key k /tmp/o
aws --endpoint-url `+localawsEndpoint+` s3api list-buckets --query 'Buckets[].Name' --output text | tr '\t' '\n' > /tmp/b
for b in from-eks data other svc-data svc-other; do grep -x "$b" /tmp/b; done`)
	runPod(ctx, t, cs, "unsigned requests are refused while eks is attached", "default", "", nil, `
if aws --no-sign-request --endpoint-url `+localawsEndpoint+` s3api list-objects-v2 --bucket from-localaws 2>/tmp/err; then
  echo "an unsigned request was served"; exit 1
fi
grep AccessDenied /tmp/err`)
	if st := localawsAuthState(ctx, t, cs); !strings.HasPrefix(st, "sha256:") {
		t.Errorf("the localaws gateway's S3 checks against %q, want eks's merged config", st)
	}

	// Uninstalling both opens the add-on's S3 again, explicitly.
	if uerr := servicesAddon.Uninstall(ctx, s); uerr != nil {
		t.Fatalf("services add-on uninstall: %v", uerr)
	}
	if st := localawsAuthState(ctx, t, cs); !strings.HasPrefix(st, "sha256:") {
		t.Errorf("with the cluster's instance still attached, the localaws gateway's S3 is %q", st)
	}
	if uerr := clusterAddon.Uninstall(ctx, s); uerr != nil {
		t.Fatalf("cluster add-on uninstall: %v", uerr)
	}
	if st := localawsAuthState(ctx, t, cs); st != "open" {
		t.Errorf("after both uninstalls the localaws gateway's S3 is %q, want open", st)
	}
	sec, err := cs.CoreV1().Secrets(localawsNS).Get(ctx, stack.LocalAWSAuthSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for k := range sec.Data {
		if strings.HasPrefix(k, "eks-") || k == "locked" {
			t.Errorf("after both uninstalls the s3-auth Secret still has %s", k)
		}
	}
	runPod(ctx, t, cs, "unsigned requests are served again", "default", "", nil, `
aws --no-sign-request --endpoint-url `+localawsEndpoint+` s3api list-objects-v2 --bucket from-localaws`)
}

// s3Checks are what the stand-in must allow and refuse, whichever gateway
// serves it.
func s3Checks(ctx context.Context, t *testing.T, cs kubernetes.Interface, phase string) {
	t.Helper()
	runPod(ctx, t, cs, phase+": an associated pod writes and reads its bucket", "default", "app", nil, `
aws s3api put-object --bucket data --key k --body /etc/hostname
aws s3api get-object --bucket data --key k /tmp/o
if aws s3api list-objects-v2 --bucket other 2>/tmp/err; then echo "another bucket was listed"; exit 1; fi
grep AccessDenied /tmp/err`)
	runPod(ctx, t, cs, phase+": a read-only role reads, and its write is refused", "default", "reader", nil, `
aws s3api get-object --bucket data --key k /tmp/o
if aws s3api put-object --bucket data --key r --body /etc/hostname 2>/tmp/err; then echo "the write was allowed"; exit 1; fi
grep AccessDenied /tmp/err`)
	if env := admittedEnv(ctx, t, cs, "default"); env["AWS_CONTAINER_CREDENTIALS_FULL_URI"] != "" ||
		env["AWS_ACCESS_KEY_ID"] != "" {
		t.Errorf("%s: a pod with no association got credentials: %v", phase, env)
	}
	keys := staticKeys(ctx, t, cs, "team-s3", "team-s3.worker")
	runPod(ctx, t, cs, phase+": a services instance's static keys", "team-s3", "", keys, `
export AWS_ENDPOINT_URL_S3=http://s3.team-s3.svc.cluster.local:8333
aws s3api put-object --bucket svc-data --key k --body /etc/hostname
aws s3api get-object --bucket svc-data --key k /tmp/o
if aws s3api list-objects-v2 --bucket svc-other 2>/tmp/err; then echo "another bucket was listed"; exit 1; fi
grep AccessDenied /tmp/err`)
}

// runPod runs script (sh, -e) in the AWS CLI image as service account sa
// (empty: default) with env, and fails the test unless it exits 0. A
// refusal is asserted inside the script, so a pod that cannot start fails.
func runPod(ctx context.Context, t *testing.T, cs kubernetes.Interface, what, ns, sa string, env map[string]string,
	script string,
) {
	t.Helper()
	vars := make([]corev1.EnvVar, 0, 2+len(env))
	vars = append(vars, corev1.EnvVar{Name: "AWS_REGION", Value: "us-east-1"}, corev1.EnvVar{Name: "AWS_PAGER", Value: ""})
	for k, v := range env {
		vars = append(vars, corev1.EnvVar{Name: k, Value: v})
	}
	p, err := cs.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "s3check-"},
		Spec: corev1.PodSpec{
			ServiceAccountName: sa, RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name: "cli", Image: cliImage, ImagePullPolicy: corev1.PullIfNotPresent, Env: vars,
				Command: []string{"sh", "-ec", script},
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("%s: creating the pod: %v", what, err)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		p, err = cs.CoreV1().Pods(ns).Get(ctx, p.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the pod never finished (%s)", what, p.Status.Phase)
		}
		time.Sleep(2 * time.Second)
	}
	logs, lerr := cs.CoreV1().Pods(ns).GetLogs(p.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if lerr != nil {
		logs = []byte("(no log: " + lerr.Error() + ")")
	}
	if p.Status.Phase != corev1.PodSucceeded {
		t.Errorf("%s: the pod %s; its log:\n%s", what, p.Status.Phase, logs)
	} else {
		t.Logf("%s: ok", what)
	}
}

// s3Args are the S3 stand-in's container's arguments in ns.
func s3Args(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns string) string {
	t.Helper()
	d, err := cs.AppsV1().Deployments(ns).Get(ctx, "s3", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(d.Spec.Template.Spec.Containers[0].Args, " ")
}

// staticKeys are a services instance's static keys for an association,
// from its kind-aws-iam Secret.
func staticKeys(ctx context.Context, t *testing.T, cs kubernetes.Interface, ns, prefix string) map[string]string {
	t.Helper()
	sec, err := cs.CoreV1().Secrets(ns).Get(ctx, stack.IAMKeysSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"AWS_ACCESS_KEY_ID":     string(sec.Data[prefix+".AWS_ACCESS_KEY_ID"]),
		"AWS_SECRET_ACCESS_KEY": string(sec.Data[prefix+".AWS_SECRET_ACCESS_KEY"]),
	}
}

// eksAdmin is the S3 admin's keys of the cluster's instance.
func eksAdmin(ctx context.Context, t *testing.T, cs kubernetes.Interface) map[string]string {
	t.Helper()
	sec, err := cs.CoreV1().Secrets(stack.Namespace).Get(ctx, "s3-config", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var auth struct {
		Identities []struct {
			Name, AccessKeyID, SecretAccessKey string
		} `json:"identities"`
	}
	if err := json.Unmarshal(sec.Data["auth.json"], &auth); err != nil {
		t.Fatal(err)
	}
	for _, id := range auth.Identities {
		if id.Name == "kind-aws-admin" {
			return map[string]string{"AWS_ACCESS_KEY_ID": id.AccessKeyID, "AWS_SECRET_ACCESS_KEY": id.SecretAccessKey}
		}
	}
	t.Fatal("no admin in kind-aws/s3-config")
	return nil
}

// localawsKeys are the keys localaws hands its clients.
func localawsKeys() map[string]string {
	return map[string]string{"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test"}
}

// localaws installs the localaws add-on's gateway as localcloud-aws's
// awspack makes it for sharing S3: its labels, the s3-auth Secret with its
// own keys mounted as a directory, -auth auto and a data directory.
func localaws(ctx context.Context, t *testing.T, cs kubernetes.Interface) {
	t.Helper()
	lbl := map[string]string{"app.kubernetes.io/name": "gateway", "app.kubernetes.io/managed-by": "localcloud"}
	sel := map[string]string{"app.kubernetes.io/name": "gateway"}
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: localawsNS, Labels: lbl},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Secrets(localawsNS).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: stack.LocalAWSAuthSecret, Labels: lbl},
		Data: map[string][]byte{"localaws.json": []byte(
			`{"identities":[{"name":"localaws","accessKeyId":"test","secretAccessKey":"test","admin":true}]}`,
		)},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	one, yes, no, uid := int32(1), true, false, int64(65532)
	if _, err := cs.AppsV1().Deployments(localawsNS).Create(ctx, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway", Labels: lbl},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one, Selector: &metav1.LabelSelector{MatchLabels: sel},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec: corev1.PodSpec{
					SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &yes, RunAsUser: &uid, FSGroup: &uid},
					Containers: []corev1.Container{{
						Name: "gateway", Image: gatewayImage, ImagePullPolicy: corev1.PullIfNotPresent,
						Args: []string{
							"-listen", ":4566", "-log-format", "json", "-data-dir", "/var/lib/localaws",
							"-auth", "auto", "-auth-config", "/etc/localaws/s3-auth/auth.json",
						},
						Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 4566}},
						ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
							Path: "/_localaws/health", Port: intstr.FromString("http"),
						}}, PeriodSeconds: 2},
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "s3-auth", MountPath: "/etc/localaws/s3-auth", ReadOnly: true},
							{Name: "data", MountPath: "/var/lib/localaws"},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "s3-auth", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: stack.LocalAWSAuthSecret, Optional: &yes,
						}}},
						{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
					},
				},
			},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CoreV1().Services(localawsNS).Create(ctx, &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway", Labels: lbl},
		Spec: corev1.ServiceSpec{Selector: sel, Ports: []corev1.ServicePort{{
			Name: "http", Port: 4566, TargetPort: intstr.FromString("http"),
		}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		d, err := cs.AppsV1().Deployments(localawsNS).Get(ctx, "gateway", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if d.Status.AvailableReplicas >= 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the localaws gateway never became ready")
		}
		time.Sleep(2 * time.Second)
	}
}

// localawsAuthState is what the localaws gateway's S3 checks requests
// against, from its health through the API server's service proxy.
func localawsAuthState(ctx context.Context, t *testing.T, cs kubernetes.Interface) string {
	t.Helper()
	raw, err := cs.CoreV1().Services(localawsNS).ProxyGet("http", "gateway", "http", "/_localaws/health", nil).DoRaw(ctx)
	if err != nil {
		t.Fatalf("the localaws gateway's health: %v", err)
	}
	var h struct {
		S3Auth string `json:"s3Auth"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatalf("the localaws gateway's health %s: %v", raw, err)
	}
	return h.S3Auth
}

func parseServices(t *testing.T, body string) *config.File {
	t.Helper()
	f, err := config.ParseServices([]byte(body), nil)
	if err != nil {
		t.Fatal(fmt.Errorf("services file: %w", err))
	}
	return f
}
