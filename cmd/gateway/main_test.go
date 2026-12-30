// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kubeengines "github.com/localcloud-io/localcloud-aws/eks/engines"
	"github.com/localcloud-io/localcloud-aws/internal/gateway"
	"github.com/localcloud-io/localcloud-aws/internal/s3"
)

func TestParse(t *testing.T) {
	t.Setenv("LOCALAWS_LISTEN", "")
	t.Setenv("LOCALAWS_SERVICES", "")
	for _, args := range [][]string{
		nil,
		{"serve", "-listen", ":1"},
		{"-services", "s3, sqs", "-log-format", "json", "-quiet"},
	} {
		if _, err := parse(args, io.Discard); err != nil {
			t.Errorf("parse(%q): %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"-services", "s3,nope"},
		{"-log-format", "xml"},
		{"extra"},
		{"-no-such-flag"},
	} {
		if _, err := parse(args, io.Discard); err == nil {
			t.Errorf("parse(%q) accepted", args)
		}
	}
}

func TestParseReadsTheEnvironment(t *testing.T) {
	t.Setenv("LOCALAWS_LISTEN", "127.0.0.1:9")
	t.Setenv("LOCALAWS_SERVICES", "sqs")
	c, err := parse(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.enabled(); c.listen != "127.0.0.1:9" || len(got) != 1 || got[0] != "sqs" {
		t.Errorf("config = %+v, enabled %v", c, got)
	}
}

func TestParseEngines(t *testing.T) {
	t.Setenv("LOCALAWS_ENGINES", "")
	t.Setenv("LOCALAWS_DOCKER_SOCKET", "")
	c, err := parse(nil, io.Discard)
	if err != nil || c.engines != "none" || c.dockerSocket != "/var/run/docker.sock" {
		t.Fatalf("default = %+v, %v", c, err)
	}
	if c.hostPorts.String() != "4510-4559" || c.nodePorts.String() != "30510-30559" ||
		c.enginesNamespace != "localcloud-aws-engines" || c.enginesStateNamespace != "localcloud-aws" {
		t.Errorf("the kube driver's defaults = %+v", c)
	}
	k, err := parse([]string{
		"-engines", "kube", "-engines-host-ports", "5000-5009", "-engines-node-ports", "31000-31009",
		"-engines-namespace", "eng", "-engines-host-address", "192.0.2.1",
	}, io.Discard)
	if err != nil || k.engines != "kube" || k.hostPorts.First != 5000 || k.nodePorts.Last != 31009 ||
		k.enginesNamespace != "eng" || k.enginesHostAddress != "192.0.2.1" {
		t.Errorf("-engines kube = %+v, %v", k, err)
	}
	if n, nerr := parse([]string{
		"-engines", "kube", "-engines-host-ports", "none", "-engines-node-ports", "none",
	}, io.Discard); nerr != nil || n.hostPorts != kubeengines.NoPorts || n.nodePorts.String() != "none" {
		t.Errorf("no host port pool = %+v, %v", n, nerr)
	}
	for _, bad := range [][]string{
		{"-engines", "podman"},
		{"-engines", "kube", "-engines-host-ports", "none"},
		{"-engines", "kube", "-engines-host-ports", "5000-5001"},
		{"-engines", "kube", "-engines-node-ports", "nope"},
	} {
		if _, perr := parse(bad, io.Discard); perr == nil {
			t.Errorf("parse(%q) accepted", bad)
		}
	}
	t.Setenv("LOCALAWS_ENGINES", "docker")
	t.Setenv("LOCALAWS_DOCKER_SOCKET", "/tmp/d.sock")
	c, err = parse([]string{"-engines-owner", "gw1"}, io.Discard)
	if err != nil || c.engines != "docker" || c.dockerSocket != "/tmp/d.sock" || c.enginesOwner != "gw1" {
		t.Fatalf("from the environment = %+v, %v", c, err)
	}
}

// With -engines docker and no daemon, the gateway does not start: it says
// where it looked.
func TestServeEnginesNeedsTheDaemon(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	err := serve(t.Context(), config{
		listen: "127.0.0.1:0", logFormat: "text", quiet: true, engines: "docker", dockerSocket: sock,
	}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), sock) {
		t.Fatalf("serve = %v", err)
	}
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version"}, &out, io.Discard); err != nil || out.String() != "gateway dev\n" {
		t.Errorf("version: %q, %v", out.String(), err)
	}
}

// serve answers the services it was given and stops when its context ends.
func TestServe(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{listen: addr, services: "s3", logFormat: "text", quiet: true}, io.Discard)
	}()

	var h gateway.Health
	for deadline := time.Now().Add(10 * time.Second); ; {
		resp, err := http.Get("http://" + addr + "/_localaws/health") //nolint:noctx // test
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&h)
			_ = resp.Body.Close()
		}
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the gateway never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h.Services["s3"] != "running" || h.Services["sqs"] != "disabled" {
		t.Errorf("services = %v", h.Services)
	}
	cancel()
	if err := <-done; err != nil && !strings.Contains(err.Error(), "closed") {
		t.Errorf("serve: %v", err)
	}
}

func TestParseAuth(t *testing.T) {
	t.Setenv("LOCALAWS_AUTH", "")
	t.Setenv("LOCALAWS_AUTH_CONFIG", "")
	for _, args := range [][]string{
		{"-auth", "sigv4", "-auth-config", "a.json"},
		{"-auth", "auto", "-auth-config", "a.json"},
	} {
		if _, err := parse(args, io.Discard); err != nil {
			t.Errorf("parse(%q): %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"-auth", "auto"},
		{"-auth", "sigv4"},
		{"-auth-config", "a.json"},
		{"-auth", "basic", "-auth-config", "a.json"},
	} {
		if _, err := parse(args, io.Discard); err == nil {
			t.Errorf("parse(%q) accepted", args)
		}
	}
}

// health says what S3 checks against with -auth auto: open with no config,
// and the config's hash once the file is there, read again without a
// restart.
func TestServeAuthAutoReportsItsState(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{
			listen: addr, services: "s3", logFormat: "text", quiet: true,
			auth: "auto", authConfig: authFile, dataDir: filepath.Join(dir, "data"),
		}, io.Discard)
	}()
	if got := waitHealth(t, addr, func(h gateway.Health) bool { return h.S3Auth != "" }).S3Auth; got != "open" {
		t.Errorf("s3Auth with no config = %q", got)
	}
	raw := []byte(`{"identities":[{"name":"a","accessKeyId":"AKIAA","secretAccessKey":"s","admin":true}]}`)
	if err := os.WriteFile(authFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	want := s3.AuthConfigState(raw)
	waitHealth(t, addr, func(h gateway.Health) bool { return h.S3Auth == want })
	if _, err := os.Stat(filepath.Join(dir, "data", s3.LockFileName)); err != nil {
		t.Errorf("no lock under the data directory: %v", err)
	}
	cancel()
	if err := <-done; err != nil && !strings.Contains(err.Error(), "closed") {
		t.Errorf("serve: %v", err)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// waitHealth polls the gateway's health until ok, for up to 15 seconds.
func waitHealth(t *testing.T, addr string, ok func(gateway.Health) bool) gateway.Health {
	t.Helper()
	var last error
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var h gateway.Health
		resp, err := http.Get("http://" + addr + "/_localaws/health") //nolint:noctx // test
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&h)
			_ = resp.Body.Close()
		}
		if err == nil && ok(h) {
			return h
		}
		last = err
	}
	t.Fatalf("the gateway's health never got there: %v", last)
	return gateway.Health{}
}
