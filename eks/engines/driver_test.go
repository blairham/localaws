// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// fakeCluster stands in for the stack: apply makes each endpoint's
// stand-in Service (what the NodePort Services copy) and records the file;
// remove records what went.
type fakeCluster struct {
	cs      kubernetes.Interface
	err     error
	applied []*config.File
	removed []*config.File
	mu      sync.Mutex
}

func (c *fakeCluster) apply(ctx context.Context, f *config.File) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.applied = append(c.applied, f)
	for _, svc := range stack.EndpointServices(f) {
		_, err := c.cs.CoreV1().Services(DefaultNamespace).Create(ctx, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: svc, Namespace: DefaultNamespace},
			Spec: corev1.ServiceSpec{
				Selector: map[string]string{"kind-aws/app": svc},
				Ports: []corev1.ServicePort{
					{Name: "a", Port: 5432, TargetPort: intstr.FromString("pg")},
					{Name: "e", Port: 3306, TargetPort: intstr.FromString("mysql")},
					{Name: "b", Port: 6379, TargetPort: intstr.FromInt32(6379)},
					{Name: "c", Port: 9092, TargetPort: intstr.FromInt32(9092)},
					{Name: "d", Port: 9094, TargetPort: intstr.FromInt32(9094)},
				},
			},
		}, metav1.CreateOptions{})
		if err != nil && !strings.Contains(err.Error(), "already exists") {
			return err
		}
	}
	return nil
}

func (c *fakeCluster) remove(_ context.Context, gone *config.File) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removed = append(c.removed, gone)
	return nil
}

// newTestDriver is a driver on a fake clientset, with no background
// applies: tests call reconcile.
func newTestDriver(t *testing.T, o Options, cs kubernetes.Interface) (*Driver, *fakeCluster) {
	t.Helper()
	o, err := o.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	cl := &fakeCluster{cs: cs}
	d := &Driver{cs: cs, cluster: cl, opts: o, records: map[string]*record{}, kick: make(chan struct{}, 1), gen: 1}
	if err := d.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	return d, cl
}

func setReady(t *testing.T, cs kubernetes.Interface, f *config.File, ready bool) {
	t.Helper()
	ctx := t.Context()
	for _, s := range stack.StandIns(f) {
		n := int32(0)
		if ready {
			n = 1
		}
		meta := metav1.ObjectMeta{Name: s.Name, Namespace: DefaultNamespace, Generation: 1}
		var err error
		if s.Kind == "StatefulSet" {
			x := &appsv1.StatefulSet{ObjectMeta: meta, Status: appsv1.StatefulSetStatus{
				ObservedGeneration: 1, ReadyReplicas: n, UpdatedReplicas: n,
			}}
			if _, err = cs.AppsV1().StatefulSets(DefaultNamespace).Update(ctx, x, metav1.UpdateOptions{}); err != nil {
				_, err = cs.AppsV1().StatefulSets(DefaultNamespace).Create(ctx, x, metav1.CreateOptions{})
			}
		} else {
			x := &appsv1.Deployment{ObjectMeta: meta, Status: appsv1.DeploymentStatus{
				ObservedGeneration: 1, ReadyReplicas: n, UpdatedReplicas: n, Replicas: 1,
			}}
			if _, err = cs.AppsV1().Deployments(DefaultNamespace).Update(ctx, x, metav1.UpdateOptions{}); err != nil {
				_, err = cs.AppsV1().Deployments(DefaultNamespace).Create(ctx, x, metav1.CreateOptions{})
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func stateOf(t *testing.T, cs kubernetes.Interface) map[string]*record {
	t.Helper()
	s, err := cs.CoreV1().Secrets(DefaultStateNamespace).Get(t.Context(), StateSecret, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var recs map[string]*record
	if err := json.Unmarshal(s.Data[stateKey], &recs); err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestAnEngineGoesFromCreatingToAvailable(t *testing.T) {
	cs := fake.NewClientset()
	d, cl := newTestDriver(t, Options{}, cs)
	ctx := t.Context()
	sp := postgresSpec()
	ep, st, err := d.Ensure(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != Creating || len(ep.Addresses) != 1 || ep.Addresses[0] != (Address{Port: 5432}) {
		t.Fatalf("Ensure = %+v, %+v", ep, st)
	}
	want := []HostPort{{
		Name: sp.Hosts[0], Port: 5432, NodePort: 30510, Address: "127.0.0.1:4510",
		Service: "rds-orders-host", StandIn: "rds-orders",
	}}
	if !slices.Equal(st.HostPorts, want) || !strings.Contains(st.Message, "127.0.0.1:4510") {
		t.Errorf("host ports = %+v, message %q; want %+v", st.HostPorts, st.Message, want)
	}
	if recs := stateOf(t, cs); recs[sp.String()] == nil || recs[sp.Ref.String()].Spec.Password != sp.Password {
		t.Errorf("the state Secret holds %+v", recs)
	}
	if err = d.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if len(cl.applied) != 1 || len(cl.applied[0].RDS) != 1 || cl.applied[0].RDS[0].Endpoint != sp.Hosts[0] {
		t.Fatalf("applied %+v", cl.applied)
	}
	np, err := cs.CoreV1().Services(DefaultNamespace).Get(ctx, "rds-orders-host", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p := np.Spec.Ports[0]; np.Spec.Type != corev1.ServiceTypeNodePort || p.NodePort != 30510 || p.Port != 5432 ||
		p.TargetPort != intstr.FromString("pg") || np.Spec.Selector["kind-aws/app"] != "rds-orders" {
		t.Errorf("NodePort Service = %+v", np.Spec)
	}
	// Status reads the workload, never assumes.
	if _, st, _ = d.Status(ctx, sp.Ref); st.State != Creating {
		t.Errorf("with no workload, state = %s", st.State)
	}
	setReady(t, cs, d.records[sp.Ref.String()].file, false)
	if _, st, _ = d.Status(ctx, sp.Ref); st.State != Creating {
		t.Errorf("with an unready workload, state = %s", st.State)
	}
	setReady(t, cs, d.records[sp.Ref.String()].file, true)
	if _, st, _ = d.Status(ctx, sp.Ref); st.State != Available {
		t.Errorf("with a ready workload, state = %s", st.State)
	}
	// Ready, then not: restarting on its own.
	setReady(t, cs, d.records[sp.Ref.String()].file, false)
	if _, st, _ = d.Status(ctx, sp.Ref); st.State != Restarting {
		t.Errorf("after losing readiness, state = %s", st.State)
	}
}

func TestStatusMapping(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset()
	d, cl := newTestDriver(t, Options{}, cs)
	if _, st, err := d.Status(ctx, Ref{Service: "rds", Region: "us-east-1", ID: "none"}); err != nil || st.State != Gone {
		t.Errorf("an unknown engine is %s, %v", st.State, err)
	}
	sp := valkeySpec()
	if _, _, err := d.Ensure(ctx, sp); err != nil {
		t.Fatal(err)
	}
	f := d.records[sp.Ref.String()].file
	if got := stack.StandIns(f); len(got) != 2 {
		t.Fatalf("a primary and a replica run as %+v", got)
	}
	// A failed apply is Failed, with its error.
	cl.err = errors.New("cert-manager is not installed")
	if err := d.reconcile(ctx); err == nil {
		t.Fatal("reconcile succeeded")
	}
	if _, st, _ := d.Status(ctx, sp.Ref); st.State != Failed || !strings.Contains(st.Message, "cert-manager") {
		t.Errorf("after a failed apply: %+v", st)
	}
	cl.err = nil
	if err := d.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := d.Status(ctx, sp.Ref); st.State != Creating {
		t.Errorf("after the retry: %s", st.State)
	}
	setReady(t, cs, f, true)
	// A changed spec is Modifying until it is ready again.
	sp.Parameters = map[string]string{"maxmemory-policy": "noeviction"}
	if _, st, err := d.Ensure(ctx, sp); err != nil || st.State != Modifying {
		t.Errorf("a modified engine is %s, %v", st.State, err)
	}
	// An unchanged Ensure reads the workloads.
	if _, st, err := d.Ensure(ctx, sp); err != nil || st.State != Available {
		t.Errorf("an unchanged ready engine is %s, %v", st.State, err)
	}
	// Restart rolls the workloads.
	if err := d.Restart(ctx, sp.Ref); err != nil {
		t.Fatal(err)
	}
	dep, err := cs.AppsV1().Deployments(DefaultNamespace).Get(ctx, "elasticache-sessions", metav1.GetOptions{})
	if err != nil || dep.Spec.Template.Annotations[restartedAt] == "" {
		t.Errorf("the primary was not restarted: %v %+v", err, dep)
	}
	setReady(t, cs, f, false)
	if _, st, _ := d.Status(ctx, sp.Ref); st.State != Restarting {
		t.Errorf("a restarted engine is %s", st.State)
	}
	if err := d.Restart(ctx, Ref{ID: "none"}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("restarting an unknown engine: %v", err)
	}
}

func TestDeleteRemovesTheEngineAndItsHostPorts(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset()
	d, cl := newTestDriver(t, Options{}, cs)
	keep, gone := mysqlSpec(), kafkaSpec()
	for _, sp := range []Spec{keep, gone} {
		if _, _, err := d.Ensure(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	// Three brokers, plaintext and TLS: six NodePort Services.
	if hps := d.records[gone.Ref.String()].Ports; len(hps) != 6 || hps[5].Address != "127.0.0.1:4516" {
		t.Fatalf("the cluster's host ports are %+v", hps)
	}
	if err := d.Delete(ctx, gone.Ref); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := d.Status(ctx, gone.Ref); st.State != Deleting {
		t.Errorf("a deleting engine is %s", st.State)
	}
	if err := d.reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	last := cl.applied[len(cl.applied)-1]
	if len(last.MSK) != 0 || len(last.RDS) != 1 {
		t.Errorf("the services file after the delete: %+v", last)
	}
	if len(cl.removed) != 1 || len(cl.removed[0].MSK) != 1 || cl.removed[0].MSK[0].ClusterName != gone.ID {
		t.Errorf("removed %+v", cl.removed)
	}
	svcs, err := cs.CoreV1().
		Services(DefaultNamespace).
		List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/part-of=localcloud-aws-engines"})
	if err != nil {
		t.Fatal(err)
	}
	if len(svcs.Items) != 1 || svcs.Items[0].Name != "rds-users-host" {
		t.Errorf("NodePort Services left: %+v", svcs.Items)
	}
	if _, st, _ := d.Status(ctx, gone.Ref); st.State != Gone {
		t.Errorf("a deleted engine is %s", st.State)
	}
	if recs := stateOf(t, cs); len(recs) != 1 || recs[keep.String()] == nil {
		t.Errorf("the state after the delete: %+v", recs)
	}
	if err := d.Delete(ctx, gone.Ref); err != nil {
		t.Errorf("deleting a gone engine: %v", err)
	}
	// Its NodePorts are free again.
	again := redisClusterSpec()
	if _, st, err := d.Ensure(ctx, again); err != nil || st.HostPorts[0].NodePort != 30511 {
		t.Errorf("the next engine's host ports: %+v, %v", st.HostPorts, err)
	}
}

// The state is the gateway's, and a new gateway remembers no resource: a new
// driver deletes the engines the last one left (a crash, a kill).
func TestANewDriverSweepsWhatTheLastOneLeft(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset()
	d, _ := newTestDriver(t, Options{}, cs)
	sp := mysqlSpec()
	if _, _, err := d.Ensure(ctx, sp); err != nil {
		t.Fatal(err)
	}
	o, _ := Options{}.withDefaults()
	cl := &fakeCluster{cs: cs}
	d2, err := start(ctx, cs, cl, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, st, _ := d2.Status(ctx, sp.Ref); st.State != Deleting && st.State != Gone {
		t.Errorf("the left engine is %s", st.State)
	}
	if err = d2.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, st, _ := d2.Status(ctx, sp.Ref); st.State != Gone {
		t.Errorf("after the sweep the left engine is %s", st.State)
	}
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if len(cl.removed) == 0 || len(cl.removed[0].RDS) != 1 {
		t.Errorf("removed %+v", cl.removed)
	}
	for _, f := range cl.applied {
		if len(f.RDS) != 0 {
			t.Errorf("the new driver applied the left engine: %+v", f)
		}
	}
}

func TestThePoolsAreConfigurable(t *testing.T) {
	ctx := t.Context()
	o := Options{
		HostPorts: PortRange{First: 6000, Last: 6000}, NodePorts: PortRange{First: 31000, Last: 31000},
		HostAddress: "192.0.2.1",
	}
	d, _ := newTestDriver(t, o, fake.NewClientset())
	_, st, err := d.Ensure(ctx, mysqlSpec())
	if err != nil || st.HostPorts[0].Address != "192.0.2.1:6000" || st.HostPorts[0].NodePort != 31000 {
		t.Fatalf("Ensure = %+v, %v", st, err)
	}
	// The pool is spent: the engine runs, reached in the cluster only.
	_, st, err = d.Ensure(ctx, postgresSpec())
	if err != nil || st.HostPorts[0].NodePort != 0 || !strings.Contains(st.Message, "no host port left") {
		t.Errorf("Ensure past the pool = %+v, %v", st, err)
	}
	if _, err := (Options{HostPorts: PortRange{1, 2}}).withDefaults(); err == nil {
		t.Error("pools of different sizes were accepted")
	}
}

func TestEnsureRefusesAConflict(t *testing.T) {
	d, _ := newTestDriver(t, Options{}, fake.NewClientset())
	a := mysqlSpec()
	b := mysqlSpec()
	b.Region = "us-west-2"
	b.Hosts = []string{"users.c0abcdefghij.us-west-2.rds.amazonaws.com"}
	if _, _, err := d.Ensure(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Ensure(t.Context(), b); !errors.Is(err, errConflict) {
		t.Errorf("err = %v", err)
	}
}

func TestParsePortRange(t *testing.T) {
	if r, err := ParsePortRange("4510-4559"); err != nil || r != DefaultHostPorts || r.Size() != 50 {
		t.Errorf("4510-4559 = %+v, %v", r, err)
	}
	if r, err := ParsePortRange("none"); err != nil || r != NoPorts || r.Size() != 0 || r.String() != "none" {
		t.Errorf("none = %+v (size %d, %q), %v", r, r.Size(), r, err)
	}
	for _, bad := range []string{"", "4510", "4559-4510", "0-1", "a-b", "1-70000", "None", "none-1"} {
		if _, err := ParsePortRange(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// With no pool, no endpoint gets a NodePort or a host address: the engine is
// reached in the cluster only.
func TestNoPortsAllocatesNone(t *testing.T) {
	d := &Driver{opts: Options{NodePorts: NoPorts, HostPorts: NoPorts, HostAddress: "127.0.0.1"}}
	got := d.allocate([]HostPort{{Name: "a.example.dev", Port: 5432}}, nil)
	if got[0].NodePort != 0 || got[0].Address != "" {
		t.Errorf("allocated %+v from no pool", got[0])
	}
}

func TestServiceNamesFit(t *testing.T) {
	n := serviceName("rds-"+strings.Repeat("x", 63), "-host-tls")
	if len(n) > 63 || !strings.HasSuffix(n, "-host-tls") {
		t.Errorf("name %q (%d)", n, len(n))
	}
}

// Shutdown stops the background applies and carries out the deletes the
// gateway's Close asked for.
func TestShutdownFinishesTheDeletes(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset()
	o, _ := Options{}.withDefaults()
	cl := &fakeCluster{cs: cs}
	d, err := start(ctx, cs, cl, o)
	if err != nil {
		t.Fatal(err)
	}
	sp := mysqlSpec()
	if _, _, err = d.Ensure(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if err = d.Delete(ctx, sp.Ref); err != nil {
		t.Fatal(err)
	}
	if err = d.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if recs := stateOf(t, cs); len(recs) != 0 {
		t.Errorf("left in the state: %+v", recs)
	}
	cl.mu.Lock()
	defer cl.mu.Unlock()
	if len(cl.removed) == 0 || len(cl.removed[len(cl.removed)-1].RDS) != 1 {
		t.Errorf("removed %+v", cl.removed)
	}
}
