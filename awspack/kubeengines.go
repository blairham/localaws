// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	ekskube "github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// With option engines=true on a Kubernetes session the gateway runs RDS,
// ElastiCache and MSK engines in the cluster (-engines kube), through the
// eks module's services stack, as a services instance in enginesNamespace.
// It runs as its own ServiceAccount, bound to the Roles below and nothing
// cluster-wide; docs/reference/pack.md lists every rule and why.
const (
	enginesNamespace = kubeengines.DefaultNamespace
	// serviceAccount is the gateway's identity when engines are on.
	serviceAccount = name
	// enginesRBAC names each Role and RoleBinding.
	enginesRBAC = "localcloud-aws-engines"
	kubeSystem  = "kube-system"
	// kindAWSNamespace is where the eks stack's associations lease lives,
	// on a cluster with kind-aws's add-ons.
	kindAWSNamespace = stack.Namespace
	// annotationEngines records the engines option on the Deployment.
	annotationEngines = "localcloud.io/aws-engines"
)

const (
	coreDNS    = "coredns"
	corednsCM  = "coredns-custom"
	verbCreate = "create"
	configMaps = "configmaps"
)

const (
	verbGet    = "get"
	verbUpdate = "update"
	secrets    = "secrets"
)

var allVerbs = []string{verbGet, "list", "watch", verbCreate, verbUpdate, "patch", "delete"}

// enginesRoles are the gateway's rules, by namespace, when engines are on:
// the gateway in namespace gw, its engines in engines.
func enginesRoles(gw, engines string) map[string][]rbacv1.PolicyRule {
	return map[string][]rbacv1.PolicyRule{
		// The engines' instance: the stand-ins the stack applies
		// (StatefulSets, Deployments, Services, ConfigMaps, Secrets), their
		// volumes, the instance's own CA and the engines' certificates
		// (namespaced Issuers and Certificates), and the stack's state.
		engines: {
			{APIGroups: []string{"apps"}, Resources: []string{"statefulsets", "deployments"}, Verbs: allVerbs},
			{
				APIGroups: []string{""},
				Resources: []string{"services", configMaps, secrets, "persistentvolumeclaims"},
				Verbs:     allVerbs,
			},
			{APIGroups: []string{"cert-manager.io"}, Resources: []string{"issuers", "certificates"}, Verbs: allVerbs},
		},
		// The driver's state Secret, beside the gateway. create cannot be
		// limited to a name.
		gw: {
			{
				APIGroups: []string{""}, Resources: []string{secrets}, Verbs: []string{verbGet, verbUpdate},
				ResourceNames: []string{kubeengines.StateSecret},
			},
			{APIGroups: []string{""}, Resources: []string{secrets}, Verbs: []string{verbCreate}},
		},
		// CoreDNS: the stack writes the instance's section of the Corefile
		// (on k3s, its key of coredns-custom, which it creates when missing)
		// and restarts CoreDNS so the AWS names resolve in the cluster.
		kubeSystem: {
			{
				APIGroups: []string{""}, Resources: []string{configMaps}, Verbs: []string{verbGet, verbUpdate},
				ResourceNames: []string{coreDNS, corednsCM},
			},
			{APIGroups: []string{""}, Resources: []string{configMaps}, Verbs: []string{verbCreate}},
			{
				APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{verbGet, "patch"},
				ResourceNames: []string{coreDNS},
			},
		},
		// The associations lease, so an apply never interleaves with
		// kind-aws's own installs and association changes. Only on a
		// cluster that has the namespace: without it no such change runs,
		// and the stack applies without the lease.
		kindAWSNamespace: {
			{
				APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"},
				Verbs: []string{verbGet, verbUpdate, "delete"}, ResourceNames: []string{"pod-identity-associations"},
			},
			{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{verbCreate}},
		},
	}
}

// enginesStack is what the engines option needs of the eks stack, with the
// pack's own (the session's) identity: cert-manager, which is cluster-wide,
// and the engines' instance's removal. Tests replace it.
type enginesStack interface {
	certManager(ctx context.Context) error
	uninstall(ctx context.Context, namespace string) error
}

type eksStack struct{ c *ekskube.Client }

func newEKSStack(cfg *rest.Config) (enginesStack, error) {
	c, err := ekskube.New(cfg)
	if err != nil {
		return nil, err
	}
	return eksStack{c: c}, nil
}

func (s eksStack) certManager(ctx context.Context) error {
	return stack.EnsureCertManager(ctx, io.Discard, s.c)
}

func (s eksStack) uninstall(ctx context.Context, namespace string) error {
	return stack.UninstallServices(ctx, io.Discard, s.c, namespace, nil)
}

// ensureEngines makes what the gateway needs to run engines: their
// namespace, its ServiceAccount and Roles, and cert-manager.
func (k *kube) ensureEngines(ctx context.Context) error {
	gw, engines := k.gatewayNS(), k.enginesNS()
	if _, err := k.c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: engines, Labels: k.labels()},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("awspack: namespace %s: %w", engines, err)
	}
	if _, err := k.c.CoreV1().ServiceAccounts(gw).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: serviceAccount, Namespace: gw, Labels: k.labels()},
	}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("awspack: the gateway's ServiceAccount: %w", err)
	}
	for ns, rules := range enginesRoles(gw, engines) {
		if ns == kindAWSNamespace {
			if _, err := k.c.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
				continue
			} else if err != nil {
				return fmt.Errorf("awspack: namespace %s: %w", ns, err)
			}
		}
		if err := k.ensureRole(ctx, ns, rules); err != nil {
			return err
		}
	}
	if err := k.stack.certManager(ctx); err != nil {
		return fmt.Errorf("awspack: cert-manager, for the engines' TLS: %w", err)
	}
	return nil
}

// ensureRole makes or updates the Role and its binding to the gateway in ns.
func (k *kube) ensureRole(ctx context.Context, ns string, rules []rbacv1.PolicyRule) error {
	rbac := k.rbacName()
	roles := k.c.RbacV1().Roles(ns)
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: rbac, Namespace: ns, Labels: k.labels()}, Rules: rules}
	if old, err := roles.Get(ctx, rbac, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		_, err = roles.Create(ctx, role, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("awspack: Role %s/%s: %w", ns, rbac, err)
		}
	} else if err != nil {
		return fmt.Errorf("awspack: Role %s/%s: %w", ns, rbac, err)
	} else {
		old.Rules = rules
		if _, err = roles.Update(ctx, old, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("awspack: Role %s/%s: %w", ns, rbac, err)
		}
	}
	_, err := k.c.RbacV1().RoleBindings(ns).Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: rbac, Namespace: ns, Labels: k.labels()},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: rbac},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: serviceAccount, Namespace: k.gatewayNS()}},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("awspack: RoleBinding %s/%s: %w", ns, rbac, err)
	}
	return nil
}

// removeEngines takes away what ensureEngines made and every engine: the
// engines' instance (its CoreDNS section first), their namespace, and the
// Roles outside the gateway's namespace. Call it once the gateway is gone,
// so nothing applies the engines again.
func (k *kube) removeEngines(ctx context.Context) error {
	engines, rbac := k.enginesNS(), k.rbacName()
	_, err := k.c.CoreV1().Namespaces().Get(ctx, engines, metav1.GetOptions{})
	switch {
	case err == nil:
		if err = k.stack.uninstall(ctx, engines); err != nil {
			return fmt.Errorf("awspack: removing the engines: %w", err)
		}
		fg := metav1.DeletePropagationForeground
		err = k.c.CoreV1().Namespaces().Delete(ctx, engines, metav1.DeleteOptions{PropagationPolicy: &fg})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("awspack: deleting namespace %s: %w", engines, err)
		}
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("awspack: namespace %s: %w", engines, err)
	}
	for _, ns := range []string{k.gatewayNS(), kubeSystem, kindAWSNamespace} {
		for _, del := range []func() error{
			func() error { return k.c.RbacV1().RoleBindings(ns).Delete(ctx, rbac, metav1.DeleteOptions{}) },
			func() error { return k.c.RbacV1().Roles(ns).Delete(ctx, rbac, metav1.DeleteOptions{}) },
		} {
			if err := del(); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("awspack: the engines' Role in %s: %w", ns, err)
			}
		}
	}
	return nil
}
