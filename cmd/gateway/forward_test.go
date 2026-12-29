// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseForward(t *testing.T) {
	t.Parallel()
	c, err := parseForward([]string{"-listen", ":8333", "-to", "gateway.ns.svc.cluster.local:4566"}, io.Discard)
	if err != nil || c.listen != ":8333" || c.to != "gateway.ns.svc.cluster.local:4566" {
		t.Errorf("parseForward = %+v, %v", c, err)
	}
	for _, bad := range [][]string{
		nil,
		{"-listen", ":1"},
		{"-to", "h:1"},
		{"-listen", ":1", "-to", "nope"},
		{"-listen", ":1", "-to", "h:1", "extra"},
	} {
		if _, err := parseForward(bad, io.Discard); err == nil {
			t.Errorf("parseForward(%q) accepted", bad)
		}
	}
}

// Every connection reaches the target, and the forward stops with its
// context.
func TestForward(t *testing.T) {
	t.Parallel()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "host "+r.Host)
	}))
	defer target.Close()
	ctx, cancel := context.WithCancel(t.Context())
	addrc := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- runForward(ctx, forwardConfig{listen: "127.0.0.1:0", to: target.Listener.Addr().String()},
			func(a net.Addr) { addrc <- a }, slog.New(slog.DiscardHandler))
	}()
	addr := (<-addrc).String()
	for range 3 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		// The Host header is the client's, untouched: SigV4 signs it.
		if string(body) != "host "+addr {
			t.Errorf("through the forward: %q", body)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("runForward: %v", err)
	}
}
