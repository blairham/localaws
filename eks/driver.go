// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	"sigs.k8s.io/yaml"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

// AddonName is the name of the add-on [Driver] makes: published as
// cluster/addon/eks.
const AddonName = "eks"

// DefaultServicesNamespace holds the add-on's data services when its
// options name no namespace.
const DefaultServicesNamespace = "eks-services"

// defaultClusterName is the file's name: when the config gives none.
const defaultClusterName = "kind-aws"

// AddonOptions are the eks add-on's options.
type AddonOptions struct {
	// Config is a kind-aws.yml, inline (a YAML block scalar in a backends
	// file): its cluster sections make the cluster EKS-shaped, and its data
	// services (rds, elasticache, msk, s3 and the podIdentity grants on
	// them) are installed as an instance in Namespace. Empty means every
	// default and no data services; a missing name: is kind-aws.
	Config string `yaml:"config" long:"config" value-name:"YAML" description:"kind-aws.yml contents (default: every default)"`
	// Image is the eks image (cmd/eks); empty means the driver's default,
	// the release image of its version.
	Image string `yaml:"image" long:"image" value-name:"REF" description:"eks image (default: the release image of this version)"`
	// Namespace holds the data services' instance. It must not be
	// kind-aws, the cluster's own.
	Namespace string `yaml:"namespace" long:"namespace" value-name:"NAME" description:"namespace for the data services (default eks-services)"`
	// ServicesOnly makes the add-on the data services' instance in
	// Namespace alone, as a project on a shared cluster has it: Install and
	// Uninstall never install or remove a cluster add-on (Pod Identity, the
	// STS, ECR and ALB stand-ins, metrics-server, storage classes,
	// cert-manager, the kind-aws namespace's instance), and Status reports
	// the instance alone. The config's cluster sections are ignored; it
	// must have a data service. A cluster that lacks what the instance
	// needs cluster-wide (cert-manager for a data service that serves TLS,
	// CoreDNS) is refused before any change. The outputs are the same.
	ServicesOnly bool `yaml:"servicesOnly" long:"services-only" description:"install only the data services in the namespace, never the cluster add-ons"`
}

// Driver returns the eks add-on's driver: [Cluster] with the config's
// cluster sections, then [Services] with its data services in their own
// namespace, as one add-on. image is the eks image used when the options
// name none; it must not be empty.
//
// Its outputs are exactly the services add-on's (outputs.go), so a project
// sees the same KIND_AWS_* values and rds/, msk/ services. Its S3 stand-in
// is SeaweedFS, in the services' namespace.
func Driver(image string) addon.Driver { return addonDriver{image: image} }

type addonDriver struct{ image string }

func (addonDriver) Name() string { return AddonName }
func (addonDriver) Options() any { return &AddonOptions{} }

func (d addonDriver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*AddonOptions)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: AddonName,
			Problems: []string{fmt.Sprintf("options are %T, want *eks.AddonOptions", options)},
		}
	}
	return open(*o, d.image, s)
}

func open(o AddonOptions, image string, s cluster.Settings) (*eksAddon, error) {
	if o.Image == "" {
		o.Image = image
	}
	if o.Namespace == "" {
		o.Namespace = DefaultServicesNamespace
	}
	var problems []string
	if o.Image == "" {
		problems = append(problems, "image is required")
	}
	if o.Namespace == stack.Namespace {
		problems = append(problems, "namespace "+stack.Namespace+" is the cluster's own instance")
	}
	b, err := withName([]byte(o.Config))
	if err != nil {
		problems = append(problems, "config: "+err.Error())
	}
	env := lookupIn(s.Env)
	if o.ServicesOnly {
		return openServicesOnly(o, b, err == nil, env, problems)
	}
	var whole, svcs *config.File
	if err == nil {
		if whole, err = config.Parse(b, env); err != nil {
			problems = append(problems, "config: "+err.Error())
		}
	}
	if whole != nil && whole.HasServices() {
		if svcs, err = config.ParseServices(b, env); err != nil {
			problems = append(problems, "config: "+err.Error())
		}
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: AddonName, Problems: problems}
	}
	// The cluster's own instance gets none of the data services: they are
	// the services instance's, as a provider's clusterOnly leaves them.
	whole.RDS, whole.ElastiCache, whole.MSK, whole.MSKServerless, whole.S3, whole.PodIdentity = nil, nil, nil, nil, nil, nil
	a := &eksAddon{cluster: Cluster(ClusterOptions{File: whole, Image: o.Image})}
	if svcs != nil {
		a.services = Services(ServicesOptions{File: svcs, Namespace: o.Namespace})
	}
	return a, nil
}

// openServicesOnly is the add-on with servicesOnly: the services instance
// of b's data services alone, read as kind-compose reads a kind-aws file's
// (config.ParseServices, which takes a whole file and ignores its cluster
// sections). parsed is false when b is no YAML, already a problem.
func openServicesOnly(
	o AddonOptions,
	b []byte,
	parsed bool,
	env func(string) string,
	problems []string,
) (*eksAddon, error) {
	var svcs *config.File
	if parsed {
		f, err := config.ParseServices(b, env)
		switch {
		case err != nil:
			problems = append(problems, "config: "+err.Error())
		case !f.HasServices():
			problems = append(problems, "servicesOnly: config has no rds, elasticache, msk or s3 section to install")
		default:
			svcs = f
		}
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: AddonName, Problems: problems}
	}
	return &eksAddon{services: &services{
		opts: ServicesOptions{File: svcs, Namespace: o.Namespace}, client: client, only: true,
	}}, nil
}

// withName is b with name: kind-aws when it has no name.
func withName(b []byte) ([]byte, error) {
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if _, ok := m["name"]; ok {
		return b, nil
	}
	return append([]byte("name: "+defaultClusterName+"\n"), b...), nil
}

// lookupIn looks a variable up in env, a list of "KEY=value"; the last one
// wins.
func lookupIn(env []string) func(string) string {
	return func(key string) string {
		for _, kv := range slices.Backward(env) {
			if k, v, ok := strings.Cut(kv, "="); ok && k == key {
				return v
			}
		}
		return ""
	}
}

// eksAddon is Cluster, then Services when the config has data services;
// with servicesOnly, cluster is nil and it is Services alone.
type eksAddon struct {
	cluster  addon.Addon
	services addon.Addon
}

var (
	_ addon.Addon     = (*eksAddon)(nil)
	_ addon.Outputter = (*eksAddon)(nil)
)

func (*eksAddon) Name() string { return AddonName }

// kubernetes refuses a session that is not a Kubernetes cluster before
// anything is changed.
func kubernetes(s cluster.Session) error {
	if k := engine.KindOf(s); k != engine.SessionKubernetes {
		return &cluster.UnsupportedError{
			Provider: AddonName,
			Op:       fmt.Sprintf("a %s session (it needs a Kubernetes cluster)", k),
		}
	}
	return nil
}

// Install implements addon.Addon: the cluster add-ons (refusing, before any
// change, what the cluster cannot carry), then the data services.
func (a *eksAddon) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := kubernetes(s); err != nil {
		return nil, err
	}
	if a.cluster == nil {
		return a.services.Install(ctx, s)
	}
	cst, err := a.cluster.Install(ctx, s)
	if err != nil {
		return nil, err
	}
	if a.services == nil {
		return cst, nil
	}
	sst, err := a.services.Install(ctx, s)
	if err != nil {
		return nil, err
	}
	return merge(cst, sst), nil
}

// merge is the add-on's status from the cluster's and the services'.
func merge(c, s *addon.Status) *addon.Status {
	if s == nil {
		return c
	}
	return &addon.Status{
		Version: c.Version, Installed: c.Installed && s.Installed, Ready: c.Ready && s.Ready,
		Endpoints: s.Endpoints,
	}
}

// Status implements addon.Addon.
func (a *eksAddon) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := kubernetes(s); err != nil {
		return nil, err
	}
	if a.cluster == nil {
		return a.services.Status(ctx, s)
	}
	cst, err := a.cluster.Status(ctx, s)
	if err != nil || a.services == nil {
		return cst, err
	}
	sst, err := a.services.Status(ctx, s)
	if err != nil {
		return nil, err
	}
	return merge(cst, sst), nil
}

// Uninstall implements addon.Addon: the data services, then the cluster
// add-ons (which refuse while another services instance remains, such as
// the localaws add-on's engines). With servicesOnly it is the data services
// alone, whatever other instances remain: it removes only its own.
func (a *eksAddon) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := kubernetes(s); err != nil {
		return err
	}
	if a.services != nil {
		if err := a.services.Uninstall(ctx, s); err != nil {
			return err
		}
	}
	if a.cluster == nil {
		return nil
	}
	return a.cluster.Uninstall(ctx, s)
}

// Outputs implements addon.Outputter: the services add-on's outputs, or
// none when the config has no data services.
func (a *eksAddon) Outputs(ctx context.Context) (*addon.Outputs, error) {
	if a.services == nil {
		return &addon.Outputs{Prefix: OutputPrefix, Values: map[string]string{}, Services: map[string]addon.Service{}}, nil
	}
	o, ok := a.services.(addon.Outputter)
	if !ok {
		return nil, errors.New(AddonName + ": the services add-on offers no outputs")
	}
	return o.Outputs(ctx)
}
