// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package engines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// The defaults of Options.
const (
	// DefaultNamespace holds the engines: a services instance of their own.
	DefaultNamespace = "localcloud-aws-engines"
	// DefaultStateNamespace is the gateway's namespace, where the driver
	// keeps StateSecret.
	DefaultStateNamespace = "localcloud-aws"
	// DefaultHostAddress is where the host port pool is published.
	DefaultHostAddress = "127.0.0.1"
)

const (
	// StateSecret holds the engines the driver runs (stateKey, JSON): the
	// services file is made from it and nothing else. A Secret, since the
	// specs carry the master passwords and tokens.
	StateSecret = "localcloud-aws-engines"
	stateKey    = "engines.json"
	// FieldManager is the driver's own: its NodePort Services and restarts.
	FieldManager = "localcloud-aws-engines"
	// restartedAt is the pod template annotation a Restart sets.
	restartedAt = "localcloud.io/restarted-at"
)

// The labels on what the driver makes itself (its state and NodePort
// Services); the stack labels the stand-ins as its own.
var ownLabels = map[string]string{
	"app.kubernetes.io/managed-by": "localcloud",
	"app.kubernetes.io/part-of":    "localcloud-aws-engines",
}

// Options configure a Driver. The zero value is every default.
type Options struct {
	// Logf reports what the driver's background applies run into; nil
	// reports nothing.
	Logf func(format string, args ...any)
	// Namespace holds the engines' services instance (DefaultNamespace).
	// It must exist: the AWS pack makes it, with the gateway's Role there.
	Namespace string
	// StateNamespace holds StateSecret (DefaultStateNamespace).
	StateNamespace string
	// HostAddress is where the host reaches HostPorts (DefaultHostAddress).
	HostAddress string
	// StorageClass is the engines' volumes' class; empty is the cluster's
	// default.
	StorageClass string
	// ImageRegistry, when set, replaces Docker Hub in the engines' images.
	ImageRegistry string
	// NodePorts is the NodePort pool, one per endpoint (DefaultNodePorts),
	// and HostPorts the host ports they are mapped to from the node, one for
	// one (DefaultHostPorts): the two are the same size.
	NodePorts, HostPorts PortRange
	// Retry is how long a failed apply waits before the next (5s).
	Retry time.Duration
}

func (o Options) withDefaults() (Options, error) {
	if o.Namespace == "" {
		o.Namespace = DefaultNamespace
	}
	if o.StateNamespace == "" {
		o.StateNamespace = DefaultStateNamespace
	}
	if o.HostAddress == "" {
		o.HostAddress = DefaultHostAddress
	}
	if o.NodePorts == (PortRange{}) {
		o.NodePorts = DefaultNodePorts
	}
	if o.HostPorts == (PortRange{}) {
		o.HostPorts = DefaultHostPorts
	}
	if o.Retry == 0 {
		o.Retry = 5 * time.Second
	}
	if o.NodePorts.Size() != o.HostPorts.Size() {
		return o, fmt.Errorf("engines: the NodePort pool %s and the host port pool %s differ in size",
			o.NodePorts, o.HostPorts)
	}
	if o.Namespace == stack.Namespace {
		return o, errors.New("engines: namespace " + stack.Namespace + " is a kind-aws cluster's own instance")
	}
	return o, nil
}

// cluster is what the driver does through the stack; tests replace it,
// since the stack's server-side apply needs a real API server.
type cluster interface {
	// apply applies the instance's whole services file.
	apply(ctx context.Context, f *config.File) error
	// remove deletes gone's engines' objects and volumes.
	remove(ctx context.Context, gone *config.File) error
}

type stackCluster struct {
	c  *kube.Client
	in stack.Instance
}

func (s stackCluster) apply(ctx context.Context, f *config.File) error {
	return stack.ApplyServices(ctx, io.Discard, s.c, f, s.in)
}

func (s stackCluster) remove(ctx context.Context, gone *config.File) error {
	return stack.RemoveServices(ctx, io.Discard, s.c, s.in.Namespace, gone)
}

// record is one engine the driver runs, as StateSecret keeps it.
type record struct {
	file     *config.File
	Phase    State      `json:"phase,omitempty"`
	Ports    []HostPort `json:"ports,omitempty"`
	Spec     Spec       `json:"spec"`
	gen      uint64
	Deleting bool `json:"deleting,omitempty"`
}

// Driver runs engines as a services instance. It is safe for concurrent
// use; Close stops its background applies.
type Driver struct {
	cs      kubernetes.Interface
	cluster cluster
	records map[string]*record
	lastErr error
	kick    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
	opts    Options
	// gen counts changes; errGen is the one whose apply failed with
	// lastErr.
	gen, errGen uint64
	mu          sync.Mutex
}

// New returns a driver for the cluster cfg reaches (in the gateway,
// rest.InClusterConfig) and starts its background applies. The gateway
// keeps its resources in memory, so the engines StateSecret lists from an
// earlier gateway belong to no resource any more: the first apply deletes
// them, as the Docker driver sweeps what its owner left.
func New(ctx context.Context, cfg *rest.Config, o Options) (*Driver, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	c, err := kube.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("engines: %w", err)
	}
	in := stack.Instance{Namespace: o.Namespace, StorageClass: o.StorageClass, ImageRegistry: o.ImageRegistry}
	return start(ctx, c.CS, stackCluster{c: c, in: in}, o)
}

func start(ctx context.Context, cs kubernetes.Interface, cl cluster, o Options) (*Driver, error) {
	d := &Driver{cs: cs, cluster: cl, opts: o, records: map[string]*record{}, kick: make(chan struct{}, 1)}
	if err := d.load(ctx); err != nil {
		return nil, err
	}
	d.gen = 1
	if len(d.records) > 0 {
		for _, r := range d.records {
			r.Deleting, r.gen = true, d.gen
		}
		if err := d.save(ctx); err != nil {
			return nil, err
		}
	}
	ctx, d.stop = context.WithCancel(context.WithoutCancel(ctx))
	d.done = make(chan struct{})
	d.kick <- struct{}{}
	go d.run(ctx)
	return d, nil
}

// Shutdown stops the background applies, then applies once more within
// ctx, so the deletes the gateway's Close asked for are carried out before
// the process ends. What it cannot finish stays in StateSecret, for the
// next driver's sweep.
func (d *Driver) Shutdown(ctx context.Context) error {
	d.stop()
	<-d.done
	return d.reconcile(ctx)
}

// Ensure records sp's engine and returns at once: a background apply runs
// it, and Status reads its workloads.
func (d *Driver) Ensure(ctx context.Context, sp Spec) (Endpoint, Status, error) {
	f, err := entryFile(sp)
	if err != nil {
		return Endpoint{}, Status{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := sp.String()
	if err := conflict(sp.Ref, f, d.files(false)); err != nil {
		return Endpoint{}, Status{}, err
	}
	prev := d.records[key]
	rec := &record{Spec: sp, file: f, Phase: Creating}
	if prev != nil && !prev.Deleting {
		rec.Phase = prev.Phase
		if !sameSpec(prev.Spec, sp) {
			rec.Phase = Modifying
		}
	}
	var old []HostPort
	if prev != nil {
		old = prev.Ports
	}
	rec.Ports = d.allocate(hostPorts(sp, stack.EndpointServices(f)), old)
	changed := prev == nil || prev.Deleting || !sameSpec(prev.Spec, sp) || !slices.Equal(prev.Ports, rec.Ports)
	if !changed {
		st, err := d.status(ctx, prev)
		return endpoint(sp), st, err
	}
	d.gen++
	rec.gen = d.gen
	d.records[key] = rec
	if err := d.save(ctx); err != nil {
		if prev == nil {
			delete(d.records, key)
		} else {
			d.records[key] = prev
		}
		return Endpoint{}, Status{}, err
	}
	d.wake()
	return endpoint(sp), Status{State: rec.Phase, Message: describe(rec.Ports), HostPorts: rec.Ports}, nil
}

// Status implements the contract: Gone for an engine the driver does not
// run; otherwise its workloads' readiness.
func (d *Driver) Status(ctx context.Context, ref Ref) (Endpoint, Status, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec := d.records[ref.String()]
	if rec == nil {
		return Endpoint{}, Status{State: Gone}, nil
	}
	st, err := d.status(ctx, rec)
	return endpoint(rec.Spec), st, err
}

// status reads rec's workloads: Available once every one has its replicas
// ready on its current revision.
func (d *Driver) status(ctx context.Context, rec *record) (Status, error) {
	st := Status{Message: describe(rec.Ports), HostPorts: rec.Ports}
	if rec.Deleting {
		st.State = Deleting
		return st, nil
	}
	ready, err := d.ready(ctx, rec.file)
	if err != nil {
		return Status{}, err
	}
	switch {
	case ready:
		rec.Phase = ""
		st.State = Available
	case d.lastErr != nil && d.errGen >= rec.gen:
		st.State, st.Message = Failed, d.lastErr.Error()
	case rec.Phase != "":
		st.State = rec.Phase
	default:
		// Was available and is not now: a pod restarting on its own.
		st.State = Restarting
	}
	return st, nil
}

// ready reports whether f's every workload is ready.
func (d *Driver) ready(ctx context.Context, f *config.File) (bool, error) {
	for _, s := range stack.StandIns(f) {
		ok, err := d.standInReady(ctx, s)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// standInReady reports whether s exists and is ready.
func (d *Driver) standInReady(ctx context.Context, s stack.StandIn) (bool, error) {
	var ok bool
	var err error
	if s.Kind == kindStatefulSet {
		var x *appsv1.StatefulSet
		if x, err = d.cs.AppsV1().StatefulSets(d.opts.Namespace).Get(ctx, s.Name, metav1.GetOptions{}); err == nil {
			ok = kube.StatefulSetReady(x)
		}
	} else {
		var x *appsv1.Deployment
		if x, err = d.cs.AppsV1().Deployments(d.opts.Namespace).Get(ctx, s.Name, metav1.GetOptions{}); err == nil {
			ok = kube.DeploymentReady(x)
		}
	}
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return ok, err
}

// kindStatefulSet is a StandIn's Kind for a StatefulSet.
const kindStatefulSet = "StatefulSet"

// ErrNotRunning is Restart's error for an engine the driver does not run.
var ErrNotRunning = errors.New("engines: no such engine is running")

// Restart rolls the engine's workloads (as kubectl rollout restart does):
// it reports Restarting until they are ready again.
func (d *Driver) Restart(ctx context.Context, ref Ref) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec := d.records[ref.String()]
	if rec == nil || rec.Deleting {
		return fmt.Errorf("%w: %s", ErrNotRunning, ref)
	}
	patch := fmt.Appendf(nil, `{"spec":{"template":{"metadata":{"annotations":{%q:%q}}}}}`,
		restartedAt, time.Now().UTC().Format(time.RFC3339Nano))
	opts := metav1.PatchOptions{FieldManager: FieldManager}
	for _, s := range stack.StandIns(rec.file) {
		var err error
		if s.Kind == kindStatefulSet {
			_, err = d.cs.AppsV1().StatefulSets(d.opts.Namespace).Patch(ctx, s.Name, types.StrategicMergePatchType,
				patch, opts)
		} else {
			_, err = d.cs.AppsV1().Deployments(d.opts.Namespace).Patch(ctx, s.Name, types.StrategicMergePatchType,
				patch, opts)
		}
		if err != nil {
			return fmt.Errorf("engines: restarting %s %s: %w", s.Kind, s.Name, err)
		}
	}
	rec.Phase = Restarting
	return d.save(ctx)
}

// Delete marks the engine for deletion and returns at once: the background
// apply takes it out of the services file, deletes its objects, volumes
// and NodePort Services, and then forgets it (Gone).
func (d *Driver) Delete(ctx context.Context, ref Ref) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec := d.records[ref.String()]
	if rec == nil || rec.Deleting {
		return nil
	}
	rec.Deleting = true
	d.gen++
	rec.gen = d.gen
	if err := d.save(ctx); err != nil {
		rec.Deleting = false
		return err
	}
	d.wake()
	return nil
}

func (d *Driver) wake() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// run applies the state after each change, and again after a failure.
func (d *Driver) run(ctx context.Context) {
	defer close(d.done)
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.kick:
		case <-retry:
		}
		retry = nil
		if err := d.reconcile(ctx); err != nil && ctx.Err() == nil {
			if d.opts.Logf != nil {
				d.opts.Logf("engines: applying the engines failed (retrying): %v", err)
			}
			retry = time.After(d.opts.Retry)
		}
	}
}

// reconcile applies every engine not being deleted, fronts each with its
// NodePort Services, then removes the engines being deleted.
func (d *Driver) reconcile(ctx context.Context) error {
	d.mu.Lock()
	gen := d.gen
	live := d.files(false)
	gone := map[string]*record{}
	var ports []HostPort
	for k, r := range d.records {
		if r.Deleting {
			gone[k] = r
		} else {
			ports = append(ports, r.Ports...)
		}
	}
	d.mu.Unlock()

	err := d.cluster.apply(ctx, merge(live))
	if err == nil {
		err = d.applyHostServices(ctx, ports)
	}
	if err == nil && len(gone) > 0 {
		files := map[string]*config.File{}
		for k, r := range gone {
			files[k] = r.file
		}
		err = d.cluster.remove(ctx, merge(files))
	}
	if err == nil {
		err = d.sweepHostServices(ctx, ports)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		d.lastErr, d.errGen = err, gen
		return err
	}
	d.lastErr = nil
	removed := false
	for k, r := range gone {
		if cur := d.records[k]; cur == r && cur.Deleting {
			delete(d.records, k)
			removed = true
		}
	}
	if removed {
		return d.save(ctx)
	}
	return nil
}

// files are the records' services files, by engine: the live ones, or with
// deleting also those being deleted.
func (d *Driver) files(deleting bool) map[string]*config.File {
	out := map[string]*config.File{}
	for k, r := range d.records {
		if deleting || !r.Deleting {
			out[k] = r.file
		}
	}
	return out
}

func endpoint(sp Spec) Endpoint {
	ep := Endpoint{Addresses: make([]Address, len(sp.Hosts))}
	for i := range sp.Hosts {
		ep.Addresses[i] = Address{Port: sp.Port, TLSPort: sp.TLSPort}
	}
	return ep
}

// sameSpec reports whether a and b ask for the same engine; an empty map or
// list is the same as none, as the state's JSON keeps them.
func sameSpec(a, b Spec) bool {
	norm := func(s Spec) Spec {
		if len(s.Parameters) == 0 {
			s.Parameters = nil
		}
		if len(s.Hosts) == 0 {
			s.Hosts = nil
		}
		return s
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

// load reads StateSecret.
func (d *Driver) load(ctx context.Context) error {
	s, err := d.cs.CoreV1().Secrets(d.opts.StateNamespace).Get(ctx, StateSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("engines: reading Secret %s/%s: %w", d.opts.StateNamespace, StateSecret, err)
	}
	var recs map[string]*record
	if err = json.Unmarshal(s.Data[stateKey], &recs); err != nil {
		return fmt.Errorf("engines: Secret %s/%s: %w", d.opts.StateNamespace, StateSecret, err)
	}
	for _, k := range slices.Sorted(maps.Keys(recs)) {
		r := recs[k]
		if r.file, err = entryFile(r.Spec); err != nil {
			return fmt.Errorf("engines: Secret %s/%s: %w", d.opts.StateNamespace, StateSecret, err)
		}
		d.records[k] = r
	}
	return nil
}

// save writes StateSecret.
func (d *Driver) save(ctx context.Context) error {
	b, err := json.Marshal(d.records) //nolint:gosec // the state Secret is where the engines' passwords live
	if err != nil {
		return err
	}
	secrets := d.cs.CoreV1().Secrets(d.opts.StateNamespace)
	s, err := secrets.Get(ctx, StateSecret, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		s = newStateSecret(d.opts.StateNamespace)
		s.Data = map[string][]byte{stateKey: b}
		_, err = secrets.Create(ctx, s, metav1.CreateOptions{FieldManager: FieldManager})
	case err == nil:
		s.Data = map[string][]byte{stateKey: b}
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{FieldManager: FieldManager})
	}
	if err != nil {
		return fmt.Errorf("engines: writing Secret %s/%s: %w", d.opts.StateNamespace, StateSecret, err)
	}
	return nil
}
