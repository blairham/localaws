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
	template string
	starts   int
	mu       sync.Mutex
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
	k := &kube{c: f.c, poll: time.Millisecond}
	k.proxy = f.proxy
	return k, f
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
	if _, err := f.c.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); err != nil {
		f.stop()
		return nil
	}
	d, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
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

// Engines on Kubernetes are a later driver's: the option is refused before
// anything is made.
func TestKubeRefusesEngines(t *testing.T) {
	t.Parallel()
	k, f := newFakeKube(t)
	p := packOn(k)
	ctx := context.Background()
	_, err := p.Install(ctx, fakeSession{}, pack.Request{Options: map[string]string{"engines": "true"}})
	if err == nil || !strings.Contains(err.Error(), "Docker session only") {
		t.Fatalf("Install = %v", err)
	}
	if _, err := f.c.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{}); err == nil {
		t.Fatal("a refused install made the gateway")
	}
}
