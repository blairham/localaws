// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

const testOwner = "addon-test"

var kubeSession = fakeSession{kind: engine.SessionKubernetes}

func openAddon(t *testing.T, o *AddonOptions) *localaws {
	t.Helper()
	a, err := AddonDriver("1.2.3").Open(t.Context(), o, cluster.Settings{Owner: testOwner})
	if err != nil {
		t.Fatal(err)
	}
	return a.(*localaws) //nolint:forcetypeassert // the driver's own type
}

// onFake points the add-on at a fake cluster, in its namespace and with its
// owner label, as newKubeIn would.
func onFake(t *testing.T, a *localaws) *fakeKube {
	t.Helper()
	k, f := newFakeKube(t)
	k.ns, k.extra = a.opts.Namespace, map[string]string{cluster.OwnerLabel(): a.owner}
	f.ns = a.opts.Namespace
	a.newKube = func(context.Context, cluster.Session) (*kube, error) { return k, nil }
	a.poll = time.Millisecond
	return f
}

func TestAddonDriverDefaultsAndRefusals(t *testing.T) {
	t.Parallel()
	d := AddonDriver("v1.2.3")
	if d.Name() != "localaws" {
		t.Errorf("Name() = %q", d.Name())
	}
	if _, ok := d.Options().(*AddonOptions); !ok {
		t.Errorf("Options() = %T", d.Options())
	}
	a := openAddon(t, &AddonOptions{})
	want := AddonOptions{
		Image: ReleaseImage + ":1.2.3", Namespace: "localcloud-aws", Region: "us-east-1",
		Services: gateway.Services, NodePort: DefaultNodePort,
	}
	if got, wanted := mustJSON(t, a.opts), mustJSON(t, want); got != wanted {
		t.Errorf("defaults %s, want %s", got, wanted)
	}

	if _, err := d.Open(t.Context(), &AddonOptions{}, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	_, err := d.Open(t.Context(), &AddonOptions{
		Namespace: "Not_A_Label", Services: []string{"s3", "nope"}, NodePort: 70000,
		EnginesHostPorts: "none", Storage: "lots",
	}, cluster.Settings{Owner: testOwner})
	var oe *cluster.OptionsError
	if !errors.As(err, &oe) || len(oe.Problems) != 5 {
		t.Errorf("bad options: %v, want an OptionsError with five problems", err)
	}
}

// With storage, the data volume is a claim of that size, the Deployment
// recreates its pod (a ReadWriteOnce claim is one pod's), and turning
// storage on later rolls the pod onto the claim.
func TestAddonStorage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := openAddon(t, &AddonOptions{Namespace: "aws"})
	f := onFake(t, a)
	if _, err := a.Install(ctx, kubeSession); err != nil {
		t.Fatal(err)
	}
	d, err := f.c.AppsV1().Deployments("aws").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v := d.Spec.Template.Spec.Volumes[1]; v.Name != dataVolume || v.EmptyDir == nil ||
		!slices.Contains(d.Spec.Template.Spec.Containers[0].Args, dataDir) {
		t.Fatalf("without storage: %+v, args %q", v, d.Spec.Template.Spec.Containers[0].Args)
	}
	a.opts.Storage = "2Gi"
	if _, err = a.Install(ctx, kubeSession); err != nil {
		t.Fatal(err)
	}
	c, err := f.c.CoreV1().PersistentVolumeClaims("aws").Get(ctx, dataClaim, metav1.GetOptions{})
	if err != nil || c.Spec.Resources.Requests.Storage().String() != "2Gi" || c.Labels[cluster.OwnerLabel()] != testOwner {
		t.Fatalf("claim: %v %+v", err, c)
	}
	if d, err = f.c.AppsV1().Deployments("aws").Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	if v := d.Spec.Template.Spec.Volumes[1]; v.PersistentVolumeClaim == nil ||
		v.PersistentVolumeClaim.ClaimName != dataClaim ||
		d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("with storage: %+v, strategy %q", v, d.Spec.Strategy.Type)
	}
}

// The engines' pools are checked as the gateway checks them, and reach its
// spec in the gateway's form.
func TestAddonEnginesPools(t *testing.T) {
	t.Parallel()
	a := openAddon(t, &AddonOptions{Engines: true, EnginesHostPorts: "none", EnginesNodePorts: " none"})
	if sp := a.spec(); sp.HostPorts != "none" || sp.NodePorts != "none" {
		t.Errorf("spec pools %q %q", sp.HostPorts, sp.NodePorts)
	}
	if sp := openAddon(t, &AddonOptions{}).spec(); sp.HostPorts != "" || sp.NodePorts != "" {
		t.Errorf("default pools %q %q, want the gateway's (empty)", sp.HostPorts, sp.NodePorts)
	}
	for _, o := range []AddonOptions{
		{EnginesHostPorts: "4510"},
		{EnginesNodePorts: "a-b"},
		{EnginesHostPorts: "5000-5001"},
		{EnginesHostPorts: "none", EnginesNodePorts: "30510-30511"},
	} {
		_, err := AddonDriver("v1.2.3").Open(t.Context(), &o, cluster.Settings{Owner: testOwner})
		var oe *cluster.OptionsError
		if !errors.As(err, &oe) || len(oe.Problems) != 1 || !strings.Contains(oe.Problems[0], "engines-") {
			t.Errorf("%+v: %v, want one problem naming the option", o, err)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// On a Docker session the add-on refuses before it touches anything: the
// pack runs the gateway there.
func TestAddonRefusesADockerSession(t *testing.T) {
	t.Parallel()
	a := openAddon(t, &AddonOptions{})
	a.newKube = func(context.Context, cluster.Session) (*kube, error) {
		t.Error("the add-on reached for a cluster on a docker session")
		return nil, errors.New("no cluster")
	}
	var unsupported *cluster.UnsupportedError
	if _, err := a.Install(t.Context(), fakeSession{kind: engine.SessionDocker}); !errors.As(err, &unsupported) {
		t.Errorf("Install on docker: %v, want an UnsupportedError", err)
	}
	if err := a.Uninstall(t.Context(), fakeSession{kind: engine.SessionDocker}); !errors.As(err, &unsupported) {
		t.Errorf("Uninstall on docker: %v, want an UnsupportedError", err)
	}
}

// Install makes the gateway in the add-on's namespace, labeled with its
// owner, running the services asked for; Uninstall takes it all away.
func TestAddonInstallsAndUninstalls(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := openAddon(t, &AddonOptions{Namespace: "aws", Services: []string{"sqs", "s3"}})
	f := onFake(t, a)

	if st, err := a.Status(ctx, kubeSession); err != nil || st.Installed {
		t.Fatalf("before Install: %+v, %v", st, err)
	}
	st, err := a.Install(ctx, kubeSession)
	if err != nil {
		t.Fatal(err)
	}
	wantEP := []addon.Endpoint{{Name: "gateway", Namespace: "aws", Service: "gateway", Port: 4566}}
	if !st.Installed || !st.Ready || st.Version != ReleaseImage+":1.2.3" ||
		len(st.Endpoints) != 1 || st.Endpoints[0] != wantEP[0] {
		t.Errorf("Install's status %+v, want installed, ready, at %+v", st, wantEP)
	}
	ns, err := f.c.CoreV1().Namespaces().Get(ctx, "aws", metav1.GetOptions{})
	if err != nil || ns.Labels[cluster.OwnerLabel()] != testOwner {
		t.Fatalf("namespace aws: %v, labels %v", err, ns.GetLabels())
	}
	d, err := f.c.AppsV1().Deployments("aws").Get(ctx, name, metav1.GetOptions{})
	if err != nil || d.Labels[cluster.OwnerLabel()] != testOwner ||
		d.Annotations[annotationEndpoint] != "http://gateway.aws.svc.cluster.local:4566" {
		t.Fatalf("the Deployment: %v, labels %v, annotations %v", err, d.GetLabels(), d.GetAnnotations())
	}
	h, err := health(ctx, mustKube(t, a))
	if err != nil || running(h)[0] != "s3" || len(running(h)) != 2 {
		t.Errorf("the gateway runs %v (%v), want s3 and sqs", running(h), err)
	}
	// Idempotent.
	if _, err = a.Install(ctx, kubeSession); err != nil {
		t.Fatalf("a second Install: %v", err)
	}

	if err = a.Uninstall(ctx, kubeSession); err != nil {
		t.Fatal(err)
	}
	if _, err = f.c.CoreV1().Namespaces().Get(ctx, "aws", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("namespace aws after Uninstall: %v", err)
	}
	if err = a.Uninstall(ctx, kubeSession); err != nil {
		t.Errorf("Uninstall of a missing add-on: %v", err)
	}
}

func mustKube(t *testing.T, a *localaws) *kube {
	t.Helper()
	k, err := a.newKube(t.Context(), kubeSession)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A namespace somebody else made is neither installed into nor deleted.
func TestAddonRefusesANamespaceItDidNotMake(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a := openAddon(t, &AddonOptions{})
	f := onFake(t, a)
	if _, err := f.c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "localcloud-aws", Labels: map[string]string{cluster.OwnerLabel(): "localcloud"},
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Install(ctx, kubeSession); err == nil || !strings.Contains(err.Error(), "not this add-on's") {
		t.Errorf("Install into the pack's namespace: %v", err)
	}
	if err := a.Uninstall(ctx, kubeSession); err == nil {
		t.Error("Uninstall deleted a namespace it did not make")
	}
	if _, err := f.c.CoreV1().Namespaces().Get(ctx, "localcloud-aws", metav1.GetOptions{}); err != nil {
		t.Errorf("the pack's namespace: %v", err)
	}
}

// The outputs come from the options alone: no session is needed.
func TestAddonOutputs(t *testing.T) {
	t.Parallel()
	a := openAddon(t, &AddonOptions{Namespace: "aws", Region: "eu-west-1", Services: []string{"sqs", "s3"}})
	out, err := a.Outputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"Values":{"localaws.accessKeyId":"test","localaws.endpoint":"http://gateway.aws.svc.cluster.local:4566",` +
		`"localaws.region":"eu-west-1","localaws.secretAccessKey":"test"},"Services":{` +
		`"s3":{"Capabilities":{"s3":{"Outputs":["endpoint","region"],"Secrets":null}},` +
		`"Outputs":{"endpoint":"http://gateway.aws.svc.cluster.local:4566","region":"eu-west-1"},"Secrets":null},` +
		`"sqs":{"Capabilities":{"sqs":{"Outputs":["endpoint","region"],"Secrets":null}},` +
		`"Outputs":{"endpoint":"http://gateway.aws.svc.cluster.local:4566","region":"eu-west-1"},"Secrets":null}},` +
		`"Prefix":"localaws."}`
	if string(got) != want {
		t.Errorf("outputs\n%s\nwant\n%s", got, want)
	}
}
