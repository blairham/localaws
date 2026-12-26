// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lambda

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blairham/localaws/internal/awsproto"
)

const (
	maxEnvironments = 10               // per function: concurrent invocations beyond this are throttled
	idleTTL         = 10 * time.Minute // a warm environment unused this long is stopped
	initTimeout     = 10 * time.Second // Lambda's limit on a runtime's initialization
	maxSyncPayload  = 6 << 20
	maxAsyncPayload = 256 << 10
	maxLogBuffer    = 1 << 20
	tailBytes       = 4096
	runtimePrefix   = "/2018-06-01/runtime"
	invokeEvent     = "Event"
)

// ---- invoke ----

func (s *Service) invoke(w http.ResponseWriter, r *http.Request, name string) {
	f, err := s.lookup(r, name)
	if err != nil {
		writeError(w, err)
		return
	}
	if err = runnable(f); err != nil {
		writeError(w, err)
		return
	}
	kind := r.Header.Get("X-Amz-Invocation-Type")
	if kind == "" {
		kind = "RequestResponse"
	}
	if kind != "RequestResponse" && kind != invokeEvent && kind != "DryRun" {
		writeError(w, invalid("InvocationType must be RequestResponse, Event or DryRun"))
		return
	}
	payload, err := readPayload(r, kind)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("X-Amzn-Requestid", awsproto.NewID())
	w.Header().Set("X-Amz-Executed-Version", latest)
	inv := &invocation{
		id: awsproto.NewID(), payload: payload, arn: f.arn(),
		clientContext: r.Header.Get("X-Amz-Client-Context"), done: make(chan result, 1),
	}
	// Function code reaches localaws where the caller did.
	endpoint := "http://" + r.Host
	switch kind {
	case "DryRun":
		w.WriteHeader(http.StatusNoContent)
	case invokeEvent:
		go func() {
			if _, err := s.run(f, endpoint, inv); err != nil {
				slog.Default().Warn("lambda: event invocation failed", "function", f.Name, "error", err)
			}
		}()
		w.WriteHeader(http.StatusAccepted)
	default:
		res, err := s.run(f, endpoint, inv)
		if err != nil {
			writeError(w, err)
			return
		}
		writeResult(w, res, r.Header.Get("X-Amz-Log-Type") == "Tail")
	}
}

// readPayload reads an invocation's event, which must be JSON within the
// invocation type's size limit.
func readPayload(r *http.Request, kind string) ([]byte, error) {
	limit := maxSyncPayload
	if kind == invokeEvent {
		limit = maxAsyncPayload
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err)
	}
	if len(payload) > limit {
		return nil, errorf(http.StatusRequestEntityTooLarge, "RequestTooLargeException",
			"Request must be smaller than %d bytes for the %s invocation type", limit, kind)
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return []byte("{}"), nil
	}
	if !json.Valid(payload) {
		return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException",
			"Could not parse request body into json: the payload must be JSON")
	}
	return payload, nil
}

// writeResult writes a synchronous invocation's result.
func writeResult(w http.ResponseWriter, res result, tail bool) {
	if res.unhandled {
		w.Header().Set("X-Amz-Function-Error", "Unhandled")
	}
	if tail {
		logs := res.logs
		if len(logs) > tailBytes {
			logs = logs[len(logs)-tailBytes:]
		}
		w.Header().Set("X-Amz-Log-Result", base64.StdEncoding.EncodeToString(logs))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(res.payload); err != nil {
		slog.Default().Debug("lambda: writing an invocation result", "error", err)
	}
}

// run invokes f once in a warm or new execution environment.
func (s *Service) run(f *function, endpoint string, inv *invocation) (result, error) {
	p := s.poolFor(f)
	e, err := p.get(endpoint)
	var bad *startError
	if errors.As(err, &bad) {
		// Lambda reports an unusable function as the invocation's error.
		msg := fmt.Sprintf("RequestId: %s Error: %v", inv.id, bad)
		return result{payload: errorPayload("Runtime.InvalidEntrypoint", msg), unhandled: true, logs: []byte(msg + "\n")}, nil
	}
	if err != nil {
		return result{}, err
	}
	res := e.run(inv, time.Duration(f.Timeout)*time.Second)
	p.put(e)
	return res, nil
}

func (s *Service) poolFor(f *function) *pool {
	key := f.Region + "|" + f.Name
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.funcs[key]; cur != nil {
		f = cur // an update since the lookup: run what is current
	}
	p := s.pools[key]
	if p == nil {
		p = &pool{exec: s.exec, fn: f, all: map[*env]bool{}}
		s.pools[key] = p
	}
	return p
}

// ---- pools of execution environments ----

// pool holds a function's execution environments. Updating or deleting
// the function replaces its pool, so every environment in one runs the
// same code and configuration.
type pool struct {
	exec   Executor
	fn     *function
	all    map[*env]bool
	idle   []*env
	mu     sync.Mutex
	closed bool
}

func (p *pool) get(endpoint string) (*env, error) {
	p.mu.Lock()
	for len(p.idle) > 0 {
		e := p.idle[len(p.idle)-1]
		p.idle = p.idle[:len(p.idle)-1]
		if !e.isDead() {
			p.mu.Unlock()
			return e, nil
		}
		delete(p.all, e)
	}
	if p.closed {
		p.mu.Unlock()
		return nil, errorf(http.StatusConflict, "ResourceConflictException", "The function is being updated; retry")
	}
	if len(p.all) >= maxEnvironments {
		p.mu.Unlock()
		return nil, errorf(
			http.StatusTooManyRequests,
			"TooManyRequestsException",
			"Rate Exceeded. localaws runs at most %d concurrent invocations of a function",
			maxEnvironments,
		)
	}
	e := &env{fn: p.fn, exited: make(chan struct{}), next: make(chan *invocation), cold: true}
	p.all[e] = true
	p.mu.Unlock()
	if err := e.start(p.exec, endpoint); err != nil {
		p.mu.Lock()
		delete(p.all, e)
		p.mu.Unlock()
		return nil, err
	}
	return e, nil
}

func (p *pool) put(e *env) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.isDead() || p.closed {
		delete(p.all, e)
		if !e.isDead() {
			e.kill()
		}
		return
	}
	e.cold = false
	e.lastUsed = time.Now()
	used := e.lastUsed
	p.idle = append(p.idle, e)
	time.AfterFunc(idleTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for i, x := range p.idle {
			if x == e && e.lastUsed.Equal(used) {
				p.idle = append(p.idle[:i], p.idle[i+1:]...)
				delete(p.all, e)
				e.kill()
				return
			}
		}
	})
}

func (p *pool) close() {
	p.mu.Lock()
	p.closed = true
	all := p.all
	p.all, p.idle = map[*env]bool{}, nil
	p.mu.Unlock()
	for e := range all {
		e.kill()
	}
}

// ---- execution environments ----

type invocation struct {
	deadline      time.Time
	done          chan result
	id            string
	arn           string
	clientContext string
	payload       []byte
}

type result struct {
	payload   []byte
	logs      []byte
	unhandled bool
}

// env is one execution environment: a running runtime and the Runtime
// API endpoint it polls for work.
type env struct {
	started  time.Time
	lastUsed time.Time
	exitErr  error
	proc     Process
	next     chan *invocation
	exited   chan struct{}
	srv      *http.Server
	fn       *function
	cur      *invocation
	initErr  []byte
	logs     bytes.Buffer
	initDur  time.Duration
	mu       sync.Mutex
	killed   bool
	dead     bool
	cold     bool
}

func (e *env) start(exec Executor, endpoint string) error {
	ln, err := exec.Listen()
	if err != nil {
		return err
	}
	e.started = time.Now()
	e.srv = &http.Server{Handler: http.HandlerFunc(e.serveRuntime), ReadHeaderTimeout: 10 * time.Second}
	// Serve at once: a pod's init container fetches the package from this
	// server while Start is still waiting for the pod.
	go func() { _ = e.srv.Serve(ln) }() //nolint:errcheck // Serve ends when the environment stops
	f := e.fn
	proc, err := exec.Start(Spec{
		Function: f.Name, Region: f.Region, Runtime: f.Runtime, Handler: f.Handler, Memory: f.Memory,
		Code: f.Code, Env: f.Env, API: ln.Addr().String(), Endpoint: endpoint,
		LogStream: time.Now().UTC().Format("2006/01/02") + "/[$LATEST]" + strings.ReplaceAll(awsproto.NewID(), "-", ""),
	}, e)
	if err != nil {
		_ = e.srv.Close() //nolint:errcheck // nothing to report
		return err
	}
	e.mu.Lock()
	e.proc = proc
	killed := e.killed
	e.mu.Unlock()
	if killed { // the runtime reported an init error before Start returned
		proc.Kill()
	}
	go func() { e.exit(proc.Wait()) }()
	return nil
}

// Write collects the runtime's output for the current invocation's logs.
func (e *env) Write(b []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.logs.Len()+len(b) <= maxLogBuffer {
		e.logs.Write(b)
	}
	return len(b), nil
}

func (e *env) isDead() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dead || e.killed
}

// kill stops the environment. It counts as dead at once, before its
// process has exited, so it is never handed another invocation.
func (e *env) kill() {
	e.mu.Lock()
	e.killed = true
	e.mu.Unlock()
	if proc := e.process(); proc != nil {
		proc.Kill()
	}
}

func (e *env) exit(err error) {
	e.mu.Lock()
	if e.dead {
		e.mu.Unlock()
		return
	}
	e.dead, e.exitErr = true, err
	e.mu.Unlock()
	close(e.exited)
	_ = e.srv.Close() //nolint:errcheck // nothing to report
}

// run hands inv to the runtime and waits for its result, its failure, or
// the function's timeout.
func (e *env) run(inv *invocation, timeout time.Duration) result {
	start := time.Now()
	pickup := time.NewTimer(initTimeout + timeout)
	defer pickup.Stop()
	inv.deadline = time.Now().Add(timeout)
	select {
	case e.next <- inv:
	case <-e.exited:
		return e.finish(inv, start, e.crashed(inv))
	case <-pickup.C:
		e.kill()
		return e.finish(inv, start, e.timedOut(inv, timeout))
	}
	// The clock starts when the runtime takes the event, as Lambda's does.
	limit := time.NewTimer(time.Until(inv.deadline))
	defer limit.Stop()
	select {
	case res := <-inv.done:
		return e.finish(inv, start, res)
	case <-e.exited:
		return e.finish(inv, start, e.crashed(inv))
	case <-limit.C:
		e.kill()
		return e.finish(inv, start, e.timedOut(inv, timeout))
	}
}

func (e *env) timedOut(inv *invocation, timeout time.Duration) result {
	msg := fmt.Sprintf("RequestId: %s Error: Task timed out after %.2f seconds", inv.id, timeout.Seconds())
	_, _ = fmt.Fprintf(e, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), msg) //nolint:errcheck // a buffer
	return result{payload: errorPayload("Sandbox.Timedout", msg), unhandled: true}
}

// crashed is the result of an invocation whose runtime stopped: its init
// error if it reported one, else its exit.
func (e *env) crashed(inv *invocation) result {
	e.mu.Lock()
	initErr, exitErr := e.initErr, e.exitErr
	e.mu.Unlock()
	if initErr != nil {
		return result{payload: initErr, unhandled: true}
	}
	why := "exit status 0"
	if exitErr != nil {
		why = exitErr.Error()
	}
	return result{
		payload: errorPayload(
			"Runtime.ExitError",
			fmt.Sprintf("RequestId: %s Error: Runtime exited with error: %s", inv.id, why),
		),
		unhandled: true,
	}
}

// finish adds the END and REPORT lines Lambda writes, and takes this
// invocation's logs.
func (e *env) finish(inv *invocation, start time.Time, res result) result {
	d := time.Since(start)
	// An executor whose logs lag the runtime (a pod's log stream) lets them
	// catch up, so this invocation's output is not taken by the next.
	if s, ok := e.process().(interface{ settleLogs() }); ok {
		s.settleLogs()
	}
	ms := float64(d.Microseconds()) / 1000
	e.mu.Lock()
	defer e.mu.Unlock()
	report := fmt.Sprintf(
		"REPORT RequestId: %s\tDuration: %.2f ms\tBilled Duration: %d ms\tMemory Size: %d MB\tMax Memory Used: %d MB",
		inv.id,
		ms,
		int(ms)+1,
		e.fn.Memory,
		e.fn.Memory,
	)
	if e.cold && e.initDur > 0 {
		report += fmt.Sprintf("\tInit Duration: %.2f ms", float64(e.initDur.Microseconds())/1000)
	}
	fmt.Fprintf(&e.logs, "END RequestId: %s\n%s\n", inv.id, report)
	res.logs = append([]byte(nil), e.logs.Bytes()...)
	e.logs.Reset()
	e.cur = nil
	return res
}

// serveRuntime is the Lambda Runtime API, as the runtime in this
// environment sees it.
func (e *env) serveRuntime(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, runtimePrefix)
	switch {
	case r.URL.Path == codePath && r.Method == http.MethodGet:
		// A function pod's init container fetches the package here.
		w.Header().Set("Content-Type", "application/zip")
		if _, err := w.Write(e.fn.Code); err != nil {
			slog.Default().Debug("lambda: serving a package", "error", err)
		}
	case path == "/invocation/next" && r.Method == http.MethodGet:
		e.serveNext(w, r)
	case path == "/init/error" && r.Method == http.MethodPost:
		body, _ := io.ReadAll(io.LimitReader(r.Body, maxSyncPayload)) //nolint:errcheck // a partial body still reports
		e.mu.Lock()
		e.initErr = errorBody(body, r.Header.Get("Lambda-Runtime-Function-Error-Type"), "Runtime.Unknown")
		e.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"OK"}`) //nolint:errcheck // best effort
		e.kill()
	case strings.HasPrefix(path, "/invocation/") && r.Method == http.MethodPost:
		id, what, _ := strings.Cut(strings.TrimPrefix(path, "/invocation/"), "/")
		e.serveResult(w, r, id, what)
	default:
		http.Error(w, `{"errorMessage":"unknown Runtime API path","errorType":"InvalidRequest"}`, http.StatusNotFound)
	}
}

func (e *env) serveNext(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	if e.initDur == 0 {
		e.initDur = time.Since(e.started)
	}
	e.mu.Unlock()
	select {
	case inv := <-e.next:
		e.mu.Lock()
		e.cur = inv
		fmt.Fprintf(&e.logs, "START RequestId: %s Version: %s\n", inv.id, latest)
		e.mu.Unlock()
		h := w.Header()
		h.Set("Lambda-Runtime-Aws-Request-Id", inv.id)
		h.Set("Lambda-Runtime-Deadline-Ms", strconv.FormatInt(inv.deadline.UnixMilli(), 10))
		h.Set("Lambda-Runtime-Invoked-Function-Arn", inv.arn)
		h.Set(
			"Lambda-Runtime-Trace-Id",
			"Root=1-"+strconv.FormatInt(
				time.Now().Unix(),
				16,
			)+"-"+strings.ReplaceAll(awsproto.NewID(), "-", "")[:24]+";Sampled=0",
		)
		if inv.clientContext != "" {
			if cc, err := base64.StdEncoding.DecodeString(inv.clientContext); err == nil {
				h.Set("Lambda-Runtime-Client-Context", string(cc))
			}
		}
		h.Set("Content-Type", "application/json")
		_, _ = w.Write(inv.payload) //nolint:errcheck // a lost event times out
	case <-e.exited:
		w.WriteHeader(http.StatusGone)
	case <-r.Context().Done():
	}
}

func (e *env) serveResult(w http.ResponseWriter, r *http.Request, id, what string) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSyncPayload+1))
	e.mu.Lock()
	inv := e.cur
	e.mu.Unlock()
	if inv == nil || inv.id != id {
		http.Error(
			w,
			`{"errorMessage":"no invocation with that request ID is in progress","errorType":"InvalidRequestID"}`,
			http.StatusBadRequest,
		)
		return
	}
	var res result
	switch {
	case what == "response" && err == nil && len(body) <= maxSyncPayload:
		res = result{payload: body}
	case what == "response":
		res = result{
			payload: errorPayload(
				"Function.ResponseSizeTooLarge",
				"Response payload size exceeded maximum allowed payload size (6291556 bytes).",
			),
			unhandled: true,
		}
	case what == "error":
		res = result{
			payload:   errorBody(body, r.Header.Get("Lambda-Runtime-Function-Error-Type"), "Unhandled"),
			unhandled: true,
		}
	default:
		http.Error(w, `{"errorMessage":"unknown Runtime API path","errorType":"InvalidRequest"}`, http.StatusNotFound)
		return
	}
	select {
	case inv.done <- res:
	default: // already answered
	}
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, `{"status":"OK"}`) //nolint:errcheck // best effort
}

// errorBody is the error a runtime reported, as the invoker sees it: its
// body when it is a JSON error, else one made from the error type header.
func errorBody(body []byte, header, fallback string) []byte {
	var v map[string]any
	if json.Unmarshal(body, &v) == nil && v["errorMessage"] != nil {
		if v["errorType"] == nil || v["errorType"] == "" {
			v["errorType"] = header
		}
		b, err := json.Marshal(v)
		if err == nil {
			return b
		}
	}
	if header == "" {
		header = fallback
	}
	return errorPayload(header, strings.TrimSpace(string(body)))
}

// ensure env satisfies io.Writer for an Executor's output.
var _ io.Writer = (*env)(nil)

// listenLoopback is the Runtime API listener for environments on this machine.
func listenLoopback() (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(context0(), "tcp", "127.0.0.1:0")
}

// process is the environment's runtime, once Start has returned it.
func (e *env) process() Process {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.proc
}
