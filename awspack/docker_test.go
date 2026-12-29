// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awspack

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/blairham/stack-spec/engine"
	"github.com/localcloud-io/localcloud/pack"
	"github.com/localcloud-io/localcloud/pack/conformance"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
)

// fakeDocker is the slice of the Docker Engine API the pack uses. Starting
// the container starts a real gateway on the host port it publishes.
type fakeDocker struct {
	t       *testing.T
	running *httptest.Server
	created *fakeContainer
	images  map[string]bool
	pulls   []string
	starts  int
	mu      sync.Mutex
}

type fakeContainer struct {
	Labels   map[string]string
	Image    string
	HostPort string
	Env      []string
}

func newFakeDocker(t *testing.T) (*fakeDocker, *httptest.Server) {
	t.Helper()
	f := &fakeDocker{t: t, images: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		srv.Close()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stop()
	})
	return f, srv
}

func (f *fakeDocker) stop() {
	if f.running != nil {
		f.running.Close()
		f.running = nil
	}
}

func (f *fakeDocker) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, dockerAPI)
	switch {
	case r.Method == http.MethodGet && path == "/containers/"+containerName+"/json":
		if f.created == nil {
			http.Error(w, `{"message": "no such container"}`, http.StatusNotFound)
			return
		}
		var c containerJSON
		c.ID, c.Config.Image, c.Config.Labels = "c1", f.created.Image, f.created.Labels
		c.State.Running = f.running != nil
		_ = json.NewEncoder(w).Encode(c) //nolint:errcheck // a test server
	case r.Method == http.MethodPost && path == "/containers/create":
		var body struct {
			HostConfig struct {
				PortBindings map[string][]struct{ HostIP, HostPort string }
			}
			Labels map[string]string
			Image  string
			Env    []string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Query().Get("name") != containerName {
			http.Error(w, `{"message": "bad create"}`, http.StatusBadRequest)
			return
		}
		if f.created != nil {
			http.Error(w, `{"message": "name in use"}`, http.StatusConflict)
			return
		}
		b := body.HostConfig.PortBindings[strconv.Itoa(containerPort)+"/tcp"]
		if len(b) != 1 || b[0].HostIP != "127.0.0.1" {
			f.t.Errorf("port bindings %+v: want one, on 127.0.0.1", body.HostConfig.PortBindings)
			http.Error(w, `{"message": "bad ports"}`, http.StatusBadRequest)
			return
		}
		f.created = &fakeContainer{Labels: body.Labels, Image: body.Image, Env: body.Env, HostPort: b[0].HostPort}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id": "c1"}`)) //nolint:errcheck // a test server
	case r.Method == http.MethodPost && path == "/containers/"+containerName+"/start":
		if f.created == nil {
			http.Error(w, `{"message": "no such container"}`, http.StatusNotFound)
			return
		}
		if f.running == nil {
			f.start()
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && path == "/containers/"+containerName:
		if f.created == nil {
			http.Error(w, `{"message": "no such container"}`, http.StatusNotFound)
			return
		}
		f.stop()
		f.created = nil
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		if !f.images[strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")] {
			http.Error(w, `{"message": "no such image"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{}`)) //nolint:errcheck // a test server
	case r.Method == http.MethodPost && path == "/images/create":
		img := r.URL.Query().Get("fromImage") + ":" + r.URL.Query().Get("tag")
		f.pulls = append(f.pulls, img)
		f.images[img] = true
		_, _ = w.Write([]byte(`{"status": "Downloaded"}` + "\n")) //nolint:errcheck // a test server
	default:
		f.t.Errorf("unexpected Docker API %s %s", r.Method, r.URL)
		http.Error(w, `{"message": "unexpected"}`, http.StatusNotImplemented)
	}
}

// start runs the gateway as the container would, on its published port.
func (f *fakeDocker) start() {
	var services []string
	for _, e := range f.created.Env {
		if v, ok := strings.CutPrefix(e, "LOCALAWS_SERVICES="); ok && v != "" {
			services = strings.Split(v, ",")
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+f.created.HostPort)
	if err != nil {
		f.t.Errorf("publishing port %s: %v", f.created.HostPort, err)
		return
	}
	srv := httptest.NewUnstartedServer(gateway.New(services, "test", quiet()))
	_ = srv.Listener.Close() //nolint:errcheck // replaced below
	srv.Listener = l
	srv.Start()
	f.running = srv
	f.starts++
}

// freePort is a loopback port nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port //nolint:errcheck,forcetypeassert // a TCP listener
	_ = l.Close()                        //nolint:errcheck // freed for the fake container
	return port
}

func dockerPack(t *testing.T) (*Pack, *fakeDocker, map[string]string) {
	t.Helper()
	f, srv := newFakeDocker(t)
	d, err := newDocker(engine.DockerEndpoint{Host: "tcp://" + srv.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	return packOn(d), f, map[string]string{"port": strconv.Itoa(freePort(t))}
}

// The docker backend, against a fake Engine API and a real gateway on the
// published port, passes the contract.
func TestDockerConforms(t *testing.T) {
	t.Parallel()
	p, f, opts := dockerPack(t)
	conformance.Run(
		t,
		conformance.Config{Pack: p, Session: fakeSession{kind: engine.SessionDocker}, Cloud: Cloud, Options: opts},
	)
	if len(f.pulls) != 1 || f.pulls[0] != ReleaseImage+":1.2.3" {
		t.Fatalf("pulls %v: want the release image, once", f.pulls)
	}
}

// A change of services keeps the container; a new image replaces it.
func TestDockerKeepsTheContainerForAChangeOfServices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, f, opts := dockerPack(t)
	s := fakeSession{kind: engine.SessionDocker}
	if _, err := p.Install(ctx, s, pack.Request{Options: opts}); err != nil {
		t.Fatal(err)
	}
	st, err := p.Install(ctx, s, pack.Request{Options: opts, Services: []string{"sqs"}})
	if err != nil {
		t.Fatal(err)
	}
	if f.starts != 1 || len(st.Services) != 1 || st.Services[0].Name != "sqs" || !st.Services[0].Ready {
		t.Fatalf("%d starts, status %+v: want one start, sqs ready", f.starts, st)
	}
	opts["image"] = "localcloud-aws:dev"
	f.images["localcloud-aws:dev"] = true // built on this machine: never pulled
	if _, err := p.Install(ctx, s, pack.Request{Options: opts}); err != nil {
		t.Fatal(err)
	}
	if f.starts != 2 || f.created.Image != "localcloud-aws:dev" || len(f.pulls) != 1 {
		t.Fatalf("%d starts, image %s, pulls %v", f.starts, f.created.Image, f.pulls)
	}
}

// A container of the same name that localcloud did not make is left alone.
func TestDockerRefusesAForeignContainer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, f, opts := dockerPack(t)
	f.created = &fakeContainer{Image: "someone/else", Labels: map[string]string{}, HostPort: opts["port"]}
	s := fakeSession{kind: engine.SessionDocker}
	if err := p.Uninstall(ctx, s); err == nil || !strings.Contains(err.Error(), "did not make it") {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := p.Access(ctx, s); err == nil {
		t.Fatal("Access answered for a foreign container")
	}
	if f.created == nil {
		t.Fatal("the foreign container was removed")
	}
}

func TestNewDockerRefusesOtherHosts(t *testing.T) {
	t.Parallel()
	if _, err := newDocker(engine.DockerEndpoint{Host: "ssh://somewhere"}); err == nil {
		t.Fatal("an ssh host was accepted")
	}
	if _, err := newDocker(
		engine.DockerEndpoint{Host: "tcp://h:2376", TLS: &engine.DockerTLS{CA: []byte("not pem")}},
	); err == nil {
		t.Fatal("a CA that is not PEM was accepted")
	}
	if _, err := newDocker(engine.DockerEndpoint{Host: "unix:///var/run/docker.sock"}); err != nil {
		t.Fatal(err)
	}
}
