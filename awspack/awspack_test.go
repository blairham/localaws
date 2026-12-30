// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/stack-spec/engine"
	"github.com/localcloud-io/localcloud/pack"
	"github.com/localcloud-io/localcloud/pack/conformance"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// fakeSession is a session with an identity and nothing behind it; the
// tests hand the pack its backend directly.
type fakeSession struct{ kind engine.SessionKind }

func (fakeSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "memory", Name: "test", ID: "id-test"}
}

func (fakeSession) Kubeconfig(context.Context) ([]byte, error) { return nil, errors.New("no cluster") }
func (fakeSession) Capabilities() cluster.Capabilities         { return cluster.Capabilities{} }
func (fakeSession) Host() (cluster.Session, bool)              { return nil, false }
func (fakeSession) Names() cluster.NameMap                     { return nil }
func (fakeSession) Close() error                               { return nil }
func (s fakeSession) Kind() engine.SessionKind                 { return s.kind }

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// serve runs one request through g, as the gateway's listener would.
func serve(g *gateway.Gateway, method, path string, body []byte) ([]byte, int) {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec.Body.Bytes(), rec.Code
}

// memBackend runs a real gateway in process, started the way a container
// is: with the services asked for at creation, kept while the image and
// port stay the same.
type memBackend struct {
	gw     *gateway.Gateway
	sp     spec
	starts int
	mu     sync.Mutex
}

func (m *memBackend) ensure(_ context.Context, sp spec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gw == nil || m.sp.Image != sp.Image || m.sp.Port != sp.Port {
		if m.gw != nil {
			_ = m.gw.Close() //nolint:errcheck // replaced either way
		}
		m.gw = gateway.New(sp.Services, "test", quiet())
		m.starts++
	}
	m.sp = sp
	return nil
}

func (m *memBackend) installed(context.Context) (spec, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sp, m.gw != nil, nil
}

func (m *memBackend) control(_ context.Context, method, path string, body []byte) ([]byte, int, error) {
	m.mu.Lock()
	g := m.gw
	m.mu.Unlock()
	if g == nil {
		return nil, 0, errors.New("not installed")
	}
	data, code := serve(g, method, path, body)
	return data, code, nil
}

func (m *memBackend) remove(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gw != nil {
		_ = m.gw.Close() //nolint:errcheck // gone either way
	}
	m.gw, m.sp = nil, spec{}
	return nil
}

func packOn(b backend) *Pack {
	return &Pack{
		Version:    "v1.2.3",
		poll:       time.Millisecond,
		newBackend: func(context.Context, cluster.Session) (backend, error) { return b, nil },
	}
}

// The pack's own logic, over a gateway in process, passes the contract.
func TestConformsInMemory(t *testing.T) {
	t.Parallel()
	m := &memBackend{}
	t.Cleanup(func() { _ = m.remove(context.Background()) }) //nolint:errcheck // cleanup
	conformance.Run(t, conformance.Config{Pack: packOn(m), Session: fakeSession{}, Cloud: Cloud})
}

// Changing the services is a runtime change: the gateway keeps its state.
func TestChangingServicesKeepsState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := &memBackend{}
	p := packOn(m)
	if _, err := p.Install(ctx, fakeSession{}, pack.Request{Services: []string{"sqs", "s3"}}); err != nil {
		t.Fatal(err)
	}
	if out, code := sqsCall(m.gw, "CreateQueue", `{"QueueName": "kept"}`); code != http.StatusOK {
		t.Fatalf("CreateQueue: HTTP %d: %s", code, out)
	}
	st, err := p.Install(ctx, fakeSession{}, pack.Request{Services: []string{"sqs"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.starts != 1 {
		t.Fatalf("the gateway restarted %d times for a change of services", m.starts-1)
	}
	if got := names(st); !slices.Equal(got, []string{"sqs"}) {
		t.Fatalf("running %v, want [sqs]", got)
	}
	out, _ := sqsCall(m.gw, "ListQueues", `{}`)
	if !strings.Contains(string(out), "kept") {
		t.Fatalf("the queue was lost: %s", out)
	}
}

// sqsCall makes one SQS JSON-protocol call, as the SDKs do.
func sqsCall(g *gateway.Gateway, action, body string) ([]byte, int) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("X-Amz-Target", "AmazonSQS."+action)
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=test/20260101/us-east-1/sqs/aws4_request, SignedHeaders=host, Signature=x")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec.Body.Bytes(), rec.Code
}

func names(st pack.Status) []string {
	out := make([]string, 0, len(st.Services))
	for _, s := range st.Services {
		out = append(out, s.Name)
	}
	return out
}

func TestSpecFor(t *testing.T) {
	t.Parallel()
	p := New("v1.2.3")
	sp, err := p.specFor(pack.Request{Services: []string{"sqs", "s3", "sqs"}})
	if err != nil {
		t.Fatal(err)
	}
	want := spec{
		Image: ReleaseImage + ":1.2.3", Endpoint: "http://localhost:4566",
		Services: []string{"s3", "sqs"}, Port: DefaultPort, NodePort: DefaultNodePort,
	}
	if sp.Image != want.Image || sp.Endpoint != want.Endpoint || sp.Port != want.Port ||
		sp.NodePort != want.NodePort || !slices.Equal(sp.Services, want.Services) {
		t.Fatalf("spec %+v, want %+v", sp, want)
	}
	sp, err = p.specFor(pack.Request{Options: map[string]string{"port": "5000", "node-port": "31000", "image": "x:dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if sp.Endpoint != "http://localhost:5000" || sp.NodePort != 31000 || sp.Image != "x:dev" ||
		len(sp.Services) != len(gateway.Services) {
		t.Fatalf("spec %+v", sp)
	}
	if sp.HostPorts != "" || sp.NodePorts != "" {
		t.Errorf("default pools %q %q, want the gateway's (empty)", sp.HostPorts, sp.NodePorts)
	}
	for opts, want := range map[[2]string][2]string{
		{"5000-5009", "31000-31009"}: {"5000-5009", "31000-31009"},
		{" 5000-5049 ", ""}:          {"5000-5049", ""}, // the same size as the default NodePorts
		{"none", "none"}:             {"none", "none"},
	} {
		o := map[string]string{}
		if opts[0] != "" {
			o["engines-host-ports"] = opts[0]
		}
		if opts[1] != "" {
			o["engines-node-ports"] = opts[1]
		}
		sp, err = p.specFor(pack.Request{Options: o})
		if err != nil || sp.HostPorts != want[0] || sp.NodePorts != want[1] {
			t.Errorf("pools %q: %q %q, %v; want %q", opts, sp.HostPorts, sp.NodePorts, err, want)
		}
	}
	for name, r := range map[string]pack.Request{
		"unknown option":        {Options: map[string]string{"color": "blue"}},
		"port not a port":       {Options: map[string]string{"port": "70000"}},
		"host pool not a range": {Options: map[string]string{"engines-host-ports": "4510"}},
		"node pool backwards":   {Options: map[string]string{"engines-node-ports": "30559-30510"}},
		"pools differ in size":  {Options: map[string]string{"engines-host-ports": "5000-5001"}},
		"one pool none":         {Options: map[string]string{"engines-host-ports": "none"}},
		"none and a range":      {Options: map[string]string{"engines-host-ports": "none", "engines-node-ports": "30510-30511"}},
		"empty image":           {Options: map[string]string{"image": ""}},
		"unknown service":       {Services: []string{"glacier"}},
	} {
		if _, err := p.specFor(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestImageFollowsTheVersion(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]string{
		"v0.1.0": ReleaseImage + ":0.1.0",
		"dev":    ReleaseImage + ":latest",
		"":       ReleaseImage + ":latest",
	} {
		if got := New(v).image(); got != want {
			t.Errorf("version %q: image %s, want %s", v, got, want)
		}
	}
}

func TestBackendForRefusesOtherSessions(t *testing.T) {
	t.Parallel()
	if _, err := backendFor(context.Background(), fakeSession{kind: "vm"}); err == nil {
		t.Fatal("a vm session was accepted")
	}
	if _, err := backendFor(context.Background(), fakeSession{kind: engine.SessionDocker}); err == nil {
		t.Fatal("a docker session without a Docker endpoint was accepted")
	}
}
