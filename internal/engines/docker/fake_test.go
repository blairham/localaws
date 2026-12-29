// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeDaemon is the slice of the Docker Engine API the driver uses, served
// on a unix socket. Starting a container starts a fake engine of its kind
// on 127.0.0.1 at the host port it publishes: enough of each protocol for
// the driver's readiness probes.
type fakeDaemon struct {
	containers map[string]*fakeContainer
	volumes    map[string]map[string]string
	networks   map[string]map[string]string
	images     map[string]bool
	connected  map[string][]string
	t          *testing.T
	socket     string
	pulls      []string
	execs      [][]string
	next       int
	creates    int
	mu         sync.Mutex
	answering  bool
}

type fakeContainer struct {
	ln       net.Listener
	labels   map[string]string
	files    map[string]string
	id       string
	name     string
	image    string
	hostPort string
	network  string
	env      []string
	cmd      []string
	port     int
	exitCode int
	running  bool
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "d.sock")
	if len(sock) > 100 {
		// macOS caps a socket's path at 104 bytes.
		t.Chdir(dir)
		sock = "d.sock"
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDaemon{
		t: t, socket: sock, answering: true,
		containers: map[string]*fakeContainer{}, volumes: map[string]map[string]string{},
		networks: map[string]map[string]string{}, images: map[string]bool{}, connected: map[string][]string{},
	}
	srv := &http.Server{Handler: http.HandlerFunc(f.serve)} //nolint:gosec // a test server
	go func() { _ = srv.Serve(ln) }()                       //nolint:errcheck // closed below
	t.Cleanup(func() {
		_ = srv.Close() //nolint:errcheck // a test server
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.containers {
			c.stop()
		}
	})
	return f
}

func (c *fakeContainer) stop() {
	if c.ln != nil {
		_ = c.ln.Close() //nolint:errcheck // a test listener
		c.ln = nil
	}
	c.running = false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // a test server
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"message": msg})
}

func (f *fakeDaemon) find(idOrName string) *fakeContainer {
	for _, c := range f.containers {
		if c.id == idOrName || c.name == idOrName {
			return c
		}
	}
	return nil
}

func labelsMatch(have map[string]string, q url.Values) bool {
	var fl struct {
		Label []string `json:"label"`
	}
	if s := q.Get("filters"); s != "" {
		_ = json.Unmarshal([]byte(s), &fl) //nolint:errcheck // a test server
	}
	for _, l := range fl.Label {
		k, v, _ := strings.Cut(l, "=")
		if have[k] != v {
			return false
		}
	}
	return true
}

func (f *fakeDaemon) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, apiVersion)
	parts := strings.Split(strings.Trim(path, "/"), "/")
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && path == "/version":
		writeJSON(w, 200, map[string]string{"ApiVersion": "1.41"})

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		if !f.images[strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")] {
			fail(w, 404, "no such image")
			return
		}
		writeJSON(w, 200, map[string]string{})
	case r.Method == http.MethodPost && path == "/images/create":
		image := q.Get("fromImage") + ":" + q.Get("tag")
		f.pulls = append(f.pulls, image)
		f.images[image] = true
		_, _ = io.WriteString(w, `{"status":"Pulling"}`+"\n") //nolint:errcheck // a test server

	case r.Method == http.MethodGet && path == "/containers/json":
		var out []map[string]string
		for _, c := range f.containers {
			if labelsMatch(c.labels, q) {
				out = append(out, map[string]string{"Id": c.id})
			}
		}
		writeJSON(w, 200, out)
	case r.Method == http.MethodPost && path == "/containers/create":
		f.create(w, r)
	case len(parts) >= 2 && parts[0] == "containers":
		f.containerOp(w, r, parts)
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "exec" && parts[2] == "start":
		w.WriteHeader(200)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "exec":
		writeJSON(w, 200, map[string]any{"Running": false, "ExitCode": 0})

	case r.Method == http.MethodPost && path == "/volumes/create":
		var body struct {
			Labels map[string]string
			Name   string
		}
		_ = json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck // a test server
		if _, ok := f.volumes[body.Name]; !ok {
			f.volumes[body.Name] = body.Labels
		}
		writeJSON(w, 201, map[string]string{"Name": body.Name})
	case r.Method == http.MethodGet && path == "/volumes":
		var out []map[string]string
		for name, l := range f.volumes {
			if labelsMatch(l, q) {
				out = append(out, map[string]string{"Name": name})
			}
		}
		writeJSON(w, 200, map[string]any{"Volumes": out})
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "volumes":
		if _, ok := f.volumes[parts[1]]; !ok {
			fail(w, 404, "no such volume")
			return
		}
		delete(f.volumes, parts[1])
		w.WriteHeader(204)

	case r.Method == http.MethodPost && path == "/networks/create":
		var body struct {
			Labels map[string]string
			Name   string
		}
		_ = json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck // a test server
		if _, ok := f.networks[body.Name]; ok {
			fail(w, 409, "network exists")
			return
		}
		f.networks[body.Name] = body.Labels
		writeJSON(w, 201, map[string]string{"Id": body.Name})
	case len(parts) == 2 && parts[0] == "networks":
		l, ok := f.networks[parts[1]]
		if !ok {
			fail(w, 404, "no such network")
			return
		}
		if r.Method == http.MethodDelete {
			if len(f.connected[parts[1]]) > 0 {
				fail(w, 403, "network has active endpoints")
				return
			}
			delete(f.networks, parts[1])
			w.WriteHeader(204)
			return
		}
		writeJSON(w, 200, map[string]any{"Id": parts[1], "Name": parts[1], "Labels": l})
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "networks":
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck // a test server
		if parts[2] == "connect" {
			f.connected[parts[1]] = append(f.connected[parts[1]], body.Container)
		} else {
			f.connected[parts[1]] = nil
		}
		w.WriteHeader(200)
	default:
		f.t.Errorf("fake docker: unexpected %s %s", r.Method, r.URL)
		fail(w, 500, "not in the fake")
	}
}

func (f *fakeDaemon) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		HostConfig struct {
			PortBindings map[string][]struct{ HostIP, HostPort string }
			NetworkMode  string
		}
		Labels map[string]string
		Image  string
		Env    []string
		Cmd    []string
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		fail(w, 400, err.Error())
		return
	}
	name := r.URL.Query().Get("name")
	if f.find(name) != nil {
		fail(w, 409, "name in use")
		return
	}
	if !f.images[body.Image] {
		fail(w, 404, "no such image "+body.Image)
		return
	}
	if _, ok := f.networks[body.HostConfig.NetworkMode]; !ok {
		fail(w, 404, "no such network "+body.HostConfig.NetworkMode)
		return
	}
	if _, ok := f.volumes[name]; !ok {
		fail(w, 404, "no volume "+name)
		return
	}
	f.next++
	f.creates++
	c := &fakeContainer{
		id: fmt.Sprintf("c%04d", f.next), name: name, labels: body.Labels, image: body.Image,
		env: body.Env, cmd: body.Cmd, network: body.HostConfig.NetworkMode, files: map[string]string{},
	}
	for port, b := range body.HostConfig.PortBindings {
		if len(b) != 1 || b[0].HostIP != "127.0.0.1" {
			f.t.Errorf("port bindings %+v: want one, on 127.0.0.1", body.HostConfig.PortBindings)
		}
		c.port, _ = strconv.Atoi(strings.TrimSuffix(port, "/tcp"))
		c.hostPort = b[0].HostPort
	}
	f.containers[c.id] = c
	writeJSON(w, 201, map[string]string{"Id": c.id})
}

func (f *fakeDaemon) containerOp(w http.ResponseWriter, r *http.Request, parts []string) {
	c := f.find(parts[1])
	if c == nil {
		fail(w, 404, "no such container")
		return
	}
	op := ""
	if len(parts) > 2 {
		op = parts[2]
	}
	switch {
	case r.Method == http.MethodGet && op == "json":
		var out container
		out.ID, out.Name = c.id, "/"+c.name
		out.Config.Labels, out.Config.Image = c.labels, c.image
		out.State.Running, out.State.ExitCode = c.running, c.exitCode
		out.State.Status = "exited"
		if c.running {
			out.State.Status = "running"
		}
		out.NetworkSettings.Ports = map[string][]struct{ HostIP, HostPort string }{}
		if c.running {
			out.NetworkSettings.Ports[strconv.Itoa(c.port)+"/tcp"] = []struct{ HostIP, HostPort string }{
				{"127.0.0.1", c.hostPort},
			}
		}
		writeJSON(w, 200, out)
	case r.Method == http.MethodPost && op == "start":
		if err := f.start(r.Context(), c); err != nil {
			fail(w, 500, err.Error())
			return
		}
		w.WriteHeader(204)
	case r.Method == http.MethodPost && op == "restart":
		c.stop()
		if err := f.start(r.Context(), c); err != nil {
			fail(w, 500, err.Error())
			return
		}
		w.WriteHeader(204)
	case r.Method == http.MethodPut && op == "archive":
		tr := tar.NewReader(r.Body)
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			b, _ := io.ReadAll(tr) //nolint:errcheck // a test server
			c.files[r.URL.Query().Get("path")+"/"+h.Name] = string(b)
		}
		w.WriteHeader(200)
	case r.Method == http.MethodPost && op == "exec":
		var body struct{ Cmd []string }
		_ = json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck // a test server
		f.execs = append(f.execs, body.Cmd)
		writeJSON(w, 201, map[string]string{"Id": "e1"})
	case r.Method == http.MethodDelete && op == "":
		c.stop()
		delete(f.containers, c.id)
		w.WriteHeader(204)
	default:
		f.t.Errorf("fake docker: unexpected %s %s", r.Method, r.URL)
		fail(w, 500, "not in the fake")
	}
}

// start runs the container's fake engine on its host port.
func (f *fakeDaemon) start(ctx context.Context, c *fakeContainer) error {
	if c.running {
		return nil
	}
	addr := "127.0.0.1:" + c.hostPort
	if c.hostPort == "" {
		addr = "127.0.0.1:0"
	}
	var lc net.ListenConfig
	// The engine outlives the request that started it.
	ln, err := lc.Listen(context.WithoutCancel(ctx), "tcp", addr)
	if err != nil {
		return errors.New(
			"driver failed programming external connectivity: Bind for " + addr + " failed: port is already allocated",
		)
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close() //nolint:errcheck // a test listener
		return errors.New("not a TCP listener")
	}
	c.ln, c.running = ln, true
	c.hostPort = strconv.Itoa(tcp.Port)
	brokers := 1
	for _, e := range c.env {
		if v, ok := strings.CutPrefix(e, "KAFKA_CONTROLLER_QUORUM_VOTERS="); ok {
			brokers = strings.Count(v, ",") + 1
		}
	}
	kind := c.labels[labelKind]
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			answering := f.answering
			f.mu.Unlock()
			go fakeEngine(conn, kind, brokers, answering)
		}
	}()
	return nil
}

// fakeEngine answers one probe as the engine would.
func fakeEngine(conn net.Conn, kind string, brokers int, answering bool) {
	defer conn.Close() //nolint:errcheck // a test server
	if !answering {
		return
	}
	r := bufio.NewReader(conn)
	switch kind {
	case "postgres":
		var n int32
		if binary.Read(r, binary.BigEndian, &n) != nil {
			return
		}
		_, _ = io.CopyN(io.Discard, r, int64(n-4))             //nolint:errcheck // a test server
		_, _ = conn.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0}) //nolint:errcheck // AuthenticationOk
	case "mysql":
		payload := append([]byte{10}, "8.4.5\x00"...)
		_, _ = conn.Write(append([]byte{byte(len(payload)), 0, 0, 0}, payload...)) //nolint:errcheck // a test server
	case "valkey", "redis":
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.EqualFold(strings.TrimSpace(line), "PING"):
				_, _ = io.WriteString(conn, "+PONG\r\n") //nolint:errcheck // a test server
			case strings.EqualFold(strings.TrimSpace(line), "AUTH"):
				_, _ = io.WriteString(conn, "+OK\r\n") //nolint:errcheck // a test server
			}
		}
	case "kafka":
		var n int32
		if binary.Read(r, binary.BigEndian, &n) != nil {
			return
		}
		req := make([]byte, n)
		if _, err := io.ReadFull(r, req); err != nil {
			return
		}
		resp := binary.BigEndian.AppendUint32(nil, binary.BigEndian.Uint32(req[4:])) // correlation
		resp = binary.BigEndian.AppendUint32(resp, 0)                                // throttle
		resp = binary.BigEndian.AppendUint32(resp, uint32(brokers))                  //nolint:gosec // a few
		_, _ = conn.Write(
			append(binary.BigEndian.AppendUint32(nil, uint32(len(resp))), resp...),
		) //nolint:errcheck,gosec // a test server
	}
}

func (f *fakeDaemon) byRef(ref string) []*fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakeContainer
	for _, c := range f.containers {
		if c.labels[labelRef] == ref {
			out = append(out, c)
		}
	}
	return out
}
