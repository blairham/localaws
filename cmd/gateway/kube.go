// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"k8s.io/client-go/rest"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
)

// kubeDriver is the eks module's engines driver (-engines kube) as the
// gateway's engines.Engines. The eks module cannot import the gateway's
// internal packages, and the gateway must not link a Kubernetes client, so
// the two contracts meet here, in the binary's main package only.
type kubeDriver struct {
	d interface {
		Ensure(context.Context, kubeengines.Spec) (kubeengines.Endpoint, kubeengines.Status, error)
		Status(context.Context, kubeengines.Ref) (kubeengines.Endpoint, kubeengines.Status, error)
		Restart(context.Context, kubeengines.Ref) error
		Delete(context.Context, kubeengines.Ref) error
	}
}

var _ engines.Engines = kubeDriver{}

// startKube starts the kube driver on the pod's in-cluster config.
func startKube(ctx context.Context, c config, log *slog.Logger) (*kubeengines.Driver, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("-engines kube runs only in a pod (the AWS pack's engines option): %w", err)
	}
	return kubeengines.New(ctx, cfg, kubeengines.Options{
		Namespace:      c.enginesNamespace,
		StateNamespace: c.enginesStateNamespace,
		HostAddress:    c.enginesHostAddress,
		HostPorts:      c.hostPorts,
		NodePorts:      c.nodePorts,
		Logf:           func(format string, args ...any) { log.Error(fmt.Sprintf(format, args...)) },
	})
}

func (k kubeDriver) Ensure(ctx context.Context, sp engines.Spec) (engines.Endpoint, engines.Status, error) {
	ep, st, err := k.d.Ensure(ctx, kubeSpec(sp))
	return fromKubeEndpoint(ep), fromKubeStatus(st), err
}

func (k kubeDriver) Status(ctx context.Context, ref engines.Ref) (engines.Endpoint, engines.Status, error) {
	ep, st, err := k.d.Status(ctx, kubeRef(ref))
	return fromKubeEndpoint(ep), fromKubeStatus(st), err
}

func (k kubeDriver) Restart(ctx context.Context, ref engines.Ref) error {
	return k.d.Restart(ctx, kubeRef(ref))
}

func (k kubeDriver) Delete(ctx context.Context, ref engines.Ref) error {
	return k.d.Delete(ctx, kubeRef(ref))
}

func kubeRef(r engines.Ref) kubeengines.Ref {
	return kubeengines.Ref{Service: r.Service, Region: r.Region, ID: r.ID}
}

func kubeSpec(sp engines.Spec) kubeengines.Spec {
	return kubeengines.Spec{
		Parameters: maps.Clone(sp.Parameters),
		Ref:        kubeRef(sp.Ref),
		AuthToken:  sp.AuthToken,
		Username:   sp.Username,
		Password:   sp.Password,
		Database:   sp.Database,
		Version:    sp.Version,
		Kind:       kubeengines.Kind(sp.Kind),
		Hosts:      slices.Clone(sp.Hosts),
		Nodes:      sp.Nodes,
		StorageGiB: sp.StorageGiB,
		Port:       sp.Port,
		TLSPort:    sp.TLSPort,
		TLS:        sp.TLS,
		Plaintext:  sp.Plaintext,
	}
}

func fromKubeEndpoint(ep kubeengines.Endpoint) engines.Endpoint {
	if ep.Addresses == nil {
		return engines.Endpoint{}
	}
	out := engines.Endpoint{Addresses: make([]engines.Address, len(ep.Addresses))}
	for i, a := range ep.Addresses {
		out.Addresses[i] = engines.Address{Host: a.Host, Port: a.Port, TLSPort: a.TLSPort}
	}
	return out
}

// fromKubeStatus keeps the message, which names the host ports.
func fromKubeStatus(st kubeengines.Status) engines.Status {
	return engines.Status{State: engines.State(st.State), Message: st.Message}
}
