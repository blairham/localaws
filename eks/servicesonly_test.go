// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	clienttesting "k8s.io/client-go/testing"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// soNamespace is the services-only instance's namespace; teamA's and
// kind-aws's instances are other projects' and the cluster's own.
const (
	soNamespace = "team-b"
	teamA       = "team-a"
)

// mysqlConfig is a whole kind-aws.yml, cluster sections and all, whose one
// data service serves no TLS, so an instance of it needs no cert-manager.
const mysqlConfig = `name: shared
nodeGroups:
  - name: workers
rds:
  - endpoint: legacy.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: hunter2
`

// sharedCluster is a cluster the typed and dynamic fakes share: one object
// tracker behind both, discovery of the kinds the instance uses (and of
// cert-manager when certManager), and every StatefulSet and Deployment
// read as ready. It already has CoreDNS, the project's namespace, and two
// other services instances: the cluster's own and teamA's.
type sharedCluster struct {
	cs  *fake.Clientset
	dyn *dynfake.FakeDynamicClient
	c   *kube.Client
}

func newFakeCluster(t *testing.T, certManager bool, extra ...runtime.Object) *sharedCluster {
	t.Helper()
	objs := append([]runtime.Object{
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system"},
			Data:       map[string]string{"Corefile": ".:53 {\n    forward . /etc/resolv.conf\n}\n"},
		},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: soNamespace}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: teamA}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: stack.Namespace}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stack.StateConfigMap, Namespace: teamA}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: stack.StateConfigMap, Namespace: stack.Namespace}},
	}, extra...)
	cs := fake.NewClientset(objs...)
	res := func(name, kind string, namespaced bool) metav1.APIResource {
		return metav1.APIResource{
			Name: name, Kind: kind, Namespaced: namespaced,
			Verbs: metav1.Verbs{"get", "list", "create", "update", "patch", "delete"},
		}
	}
	cs.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			res("namespaces", "Namespace", false), res("configmaps", "ConfigMap", true),
			res("secrets", "Secret", true), res("services", "Service", true),
			res("serviceaccounts", "ServiceAccount", true), res("persistentvolumeclaims", "PersistentVolumeClaim", true),
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			res("statefulsets", "StatefulSet", true), res("deployments", "Deployment", true),
		}},
	}
	if certManager {
		cs.Resources = append(cs.Resources, &metav1.APIResourceList{
			GroupVersion: "cert-manager.io/v1", APIResources: []metav1.APIResource{res("issuers", "Issuer", true)},
		})
	}
	ready := func(a clienttesting.Action) (bool, runtime.Object, error) {
		g := a.(clienttesting.GetAction) //nolint:forcetypeassert // registered for gets only
		obj, err := cs.Tracker().Get(g.GetResource(), g.GetNamespace(), g.GetName())
		switch o := obj.(type) {
		case *appsv1.StatefulSet:
			want := int32(1)
			if o.Spec.Replicas != nil {
				want = *o.Spec.Replicas
			}
			o.Status.ReadyReplicas, o.Status.UpdatedReplicas = want, want
		case *appsv1.Deployment:
			want := int32(1)
			if o.Spec.Replicas != nil {
				want = *o.Spec.Replicas
			}
			o.Status.ReadyReplicas, o.Status.UpdatedReplicas, o.Status.AvailableReplicas = want, want, want
			o.Status.Replicas = want
		}
		return true, obj, err
	}
	cs.PrependReactor("get", "statefulsets", ready)
	cs.PrependReactor("get", "deployments", ready)
	dyn := dynfake.NewSimpleDynamicClient(scheme.Scheme)
	typed := clienttesting.ObjectReaction(cs.Tracker())
	dyn.PrependReactor("*", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
		handled, obj, err := typed(a)
		if err != nil || obj == nil {
			return handled, obj, err
		}
		u, err := asUnstructured(obj)
		return handled, u, err
	})
	return &sharedCluster{cs: cs, dyn: dyn, c: kube.NewFromClients(cs, dyn)}
}

// asUnstructured is a typed object (or list) from the tracker as the
// dynamic client returns it.
func asUnstructured(obj runtime.Object) (runtime.Object, error) {
	one := func(o runtime.Object) (*unstructured.Unstructured, error) {
		gvks, _, err := scheme.Scheme.ObjectKinds(o)
		if err != nil {
			return nil, err
		}
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvks[0])
		return u, nil
	}
	if !meta.IsListType(obj) {
		return one(obj)
	}
	items, err := meta.ExtractList(obj)
	if err != nil {
		return nil, err
	}
	list := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "v1", "kind": "List"}}
	for _, it := range items {
		u, err := one(it)
		if err != nil {
			return nil, err
		}
		list.Items = append(list.Items, *u)
	}
	return list, nil
}

// write is one change a client asked the cluster for.
type write struct {
	verb, resource, namespace, name string
}

func (w write) String() string {
	return w.verb + " " + w.resource + " " + w.namespace + "/" + w.name
}

// writes are the changes asked of either client, in order.
func (f *sharedCluster) writes() []write {
	actions := append(f.cs.Actions(), f.dyn.Actions()...)
	out := make([]write, 0, len(actions))
	for _, a := range actions {
		var name string
		switch a := a.(type) {
		case clienttesting.CreateAction: // and UpdateAction, the same interface
			if o, err := metaName(a.GetObject()); err == nil {
				name = o
			}
		case clienttesting.PatchAction:
			name = a.GetName()
		case clienttesting.DeleteAction:
			name = a.GetName()
		default:
			continue
		}
		out = append(out, write{a.GetVerb(), a.GetResource().Resource, a.GetNamespace(), name})
	}
	return out
}

func metaName(o runtime.Object) (string, error) {
	m, ok := o.(metav1.Object)
	if !ok {
		return "", errors.New("no metadata")
	}
	return m.GetName(), nil
}

// sharedShare reports whether w is the instance's own share of an object
// every instance shares: its section of CoreDNS's ConfigMap, and the
// restart that makes CoreDNS read it.
func sharedShare(w write) bool {
	return w.namespace == "kube-system" && w.name == "coredns" &&
		(w.resource == "configmaps" && w.verb == "update" || w.resource == "deployments" && w.verb == "patch")
}

// session is a Kubernetes session; the add-on's client is the fake's.
func (*sharedCluster) session() cluster.Session { return capsSession{} }

func openSO(t *testing.T, f *sharedCluster, cfg string) *eksAddon {
	t.Helper()
	a := openEKS(t, &AddonOptions{Config: cfg, Namespace: soNamespace, ServicesOnly: true})
	if a.cluster != nil {
		t.Fatal("servicesOnly opened the cluster add-ons")
	}
	s := a.services.(*services) //nolint:forcetypeassert // Services' type
	s.client = func(context.Context, cluster.Session) (*kube.Client, error) { return f.c, nil }
	return a
}

// With servicesOnly, Install applies the instance's objects in its namespace
// and nothing else but its CoreDNS section: no cluster-scoped object, no
// object in another namespace. Uninstall removes those alone, and succeeds
// while other instances (the cluster's own, another project's) remain.
func TestServicesOnlyTouchesOnlyItsNamespace(t *testing.T) {
	t.Parallel()
	f := newFakeCluster(t, false)
	a := openSO(t, f, mysqlConfig)
	st, err := a.Install(t.Context(), f.session())
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	// Status is the instance's alone: its own endpoints, nothing of the
	// cluster add-ons'.
	if !st.Installed || len(st.Endpoints) != 1 || st.Endpoints[0].Namespace != soNamespace {
		t.Errorf("status after Install %+v, want the instance in %s alone", st, soNamespace)
	}
	installed := f.writes()
	applied := 0
	for _, w := range installed {
		switch {
		case w.namespace == soNamespace:
			applied++
		case sharedShare(w):
		default:
			t.Errorf("Install changed %s, outside namespace %s", w, soNamespace)
		}
	}
	if applied == 0 {
		t.Fatalf("Install applied nothing in %s: %v", soNamespace, installed)
	}
	if _, err = f.cs.AppsV1().StatefulSets(soNamespace).Get(t.Context(), "rds-legacy", metav1.GetOptions{}); err != nil {
		t.Errorf("the RDS stand-in: %v", err)
	}
	cm, err := f.cs.CoreV1().ConfigMaps("kube-system").Get(t.Context(), "coredns", metav1.GetOptions{})
	if err != nil || stack.CorefileSection(cm.Data["Corefile"], soNamespace) == nil {
		t.Errorf("the instance's CoreDNS section: %v\n%s", err, cm.Data["Corefile"])
	}
	for _, ns := range []string{teamA, stack.Namespace} {
		if l, lerr := f.cs.AppsV1().
			StatefulSets(ns).
			List(t.Context(), metav1.ListOptions{}); lerr != nil ||
			len(l.Items) > 0 {
			t.Errorf("StatefulSets in %s: %v %v", ns, l, lerr)
		}
	}

	f.cs.ClearActions()
	f.dyn.ClearActions()
	if err = a.Uninstall(t.Context(), f.session()); err != nil {
		t.Fatalf("Uninstall while %s and %s hold instances: %v", teamA, stack.Namespace, err)
	}
	removed := 0
	for _, w := range f.writes() {
		switch {
		case w.namespace == soNamespace && w.verb == "delete":
			removed++
		case sharedShare(w):
		default:
			t.Errorf("Uninstall changed %s", w)
		}
	}
	if removed == 0 {
		t.Error("Uninstall deleted nothing")
	}
	for _, ns := range []string{teamA, stack.Namespace} {
		if _, gerr := f.cs.CoreV1().ConfigMaps(ns).Get(t.Context(), stack.StateConfigMap, metav1.GetOptions{}); gerr != nil {
			t.Errorf("the instance in %s after Uninstall: %v", ns, gerr)
		}
	}
	if _, gerr := f.cs.CoreV1().Namespaces().Get(t.Context(), soNamespace, metav1.GetOptions{}); gerr != nil {
		t.Errorf("the namespace the instance did not create: %v", gerr)
	}
	st, err = a.Status(t.Context(), f.session())
	if err != nil || st.Installed {
		t.Errorf("status after Uninstall %+v, %v; want nothing installed", st, err)
	}
}

// What servicesOnly would otherwise install cluster-wide it refuses, before
// any change: cert-manager for a data service that serves TLS, and a cluster
// with no CoreDNS to answer the instance's names.
func TestServicesOnlyRefusesWhatItWouldInstall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg         string
		want        string
		certManager bool
		dropCoreDNS bool
	}{
		// The refusal says how: cert-manager's install docs.
		"postgres without cert-manager": {cfg: servicesConfig, want: "install cert-manager on the cluster first, " +
			stack.CertManagerInstallDocs},
		"no CoreDNS": {cfg: mysqlConfig, certManager: true, dropCoreDNS: true, want: "CoreDNS"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeCluster(t, tc.certManager)
			if tc.dropCoreDNS {
				if err := f.cs.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"},
					"kube-system", "coredns"); err != nil {
					t.Fatal(err)
				}
				f.cs.ClearActions()
			}
			a := openSO(t, f, tc.cfg)
			_, err := a.Install(t.Context(), f.session())
			var unsupported *cluster.UnsupportedError
			if !errors.As(err, &unsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Install: %v, want an UnsupportedError naming %s", err, tc.want)
			}
			if w := f.writes(); len(w) > 0 {
				t.Errorf("Install changed %v before refusing", w)
			}
		})
	}
	// With cert-manager served, nothing is missing.
	f := newFakeCluster(t, true)
	file, err := config.ParseServices([]byte(servicesConfig), func(string) string { return "pw" })
	if err != nil {
		t.Fatal(err)
	}
	if missing, merr := stack.MissingForServices(t.Context(), f.c, file); merr != nil || len(missing) > 0 {
		t.Errorf("missing %v, %v; want nothing", missing, merr)
	}
}

func TestServicesOnlyOptions(t *testing.T) {
	t.Parallel()
	d := Driver("img")
	var oe *cluster.OptionsError
	for name, o := range map[string]*AddonOptions{
		"no data service":        {ServicesOnly: true, Config: "name: shared\necr: {}\n"},
		"no config":              {ServicesOnly: true},
		"kind-aws's namespace":   {ServicesOnly: true, Config: mysqlConfig, Namespace: stack.Namespace},
		"config that is no YAML": {ServicesOnly: true, Config: "nope: [1"},
	} {
		if _, err := d.Open(t.Context(), o, owner); !errors.As(err, &oe) {
			t.Errorf("%s: %v, want an OptionsError", name, err)
		}
	}
	// A whole kind-aws.yml opens: its cluster sections are ignored.
	a := openEKS(t, &AddonOptions{ServicesOnly: true, Config: mysqlConfig})
	s := a.services.(*services) //nolint:forcetypeassert // Services' type
	if a.cluster != nil || !s.only || s.opts.Namespace != DefaultServicesNamespace || len(s.opts.File.RDS) != 1 {
		t.Errorf("servicesOnly opened cluster %v, services %+v", a.cluster, s.opts)
	}
	// The default is the add-on as it was: the cluster add-ons and the
	// instance, which does not refuse what it can install.
	full := openEKS(t, &AddonOptions{Config: mysqlConfig})
	if full.cluster == nil || full.services.(*services).only { //nolint:forcetypeassert // Services' type
		t.Error("without servicesOnly the add-on lost its cluster add-ons or refuses like servicesOnly")
	}
}

// servicesOnly's outputs are the services add-on's, which the golden pins,
// and the same as the add-on's without it.
func TestServicesOnlyOutputsAreTheServicesAddons(t *testing.T) {
	t.Parallel()
	so := openEKS(t, &AddonOptions{Config: servicesConfig, Namespace: "shop", ServicesOnly: true})
	full := openEKS(t, &AddonOptions{Config: servicesConfig, Namespace: "shop"})
	f, err := config.ParseServices([]byte(servicesConfig), lookupIn(owner.Env))
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := Services(ServicesOptions{File: f, Namespace: "shop"}).(addon.Outputter)
	if !ok {
		t.Fatal("the services add-on is no Outputter")
	}
	want, err := ref.Outputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]*eksAddon{"servicesOnly": so, "default": full} {
		got, oerr := a.Outputs(t.Context())
		if oerr != nil {
			t.Fatal(oerr)
		}
		if g, w := mustJSON(t, got), mustJSON(t, want); g != w {
			t.Errorf("%s outputs\n%s\nwant the services add-on's\n%s", name, g, w)
		}
	}
}
