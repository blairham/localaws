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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/blairham/localaws/internal/gateway"
)

// Version is set at build time.
var Version = "dev"

const usage = `localaws — AWS on your machine, on one port

usage:
  localaws start    [flags]   run the services (in the foreground, or -d in the background)
  localaws stop               stop the background instance
  localaws status   [-json]   report whether localaws is up and which services run
  localaws logs     [-f]      print the background instance's log
  localaws reset              discard every resource in a running instance
  localaws env                print the environment that points AWS tools at localaws
  localaws services           list the services localaws emulates
  localaws version            print the version

environment:
  LOCALAWS_LISTEN     address to listen on (default :4566)
  LOCALAWS_ENDPOINT   where the client commands find localaws (default http://localhost:4566)
  LOCALAWS_SERVICES   comma-separated services to run (default: all)

run "localaws <command> -h" for a command's flags
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "start":
		err = runStart(args)
	case "stop":
		err = runStop()
	case "status":
		err = runStatus(args)
	case "logs":
		err = runLogs(args)
	case "reset":
		err = runReset()
	case "env":
		runEnv()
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
	return strings.TrimSuffix(envOr("LOCALAWS_ENDPOINT", "http://localhost:4566"), "/")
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

func runStart(args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	listen := fs.String("listen", envOr("LOCALAWS_LISTEN", ":4566"), "address to listen on")
	services := fs.String("services", envOr("LOCALAWS_SERVICES", ""), "comma-separated services to run (default: all)")
	detach := fs.Bool("d", false, "run in the background; see `localaws logs` and `localaws stop`")
	logFormat := fs.String("log-format", "text", "request log format: text or json")
	quiet := fs.Bool("quiet", false, "log only errors")
	_ = fs.Parse(args)

	var enabled []string
	if *services != "" {
		known := map[string]bool{}
		for _, s := range gateway.Services {
			known[s] = true
		}
		for _, s := range strings.Split(*services, ",") {
			s = strings.TrimSpace(s)
			if !known[s] {
				return fmt.Errorf("unknown service %q (see `localaws services`)", s)
			}
			enabled = append(enabled, s)
		}
	}
	if *detach {
		return startDetached(args)
	}

	level := slog.LevelInfo
	if *quiet {
		level = slog.LevelError
	}
	var handler slog.Handler = slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	if *logFormat == "json" {
		handler = slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	}
	log := slog.New(handler)
	slog.SetDefault(log)

	gw := gateway.New(enabled, Version, log)
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: gw, ReadHeaderTimeout: 30 * time.Second}
	log.Info(
		"localaws ready",
		"version",
		Version,
		"listen",
		ln.Addr().String(),
		"services",
		strings.Join(gw.Enabled(), ","),
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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

func startDetached(args []string) error {
	if h, err := fetchHealth(); err == nil {
		return fmt.Errorf("localaws is already running at %s (version %s)", endpoint(), h.Version)
	}
	dir, err := stateDir()
	if err != nil {
		return err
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
	var childArgs []string
	for _, a := range args {
		if a != "-d" && a != "--d" && a != "-d=true" {
			childArgs = append(childArgs, a)
		}
	}
	cmd := exec.Command(self, append([]string{"start"}, childArgs...)...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(dir, "localaws.pid"), []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	for range 50 {
		if _, err := fetchHealth(); err == nil {
			fmt.Printf("localaws is running at %s (pid %d, log %s)\n", endpoint(), pid, logPath)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("localaws did not become ready; see %s", logPath)
}

func runStop() error {
	dir, err := stateDir()
	if err != nil {
		return err
	}
	pidPath := filepath.Join(dir, "localaws.pid")
	raw, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("no background instance (it was not started with `localaws start -d`)")
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return fmt.Errorf("bad pid file %s", pidPath)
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

func fetchHealth() (*gateway.Health, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(endpoint() + "/_localaws/health")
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
	fmt.Printf("localaws %s is running at %s (up %s)\n\n", h.Version, endpoint(), h.Uptime)
	for _, s := range gateway.Services {
		fmt.Printf("  %-16s %s\n", s, h.Services[s])
	}
	return nil
}

func runLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	follow := fs.Bool("f", false, "keep printing as the log grows")
	_ = fs.Parse(args)
	dir, err := stateDir()
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(dir, "localaws.log"))
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if _, err := io.Copy(os.Stdout, f); err != nil {
			return err
		}
		if !*follow {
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
