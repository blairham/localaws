// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/kindrt"
)

const (
	runtimeKind    = "kind"
	runtimeProcess = "process"
	// releaseImage is where releases publish the image.
	releaseImage = "ghcr.io/localcloud-io/localcloud-aws"
)

func runStart(args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	var c serveConfig
	c.register(fs)
	runtime := fs.String("runtime", envOr("LOCALAWS_RUNTIME", or(settings.Runtime, runtimeKind)),
		"where to run localaws: kind (a kind cluster) or process (this machine)")
	detach := fs.Bool("d", false, "with -runtime=process, run in the background (kind always does)")
	image := fs.String("image", envOr("LOCALAWS_IMAGE", settings.Image),
		"with -runtime=kind, the image to run (default localaws:<version> when built here, else "+releaseImage+")")
	cluster := fs.String("cluster", envOr("LOCALAWS_CLUSTER", or(settings.Cluster, kindrt.DefaultCluster)),
		"with -runtime=kind, the kind cluster to run in")
	if err := fs.Parse(args); err != nil {
		return err
	}
	from, err := c.resolveServices()
	if err != nil {
		return err
	}
	if from != "" {
		fmt.Printf("services from %s: %s\n", from, c.services)
	}
	if _, err := c.enabled(); err != nil {
		return err
	}
	switch *runtime {
	case runtimeProcess:
		if *detach {
			return startDetached(c)
		}
		return serve(c)
	case runtimeKind:
		return startKind(c, *image, *cluster)
	}
	return fmt.Errorf("-runtime=%s: want %s or %s", *runtime, runtimeKind, runtimeProcess)
}

// startKind runs the gateway in a kind cluster, published on c.listen, and
// waits for it to answer there.
func startKind(c serveConfig, image, cluster string) error {
	base, host, port, err := listenURL(c.listen)
	if err != nil {
		return err
	}
	if h, herr := fetchHealthAt(base); herr == nil {
		return fmt.Errorf("localaws %s is already running at %s", h.Version, base)
	}
	enabled, err := c.enabled()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if image == "" {
		image = defaultImage(ctx)
	}
	rt, err := newKind(ctx, cluster, kindrt.Options{
		ListenAddress: host, HostPort: int32(port), Image: image, Services: enabled,
	})
	if err != nil {
		return err
	}
	if err := rt.Up(ctx); err != nil {
		return err
	}
	for range 150 {
		if _, err := fetchHealthAt(base); err == nil {
			fmt.Printf("localaws is running at %s in kind cluster %q (image %s)\n", base, cluster, image)
			fmt.Printf("console: %s/\n", base)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("the gateway rolled out but does not answer at %s; see `localaws logs`", base)
}

// listenURL is where a client on this machine reaches a server listening on
// listen (":4566" is http://127.0.0.1:4566), with its host and port.
func listenURL(listen string) (base, host string, port uint16, err error) {
	host, portStr, err := net.SplitHostPort(listen)
	if err != nil {
		return "", "", 0, fmt.Errorf("-listen=%s: %w", listen, err)
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || p == 0 {
		return "", "", 0, fmt.Errorf("-listen=%s: want a port", listen)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, portStr), host, uint16(p), nil
}

// defaultImage is the image this binary's own build produced (make image
// tags localaws:<version>) when this machine has it, else the release's.
func defaultImage(ctx context.Context) string {
	local := "localaws:" + Version
	if exec.CommandContext(ctx, "docker", "image", "inspect", local).Run() == nil {
		return local
	}
	return releaseImage + ":" + Version
}

func newKind(ctx context.Context, cluster string, o kindrt.Options) (*kindrt.Runtime, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	o.Cluster = cluster
	o.Kubeconfig = filepath.Join(dir, "kubeconfig-"+cluster)
	o.Out = os.Stderr
	return kindrt.New(ctx, o)
}

// processFiles are the background process's pid file and log, when it has
// a pid file.
func processFiles() (pidPath, logPath string, running bool, err error) {
	dir, err := stateDir()
	if err != nil {
		return "", "", false, err
	}
	pidPath, logPath = filepath.Join(dir, pidFile), filepath.Join(dir, "localaws.log")
	_, err = os.Stat(pidPath)
	switch {
	case err == nil:
		return pidPath, logPath, true, nil
	case errors.Is(err, os.ErrNotExist):
		return pidPath, logPath, false, nil
	}
	return "", "", false, err
}

// runStop stops the background process when there is one, else deletes the
// kind cluster.
func runStop(args []string) error {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	cluster := fs.String("cluster", envOr("LOCALAWS_CLUSTER", kindrt.DefaultCluster), "the kind cluster to delete")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pidPath, _, running, err := processFiles()
	if err != nil {
		return err
	}
	if running {
		return stopProcess(pidPath)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rt, err := newKind(ctx, *cluster, kindrt.Options{})
	if err != nil {
		return err
	}
	exists, err := rt.Exists()
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("localaws is not running (no background process, no kind cluster %q)", *cluster)
	}
	if err := rt.Down(); err != nil {
		return err
	}
	fmt.Printf("localaws stopped: deleted kind cluster %q\n", *cluster)
	return nil
}

// runLogs prints the background process's log when there is one, else the
// gateway's in the kind cluster.
func runLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	follow := fs.Bool("f", false, "keep printing as the log grows")
	cluster := fs.String("cluster", envOr("LOCALAWS_CLUSTER", kindrt.DefaultCluster), "the kind cluster")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, logPath, running, err := processFiles()
	if err != nil {
		return err
	}
	if running {
		return tailFile(logPath, *follow)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rt, err := newKind(ctx, *cluster, kindrt.Options{})
	if err != nil {
		return err
	}
	return rt.Logs(os.Stdout, *follow)
}
