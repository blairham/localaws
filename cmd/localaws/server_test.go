// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"net"
	"net/http"
	"testing"
)

// The server answers both HTTP/1.1 and prior-knowledge HTTP/2 over plain
// TCP, as the JavaScript SDK's Kinesis client in Node.js sends.
func TestServerSpeaksH2C(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Proto))
	}))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	for _, tc := range []struct {
		set   func(*http.Protocols)
		name  string
		major int
	}{
		{name: "http1", set: func(p *http.Protocols) { p.SetHTTP1(true) }, major: 1},
		{name: "h2c", set: func(p *http.Protocols) { p.SetUnencryptedHTTP2(true) }, major: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p http.Protocols
			tc.set(&p)
			c := &http.Client{Transport: &http.Transport{Protocols: &p}}
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+ln.Addr().String()+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.ProtoMajor != tc.major {
				t.Fatalf("answered over HTTP/%d, want HTTP/%d", resp.ProtoMajor, tc.major)
			}
		})
	}
}
