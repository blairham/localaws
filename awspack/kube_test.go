// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/localcloud-io/localcloud/pack"
	"github.com/localcloud-io/localcloud/pack/conformance"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// fakeKube is a fake clientset whose Deployment is always rolled out, and a
// pod: a real gateway, started from the pod template, replaced whenever the
// template changes (as a rollout replaces the pod) and gone with the
// namespace.
type fakeKube struct {
	c        *fake.Clientset
	gw       *gateway.Gateway
	stack    *fakeStack
	template string
	// ns is the gateway's namespace when it is not the pack's.
	ns     string
	starts int
	mu     sync.Mutex
}

func newFakeKube(t *testing.T) (*kube, *fakeKube) {
	t.Helper()
	f := &fakeKube{c: fake.NewClientset()}
	f.c.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		get := a.(k8stesting.GetAction) //nolint:errcheck,forcetypeassert // a get reactor
		obj, err := f.c.Tracker().Get(a.GetResource(), get.GetNamespace(), get.GetName())
		if err != nil {
			return true, nil, err
		}
		d := obj.(*appsv1.Deployment).DeepCopy() //nolint:errcheck,forcetypeassert // the deployments resource
		d.Status = appsv1.DeploymentStatus{
			ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1,
		}
		return true, d, nil
	})
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stop()
	})
	f.stack = &fakeStack{}
	k := &kube{c: f.c, poll: time.Millisecond, stack: f.stack}
	k.proxy = f.proxy
	return k, f
}

// fakeStack counts what the engines option asked of the eks stack.
type fakeStack struct {
	certManagers, uninstalls int
	mu                       sync.Mutex
}

func (s *fakeStack) certManager(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.certManagers++
	return nil
}

func (s *fakeStack) uninstall(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uninstalls++
	return nil
}

func (f *fakeKube) stop() {
	if f.gw != nil {
		_ = f.gw.Close() //nolint:errcheck // gone either way
		f.gw, f.template = nil, ""
	}
}

// pod is the gateway the current Deployment runs, or nil.
func (f *fakeKube) pod(ctx context.Context) *gateway.Gateway {
	f.mu.Lock()
	defer f.mu.Unlock()
	ns := namespace
	if f.ns != "" {
		ns = f.ns
	}
	if _, err := f.c.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); err != nil {
		f.stop()
		return nil
	}
	d, err := f.c.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil || len(d.Spec.Template.Spec.Containers) != 1 {
		f.stop()
		return nil
	}
	c := d.Spec.Template.Spec.Containers[0]
	var services []string
	for _, e := range c.Env {
		if e.Name == "LOCALAWS_SERVICES" && e.Value != "" {
			services = strings.Split(e.Value, ",")
		}
	}
	template := c.Image + " " + strings.Join(services, ",")
	if f.gw == nil || f.template != template {
		f.stop()
		f.gw, f.template = gateway.New(services, "test", quiet()), template
		f.starts++
	}
	return f.gw
}

func (f *fakeKube) proxy(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	g := f.pod(ctx)
	if g == nil {
		return nil, 0, errors.New("service unavailable")
	}
	data, code := serve(g, method, path, body)
	return data, code, nil
}

// The Kubernetes backend, on a fake clientset, passes the contract.
func TestKubeConforms(t *testing.T) {
	t.Parallel()
	k, _ := newFakeKube(t)
	conformance.Run(t, conformance.Config{Pack: packOn(k), Session: fakeSession{}, Cloud: Cloud})
}

// A change of services leaves the pod template alone, so the pod and its
// state survive it; a new image rolls the pod.
func TestKubeDoesNotRollThePodForAChangeOfServices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k, f := newFakeKube(t)
	p := packOn(k)
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{}); err != nil {
		t.Fatal(err)
	}
	st, err := p.Install(ctx, fakeSession{}, pack.Request{Services: []string{"sqs", "s3"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.starts != 1 || len(st.Services) != 2 {
		t.Fatalf("%d pod starts, status %+v: want one start, two services", f.starts, st)
	}
	d, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Annotations[annotationServices]; got != "s3,sqs" {
		t.Fatalf("services annotation %q, want s3,sqs", got)
	}
	if _, err := p.Install(
		ctx,
		fakeSession{},
		pack.Request{Options: map[string]string{"image": "localcloud-aws:dev"}},
	); err != nil {
		t.Fatal(err)
	}
	if f.starts != 2 {
		t.Fatalf("%d pod starts after a new image, want 2", f.starts)
	}
}

func TestKubeObjects(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	p := packOn(k)
	ctx := context.Background()
	if _, err := p.Install(
		ctx,
		fakeSession{},
		pack.Request{Options: map[string]string{"node-port": "31111"}},
	); err != nil {
		t.Fatal(err)
	}
	svc, err := f.c.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Type != corev1.ServiceTypeNodePort || svc.Spec.Ports[0].NodePort != 31111 {
		t.Fatalf("service %+v", svc.Spec)
	}
	_, err = p.Install(ctx, fakeSession{}, pack.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if svc, err = f.c.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{}); err != nil ||
		svc.Spec.Ports[0].NodePort != DefaultNodePort {
		t.Fatalf("node port not moved back: %v %+v", err, svc)
	}
	d, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := d.Spec.Template.Spec.Containers[0]
	if sc := c.SecurityContext; sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
		c.ReadinessProbe == nil || c.Image != ReleaseImage+":1.2.3" {
		t.Fatalf("container %+v", c)
	}
}

// The gateway's S3 auth config: the Secret s3-auth, of which the pack owns
// only localaws.json, mounted as a directory beside the data volume; a
// gateway from before them gets both in one roll; Uninstall takes the
// Secret away.
func TestKubeS3Auth(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	p := packOn(k)
	ctx := context.Background()
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{}); err != nil {
		t.Fatal(err)
	}
	secrets := f.c.CoreV1().Secrets(namespace)
	s, err := secrets.Get(ctx, s3AuthSecret, metav1.GetOptions{})
	const identity = `{"identities":[{"name":"localaws","accessKeyId":"test","secretAccessKey":"test","admin":true}]}`
	if err != nil || len(s.Data) != 1 || s.Labels[labelName] != name ||
		s.Labels["app.kubernetes.io/managed-by"] != managedBy || string(s.Data[s3AuthKey]) != identity {
		t.Fatalf("Secret %s: %v %+v", s3AuthSecret, err, s)
	}
	pod := gatewayPod(ctx, t, f)
	if !hasVolumes(&pod) || pod.SecurityContext.FSGroup == nil || *pod.SecurityContext.FSGroup != 65532 {
		t.Fatalf("pod %+v", pod)
	}
	if args := strings.Join(pod.Containers[0].Args, " "); !strings.Contains(args,
		"-data-dir /var/lib/localaws -auth auto -auth-config /etc/localaws/s3-auth/auth.json") {
		t.Errorf("the gateway runs %q", args)
	}
	for _, v := range pod.Volumes {
		if v.Name == s3AuthVolume && (v.Secret.Optional == nil || !*v.Secret.Optional) {
			t.Errorf("the Secret's volume is not optional: %+v", v)
		}
	}
	for _, m := range pod.Containers[0].VolumeMounts {
		if m.Name == s3AuthVolume && (!m.ReadOnly || m.SubPath != "") {
			t.Errorf("mount %+v, want the whole directory, read-only", m)
		}
	}

	// What the eks module wrote stays; localaws.json is the pack's.
	s.Data["eks-shop.json"], s.Data["auth.json"], s.Data[s3AuthKey] = []byte("{}"), []byte(`{"x":1}`), []byte("changed")
	s.Data["locked"] = []byte("true")
	if _, err = secrets.Update(ctx, s, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	starts := f.starts
	if _, err = p.Install(ctx, fakeSession{}, pack.Request{}); err != nil {
		t.Fatal(err)
	}
	if s, err = secrets.Get(ctx, s3AuthSecret, metav1.GetOptions{}); err != nil || len(s.Data) != 4 ||
		string(s.Data["auth.json"]) != `{"x":1}` || string(s.Data["eks-shop.json"]) != "{}" ||
		string(s.Data["locked"]) != "true" || string(s.Data[s3AuthKey]) != s3AuthIdentity {
		t.Errorf("after a second Install: %v %+v", err, s)
	}
	if f.starts != starts {
		t.Errorf("a second Install rolled the pod (%d starts, was %d)", f.starts, starts)
	}

	// A gateway installed before the mounts.
	d, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.Spec.Template.Spec.Volumes, d.Spec.Template.Spec.Containers[0].VolumeMounts = nil, nil
	if _, err = f.c.AppsV1().Deployments(namespace).Update(ctx, d, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Install(ctx, fakeSession{}, pack.Request{}); err != nil {
		t.Fatal(err)
	}
	if pod = gatewayPod(ctx, t, f); !hasVolumes(&pod) {
		t.Errorf("the upgrade did not add the volumes: %+v", pod)
	}

	if err = p.Uninstall(ctx, fakeSession{}); err != nil {
		t.Fatal(err)
	}
	if _, err = secrets.Get(ctx, s3AuthSecret, metav1.GetOptions{}); err == nil {
		t.Error("the Secret is still there after Uninstall")
	}
}

// engines=true on Kubernetes runs the gateway with -engines kube as its own
// ServiceAccount, bound to namespaced Roles only; turning it off takes the
// engines and the Roles away.
func TestKubeEngines(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	p := packOn(k)
	ctx := context.Background()
	// A cluster with kind-aws's add-ons: the stack's lease is there.
	if _, err := f.c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: kindAWSNamespace},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{Options: map[string]string{"engines": "true"}}); err != nil {
		t.Fatal(err)
	}
	pod := gatewayPod(ctx, t, f)
	if args := strings.Join(pod.Containers[0].Args, " "); !strings.Contains(args, "-engines kube") ||
		strings.Contains(args, "ports") || pod.ServiceAccountName != serviceAccount {
		t.Errorf("the gateway runs %q as %q", args, pod.ServiceAccountName)
	}
	if _, err := f.c.CoreV1().Namespaces().Get(ctx, enginesNamespace, metav1.GetOptions{}); err != nil {
		t.Errorf("the engines' namespace: %v", err)
	}
	for _, ns := range []string{enginesNamespace, namespace, kubeSystem, kindAWSNamespace} {
		role, err := f.c.RbacV1().Roles(ns).Get(ctx, enginesRBAC, metav1.GetOptions{})
		if err != nil || len(role.Rules) == 0 {
			t.Errorf("Role in %s: %v", ns, err)
		}
		rb, err := f.c.RbacV1().RoleBindings(ns).Get(ctx, enginesRBAC, metav1.GetOptions{})
		if err != nil || rb.Subjects[0].Name != serviceAccount || rb.Subjects[0].Namespace != namespace {
			t.Errorf("RoleBinding in %s: %v %+v", ns, err, rb)
		}
	}
	if crb, _ := f.c.RbacV1().ClusterRoleBindings().List(ctx, metav1.ListOptions{}); len(crb.Items) != 0 {
		t.Errorf("cluster-wide bindings: %+v", crb.Items)
	}
	if f.stack.certManagers != 1 {
		t.Errorf("cert-manager ensured %d times", f.stack.certManagers)
	}
	if sp, ok, err := k.installed(ctx); err != nil || !ok || !sp.Engines {
		t.Errorf("installed = %+v, %t, %v", sp, ok, err)
	}

	// Off again: the gateway rolls without them, then the engines go.
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{}); err != nil {
		t.Fatal(err)
	}
	pod = gatewayPod(ctx, t, f)
	if args := strings.Join(pod.Containers[0].Args, " "); strings.Contains(args, "-engines") ||
		pod.ServiceAccountName != "" {
		t.Errorf("after engines=false the gateway runs %q", args)
	}
	if f.stack.uninstalls != 1 {
		t.Errorf("the engines' instance was uninstalled %d times", f.stack.uninstalls)
	}
	if _, err := f.c.CoreV1().Namespaces().Get(ctx, enginesNamespace, metav1.GetOptions{}); err == nil {
		t.Error("the engines' namespace is still there")
	}
	for _, ns := range []string{namespace, kubeSystem, kindAWSNamespace} {
		if _, err := f.c.RbacV1().Roles(ns).Get(ctx, enginesRBAC, metav1.GetOptions{}); err == nil {
			t.Errorf("the Role in %s is still there", ns)
		}
	}
}

// gatewayPod is the gateway Deployment's pod template.
func gatewayPod(ctx context.Context, t *testing.T, f *fakeKube) corev1.PodSpec {
	t.Helper()
	d, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Spec
}

// The engines' pools reach the gateway as its flags when they are set.
func TestKubeEnginesPools(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	ctx := context.Background()
	if _, err := packOn(k).Install(ctx, fakeSession{}, pack.Request{Options: map[string]string{
		"engines": "true", "engines-host-ports": "none", "engines-node-ports": "none",
	}}); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(gatewayPod(ctx, t, f).Containers[0].Args, " ")
	if !strings.Contains(args, "-engines kube") ||
		!strings.Contains(args, "-engines-host-ports none -engines-node-ports none") {
		t.Errorf("the gateway runs %q", args)
	}
}

// Without kind-aws's namespace there is no lease to take, and no Role for it.
func TestKubeEnginesWithoutKindAWS(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	p := packOn(k)
	ctx := context.Background()
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{Options: map[string]string{"engines": "true"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.RbacV1().Roles(kindAWSNamespace).Get(ctx, enginesRBAC, metav1.GetOptions{}); err == nil {
		t.Error("a Role in a namespace that does not exist")
	}
	if err := p.Uninstall(ctx, fakeSession{}); err != nil {
		t.Fatal(err)
	}
	if f.stack.uninstalls != 1 {
		t.Errorf("the engines' instance was uninstalled %d times", f.stack.uninstalls)
	}
	if _, err := f.c.RbacV1().Roles(kubeSystem).Get(ctx, enginesRBAC, metav1.GetOptions{}); err == nil {
		t.Error("the kube-system Role is still there")
	}
}
