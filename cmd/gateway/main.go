// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command gateway is the AWS gateway: every emulated AWS service on one
// port, in memory. It is what the image runs and what the AWS pack installs;
// people start it through localcloud (or its localaws alias), not by hand.
//
//	gateway [-listen :4566] [-services s3,sqs] [-log-format text|json] [-quiet]
//	        [-data-dir DIR] [-auth sigv4 -auth-config FILE]
//	        [-engines none|docker|kube] [-docker-socket /var/run/docker.sock] [-engines-owner name]
//	        [-engines-namespace localcloud-aws-engines] [-engines-state-namespace localcloud-aws]
//	        [-engines-host-ports 4510-4559] [-engines-node-ports 30510-30559] [-engines-host-address 127.0.0.1]
//	gateway version
//
// -engines docker runs RDS, ElastiCache and MSK engines as containers on
// the Docker daemon at -docker-socket. Access to that socket is root on
// the Docker host: it is off unless asked for.
//
// -engines kube runs them in the cluster the gateway's pod is in (its
// in-cluster config), through the eks module's services stack, in
// -engines-namespace; each endpoint gets a NodePort from
// -engines-node-ports, which the host reaches on the matching port of
// -engines-host-ports (docs/eks/engines.md).
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	enginesdocker "github.com/localcloud-io/localcloud-aws/internal/engines/docker"
	"github.com/localcloud-io/localcloud-aws/internal/gateway"
	"github.com/localcloud-io/localcloud-aws/internal/s3"
)

// Version is set at build time.
var Version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err) //nolint:errcheck // nowhere else to report it
		os.Exit(1)
	}
}

// config is the gateway's flags.
type config struct {
	listen, services, logFormat string
	// engines is the engine driver: none, docker or kube.
	engines, dockerSocket, enginesOwner string
	// The kube driver's namespaces, pools and host address.
	enginesNamespace, enginesStateNamespace string
	enginesHostAddress                      string
	// dataDir keeps S3's objects across restarts; empty keeps them in memory.
	dataDir string
	// auth is "" (every request served, signed or not) or "sigv4"
	// (requests signed by authConfig's identities, as their policies allow).
	auth, authConfig     string
	hostPorts, nodePorts kubeengines.PortRange
	quiet                bool
}

// portRangeFlag is a kubeengines.PortRange as a flag.
type portRangeFlag struct{ r *kubeengines.PortRange }

func (f portRangeFlag) String() string {
	if f.r == nil {
		return ""
	}
	return f.r.String()
}

func (f portRangeFlag) Set(s string) error {
	r, err := kubeengines.ParsePortRange(s)
	if err == nil {
		*f.r = r
	}
	return err
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func parse(args []string, stderr io.Writer) (config, error) {
	// "serve" was the subcommand when this was the localaws CLI; an image
	// or a script that still says it means the same.
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var c config
	fs.StringVar(&c.listen, "listen", envOr("LOCALAWS_LISTEN", ":4566"), "address to listen on")
	fs.StringVar(&c.services, "services", envOr("LOCALAWS_SERVICES", ""), "comma-separated services to run (default: all)")
	fs.StringVar(&c.logFormat, "log-format", "text", "request log format: text or json")
	fs.BoolVar(&c.quiet, "quiet", false, "log only errors")
	fs.StringVar(&c.dataDir, "data-dir", envOr("LOCALAWS_DATA_DIR", ""),
		"directory S3 keeps its buckets and objects in across restarts (default: in memory)")
	fs.StringVar(&c.auth, "auth", envOr("LOCALAWS_AUTH", ""),
		"S3 authentication: empty serves every request; sigv4 requires requests signed by -auth-config's identities")
	fs.StringVar(&c.authConfig, "auth-config", envOr("LOCALAWS_AUTH_CONFIG", ""),
		"JSON file of the identities, policies and session key -auth sigv4 checks requests against")
	fs.StringVar(&c.engines, "engines", envOr("LOCALAWS_ENGINES", "none"),
		"where RDS, ElastiCache and MSK run their engines: none, docker (root-equivalent access to the Docker daemon), "+
			"or kube (the gateway's own cluster)")
	fs.StringVar(&c.enginesNamespace, "engines-namespace", kubeengines.DefaultNamespace,
		"the namespace -engines kube runs the engines in")
	fs.StringVar(&c.enginesStateNamespace, "engines-state-namespace", kubeengines.DefaultStateNamespace,
		"the namespace -engines kube keeps its state Secret in: the gateway's")
	fs.StringVar(&c.enginesHostAddress, "engines-host-address", kubeengines.DefaultHostAddress,
		"where the host reaches -engines-host-ports, for the addresses -engines kube reports")
	c.hostPorts, c.nodePorts = kubeengines.DefaultHostPorts, kubeengines.DefaultNodePorts
	fs.Var(portRangeFlag{&c.hostPorts}, "engines-host-ports",
		"the host ports the cluster's node maps to -engines-node-ports, one for one (none: no host pool)")
	fs.Var(portRangeFlag{&c.nodePorts}, "engines-node-ports",
		"the NodePorts -engines kube gives the engines' endpoints, one each (none: no host pool)")
	fs.StringVar(&c.dockerSocket, "docker-socket", envOr("LOCALAWS_DOCKER_SOCKET", enginesdocker.DefaultSocket),
		"the Docker daemon's unix socket, for -engines docker")
	fs.StringVar(&c.enginesOwner, "engines-owner", envOr("LOCALAWS_ENGINES_OWNER", ""),
		"the owner label on this gateway's engine containers (default: the host name)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if c.logFormat != "text" && c.logFormat != "json" {
		return c, fmt.Errorf("-log-format %q: text or json", c.logFormat)
	}
	if c.engines != "none" && c.engines != "docker" && c.engines != "kube" {
		return c, fmt.Errorf("-engines %q: none, docker or kube", c.engines)
	}
	if c.hostPorts.Size() != c.nodePorts.Size() {
		return c, fmt.Errorf("-engines-host-ports %s and -engines-node-ports %s differ in size", c.hostPorts, c.nodePorts)
	}
	switch c.auth {
	case "", "off", "none":
		c.auth = ""
		if c.authConfig != "" {
			return c, errors.New("-auth-config needs -auth sigv4")
		}
	case "sigv4":
		if c.authConfig == "" {
			return c, errors.New("-auth sigv4 needs -auth-config")
		}
	default:
		return c, fmt.Errorf("-auth %q: sigv4, or empty for none", c.auth)
	}
	_, err := c.enabled()
	return c, err
}

// enabled is the services asked for, checked; empty means all.
func (c config) enabled() ([]string, error) {
	if c.services == "" {
		return nil, nil
	}
	var enabled []string
	for s := range strings.SplitSeq(c.services, ",") {
		s = strings.TrimSpace(s)
		if !slices.Contains(gateway.Services, s) {
			return nil, fmt.Errorf("unknown service %q (one of %s)", s, strings.Join(gateway.Services, ", "))
		}
		enabled = append(enabled, s)
	}
	return enabled, nil
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "version" || args[0] == "-v" || args[0] == "--version") {
		_, err := fmt.Fprintln(stdout, "gateway", Version)
		return err
	}
	c, err := parse(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, c, stderr)
}

// serve runs the gateway until ctx ends.
func serve(ctx context.Context, c config, stderr io.Writer) error {
	enabled, err := c.enabled()
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if c.quiet {
		level = slog.LevelError
	}
	var handler slog.Handler = slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})
	if c.logFormat == "json" {
		handler = slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level})
	}
	log := slog.New(handler)

	// S3's options first: a bad -auth-config fails before any engine starts.
	opts, err := c.options()
	if err != nil {
		return err
	}
	if c.engines == "docker" {
		drv, derr := enginesdocker.New(ctx, enginesdocker.Config{
			Socket: c.dockerSocket, Owner: c.enginesOwner, Log: log.With("component", "engines"),
		})
		if derr != nil {
			return derr
		}
		// After the gateway's Close, which deletes every engine: removes
		// what is left, and the driver's network. ctx is done by then; the
		// removal gets its own two minutes.
		defer func() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			if serr := drv.Shutdown(sctx); serr != nil {
				log.Error("removing the engines", "err", serr)
			}
		}()
		opts = append(opts, gateway.WithEngines(drv))
	}
	if c.engines == "kube" {
		drv, kerr := startKube(ctx, c, log.With("component", "engines"))
		if kerr != nil {
			return kerr
		}
		// After the gateway's Close, which deletes every engine: carries
		// the deletes out before the pod ends.
		defer func() {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			if serr := drv.Shutdown(sctx); serr != nil {
				log.Error("removing the engines", "err", serr)
			}
		}()
		opts = append(opts, gateway.WithEngines(kubeDriver{drv}))
	}
	gw, err := gateway.Open(enabled, Version, log, opts...)
	if err != nil {
		return err
	}
	// Stops what services started, such as Lambda's function runtimes.
	defer func() { _ = gw.Close() }() //nolint:errcheck // shutting down regardless
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.listen)
	if err != nil {
		return err
	}
	srv := newServer(gw)
	log.Info(
		"gateway ready",
		"version",
		Version,
		"listen",
		ln.Addr().String(),
		"services",
		strings.Join(gw.Enabled(), ","),
		"engines",
		cmp.Or(c.engines, "none"),
	)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	// ctx is done; the shutdown gets its own five seconds.
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// options are the gateway's service options from the flags.
func (c config) options() ([]gateway.Option, error) {
	o := s3.Options{DataDir: c.dataDir}
	if c.auth == "sigv4" {
		ac, err := s3.LoadAuthConfig(c.authConfig)
		if err != nil {
			return nil, err
		}
		if o.Auth, err = s3.NewAuthenticator(ac); err != nil {
			return nil, err
		}
	}
	return []gateway.Option{gateway.WithS3(o)}, nil
}

// newServer serves h over HTTP/1.1 and prior-knowledge HTTP/2 on plain TCP,
// which the JavaScript SDK's Kinesis client in Node.js sends.
func newServer(h http.Handler) *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, Protocols: &p}
}
