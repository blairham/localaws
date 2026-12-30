// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/addon"
	kpcluster "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/runtime"
	"github.com/blairham/stack-spec/backends"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// testServicesOnly is a second project on the cluster the first (shop, the
// eks add-on in full beside localaws) runs on: the eks add-on with
// servicesOnly in projectB, as kind-compose installs a project's data
// services on a shared cluster. Its install creates nothing outside its
// namespace, its instance works (a pod there reaches its STS and S3 through
// Pod Identity), and its uninstall, while the first project's instance and
// the cluster's own remain, leaves the cluster as it found it: the first
// project's add-ons all there and its pod still reaching STS and S3.
func testServicesOnly(ctx context.Context, t *testing.T, rt *runtime.Runtime, first, shared *backends.Resolved,
	s kpcluster.Session, cfg *rest.Config, cs kubernetes.Interface,
) {
	t.Helper()
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d, err := rt.Addon(ctx, "eks")
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.Open(ctx, choice(t, shared, "eks").Value, rt.Settings())
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Open(ctx, choice(t, first, "eks").Value, rt.Settings())
	if err != nil {
		t.Fatal(err)
	}

	before := clusterObjects(ctx, t, cs, dyn)
	if _, err = b.Install(ctx, s); err != nil {
		t.Fatalf("Install with servicesOnly: %v", err)
	}
	eventually(t, 8*time.Minute, "the servicesOnly instance ready", func() (bool, error) {
		st, serr := b.Status(ctx, s)
		if serr != nil {
			return false, serr
		}
		return st.Ready, fmt.Errorf("status %+v", st)
	})

	t.Run("installs-nothing-beyond-its-namespace", func(t *testing.T) {
		after := clusterObjects(ctx, t, cs, dyn)
		var added, removed []string
		for k := range after {
			if !before[k] && !inProjectB(k) {
				added = append(added, k)
			}
		}
		for k := range before {
			if !after[k] {
				removed = append(removed, k)
			}
		}
		if len(added)+len(removed) > 0 {
			slices.Sort(added)
			slices.Sort(removed)
			t.Errorf("outside %s, Install added %v and removed %v", projectB, added, removed)
		}
		if !after[objectKey("", "namespaces", "", projectB)] {
			t.Errorf("no namespace %s", projectB)
		}
		// Nothing of the cluster add-ons', which the first project's add-on
		// installed, is the second's: its status is the instance alone.
		st, serr := b.Status(ctx, s)
		if serr != nil {
			t.Fatal(serr)
		}
		for _, e := range st.Endpoints {
			if e.Namespace != projectB {
				t.Errorf("status endpoint %+v, outside %s", e, projectB)
			}
		}
	})

	t.Run("outputs", func(t *testing.T) {
		o, ok := b.(addon.Outputter)
		if !ok {
			t.Fatal("the eks add-on offers no outputs")
		}
		out, oerr := o.Outputs(ctx)
		if oerr != nil {
			t.Fatal(oerr)
		}
		rds := out.Services["rds/orders-db"]
		if out.Prefix != "KIND_AWS_" || out.Values["KIND_AWS_S3_E2E_BUCKET_B_NAME"] != "e2e-bucket-b" ||
			!strings.HasPrefix(out.Values["KIND_AWS_S3_ENDPOINT"], "http://s3."+projectB+".svc.cluster.local:") ||
			rds.Secrets["password"].Namespace != projectB || rds.Outputs["database"] != "orders" {
			t.Errorf("outputs %s", mustJSON(t, out))
		}
	})

	t.Run("pod-reaches-sts-and-s3", func(t *testing.T) {
		logs := runJob(ctx, t, cs, projectB, "lca-e2e-identity-b", "amazon/aws-cli:2.22.0", "app",
			s3RoundTrip("e2e-bucket-b"), 6*time.Minute)
		if !strings.Contains(logs, ":assumed-role/app-b/") || !strings.Contains(logs, "from-a-pod") {
			t.Errorf("the second project's pod's STS identity and S3 round trip:\n%s", logs)
		}
	})

	t.Run("uninstall-leaves-the-other-project", func(t *testing.T) {
		if err := b.Uninstall(ctx, s); err != nil {
			t.Fatalf("Uninstall with servicesOnly while shop's and the cluster's instances remain: %v", err)
		}
		if st, serr := b.Status(ctx, s); serr != nil || st.Installed {
			t.Errorf("status after Uninstall %+v, %v", st, serr)
		}
		eventually(t, 5*time.Minute, "namespace "+projectB+" gone", func() (bool, error) {
			_, gerr := cs.CoreV1().Namespaces().Get(ctx, projectB, metav1.GetOptions{})
			return apierrors.IsNotFound(gerr), gerr
		})
		after := clusterObjects(ctx, t, cs, dyn)
		var added, removed []string
		for k := range after {
			if !before[k] {
				added = append(added, k)
			}
		}
		for k := range before {
			if !after[k] {
				removed = append(removed, k)
			}
		}
		if len(added)+len(removed) > 0 {
			slices.Sort(added)
			slices.Sort(removed)
			t.Errorf("after Uninstall the cluster gained %v and lost %v", added, removed)
		}
		cm, err := cs.CoreV1().ConfigMaps("kube-system").Get(ctx, "coredns", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if stack.CorefileSection(cm.Data["Corefile"], "shop") == nil ||
			stack.CorefileSection(cm.Data["Corefile"], projectB) != nil {
			t.Errorf("CoreDNS keeps shop's section and not %s's:\n%s", projectB, cm.Data["Corefile"])
		}
		st, err := a.Status(ctx, s)
		if err != nil || !st.Installed || !st.Ready {
			t.Errorf("the first project's eks add-on after the second's Uninstall: %+v, %v", st, err)
		}
		logs := runJob(ctx, t, cs, "shop", "lca-e2e-identity-again", "amazon/aws-cli:2.22.0", "app",
			s3RoundTrip("e2e-bucket"), 6*time.Minute)
		if !strings.Contains(logs, ":assumed-role/app/") || !strings.Contains(logs, "from-a-pod") {
			t.Errorf("the first project's pod after the second's Uninstall:\n%s", logs)
		}
	})
}

// s3RoundTrip is a script for an associated pod: its STS identity, then a
// write and read of bucket.
func s3RoundTrip(bucket string) string {
	return `set -e
aws configure set default.s3.addressing_style path
aws sts get-caller-identity --output text --query Arn
echo from-a-pod > /tmp/o
aws s3 cp /tmp/o s3://` + bucket + `/o
aws s3 cp s3://` + bucket + `/o -
`
}

// churn are the resources controllers make and remake on their own, which
// say nothing about what an install made: a rollout's pods and replica
// sets, events, endpoints, leases, cert-manager's requests, and this test's
// own Jobs (which the stack never makes), deleted in the background.
var churn = map[string]bool{
	"pods": true, "replicasets": true, "events": true, "endpoints": true, "endpointslices": true, "jobs": true,
	"leases": true, "controllerrevisions": true, "certificaterequests": true, "orders": true, "challenges": true,
}

// objectKey names an object across resources.
func objectKey(group, resource, ns, name string) string {
	return group + "/" + resource + " " + ns + "/" + name
}

// inProjectB reports whether key is projectB's namespace or an object in
// it.
func inProjectB(key string) bool {
	return key == objectKey("", "namespaces", "", projectB) || strings.Contains(key, " "+projectB+"/")
}

// clusterObjects is every object of every resource the cluster lists, but
// churn and the cluster-scoped objects the cluster itself makes for
// projectB's (the volumes provisioned for its claims, the ClusterIPs
// allocated to its Services), by objectKey.
func clusterObjects(ctx context.Context, t *testing.T, cs kubernetes.Interface, dyn dynamic.Interface) map[string]bool {
	t.Helper()
	lists, err := cs.Discovery().ServerPreferredResources()
	if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, l := range lists {
		gv, perr := schema.ParseGroupVersion(l.GroupVersion)
		if perr != nil {
			t.Fatal(perr)
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || churn[r.Name] || !slices.Contains(r.Verbs, "list") {
				continue
			}
			items, lerr := dyn.Resource(gv.WithResource(r.Name)).List(ctx, metav1.ListOptions{})
			if lerr != nil {
				t.Fatalf("listing %s: %v", r.Name, lerr)
			}
			for i := range items.Items {
				u := &items.Items[i]
				if r.Name == "persistentvolumes" && claimedIn(u, projectB) ||
					r.Name == "ipaddresses" && allocatedIn(u, projectB) {
					continue
				}
				out[objectKey(gv.Group, r.Name, u.GetNamespace(), u.GetName())] = true
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("the cluster listed no objects at all")
	}
	return out
}

// allocatedIn reports whether an IPAddress is the API server's allocation
// of a ClusterIP to a Service in ns.
func allocatedIn(ip *unstructured.Unstructured, ns string) bool {
	got, _, _ := unstructured.NestedString(ip.Object, "spec", "parentRef", "namespace") //nolint:errcheck // absent is ""
	return got == ns
}

// claimedIn reports whether a PersistentVolume is bound to a claim in ns.
func claimedIn(pv *unstructured.Unstructured, ns string) bool {
	got, _, _ := unstructured.NestedString(pv.Object, "spec", "claimRef", "namespace") //nolint:errcheck // absent is ""
	return got == ns
}
