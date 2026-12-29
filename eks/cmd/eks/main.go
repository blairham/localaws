// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command eks is the eks image's entrypoint: one binary for every process
// kind-aws runs in a cluster or beside it. The Pod Identity webhook
// (webhook), agent (agent), trust bundle init container (ca-bundle) and the
// ALB stand-in's router (alb) run in the cluster; the load balancer
// controller (lb-controller) and its proxies (proxy) run as containers
// beside the kind nodes. The manifests and containers that run them give
// only the arguments (`webhook -config-secret=...`), never a path, so these
// names and flags are an interface: existing clusters run them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
)

// Version is the release's version, set by the build.
var Version = "dev"

// process is one of the image's processes.
type process struct {
	// run parses args (everything after the process's name) and runs.
	run      func(ctx context.Context, stderr io.Writer, args []string) error
	synopsis string
}

var processes = map[string]process{
	"webhook":       {run: runWebhook, synopsis: "Run the pod identity webhook (in the cluster)"},
	"agent":         {run: runAgent, synopsis: "Run the pod identity agent (on every node)"},
	"lb-controller": {run: runLBController, synopsis: "Run the load balancer controller (beside the nodes)"},
	"proxy":         {run: runProxy, synopsis: "Forward published ports to node ports (a proxy container)"},
	"alb":           {run: runALB, synopsis: "Serve Ingresses of class alb (in the cluster)"},
	"ca-bundle":     {run: runCABundle, synopsis: "Write a pod's trust bundle with kind-aws's CAs (an init container)"},
}

// usageError is a failure to parse the command line: exit 2.
type usageError struct{ error }

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// say writes a line to w, which is stderr: there is nowhere else to report
// a failure to write it.
func say(w io.Writer, format string, args ...any) {
	fmt.Fprintf(w, format+"\n", args...) //nolint:errcheck // nowhere else to report it
}

func run(args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" {
		usage(stderr)
		return 2
	}
	if args[0] == "version" {
		say(stderr, "%s", Version)
		return 0
	}
	p, ok := processes[args[0]]
	if !ok {
		say(stderr, "eks: unknown process %q", args[0])
		usage(stderr)
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	err := p.run(ctx, stderr, args[1:])
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 2
	case errors.As(err, &ue):
		say(stderr, "eks %s: %v", args[0], err)
		return 2
	}
	say(stderr, "eks %s: %v", args[0], err)
	return 1
}

func usage(w io.Writer) {
	names := make([]string, 0, len(processes))
	for n := range processes {
		names = append(names, n)
	}
	sort.Strings(names)
	say(w, "Usage: eks <process> [flags]\n\nProcesses:")
	for _, n := range names {
		say(w, "  %-14s %s", n, processes[n].synopsis)
	}
	say(w, "  %-14s %s", "version", "Print the version")
}

// flags is a process's flag set, reporting errors rather than exiting.
func flags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("eks "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parse parses args into fs and checks that every required flag was given a
// value.
func parse(fs *flag.FlagSet, args []string, required ...string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))}
	}
	for _, r := range required {
		if f := fs.Lookup(r); f == nil || f.Value.String() == "" {
			return usageError{fmt.Errorf("-%s is required", r)}
		}
	}
	return nil
}

// stringsFlag is a repeatable flag.
type stringsFlag []string

func (s *stringsFlag) String() string { return strings.Join(*s, ",") }

func (s *stringsFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}
