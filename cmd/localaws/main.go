// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command localaws runs AWS services on this machine, on one port, for tests
// and local development: point any AWS SDK, the AWS CLI or Terraform at
// http://localhost:4566.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// Version is set at build time.
var Version = "dev"

const usage = `localaws — AWS on your machine, on one port

usage:
  localaws start    [flags]   run the services in a kind cluster (or -runtime=process, on this machine)
  localaws stop               stop localaws (deletes its kind cluster, or the background process)
  localaws status   [-json]   report whether localaws is up and which services run
  localaws logs     [-f]      print localaws's log
  localaws reset              discard every resource in a running instance
  localaws env                print the environment that points AWS tools at localaws
  localaws services           list the services localaws emulates
  localaws enable   <svc>...  start services in a running localaws (no restart)
  localaws disable  <svc>...  stop services in a running localaws, discarding their state
  localaws serve    [flags]   run the server in the foreground (what the cluster's pod runs)
  localaws version            print the version

environment:
  LOCALAWS_RUNTIME    where start runs localaws: kind (default) or process
  LOCALAWS_LISTEN     address to publish on (default :4566)
  LOCALAWS_ENDPOINT   where the client commands find localaws (default http://localhost:4566)
  LOCALAWS_SERVICES   comma-separated services to run (default: a .localaws.yaml's, else the user config's, else all)
  LOCALAWS_IMAGE      the image the kind runtime runs (default localaws:<version>, else ghcr.io)
  LOCALAWS_CLUSTER    the kind cluster's name (default localaws)

user config:
  $XDG_CONFIG_HOME/localaws/config.yaml (default ~/.config/localaws/config.yaml) sets your defaults:
  services, listen, runtime, logFormat, image, cluster; flags, the variables above and a
  project's .localaws.yaml (for services) win over it

run "localaws <command> -h" for a command's flags
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	// help and version answer even when the user configuration is broken.
	if settings, err = loadUserConfig(); err != nil &&
		!slices.Contains([]string{"version", "-v", "--version", "-h", "--help", "help"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, "localaws:", err)
		os.Exit(1)
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "start":
		err = runStart(args)
	case "serve":
		err = runServe(args)
	case "stop":
		err = runStop(args)
	case "status":
		err = runStatus(args)
	case "logs":
		err = runLogs(args)
	case "reset":
		err = runReset()
	case "env":
		runEnv()
	case "enable", "disable":
		err = runChange(os.Args[1], args)
	case "services":
		for _, s := range gateway.Services {
			fmt.Println(s)
		}
	case "version", "-v", "--version":
		fmt.Println("localaws", Version)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "localaws: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "localaws:", err)
		os.Exit(1)
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func endpoint() string {
	def := "http://localhost:4566"
	if settings.Listen != "" {
		def, _, _, _ = listenURL(settings.Listen) //nolint:errcheck // validated in loadUserConfig
	}
	return strings.TrimSuffix(envOr("LOCALAWS_ENDPOINT", def), "/")
}

// stateDir holds the background instance's pid file and log.
func stateDir() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(base, "localaws")
	return dir, os.MkdirAll(dir, 0o755)
}

// serveConfig is the server's flags, shared by serve and start.
type serveConfig struct {
	listen, services, logFormat string
	quiet                       bool
}

func (c *serveConfig) register(fs *flag.FlagSet) {
	fs.StringVar(&c.listen, "listen", envOr("LOCALAWS_LISTEN", or(settings.Listen, ":4566")), "address to listen on")
	fs.StringVar(&c.services, "services", envOr("LOCALAWS_SERVICES", ""),
		"comma-separated services to run (default: .localaws.yaml's services, else all)")
	fs.StringVar(&c.logFormat, "log-format", or(settings.LogFormat, "text"), "request log format: text or json")
	fs.BoolVar(&c.quiet, "quiet", false, "log only errors")
}

// enabled is the services asked for, checked against the ones localaws has;
// empty means all.
func (c *serveConfig) enabled() ([]string, error) {
	if c.services == "" {
		return nil, nil
	}
	var enabled []string
	for s := range strings.SplitSeq(c.services, ",") {
		s = strings.TrimSpace(s)
		if !slices.Contains(gateway.Services, s) {
			return nil, fmt.Errorf("unknown service %q (see `localaws services`)", s)
		}
		enabled = append(enabled, s)
	}
	return enabled, nil
}

// args is c as serve's command line, for a background process.
func (c *serveConfig) args() []string {
	return []string{
		"serve", "-listen", c.listen, "-services", c.services,
		"-log-format", c.logFormat, "-quiet=" + strconv.FormatBool(c.quiet),
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var c serveConfig
	c.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := c.resolveServices(); err != nil {
		return err
	}
	return serve(c)
}

// serve runs the gateway in the foreground until SIGINT or SIGTERM.
func serve(c serveConfig) error {
	enabled, err := c.enabled()
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if c.quiet {
		level = slog.LevelError
	}
	var handler slog.Handler = slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	if c.logFormat == "json" {
		handler = slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	}
	log := slog.New(handler)
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	gw := gateway.New(enabled, Version, log)
	// Stops what services started, such as Lambda's function runtimes.
	defer func() { _ = gw.Close() }() //nolint:errcheck // shutting down regardless
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", c.listen)
	if err != nil {
		return err
	}
	srv := newServer(gw)
	log.Info(
		"localaws ready",
		"version",
		Version,
		"listen",
		ln.Addr().String(),
		"services",
		strings.Join(gw.Enabled(), ","),
	)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// startDetached runs serve in the background, logging to the state
// directory, and waits for it to answer.
func startDetached(c serveConfig) error {
	base, _, _, err := listenURL(c.listen)
	if err != nil {
		return err
	}
	if h, herr := fetchHealthAt(base); herr == nil {
		return fmt.Errorf("localaws is already running at %s (version %s)", base, h.Version)
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	// One background instance at a time: a second would take over the pid
	// file and the log, and the first could then not be stopped.
	if berr := checkNoBackground(filepath.Join(dir, pidFile)); berr != nil {
		return berr
	}
	logPath := filepath.Join(dir, "localaws.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// Background, not a cancellable context: the child must outlive this command.
	cmd := exec.CommandContext(context.Background(), self, c.args()...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := writePidFile(filepath.Join(dir, pidFile), pid, base); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	for range 50 {
		if _, err := fetchHealthAt(base); err == nil {
			fmt.Printf("localaws is running at %s (pid %d, log %s)\n", base, pid, logPath)
			fmt.Printf("console: %s/\n", base)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("localaws did not become ready; see %s", logPath)
}

// stopProcess stops the background process whose pid file is at pidPath.
func stopProcess(pidPath string) error {
	pid, _, err := readPidFile(pidPath)
	if err != nil {
		return err
	}
	proc, err := os.FindProcess(pid)
	if err == nil {
		err = proc.Signal(syscall.SIGTERM)
	}
	_ = os.Remove(pidPath)
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stopping pid %d: %w", pid, err)
	}
	fmt.Println("localaws stopped")
	return nil
}

func fetchHealth() (*gateway.Health, error) { return fetchHealthAt(endpoint()) }

func fetchHealthAt(base string) (*gateway.Health, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_localaws/health", http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("health check answered %s", resp.Status)
	}
	var h gateway.Health
	return &h, json.NewDecoder(resp.Body).Decode(&h)
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the health report as JSON")
	_ = fs.Parse(args)
	h, err := fetchHealth()
	if err != nil {
		if *asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"running": false, "endpoint": endpoint()})
		}
		return fmt.Errorf("not running at %s", endpoint())
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"running": true, "endpoint": endpoint(), "health": h})
	}
	fmt.Printf(
		"localaws %s is running at %s (up %s)\nconsole: %s/\n\n",
		h.Version,
		endpoint(),
		h.Uptime,
		endpoint(),
	)
	for _, s := range gateway.Services {
		fmt.Printf("  %-16s %s\n", s, h.Services[s])
	}
	return nil
}

// tailFile prints the background process's log at path.
func tailFile(path string, follow bool) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if _, err := io.Copy(os.Stdout, f); err != nil {
			return err
		}
		if !follow {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func runReset() error {
	resp, err := http.Post(endpoint()+"/_localaws/reset", "application/json", nil)
	if err != nil {
		return fmt.Errorf("not running at %s", endpoint())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("reset answered %s", resp.Status)
	}
	fmt.Println("every resource was discarded")
	return nil
}

func runEnv() {
	fmt.Printf(`export AWS_ENDPOINT_URL=%s
export AWS_ACCESS_KEY_ID=test
export AWS_SECRET_ACCESS_KEY=test
export AWS_DEFAULT_REGION=${AWS_DEFAULT_REGION:-us-east-1}
export AWS_REGION=${AWS_REGION:-us-east-1}
# eval "$(localaws env)" to apply
`, endpoint())
}

// newServer serves HTTP/1.1 and unencrypted HTTP/2 (h2c) on one port.
// The AWS SDK for JavaScript's Kinesis client speaks HTTP/2 in Node.js,
// over plain http:// as well, so without h2c it cannot reach localaws.
func newServer(h http.Handler) *http.Server {
	var p http.Protocols
	p.SetHTTP1(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, Protocols: &p}
}
