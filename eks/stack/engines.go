// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"io"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/internal/output"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
)

// What a caller that runs the data services itself (eks/engines, the AWS
// gateway's driver) needs of the services layer: apply an instance without
// waiting, take one data service's objects away, and name the workloads and
// Services that stand in for each.

// ApplyServices applies f's data services as the instance in, as
// InstallServices does, but returns once they are applied: the caller reads
// their readiness itself (StandIns). It holds the associations lease while
// it applies (WithAssociationsLease). f may have no data service at all:
// the instance's CoreDNS section then goes.
func ApplyServices(ctx context.Context, w io.Writer, c *kube.Client, f *config.File, in Instance) error {
	if in.Namespace == Namespace {
		return errDefaultInstance
	}
	return WithAssociationsLease(ctx, w, c, func(ctx context.Context) error {
		return applyInstance(ctx, w, c, f, in)
	})
}

// EnsureCertManager installs cert-manager, as an instance that serves TLS
// does, when the cluster serves no cert-manager API. It is for an identity
// that may install cluster-wide objects (the AWS pack's), so that the one
// ApplyServices runs as needs only namespaced Issuers and Certificates.
func EnsureCertManager(ctx context.Context, w io.Writer, c *kube.Client) error {
	ok, err := hasCertManager(c)
	if err != nil || ok {
		return err
	}
	return installCertManager(ctx, w, c)
}

// StandIn is the workload that runs one of a data service's nodes.
type StandIn struct {
	// Kind is StatefulSet or Deployment.
	Kind, Name string
}

// StandIns are the workloads f's RDS, ElastiCache and MSK stand-ins run as,
// in the order InstallServices waits for them.
func StandIns(f *config.File) []StandIn {
	var out []StandIn
	for _, r := range f.RDS {
		out = append(out, StandIn{kindStatefulSet, r.ServiceName()})
	}
	for _, e := range f.ElastiCache {
		if e.ClusterModeEnabled() {
			out = append(out, StandIn{kindStatefulSet, e.ServiceName()})
			continue
		}
		out = append(out, StandIn{kindDeployment, e.ServiceName()})
		if e.Replicas() > 0 {
			out = append(out, StandIn{kindDeployment, e.ReaderServiceName()})
		}
	}
	for _, m := range f.AllMSK() {
		out = append(out, StandIn{kindStatefulSet, m.Name()})
	}
	return out
}

// EndpointServices are the Services in the instance's namespace that f's
// endpoint names resolve to through CoreDNS, by name.
func EndpointServices(f *config.File) map[string]string {
	out := map[string]string{}
	for _, e := range dataEndpoints(f) {
		out[e.Name] = e.Service
	}
	return out
}

// RemoveServices deletes the objects of gone's RDS instances, ElastiCache
// replication groups and MSK clusters from the instance in ns, their volumes
// and certificates' Secrets too, and nothing else: an instance that no
// longer lists them keeps every other stand-in. Apply the instance without
// them first, so their names leave its CoreDNS section.
func RemoveServices(ctx context.Context, w io.Writer, c *kube.Client, ns string, gone *config.File) error {
	in := Instance{Namespace: ns}
	n := len(gone.RDS) + len(gone.ElastiCache) + len(gone.AllMSK())
	selectors := make([]string, 0, n)
	// The Certificates carry only the component's label: they go by name,
	// with the Secrets cert-manager made for them (which carry none).
	certs := make([]*unstructured.Unstructured, 0, n)
	for _, r := range gone.RDS {
		selectors = append(selectors, rdsInstance+"="+r.Identifier())
		certs = append(certs, rdsCertificate(in, r))
	}
	for _, e := range gone.ElastiCache {
		selectors = append(selectors, cacheGroup+"="+e.ReplicationGroupID())
		certs = append(certs, cacheCertificate(in, e))
	}
	for _, m := range gone.AllMSK() {
		selectors = append(selectors, mskCluster+"="+m.Name())
		certs = append(certs, mskCertificate(in, m))
	}
	for _, sel := range selectors {
		if err := removeSelected(ctx, w, c, ns, managedByLabel+"=kind-aws,"+sel); err != nil {
			return err
		}
	}
	objs := make([]runtime.Object, 0, 2*len(certs))
	for _, crt := range certs {
		objs = append(objs, crt)
		secret, ok, err := unstructured.NestedString(crt.Object, "spec", specSecretName)
		if err != nil {
			return err
		}
		if ok {
			objs = append(objs, &corev1.Secret{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: kindSecret},
				ObjectMeta: metav1.ObjectMeta{Name: secret, Namespace: ns},
			})
		}
	}
	return c.Delete(ctx, w, objs...)
}

const (
	kindSecret    = "Secret"
	kindService   = "Service"
	kindConfigMap = "ConfigMap"
)

// removeSelected deletes what sel selects in ns: one data service's
// workloads, Services, ConfigMaps, Secrets and volumes.
func removeSelected(ctx context.Context, w io.Writer, c *kube.Client, ns, sel string) error {
	kinds := [][2]string{
		{appsAPI, kindStatefulSet},
		{appsAPI, kindDeployment},
		{"v1", kindService},
		{"v1", kindConfigMap},
		{"v1", kindSecret},
		{"v1", kindPVC},
	}
	for _, k := range kinds {
		names, err := c.DeleteAll(ctx, k[0], k[1], ns, sel)
		if err != nil {
			return err
		}
		for _, n := range names {
			output.Progress(w, "  deleted %s %s/%s", k[1], ns, n)
		}
	}
	return nil
}
