// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// AddonName is the add-on's name: its driver registers under it, and it is
// published as cluster/addon/localaws.
const AddonName = "localaws"

// OutputPrefix starts every value the add-on offers.
const OutputPrefix = "localaws."

// AddonOptions are the localaws add-on's options. Every one is optional.
type AddonOptions struct {
	// Image is the gateway image; empty means the release image of the
	// add-on's version.
	Image string `yaml:"image" long:"image" value-name:"REF" description:"gateway image (default: the release image of this version)"`
	// Namespace holds the gateway (and, with Engines, the engines in
	// <namespace>-engines). It must not exist yet, or be this add-on's.
	Namespace string `yaml:"namespace" long:"namespace" value-name:"NAME" description:"namespace for the gateway (default localcloud-aws)"`
	// Region is the region the outputs name; the gateway serves every
	// region.
	Region string `yaml:"region" long:"region" value-name:"REGION" description:"region the outputs name (default us-east-1)"`
	// EnginesHostPorts and EnginesNodePorts are the engines' host port
	// pool and the NodePorts mapped to it one for one (the gateway's
	// -engines-host-ports and -engines-node-ports): "first-last", or none
	// for both, every engine then reached in the cluster only. Empty is the
	// gateway's 4510-4559 and 30510-30559.
	EnginesHostPorts string `yaml:"enginesHostPorts" long:"engines-host-ports" value-name:"FIRST-LAST" description:"host ports the node maps to the engines' NodePorts, or none (default 4510-4559)"`
	EnginesNodePorts string `yaml:"enginesNodePorts" long:"engines-node-ports" value-name:"FIRST-LAST" description:"NodePorts the engines' endpoints get, or none (default 30510-30559)"`
	// Storage is the size of a PersistentVolumeClaim (as 1Gi) the gateway
	// keeps S3's buckets and objects in, so they outlive its pod; empty
	// keeps them only while the pod lives.
	Storage string `yaml:"storage" long:"storage" value-name:"SIZE" description:"size of a volume S3 keeps its data on across pods, as 1Gi (default: none, kept while the pod lives)"`
	// Services are the services the gateway runs; empty means every one.
	Services []string `yaml:"services" long:"service" value-name:"NAME" description:"service to run (repeatable; default every one)"`
	// NodePort is the gateway Service's node port, which a cluster
	// provider can publish on the host (kind's ports: 4566 to 30566).
	NodePort int `yaml:"nodePort" long:"node-port" value-name:"PORT" description:"node port of the gateway's Service (default 30566)"`
	// Engines runs RDS, ElastiCache and MSK engines in the cluster
	// (-engines kube), with the gateway's own ServiceAccount and namespaced
	// Roles, installing cert-manager when the cluster has none.
	Engines bool `yaml:"engines" long:"engines" description:"run RDS, ElastiCache and MSK engines in the cluster"`
}

// AddonDriver returns the localaws add-on's driver: the gateway in a
// cluster, as the pack runs it on a Kubernetes session, for tools that
// install cluster-providers add-ons. version picks the default image, as
// [New]'s does.
func AddonDriver(version string) addon.Driver { return addonDriver{version: version} }

type addonDriver struct{ version string }

func (addonDriver) Name() string { return AddonName }
func (addonDriver) Options() any { return &AddonOptions{} }

// dnsLabel is a namespace name.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func (d addonDriver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*AddonOptions)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: AddonName,
			Problems: []string{fmt.Sprintf("options are %T, want *awspack.AddonOptions", options)},
		}
	}
	a := &localaws{owner: s.Owner, opts: *o, poll: time.Second}
	if a.opts.Image == "" {
		a.opts.Image = New(d.version).image()
	}
	if problems := a.defaults(); problems != nil {
		return nil, &cluster.OptionsError{Provider: AddonName, Problems: problems}
	}
	a.newKube = func(ctx context.Context, s cluster.Session) (*kube, error) {
		return newKubeIn(ctx, s, a.opts.Namespace, map[string]string{cluster.OwnerLabel(): a.owner})
	}
	return a, nil
}

// defaults fills in a's options' defaults and returns what is wrong with
// them, every problem at once.
func (a *localaws) defaults() []string {
	var problems []string
	if a.opts.Namespace == "" {
		a.opts.Namespace = namespace
	}
	// <namespace>-engines must be a namespace too.
	if !dnsLabel.MatchString(a.opts.Namespace) || len(a.opts.Namespace) > 63-len("-engines") {
		problems = append(problems, fmt.Sprintf("namespace %q is not a DNS label of at most 55 characters", a.opts.Namespace))
	}
	if a.opts.Region == "" {
		a.opts.Region = Region
	}
	if a.opts.NodePort == 0 {
		a.opts.NodePort = DefaultNodePort
	}
	if a.opts.NodePort < 1 || a.opts.NodePort > 65535 {
		problems = append(problems, fmt.Sprintf("nodePort %d is not a port", a.opts.NodePort))
	}
	for _, name := range a.opts.Services {
		if !slices.Contains(gateway.Services, name) {
			problems = append(problems, fmt.Sprintf("no service %q (one of %s)", name, strings.Join(gateway.Services, ", ")))
		}
	}
	if h, n, perr := enginePools(a.opts.EnginesHostPorts, a.opts.EnginesNodePorts); perr != nil {
		problems = append(problems, strings.TrimPrefix(perr.Error(), "awspack: "))
	} else {
		a.opts.EnginesHostPorts, a.opts.EnginesNodePorts = h, n
	}
	if a.opts.Storage != "" {
		if q, qerr := resource.ParseQuantity(a.opts.Storage); qerr != nil || q.Sign() <= 0 {
			problems = append(problems, fmt.Sprintf("storage %q is not a size, as 1Gi", a.opts.Storage))
		}
	}
	if len(a.opts.Services) == 0 {
		a.opts.Services = slices.Clone(gateway.Services)
	}
	a.opts.Services = inOrder(a.opts.Services)
	return problems
}

// localaws is the add-on: the pack's Kubernetes backend in its own
// namespace, everything it makes labeled with its owner.
type localaws struct {
	newKube func(ctx context.Context, s cluster.Session) (*kube, error)
	owner   string
	opts    AddonOptions
	poll    time.Duration
}

var (
	_ addon.Addon     = (*localaws)(nil)
	_ addon.Outputter = (*localaws)(nil)
)

func (*localaws) Name() string { return AddonName }

// endpoint is the gateway's in-cluster URL.
func (a *localaws) endpoint() string {
	return "http://" + name + "." + a.opts.Namespace + ".svc.cluster.local:" + strconv.Itoa(containerPort)
}

func (a *localaws) spec() spec {
	return spec{
		Image: a.opts.Image, Endpoint: a.endpoint(), Services: a.opts.Services,
		Port: containerPort, NodePort: a.opts.NodePort, Engines: a.opts.Engines,
		HostPorts: a.opts.EnginesHostPorts, NodePorts: a.opts.EnginesNodePorts, Storage: a.opts.Storage,
	}
}

// kube refuses a session that is not a Kubernetes cluster, before anything
// is changed: on Docker the AWS pack runs the gateway.
func (a *localaws) kube(ctx context.Context, s cluster.Session) (*kube, error) {
	if k := engine.KindOf(s); k != engine.SessionKubernetes {
		return nil, &cluster.UnsupportedError{
			Provider: AddonName,
			Op:       fmt.Sprintf("a %s session (the add-on runs on Kubernetes; the AWS pack runs the gateway on Docker)", k),
		}
	}
	return a.newKube(ctx, s)
}

// ours refuses a namespace somebody else made: Uninstall deletes the
// namespaces, so it installs only into its own.
func (a *localaws) ours(ctx context.Context, k *kube) error {
	for _, ns := range []string{k.gatewayNS(), k.enginesNS()} {
		got, err := k.c.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("%s: namespace %s: %w", AddonName, ns, err)
		case got.Labels[cluster.OwnerLabel()] != a.owner:
			return fmt.Errorf("%s: namespace %s exists and is not this add-on's (%s=%q, want %q)",
				AddonName, ns, cluster.OwnerLabel(), got.Labels[cluster.OwnerLabel()], a.owner)
		}
	}
	return nil
}

// Install implements addon.Addon: the gateway's namespace, Deployment and
// NodePort Service (and with engines its ServiceAccount, Roles and the
// engines' namespace), ready and running the services the options name.
func (a *localaws) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	k, err := a.kube(ctx, s)
	if err != nil {
		return nil, err
	}
	if err := a.ours(ctx, k); err != nil {
		return nil, err
	}
	if err := apply(ctx, k, a.spec(), a.poll); err != nil {
		return nil, err
	}
	return a.status(ctx, k)
}

// Status implements addon.Addon.
func (a *localaws) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	k, err := a.kube(ctx, s)
	if err != nil {
		return nil, err
	}
	return a.status(ctx, k)
}

func (a *localaws) status(ctx context.Context, k *kube) (*addon.Status, error) {
	st := &addon.Status{}
	sp, ok, err := k.installed(ctx)
	if err != nil || !ok {
		return st, err
	}
	st.Installed, st.Version = true, sp.Image
	st.Endpoints = []addon.Endpoint{{Name: "gateway", Namespace: k.gatewayNS(), Service: name, Port: containerPort}}
	_, herr := health(ctx, k)
	st.Ready = herr == nil
	return st, nil
}

// Uninstall implements addon.Addon: it deletes the namespaces Install made
// (the engines with theirs) and the engines' Roles. A namespace somebody
// else made is refused, not deleted.
func (a *localaws) Uninstall(ctx context.Context, s cluster.Session) error {
	k, err := a.kube(ctx, s)
	if err != nil {
		return err
	}
	if err := a.ours(ctx, k); err != nil {
		return err
	}
	return k.remove(ctx)
}

// Outputs implements addon.Outputter, from the options alone: the gateway's
// in-cluster endpoint, the region and the credentials it accepts (any; these
// are the ones the pack's Access gives), and each service it runs as a
// stand-in named for the service, with a capability of the same name.
func (a *localaws) Outputs(context.Context) (*addon.Outputs, error) {
	const endpoint, region = "endpoint", "region"
	ep := a.endpoint()
	out := &addon.Outputs{
		Prefix: OutputPrefix,
		Values: map[string]string{
			OutputPrefix + endpoint:          ep,
			OutputPrefix + region:            a.opts.Region,
			OutputPrefix + "accessKeyId":     credential,
			OutputPrefix + "secretAccessKey": credential,
		},
		Services: map[string]addon.Service{},
	}
	for _, svc := range a.opts.Services {
		out.Services[svc] = addon.Service{
			Capabilities: map[string]addon.Capability{svc: {Outputs: []string{endpoint, region}}},
			Outputs:      map[string]string{endpoint: ep, region: a.opts.Region},
		}
	}
	return out, nil
}
