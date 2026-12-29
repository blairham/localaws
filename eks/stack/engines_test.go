// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"errors"
	"io"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
)

// RemoveServices selects one data service's objects by its own label: every
// object of each stand-in must carry it, or a delete leaves it behind.
func TestEveryStandInObjectCarriesItsServiceLabel(t *testing.T) {
	in := Instance{Namespace: "engines"}
	mysql, pg := testRDS(), testPostgres("16")
	cache := testCache()
	m := testMSK()
	for name, tc := range map[string]struct {
		key, value string
		cert       string
		objs       []runtime.Object
	}{
		"mysql":    {rdsInstance, mysql.Identifier(), "", rdsObjects(in, mysql)},
		"postgres": {rdsInstance, pg.Identifier(), rdsCertificate(in, pg).GetName(), withPostgresTLS(in, pg, rdsObjects(in, pg))},
		"elasticache": {
			cacheGroup, cache.ReplicationGroupID(), cacheCertificate(in, cache).GetName(),
			elasticacheObjects(in, cache),
		},
		"msk": {mskCluster, m.Name(), mskCertificate(in, m).GetName(), append(mskObjects(in, m, "1"), mskSecret(in, m, nil))},
	} {
		for _, o := range tc.objs {
			obj, ok := o.(metav1.Object)
			if !ok {
				t.Fatalf("%s: %T", name, o)
			}
			// Certificates go by name (RemoveServices builds the same ones).
			if u, isU := o.(*unstructured.Unstructured); isU && u.GetKind() == kindCertificate {
				if u.GetName() != tc.cert {
					t.Errorf("%s: Certificate %s is not the one RemoveServices deletes (%q)", name, u.GetName(), tc.cert)
				}
				continue
			}
			if obj.GetLabels()[tc.key] != tc.value {
				t.Errorf("%s: %T %s lacks %s=%s (labels %v)", name, o, obj.GetName(), tc.key, tc.value, obj.GetLabels())
			}
		}
	}
}

func TestStandInsAndEndpointServices(t *testing.T) {
	cache := testCache()
	f := &config.File{RDS: []config.RDS{testRDS()}, ElastiCache: []config.ElastiCache{cache}, MSK: []config.MSK{testMSK()}}
	got := StandIns(f)
	want := []StandIn{{kindStatefulSet, testRDS().ServiceName()}, {kindDeployment, cache.ServiceName()}}
	if cache.Replicas() > 0 {
		want = append(want, StandIn{kindDeployment, cache.ReaderServiceName()})
	}
	want = append(want, StandIn{kindStatefulSet, testMSK().Name()})
	if len(got) != len(want) {
		t.Fatalf("StandIns = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("StandIns[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	eps := EndpointServices(f)
	if eps[testRDS().Endpoint] != testRDS().ServiceName() || eps[testBrokers[1]] != testMSK().BrokerServiceName(1) {
		t.Errorf("EndpointServices = %v", eps)
	}
}

// Without kind-aws's namespace no kind-aws change can hold the lease, so the
// gateway's driver applies without it; kind-aws's own commands still fail.
func TestTheLeaseIsOptionalOnlyWithoutItsNamespace(t *testing.T) {
	cs := fake.NewClientset()
	cs.PrependReactor("create", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, Namespace)
	})
	c := &kube.Client{CS: cs}
	ran := false
	change := func(context.Context) error { ran = true; return nil }
	if err := WithAssociationsLease(t.Context(), io.Discard, c, change); err != nil || !ran {
		t.Errorf("optional: ran %t, %v", ran, err)
	}
	ran = false
	if err := withLease(t.Context(), io.Discard, c, change); err == nil || ran {
		t.Errorf("required: ran %t, %v", ran, err)
	}
}

func TestWithAssociationsLeaseHoldsTheLease(t *testing.T) {
	cs := fake.NewClientset()
	err := WithAssociationsLease(t.Context(), io.Discard, &kube.Client{CS: cs}, func(ctx context.Context) error {
		if heldLease(ctx, t, cs) == nil {
			t.Error("the lease is not held during the change")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyServicesRefusesTheDefaultInstance(t *testing.T) {
	err := ApplyServices(t.Context(), io.Discard, &kube.Client{CS: fake.NewClientset()}, &config.File{}, DefaultInstance())
	if !errors.Is(err, errDefaultInstance) {
		t.Errorf("err = %v", err)
	}
}
