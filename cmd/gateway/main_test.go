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
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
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
	if _, perr := parse([]string{"-engines", "kube"}, io.Discard); perr == nil {
		t.Error("-engines kube accepted")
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
