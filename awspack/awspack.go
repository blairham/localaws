// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package awspack is the AWS cloud pack: it runs the gateway (cmd/gateway,
// the published image) on the session localcloud hands it, and tells AWS
// SDKs and the AWS CLI where it is.
//
// On a Kubernetes session (kind, or an existing cluster) the gateway is a
// Deployment and a NodePort Service in namespace localcloud-aws, reached for
// control through the API server's service proxy; localcloud maps the node
// port to the host. On a docker session it is one container publishing the
// port on 127.0.0.1. Either way the services run are the gateway's own
// runtime selection (POST /_localaws/services), so changing them keeps the
// rest of the state.
//
// Install options, all optional:
//
//	image      the gateway image (default ghcr.io/localcloud-io/localcloud-aws:<pack version>)
//	port       the host port clients use (default 4566)
//	endpoint   the URL clients use (default http://localhost:<port>)
//	node-port  on Kubernetes, the Service's node port (default 30566)
//	engines    true runs RDS, ElastiCache and MSK engines (default false). On a
//	           Docker session they are containers on the session's daemon:
//	           the Docker socket is mounted into the gateway, which is
//	           root-equivalent access to the Docker host. On Kubernetes they
//	           run in the cluster through the eks stack (-engines kube): the
//	           gateway gets a ServiceAccount with namespaced Roles only
//	           (kubeengines.go), and the pack installs cert-manager if the
//	           cluster has none.
package awspack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	"github.com/localcloud-io/localcloud/pack"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

const (
	// Cloud is the pack's cloud.
	Cloud = "aws"
	// ReleaseImage is where releases publish the gateway image.
	ReleaseImage = "ghcr.io/localcloud-io/localcloud-aws"
	// DefaultPort is the host port clients use by default.
	DefaultPort = 4566
	// DefaultNodePort is the Service's node port on Kubernetes, which
	// localcloud maps to the host port.
	DefaultNodePort = 30566
	// containerPort is where the gateway listens inside its pod or container.
	containerPort = 4566
	// Region and the credentials are what Access tells clients; the gateway
	// accepts any credentials and serves every region.
	Region = "us-east-1"
	// credential is the access key and secret clients are told to use.
	credential = "test"
)

// Options are the Install options the pack takes; see the package doc.
var Options = []string{"image", optPort, "endpoint", "node-port", "engines", optHostPorts, optNodePorts}

const (
	optPort      = "port"
	optHostPorts = "engines-host-ports"
	optNodePorts = "engines-node-ports"
)

// enginePools checks the engines' host and NodePort pools as the gateway's
// -engines-host-ports and -engines-node-ports do ("first-last", or none),
// an empty one being the gateway's default, and returns them in the
// gateway's form: empty for a default, so the gateway's own applies.
func enginePools(host, node string) (string, string, error) {
	h, n := kubeengines.DefaultHostPorts, kubeengines.DefaultNodePorts
	var err error
	if host != "" {
		if h, err = kubeengines.ParsePortRange(host); err != nil {
			return "", "", fmt.Errorf("awspack: option %s: %w", optHostPorts, err)
		}
	}
	if node != "" {
		if n, err = kubeengines.ParsePortRange(node); err != nil {
			return "", "", fmt.Errorf("awspack: option %s: %w", optNodePorts, err)
		}
	}
	if h.Size() != n.Size() {
		return "", "", fmt.Errorf("awspack: options %s %s and %s %s differ in size", optHostPorts, h, optNodePorts, n)
	}
	if host != "" {
		host = h.String()
	}
	if node != "" {
		node = n.String()
	}
	return host, node, nil
}

var descriptions = map[string]string{
	"dynamodb":       "DynamoDB tables, items, queries and transactions",
	"ec2":            "EC2 networking: VPCs, subnets, security groups, routing",
	"elasticache":    "ElastiCache Valkey and Redis OSS caches (engines need a driver: option engines=true on Docker)",
	"events":         "EventBridge buses, rules and targets",
	"iam":            "IAM users, roles, groups and policies (stored, not enforced)",
	"kafka":          "MSK provisioned Kafka clusters (engines need a driver: option engines=true on Docker)",
	"kinesis":        "Kinesis Data Streams",
	"kms":            "KMS keys with real cryptography",
	"lambda":         "Lambda functions from zip packages",
	"logs":           "CloudWatch Logs with filter patterns",
	"rds":            "RDS PostgreSQL and MySQL instances (engines need a driver: option engines=true on Docker)",
	"s3":             "S3 buckets and objects",
	"secretsmanager": "Secrets Manager",
	"sns":            "SNS topics, delivering to SQS and HTTP",
	"sqs":            "SQS standard and FIFO queues",
	"ssm":            "SSM Parameter Store",
	"sts":            "STS identity and role sessions",
}

// Pack is the AWS pack.
type Pack struct {
	newBackend func(ctx context.Context, s cluster.Session) (backend, error)
	Version    string
	poll       time.Duration
}

// New returns the AWS pack at version.
func New(version string) *Pack {
	return &Pack{Version: version, newBackend: backendFor, poll: time.Second}
}

var _ pack.Pack = (*Pack)(nil)

// backend runs the gateway on one kind of session.
type backend interface {
	// ensure runs the gateway as spec says, creating or updating it, and
	// returns once its pod or container is up (not necessarily answering).
	ensure(ctx context.Context, spec spec) error
	// installed returns the spec the gateway was installed with, and false
	// when it is not installed (or is being removed).
	installed(ctx context.Context) (spec, bool, error)
	// control makes a request to the gateway's /_localaws API.
	control(ctx context.Context, method, path string, body []byte) ([]byte, int, error)
	// remove deletes everything ensure made and returns once it is gone.
	remove(ctx context.Context) error
}

// spec is one installation of the gateway.
type spec struct {
	Image    string
	Endpoint string
	Services []string
	Port     int
	NodePort int
	// Engines runs the data services' engines: on the session's Docker
	// daemon (the gateway's -engines docker, with the socket mounted), or
	// in the cluster (-engines kube).
	Engines bool
	// HostPorts and NodePorts are the engines' host port and NodePort
	// pools on Kubernetes (-engines-host-ports, -engines-node-ports):
	// "first-last" or "none", empty for the gateway's defaults.
	HostPorts, NodePorts string
	// Storage is the size of the gateway's data volume as a
	// PersistentVolumeClaim (the localaws add-on's storage option), so S3
	// keeps its objects across a new pod; empty is an emptyDir, kept only
	// while the pod lives.
	Storage string
}

func backendFor(ctx context.Context, s cluster.Session) (backend, error) {
	switch engine.KindOf(s) {
	case engine.SessionDocker:
		ds, ok := s.(engine.DockerSession)
		if !ok {
			return nil, errors.New("awspack: a docker session without a Docker endpoint")
		}
		ep, err := ds.Docker(ctx)
		if err != nil {
			return nil, fmt.Errorf("awspack: the session's Docker endpoint: %w", err)
		}
		return newDocker(ep)
	case engine.SessionKubernetes:
		return newKube(ctx, s)
	default:
		return nil, fmt.Errorf("awspack: a %s session: the AWS pack runs on kubernetes and docker sessions", engine.KindOf(s))
	}
}

// Info implements pack.Pack.
func (p *Pack) Info(context.Context) (pack.Info, error) {
	info := pack.Info{Cloud: Cloud, Name: "AWS", Version: p.Version}
	for _, name := range gateway.Services {
		info.Services = append(info.Services, pack.Service{Name: name, Description: descriptions[name], Default: true})
	}
	return info, nil
}

func (p *Pack) image() string {
	if p.Version == "" || p.Version == "dev" {
		return ReleaseImage + ":latest"
	}
	return ReleaseImage + ":" + strings.TrimPrefix(p.Version, "v")
}

// specFor is what r asks for.
func (p *Pack) specFor(r pack.Request) (spec, error) {
	sp := spec{Image: p.image(), Port: DefaultPort, NodePort: DefaultNodePort}
	for k, v := range r.Options {
		switch k {
		case "image":
			sp.Image = v
		case "endpoint":
			sp.Endpoint = v
		case optPort, "node-port":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65535 {
				return sp, fmt.Errorf("awspack: option %s=%q: a port is 1 to 65535", k, v)
			}
			if k == optPort {
				sp.Port = n
			} else {
				sp.NodePort = n
			}
		case "engines":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return sp, fmt.Errorf("awspack: option engines=%q: true or false", v)
			}
			sp.Engines = b
		case optHostPorts:
			sp.HostPorts = v
		case optNodePorts:
			sp.NodePorts = v
		default:
			return sp, fmt.Errorf("awspack: no option %q (%s)", k, strings.Join(Options, ", "))
		}
	}
	var err error
	if sp.HostPorts, sp.NodePorts, err = enginePools(sp.HostPorts, sp.NodePorts); err != nil {
		return sp, err
	}
	if sp.Image == "" {
		return sp, errors.New("awspack: option image is empty")
	}
	if sp.Endpoint == "" {
		sp.Endpoint = "http://localhost:" + strconv.Itoa(sp.Port)
	}
	sp.Services = r.Services
	if len(sp.Services) == 0 {
		sp.Services = slices.Clone(gateway.Services)
	}
	for _, s := range sp.Services {
		if !slices.Contains(gateway.Services, s) {
			return sp, fmt.Errorf("awspack: no service %q (one of %s)", s, strings.Join(gateway.Services, ", "))
		}
	}
	sp.Services = inOrder(sp.Services)
	return sp, nil
}

// inOrder is names in the gateway's order, without repeats.
func inOrder(names []string) []string {
	var out []string
	for _, s := range gateway.Services {
		if slices.Contains(names, s) {
			out = append(out, s)
		}
	}
	return out
}

// Install implements pack.Pack.
func (p *Pack) Install(ctx context.Context, s cluster.Session, r pack.Request) (pack.Status, error) {
	sp, err := p.specFor(r)
	if err != nil {
		return pack.Status{}, err
	}
	b, err := p.newBackend(ctx, s)
	if err != nil {
		return pack.Status{}, err
	}
	if err := apply(ctx, b, sp, p.poll); err != nil {
		return pack.Status{}, err
	}
	return p.Status(ctx, s)
}

// apply runs the gateway on b as sp says, waits for it to answer, and
// changes the services it runs to sp's.
func apply(ctx context.Context, b backend, sp spec, poll time.Duration) error {
	if err := b.ensure(ctx, sp); err != nil {
		return err
	}
	running, err := ready(ctx, b, poll)
	if err != nil {
		return err
	}
	var change gateway.ServiceChange
	for _, name := range gateway.Services {
		want, have := slices.Contains(sp.Services, name), slices.Contains(running, name)
		switch {
		case want && !have:
			change.Enable = append(change.Enable, name)
		case !want && have:
			change.Disable = append(change.Disable, name)
		}
	}
	if len(change.Enable)+len(change.Disable) > 0 {
		if err := postJSON(ctx, b, "/_localaws/services", change); err != nil {
			return fmt.Errorf("awspack: changing the services: %w", err)
		}
	}
	return nil
}

// ready waits for the gateway to answer its health check and returns the
// services it runs.
func ready(ctx context.Context, b backend, poll time.Duration) ([]string, error) {
	for {
		h, err := health(ctx, b)
		if err == nil {
			return running(h), nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("awspack: the gateway never answered: %w", err)
		case <-time.After(poll):
		}
	}
}

// Status implements pack.Pack.
func (p *Pack) Status(ctx context.Context, s cluster.Session) (pack.Status, error) {
	b, err := p.newBackend(ctx, s)
	if err != nil {
		return pack.Status{}, err
	}
	sp, ok, err := b.installed(ctx)
	if err != nil || !ok {
		return pack.Status{}, err
	}
	h, err := health(ctx, b)
	if err != nil {
		// Installed but not answering: every service it was installed with,
		// not ready.
		var st pack.Status
		for _, name := range sp.Services {
			st.Services = append(st.Services, pack.ServiceStatus{
				Name: name, Endpoint: sp.Endpoint, Message: "the gateway is not answering: " + err.Error(),
			})
		}
		return st, nil
	}
	var st pack.Status
	for _, name := range running(h) {
		st.Services = append(st.Services, pack.ServiceStatus{Name: name, Ready: true, Endpoint: sp.Endpoint})
	}
	return st, nil
}

// Reset implements pack.Pack.
func (p *Pack) Reset(ctx context.Context, s cluster.Session, services []string) error {
	b, err := p.installedBackend(ctx, s)
	if err != nil {
		return err
	}
	return postJSON(ctx, b, "/_localaws/reset", gateway.ServiceReset{Services: services})
}

// Uninstall implements pack.Pack.
func (p *Pack) Uninstall(ctx context.Context, s cluster.Session) error {
	b, err := p.newBackend(ctx, s)
	if err != nil {
		return err
	}
	return b.remove(ctx)
}

// Access implements pack.Pack.
func (p *Pack) Access(ctx context.Context, s cluster.Session) (pack.Access, error) {
	b, err := p.newBackend(ctx, s)
	if err != nil {
		return pack.Access{}, err
	}
	sp, ok, err := b.installed(ctx)
	if err != nil {
		return pack.Access{}, err
	}
	if !ok {
		return pack.Access{}, errors.New("awspack: the AWS pack is not installed")
	}
	return pack.Access{Env: map[string]string{
		"AWS_ENDPOINT_URL":      sp.Endpoint,
		"AWS_REGION":            Region,
		"AWS_DEFAULT_REGION":    Region,
		"AWS_ACCESS_KEY_ID":     credential,
		"AWS_SECRET_ACCESS_KEY": credential,
	}}, nil
}

func (p *Pack) installedBackend(ctx context.Context, s cluster.Session) (backend, error) {
	b, err := p.newBackend(ctx, s)
	if err != nil {
		return nil, err
	}
	_, ok, err := b.installed(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("awspack: the AWS pack is not installed")
	}
	return b, nil
}
