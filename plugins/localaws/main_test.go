// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/dial"
	"github.com/blairham/cluster-providers/plugin/serve"
	"github.com/blairham/plugin-registry/launch"
)

// TestMain is the plugin when a test launches this binary as one.
func TestMain(m *testing.M) {
	if serve.Launched() {
		main()
		return
	}
	os.Exit(m.Run())
}

// TestThePluginServesItsDriver launches this test binary as the plugin and
// dials it, as a host would.
func TestThePluginServesItsDriver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", "")
	m := launch.New(launch.Options{Host: "plugin-test", Stderr: io.Discard})
	t.Cleanup(m.Close)
	d, err := dial.Addon(t.Context(), m, launch.Spec{Path: os.Args[0], Name: "cluster/addon/localaws"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if d.Name() != "localaws" {
		t.Errorf("Name() = %q, want %q", d.Name(), "localaws")
	}
	if d.Options() == nil {
		t.Error("the plugin reports no options schema")
	}
	if _, err = d.Open(t.Context(), nil, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v, want ErrNoOwner across the wire", err)
	}

	// Options as a backends file gives them, and the outputs back.
	o, ok := d.Options().(*plugin.RawOptions)
	if !ok {
		t.Fatalf("Options() = %T", d.Options())
	}
	if err = o.Set([]byte("namespace: aws\nservices: [sqs]\nengines: true\n")); err != nil {
		t.Fatal(err)
	}
	a, err := d.Open(t.Context(), o, cluster.Settings{Owner: "plugin-test"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := a.(addon.Outputter).Outputs(t.Context()) //nolint:forcetypeassert // fails the test if not
	if err != nil {
		t.Fatal(err)
	}
	if out.Values["localaws.endpoint"] != "http://gateway.aws.svc.cluster.local:4566" || len(out.Services) != 1 ||
		out.Services["sqs"].Capabilities["sqs"].Outputs == nil {
		t.Errorf("outputs across the wire: %+v", out)
	}
	if err = o.Set([]byte("services: [nope]\n")); err != nil {
		t.Fatal(err)
	}
	var oe *cluster.OptionsError
	if _, err = d.Open(t.Context(), o, cluster.Settings{Owner: "plugin-test"}); !errors.As(err, &oe) {
		t.Errorf("an unknown service: %v, want an OptionsError across the wire", err)
	}
}
