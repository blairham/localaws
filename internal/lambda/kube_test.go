// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lambda

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeKube is the part of the Kubernetes API the KubeExecutor uses, with
// a fake kubelet that runs each pod as a real pod would: the init
// container's FetchCode, then a minimal runtime polling the Runtime API.
type fakeKube struct {
	t          *testing.T
	pods       map[string]*fakePod
	pullGate   chan struct{} // when set, pulls finish once it is closed
	collection string        // the labelSelector of a delete-collection
	created    []pod         // function pods, in order
	pulls      []string      // the images pull pods ran
	mu         sync.Mutex
	failInit   bool
}

type fakePod struct {
	gone    chan struct{}
	logs    chan string
	initErr string
	spec    pod
	pull    bool
	running bool
}

func newFakeKube(t *testing.T) *fakeKube {
	t.Helper()
	return &fakeKube{t: t, pods: map[string]*fakePod{}}
}

func (k *fakeKube) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer secret-token" {
		http.Error(w, `{"message":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/localaws/pods")
	name, sub, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	k.mu.Lock()
	p := k.pods[name]
	k.mu.Unlock()
	switch {
	case name == "" && r.Method == http.MethodPost:
		k.create(w, r)
	case name == "" && r.Method == http.MethodDelete:
		k.mu.Lock()
		k.collection = r.URL.Query().Get("labelSelector")
		for n, fp := range k.pods {
			close(fp.gone)
			delete(k.pods, n)
		}
		k.mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	case p == nil:
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
	case sub == "" && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(k.status(p))
	case sub == "log":
		k.serveLog(w, r, p)
	case sub == "" && r.Method == http.MethodDelete:
		k.mu.Lock()
		delete(k.pods, name)
		k.mu.Unlock()
		close(p.gone)
		_, _ = w.Write([]byte("{}"))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)
	}
}

func (k *fakeKube) create(w http.ResponseWriter, r *http.Request) {
	var spec pod
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p := &fakePod{spec: spec, gone: make(chan struct{}), logs: make(chan string, 16)}
	function := len(spec.Spec.InitContainers) > 0
	k.mu.Lock()
	k.pods[spec.Metadata.Name] = p
	if function {
		k.created = append(k.created, spec)
	} else {
		p.pull = true
		k.pulls = append(k.pulls, spec.Spec.Containers[0].Image)
	}
	fail := k.failInit
	k.mu.Unlock()
	if function {
		go k.kubelet(r.Context(), p, fail)
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte("{}"))
}

func terminated(name string, code int) map[string]any {
	return map[string]any{"name": name, "state": map[string]any{"terminated": map[string]any{"exitCode": code}}}
}

func (k *fakeKube) status(p *fakePod) map[string]any {
	k.mu.Lock()
	defer k.mu.Unlock()
	pending := map[string]any{"status": map[string]any{"phase": "Pending"}}
	switch {
	case p.pull:
		if k.pullGate != nil {
			select {
			case <-k.pullGate:
			default:
				return pending
			}
		}
		return map[string]any{
			"status": map[string]any{"phase": "Succeeded", "containerStatuses": []any{terminated("pull", 0)}},
		}
	case p.initErr != "":
		return map[string]any{
			"status": map[string]any{"phase": "Pending", "initContainerStatuses": []any{terminated(codeContainer, 1)}},
		}
	case p.running:
		return map[string]any{"status": map[string]any{
			"phase": "Running",
			"containerStatuses": []any{
				map[string]any{"name": runtimeContainer, "state": map[string]any{"running": map[string]any{}}},
			},
		}}
	}
	return pending
}

func (k *fakeKube) serveLog(w http.ResponseWriter, r *http.Request, p *fakePod) {
	if r.URL.Query().Get("follow") != "true" {
		k.mu.Lock()
		msg := p.initErr
		k.mu.Unlock()
		_, _ = io.WriteString(w, msg)
		return
	}
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flusher", http.StatusInternalServerError)
		return
	}
	f.Flush()
	for {
		select {
		case line := <-p.logs:
			_, _ = io.WriteString(w, line)
			f.Flush()
		case <-p.gone:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// kubelet runs a function pod: the init container, then the runtime.
func (k *fakeKube) kubelet(ctx context.Context, p *fakePod, failInit bool) {
	ctx = context.WithoutCancel(ctx) // the pod outlives the request that created it
	task := k.t.TempDir()
	setInitErr := func(msg string) {
		k.mu.Lock()
		p.initErr = msg
		k.mu.Unlock()
	}
	if failInit {
		setInitErr("fetching http://x: connection refused")
		return
	}
	if err := FetchCode(ctx, p.spec.Spec.InitContainers[0].Args[1], task); err != nil {
		setInitErr(err.Error())
		return
	}
	env := map[string]string{}
	for _, e := range p.spec.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	k.mu.Lock()
	p.running = true
	k.mu.Unlock()
	api := "http://" + env["AWS_LAMBDA_RUNTIME_API"] + runtimePrefix
	for k.invokeOnce(ctx, p, api, task, env) {
	}
}

// invokeOnce is one turn of the fake runtime; false when it should stop.
func (k *fakeKube) invokeOnce(ctx context.Context, p *fakePod, api, task string, env map[string]string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/invocation/next", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	event, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	id := resp.Header.Get("Lambda-Runtime-Aws-Request-Id")
	p.logs <- "hello from the pod\n"
	files, _ := os.ReadDir(task)
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, f.Name())
	}
	sort.Strings(names)
	out, _ := json.Marshal(map[string]any{
		"event": json.RawMessage(event), "files": names, "endpoint": env["AWS_ENDPOINT_URL"], "root": env["LAMBDA_TASK_ROOT"],
	})
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/invocation/"+id+"/response", bytes.NewReader(out))
	if err != nil {
		return false
	}
	r, err := http.DefaultClient.Do(post)
	if err != nil {
		return false
	}
	_ = r.Body.Close()
	return true
}

func testZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func kubeService(t *testing.T, k *fakeKube) (*Service, *KubeExecutor) {
	t.Helper()
	api := httptest.NewServer(k)
	t.Cleanup(api.Close)
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := NewKubeExecutor(KubeConfig{
		Image: "localaws:dev", Endpoint: "http://localaws.localaws.svc.cluster.local:4566",
		PodIP: "127.0.0.1", PodName: "localaws-abc", PodUID: "uid-1", Namespace: "localaws",
		API: api.URL, TokenFile: tok,
	})
	s := New(x)
	t.Cleanup(func() { _ = s.Close() })
	return s, x
}

func call(t *testing.T, s *Service, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func createBody(t *testing.T, name, runtime, handler string, code []byte) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"FunctionName": name, "Runtime": runtime, "Handler": handler, "MemorySize": 256,
		"Role": "arn:aws:iam::000000000000:role/r", "Code": map[string]any{"ZipFile": code},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func createFn(t *testing.T, s *Service, name, runtime, handler string, code []byte) {
	t.Helper()
	if rec := call(
		t,
		s,
		http.MethodPost,
		"/2015-03-31/functions",
		createBody(t, name, runtime, handler, code),
		nil,
	); rec.Code != http.StatusCreated {
		t.Fatalf("CreateFunction: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, name+" is Active", func() bool { return state(t, s, name) == stateActive })
}

// state is a function's State as GetFunctionConfiguration reports it.
func state(t *testing.T, s *Service, name string) string {
	t.Helper()
	rec := call(t, s, http.MethodGet, "/2015-03-31/functions/"+name+"/configuration", "", nil)
	var c struct{ State string }
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil {
		t.Fatalf("configuration %s: %v", rec.Body, err)
	}
	return c.State
}

func (k *fakeKube) createdPods() []pod {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]pod(nil), k.created...)
}

func (k *fakeKube) podCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.pods)
}

func TestKubeExecutorRunsPods(t *testing.T) {
	k := newFakeKube(t)
	s, x := kubeService(t, k)
	createFn(
		t,
		s,
		"My_Func",
		"python3.13",
		"app.handler",
		testZip(t, map[string]string{"app.py": "x", "lib/util.py": "y"}),
	)

	for i := range 2 {
		rec := call(t, s, http.MethodPost, "/2015-03-31/functions/My_Func/invocations", fmt.Sprintf(`{"n":%d}`, i),
			map[string]string{"X-Amz-Log-Type": "Tail"})
		if rec.Code != http.StatusOK || rec.Header().Get("X-Amz-Function-Error") != "" {
			t.Fatalf("invoke %d: %d %s", i, rec.Code, rec.Body)
		}
		var got struct {
			Event    map[string]int
			Endpoint string
			Root     string
			Files    []string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("payload %s: %v", rec.Body, err)
		}
		if got.Event["n"] != i || strings.Join(got.Files, ",") != "app.py,lib" ||
			got.Endpoint != "http://localaws.localaws.svc.cluster.local:4566" || got.Root != podTaskRoot {
			t.Errorf("invoke %d payload = %s", i, rec.Body)
		}
		logs, _ := base64.StdEncoding.DecodeString(rec.Header().Get("X-Amz-Log-Result"))
		if strings.Count(string(logs), "hello from the pod") != 1 {
			t.Errorf("invoke %d log tail, want the pod's line once:\n%s", i, logs)
		}
	}
	created := k.createdPods()
	if len(created) != 1 {
		t.Fatalf("two invokes created %d pods, want 1 warm one", len(created))
	}

	p := created[0]
	if !strings.HasPrefix(p.Metadata.Name, "lambda-my-func-") {
		t.Errorf("pod name = %s", p.Metadata.Name)
	}
	if l := p.Metadata.Labels; l[labelOwner] != x.id || l["localaws/function"] != "my-func" {
		t.Errorf("labels = %v", l)
	}
	if o := p.Metadata.OwnerReferences; len(o) != 1 || o[0].UID != "uid-1" || o[0].Name != "localaws-abc" {
		t.Errorf("ownerReferences = %v", o)
	}
	rt := p.Spec.Containers[0]
	if rt.Image != "public.ecr.aws/lambda/python:3.13" || fmt.Sprint(rt.Args) != "[app.handler]" || len(rt.Command) != 0 {
		t.Errorf("runtime container = %+v", rt)
	}
	if rt.Resources == nil || rt.Resources.Limits["memory"] != "256Mi" {
		t.Errorf("resources = %+v", rt.Resources)
	}
	if sc := rt.SecurityContext; sc == nil || sc.AllowPrivilegeEscalation || !sc.ReadOnlyRootFilesystem {
		t.Errorf("runtime securityContext = %+v", sc)
	}
	if p.Spec.AutomountServiceAccountToken {
		t.Error("function pods must not mount the gateway's service account token")
	}
	if init := p.Spec.InitContainers[0]; init.Image != "localaws:dev" || init.Args[0] != "lambda-fetch-code" {
		t.Errorf("init container = %+v", init)
	}

	// Deleting the function removes its pod.
	if rec := call(t, s, http.MethodDelete, "/2015-03-31/functions/My_Func", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DeleteFunction: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "the pod is deleted", func() bool { return k.podCount() == 0 })
}

func TestKubeExecutorProvided(t *testing.T) {
	k := newFakeKube(t)
	s, _ := kubeService(t, k)
	createFn(t, s, "custom", "provided.al2023", "", testZip(t, map[string]string{"bootstrap": "#!/bin/sh"}))
	if rec := call(
		t,
		s,
		http.MethodPost,
		"/2015-03-31/functions/custom/invocations",
		`{}`,
		nil,
	); rec.Code != http.StatusOK {
		t.Fatalf("invoke: %d %s", rec.Code, rec.Body)
	}
	rt := k.createdPods()[0].Spec.Containers[0]
	if rt.Image != "public.ecr.aws/lambda/provided:al2023" || fmt.Sprint(rt.Command) != "[/var/task/bootstrap]" {
		t.Errorf("provided runtime container = %+v", rt)
	}
}

func TestKubeExecutorInitFailure(t *testing.T) {
	k := newFakeKube(t)
	k.failInit = true
	s, _ := kubeService(t, k)
	createFn(t, s, "f", "nodejs22.x", "index.handler", testZip(t, map[string]string{"index.mjs": "x"}))
	rec := call(t, s, http.MethodPost, "/2015-03-31/functions/f/invocations", `{}`, nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "connection refused") {
		t.Errorf("invoke with a failing init container: %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "the failed pod is deleted", func() bool { return k.podCount() == 0 })
}

func TestKubeExecutorCloseRemovesItsPods(t *testing.T) {
	k := newFakeKube(t)
	s, x := kubeService(t, k)
	createFn(t, s, "f", "python3.12", "app.handler", testZip(t, map[string]string{"app.py": "x"}))
	if rec := call(t, s, http.MethodPost, "/2015-03-31/functions/f/invocations", `{}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("invoke: %d %s", rec.Code, rec.Body)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.collection != labelOwner+"="+x.id {
		t.Errorf("Close deleted pods by %q, want this executor's label", k.collection)
	}
	if len(k.pods) != 0 {
		t.Errorf("%d pods left after Close", len(k.pods))
	}
}

func TestKubeExecutorPendingUntilPulled(t *testing.T) {
	k := newFakeKube(t)
	k.pullGate = make(chan struct{})
	s, _ := kubeService(t, k)
	code := testZip(t, map[string]string{"app.py": "x"})
	for _, name := range []string{"a", "b"} {
		rec := call(
			t,
			s,
			http.MethodPost,
			"/2015-03-31/functions",
			createBody(t, name, "python3.12", "app.handler", code),
			nil,
		)
		if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"State":"Pending"`) {
			t.Fatalf("CreateFunction %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	rec := call(t, s, http.MethodPost, "/2015-03-31/functions/a/invocations", `{}`, nil)
	if rec.Code != http.StatusConflict || rec.Header().Get("X-Amzn-Errortype") != "ResourceConflictException" ||
		!strings.Contains(rec.Body.String(), "state: Pending") {
		t.Errorf("invoke while Pending: %d %s", rec.Code, rec.Body)
	}
	close(k.pullGate)
	for _, name := range []string{"a", "b"} {
		waitFor(t, name+" is Active", func() bool { return state(t, s, name) == stateActive })
	}
	k.mu.Lock()
	pulls := k.pulls
	k.mu.Unlock()
	if len(pulls) != 1 || pulls[0] != "public.ecr.aws/lambda/python:3.12" {
		t.Errorf("two functions on one runtime pulled %v, want the image once", pulls)
	}
	if rec := call(t, s, http.MethodPost, "/2015-03-31/functions/a/invocations", `{}`, nil); rec.Code != http.StatusOK {
		t.Errorf("invoke once Active: %d %s", rec.Code, rec.Body)
	}
}

func TestPodName(t *testing.T) {
	for in, prefix := range map[string]string{
		"My_Func":               "lambda-my-func-",
		"__":                    "lambda-fn-",
		strings.Repeat("a", 64): "lambda-" + strings.Repeat("a", 40) + "-",
	} {
		got := podName(in)
		if !strings.HasPrefix(got, prefix) || len(got) != len(prefix)+6 || len(got) > 63 {
			t.Errorf("podName(%q) = %q, want %s + 6 characters", in, got, prefix)
		}
	}
}

func TestFetchCodeMakesBootstrapExecutable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(testZip(t, map[string]string{"bootstrap": "#!/bin/sh"}))
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	if err := FetchCode(context.Background(), srv.URL, dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, "bootstrap"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 && os.PathSeparator == '/' {
		t.Errorf("bootstrap mode = %v, want executable", fi.Mode())
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
