// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	dockerprovider "github.com/blairham/cluster-providers/docker"
	"github.com/localcloud-io/localcloud/pack"
	"github.com/localcloud-io/localcloud/pack/conformance"
)

// imageEnv names the gateway image TestConformance runs, built by `make
// image`. Unset, TestConformance is skipped: it needs a Docker daemon.
const imageEnv = "LOCALCLOUD_AWS_CONFORMANCE_IMAGE"

// TestMain serves the pack when a test launches this binary as its plugin,
// so the dialed run exercises the real plugin protocol.
func TestMain(m *testing.M) {
	if pack.Launched(Cloud) {
		pack.Serve(Cloud, New("test"))
		return
	}
	os.Exit(m.Run())
}

// The pack, on a real Docker daemon with the gateway image this tree
// built, passes the contract: in process, and dialed as the plugin
// localcloud launches. The daemon is the one the environment names
// (DOCKER_HOST or the Docker context, as the docker CLI reads it); the
// container is localcloud-aws, which the run removes.
func TestConformance(t *testing.T) { //nolint:paralleltest // one container name, so the modes run in turn
	image := os.Getenv(imageEnv)
	if image == "" {
		t.Skip(imageEnv + " is unset: run `make conformance`")
	}
	ctx := context.Background()
	prov, err := dockerprovider.New(dockerprovider.Options{}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	s, err := prov.Open(ctx, cluster.Ref{Name: dockerprovider.DefaultName()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) //nolint:errcheck // cleanup
	opts := map[string]string{"image": image, "port": strconv.Itoa(freePort(t))}
	t.Cleanup(func() {
		// Whatever a failed check left behind.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := New("test").Uninstall(ctx, s); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	for _, mode := range []struct {
		pack func(*testing.T) pack.Pack
		name string
	}{
		{func(*testing.T) pack.Pack { return New("test") }, "in-process"},
		{func(t *testing.T) pack.Pack { t.Helper(); return conformance.Launch(t, Cloud, os.Args[0]) }, "dialed"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			conformance.Run(t, conformance.Config{
				Pack: mode.pack(t), Session: s, Cloud: Cloud, Options: opts, Timeout: 2 * time.Minute,
			})
		})
	}
	t.Run("probes", func(t *testing.T) { runProbes(t, s, opts) })
}
