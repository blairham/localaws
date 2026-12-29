// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"k8s.io/client-go/dynamic"

	"github.com/localcloud-io/localcloud-aws/eks/alb"
	"github.com/localcloud-io/localcloud-aws/eks/internal/lb"
	"github.com/localcloud-io/localcloud-aws/eks/internal/s3sync"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
	"github.com/localcloud-io/localcloud-aws/eks/stack"
)

func healthz(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("ok\n")); err != nil {
			return // the prober went away
		}
	})
}

// serve runs srv until ctx ends.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, certFile, keyFile string) error {
	errc := make(chan error, 1)
	go func() {
		if certFile != "" {
			errc <- srv.ServeTLS(ln, certFile, keyFile)
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// ctx is done; shutting down still deserves a few seconds
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}

// inCluster is a client from the pod's service account.
func inCluster() (*kube.Client, error) {
	cfg, err := kube.Config("")
	if err != nil {
		return nil, err
	}
	return kube.New(cfg)
}

// secretRef splits <namespace>/<name>.
func secretRef(ref string) (ns, name string, err error) {
	ns, name, ok := strings.Cut(ref, "/")
	if !ok || ns == "" || name == "" {
		return "", "", usageError{fmt.Errorf("-config-secret=%s: want <namespace>/<name>", ref)}
	}
	return ns, name, nil
}

// webhookOptions are the webhook's flags.
type webhookOptions struct {
	ConfigSecret string
	TLSDir       string
	Listen       string
	// TrustImage is the image a pod labeled for kind-aws's CAs gets its
	// bundle from (ca-bundle): the webhook's own.
	TrustImage string
}

func parseWebhook(stderr io.Writer, args []string) (webhookOptions, error) {
	var o webhookOptions
	fs := flags("webhook", stderr)
	fs.StringVar(&o.ConfigSecret, "config-secret", "", "the config Secret, <namespace>/<name> (required)")
	fs.StringVar(&o.TLSDir, "tls-dir", "", "directory holding tls.crt and tls.key (required)")
	fs.StringVar(&o.Listen, "listen", ":8443", "address to serve on")
	fs.StringVar(&o.TrustImage, "trust-image", "", "image the ca-bundle init container runs from")
	return o, parse(fs, args, "config-secret", "tls-dir")
}

// runWebhook runs the pod identity webhook (in the cluster).
func runWebhook(ctx context.Context, stderr io.Writer, args []string) error {
	o, err := parseWebhook(stderr, args)
	if err != nil {
		return err
	}
	logger := log.New(stderr, "webhook: ", log.LstdFlags)
	ns, name, err := secretRef(o.ConfigSecret)
	if err != nil {
		return err
	}
	kc, err := inCluster()
	if err != nil {
		return err
	}
	source := podidentity.SecretConfig(kc.CS, ns, name)
	go ensureBuckets(ctx, logger, source)
	mux := http.NewServeMux()
	healthz(mux)
	wh := &podidentity.Webhook{Log: logger, Config: source}
	if o.TrustImage != "" {
		wh.TrustImage, wh.CAs = o.TrustImage, podidentity.SecretCAs(kc.CS, stack.CertManagerNamespace, stack.CASecret)
	}
	mux.Handle("/mutate", wh)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", o.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}
	logger.Printf("listening on %s", o.Listen)
	return serve(ctx, srv, ln, filepath.Join(o.TLSDir, "tls.crt"), filepath.Join(o.TLSDir, "tls.key"))
}

// ensureBuckets creates the S3 stand-in's buckets once it answers.
func ensureBuckets(ctx context.Context, logger *log.Logger, source podidentity.ConfigSource) {
	for {
		cfg, err := source(ctx)
		if err == nil && (cfg.Admin == nil || len(cfg.Buckets) == 0) {
			return
		}
		if err == nil {
			c := s3sync.New(cfg.S3Endpoint, cfg.Region, cfg.Admin.AccessKeyID, cfg.Admin.SecretAccessKey)
			if err = s3sync.EnsureBuckets(ctx, c, cfg.Buckets); err == nil {
				logger.Printf("buckets ready: %v", cfg.Buckets)
				return
			}
		}
		logger.Printf("buckets: %v (retrying)", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// agentOptions are the agent's flags.
type agentOptions struct {
	ConfigSecret string
	// Lifetime is how long a pod's credentials last (EKS's 6h by default);
	// shorter only to watch expiry and refresh happen.
	Lifetime time.Duration
}

func parseAgent(stderr io.Writer, args []string) (agentOptions, error) {
	var o agentOptions
	fs := flags("agent", stderr)
	fs.StringVar(&o.ConfigSecret, "config-secret", "", "the config Secret, <namespace>/<name> (required)")
	fs.DurationVar(&o.Lifetime, "credential-lifetime", 0, "how long a pod's credentials last (default EKS's)")
	return o, parse(fs, args, "config-secret")
}

// runAgent runs the pod identity agent (on every node).
func runAgent(ctx context.Context, stderr io.Writer, args []string) error {
	o, err := parseAgent(stderr, args)
	if err != nil {
		return err
	}
	logger := log.New(stderr, "agent: ", log.LstdFlags)
	ns, name, err := secretRef(o.ConfigSecret)
	if err != nil {
		return err
	}
	if aerr := podidentity.AddAgentAddress(); aerr != nil {
		return aerr
	}
	kc, err := inCluster()
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	healthz(mux)
	mux.Handle("/v1/credentials", &podidentity.Agent{
		Log: logger, CS: kc.CS, Config: podidentity.SecretConfig(kc.CS, ns, name), Lifetime: o.Lifetime,
	})
	var lc net.ListenConfig
	addr := net.JoinHostPort(podidentity.AgentAddress, strconv.Itoa(podidentity.AgentPort))
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	logger.Printf("listening on %s", addr)
	// Port 80, for pods admitted before the agent moved off it; a failure
	// there leaves the agent serving the pods given AgentPort.
	legacy := net.JoinHostPort(podidentity.AgentAddress, strconv.Itoa(podidentity.LegacyAgentPort))
	if lln, lerr := lc.Listen(ctx, "tcp", legacy); lerr != nil {
		logger.Printf("not listening on %s: %v", legacy, lerr)
	} else {
		logger.Printf("listening on %s", legacy)
		go func() {
			if serr := serve(ctx, &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}, lln, "", ""); serr != nil {
				logger.Printf("%s: %v", legacy, serr)
			}
		}()
	}
	return serve(ctx, &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}, ln, "", "")
}

// lbControllerOptions are the load balancer controller's flags.
type lbControllerOptions struct {
	Cluster string
	Image   string
	Address string
	Network string
	Socket  string
	Classes stringsFlag
	Default bool
}

func parseLBController(stderr io.Writer, args []string) (lbControllerOptions, error) {
	var o lbControllerOptions
	fs := flags("lb-controller", stderr)
	fs.StringVar(&o.Cluster, "cluster", "", "the kind cluster's name (required)")
	fs.StringVar(&o.Image, "image", "", "the image proxy containers run (required)")
	fs.StringVar(&o.Address, "address", "127.0.0.1", "host address to publish on")
	fs.StringVar(&o.Network, "network", "kind", "docker network of the nodes")
	fs.StringVar(&o.Socket, "socket", "/var/run/docker.sock", "docker's socket")
	fs.Var(&o.Classes, "class", "a load balancer class to serve (repeatable)")
	fs.BoolVar(&o.Default, "default", false, "also serve Services with no class")
	return o, parse(fs, args, "cluster", "image")
}

// runLBController runs the load balancer controller (beside the nodes). Its
// kubeconfig is KIND_AWS_KUBECONFIG (or the pre-rename KIND_EKS_KUBECONFIG),
// which the container that runs it is given.
func runLBController(ctx context.Context, stderr io.Writer, args []string) error {
	o, err := parseLBController(stderr, args)
	if err != nil {
		return err
	}
	kcData := getenv("KUBECONFIG")
	if kcData == "" {
		return errors.New("KIND_AWS_KUBECONFIG is not set")
	}
	cfg, err := kube.ConfigFromBytes([]byte(kcData))
	if err != nil {
		return err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return err
	}
	ctl := &lb.Controller{
		Log: log.New(stderr, "lb: ", log.LstdFlags), CS: kc.CS, Cluster: o.Cluster, Image: o.Image,
		Address: o.Address, Network: o.Network, Classes: o.Classes, Default: o.Default,
	}
	return ctl.Run(ctx, o.Socket, 2*time.Second)
}

// proxyOptions are a proxy container's flags.
type proxyOptions struct {
	ID   string
	Maps []lb.Mapping
}

func parseProxy(stderr io.Writer, args []string) (proxyOptions, error) {
	var o proxyOptions
	var maps stringsFlag
	fs := flags("proxy", stderr)
	fs.StringVar(&o.ID, "id", "", "<cluster>/<service>")
	fs.Var(&maps, "map", "PORT=HOST:PORT (repeatable, required)")
	if err := parse(fs, args, "map"); err != nil {
		return o, err
	}
	for _, s := range maps {
		m, err := lb.ParseMapping(s)
		if err != nil {
			return o, usageError{err}
		}
		o.Maps = append(o.Maps, m)
	}
	return o, nil
}

// runProxy forwards a Service's published ports (a proxy container).
func runProxy(ctx context.Context, stderr io.Writer, args []string) error {
	o, err := parseProxy(stderr, args)
	if err != nil {
		return err
	}
	if err := lb.Proxy(ctx, log.New(stderr, "proxy: ", log.LstdFlags), o.ID, o.Maps); err != nil {
		return fmt.Errorf("proxy: %w", err)
	}
	return nil
}

// albOptions are the ALB router's flags.
type albOptions struct {
	HostPorts map[int32]int32
	Namespace string
	Service   string
	Class     string
	Address   string
	Health    string
	Issuer    string
	// ServiceAddress puts the address the Service is given in the Ingresses'
	// status instead of Address: on a cluster whose own load balancer
	// publishes it.
	ServiceAddress bool
}

func parseALB(stderr io.Writer, args []string) (albOptions, error) {
	var o albOptions
	var hostPorts stringsFlag
	fs := flags("alb", stderr)
	fs.StringVar(&o.Namespace, "namespace", "", "the router's namespace (required)")
	fs.StringVar(&o.Service, "service", "", "the router's LoadBalancer Service (required)")
	fs.StringVar(&o.Class, "class", "", "the Service's load balancer class (none: the cluster's default)")
	fs.StringVar(&o.Address, "address", "127.0.0.1", "the address written into the Ingresses' status")
	fs.BoolVar(&o.ServiceAddress, "service-address", false, "write the address the Service is given instead")
	fs.StringVar(&o.Health, "health", ":10254", "the health endpoint's address")
	fs.StringVar(&o.Issuer, "issuer", "", "the ClusterIssuer of HTTPS listeners' certificates")
	fs.Var(&hostPorts, "host-port", "LISTEN=HOST (repeatable)")
	if err := parse(fs, args, "namespace", "service"); err != nil {
		return o, err
	}
	o.HostPorts = map[int32]int32{}
	for _, hp := range hostPorts {
		l, h, ok := strings.Cut(hp, "=")
		ln, lerr := strconv.ParseInt(l, 10, 32)
		hn, herr := strconv.ParseInt(h, 10, 32)
		if !ok || lerr != nil || herr != nil {
			return o, usageError{fmt.Errorf("-host-port=%s: want LISTEN=HOST", hp)}
		}
		o.HostPorts[int32(ln)] = int32(hn)
	}
	return o, nil
}

// runALB runs the ALB stand-in's router (in the cluster).
func runALB(ctx context.Context, stderr io.Writer, args []string) error {
	o, err := parseALB(stderr, args)
	if err != nil {
		return err
	}
	cfg, err := kube.Config("")
	if err != nil {
		return err
	}
	kc, err := kube.New(cfg)
	if err != nil {
		return err
	}
	var dyn dynamic.Interface
	if o.Issuer != "" {
		if dyn, err = dynamic.NewForConfig(cfg); err != nil {
			return err
		}
	}
	logger := log.New(stderr, "alb: ", log.LstdFlags)
	mux := http.NewServeMux()
	healthz(mux)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", o.Health)
	if err != nil {
		return err
	}
	go func() {
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		if err := serve(ctx, srv, ln, "", ""); err != nil {
			logger.Printf("health: %v", err)
		}
	}()
	s := &alb.Server{
		CS:        kc.CS,
		Log:       logger,
		Namespace: o.Namespace,
		Service:   o.Service,
		Class:     o.Class,
		Selector: map[string]string{
			"kind-aws/app": o.Service,
		},
		Address:   albAddress(o),
		HostPorts: o.HostPorts,
		Dyn:       dyn,
		Issuer:    o.Issuer,
		Labels:    map[string]string{"app.kubernetes.io/managed-by": "kind-aws", "app.kubernetes.io/component": "alb"},
	}
	return s.Run(ctx, 2*time.Second)
}

// albAddress is the address the router writes into the Ingresses' status:
// empty, the Service's own, with -service-address.
func albAddress(o albOptions) string {
	if o.ServiceAddress {
		return ""
	}
	return o.Address
}

// getenv reads KIND_AWS_<name>, falling back to the pre-rename KIND_EKS_<name>
// so a container started for kind-eks keeps working.
func getenv(name string) string {
	if v := os.Getenv("KIND_AWS_" + name); v != "" {
		return v
	}
	return os.Getenv("KIND_EKS_" + name)
}

// caBundleOptions are ca-bundle's flags.
type caBundleOptions struct {
	Out    string
	System string
}

func parseCABundle(stderr io.Writer, args []string) (caBundleOptions, error) {
	var o caBundleOptions
	fs := flags("ca-bundle", stderr)
	fs.StringVar(&o.Out, "out", "", "directory to write the bundle into (required)")
	fs.StringVar(&o.System, "system", "/etc/ssl/certs/ca-certificates.crt", "this image's public roots")
	return o, parse(fs, args, "out")
}

// runCABundle writes a pod's trust bundle (podidentity.InjectTrust): this
// image's public roots plus kind-aws's CAs, from KIND_AWS_CA.
func runCABundle(_ context.Context, stderr io.Writer, args []string) error {
	o, err := parseCABundle(stderr, args)
	if err != nil {
		return err
	}
	system, err := os.ReadFile(o.System)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	write := func(name string) func([]byte) error {
		return func(b []byte) error { return os.WriteFile(filepath.Join(o.Out, name), b, 0o644) } //nolint:gosec // public certificates
	}
	return podidentity.WriteBundle(system, []byte(os.Getenv(podidentity.CAEnv)),
		write(podidentity.TrustBundleFile), write(podidentity.TrustCAFile))
}
