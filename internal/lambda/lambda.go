// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package lambda emulates AWS Lambda: functions from zip packages, run
// for real through the Lambda Runtime API (runtime.go) by an Executor
// (executor.go). The API is REST-JSON under /2015-03-31/.
package lambda

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blairham/localaws/internal/awsproto"
)

const (
	apiPrefix     = "/2015-03-31/functions"
	latest        = "$LATEST"
	maxZipSize    = 50 << 20 // the direct-upload limit
	timeFormat    = "2006-01-02T15:04:05.000-0700"
	defaultTO     = 3
	defaultMemory = 128
)

// Runtimes are the runtimes localaws runs. Others are refused at
// CreateFunction rather than failing at the first invoke.
var Runtimes = []string{
	"nodejs18.x", "nodejs20.x", "nodejs22.x",
	"python3.9", "python3.10", "python3.11", "python3.12", "python3.13",
	"provided", "provided.al2", "provided.al2023",
}

// Service is the Lambda emulator.
type Service struct {
	exec  Executor
	funcs map[string]*function
	pools map[string]*pool
	mu    sync.Mutex
}

// New returns a Lambda emulator that runs functions with exec. It starts
// nothing: execution environments start on a function's first invoke.
func New(exec Executor) *Service {
	return &Service{exec: exec, funcs: map[string]*function{}, pools: map[string]*pool{}}
}

// Close stops every execution environment, as disabling Lambda requires.
func (s *Service) Close() error {
	s.mu.Lock()
	pools := s.pools
	s.pools = map[string]*pool{}
	s.mu.Unlock()
	for _, p := range pools {
		p.close()
	}
	return s.exec.Close()
}

type function struct {
	// State and UpdateStatus are Lambda's State and LastUpdateStatus: empty
	// means Active and Successful. They change only by replacing the
	// function (see prepared), never in place.
	State, StateReason, StateCode string
	UpdateStatus, UpdateReason    string
	Modified                      time.Time
	Tags                          map[string]string
	Env                           map[string]string
	Revision                      string
	Region                        string
	Runtime                       string
	Handler                       string
	Role                          string
	Description                   string
	Name                          string
	CodeSha                       string
	Code                          []byte
	Memory                        int
	Timeout                       int
}

func (f *function) arn() string {
	return awsproto.ARN("lambda", f.Region, "function:"+f.Name)
}

// config is the FunctionConfiguration every operation returns.
func (f *function) config() map[string]any {
	c := map[string]any{
		"FunctionName":     f.Name,
		"FunctionArn":      f.arn(),
		"Runtime":          f.Runtime,
		"Role":             f.Role,
		"Handler":          f.Handler,
		"CodeSize":         len(f.Code),
		"Description":      f.Description,
		"Timeout":          f.Timeout,
		"MemorySize":       f.Memory,
		"LastModified":     f.Modified.Format(timeFormat),
		"CodeSha256":       f.CodeSha,
		"Version":          latest,
		"RevisionId":       f.Revision,
		"State":            or(f.State, stateActive),
		"LastUpdateStatus": or(f.UpdateStatus, "Successful"),
		"PackageType":      "Zip",
		"Architectures":    []string{"x86_64"},
		"EphemeralStorage": map[string]any{"Size": 512},
		"TracingConfig":    map[string]any{"Mode": "PassThrough"},
		"SnapStart":        map[string]any{"ApplyOn": "None", "OptimizationStatus": "Off"},
		"LoggingConfig":    map[string]any{"LogFormat": "Text", "LogGroup": "/aws/lambda/" + f.Name},
		"RuntimeVersionConfig": map[string]any{
			"RuntimeVersionArn": "arn:aws:lambda:" + f.Region + "::runtime:localaws",
		},
	}
	if f.StateReason != "" {
		c["StateReason"], c["StateReasonCode"] = f.StateReason, f.StateCode
	}
	if f.UpdateReason != "" {
		c["LastUpdateStatusReason"] = f.UpdateReason
	}
	if len(f.Env) > 0 {
		c["Environment"] = map[string]any{"Variables": f.Env}
	}
	return c
}

// ---- routing ----

// route is one operation of the API: the path segment after the function
// name ("" for the function itself, "-" for the collection), the method,
// and the handler for a named function.
type route struct {
	h      func(s *Service, name string) op
	sub    string
	method string
	op     string
	status int
}

// at makes a route; a constructor rather than a literal, because the
// formatter reorders route's fields.
func at(sub, method, opName string, status int, h func(s *Service, name string) op) route {
	return route{sub: sub, method: method, op: opName, status: status, h: h}
}

var routes = []route{
	at("-", http.MethodPost, "CreateFunction", http.StatusCreated,
		func(s *Service, _ string) op { return s.createFunction }),
	at("-", http.MethodGet, "ListFunctions", http.StatusOK,
		func(s *Service, _ string) op { return s.listFunctions }),
	at("", http.MethodGet, "GetFunction", http.StatusOK,
		func(s *Service, n string) op { return s.named(n, s.getFunction) }),
	at("", http.MethodDelete, "DeleteFunction", http.StatusNoContent,
		func(s *Service, n string) op { return s.named(n, s.deleteFunction) }),
	at("configuration", http.MethodGet, "GetFunctionConfiguration", http.StatusOK,
		func(s *Service, n string) op { return s.named(n, s.getConfiguration) }),
	at("configuration", http.MethodPut, "UpdateFunctionConfiguration", http.StatusOK,
		func(s *Service, n string) op { return s.named(n, s.updateConfiguration) }),
	at("code", http.MethodPut, "UpdateFunctionCode", http.StatusOK,
		func(s *Service, n string) op { return s.named(n, s.updateCode) }),
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(strings.TrimSuffix(r.URL.Path, "/"), apiPrefix)
	if !ok && strings.HasPrefix(r.URL.Path, "/2017-03-31/tags/") {
		s.tags(w, r)
		return
	}
	if ok {
		name, sub, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
		if name == "" {
			sub = "-"
		}
		if sub == "invocations" && r.Method == http.MethodPost {
			awsproto.SetOperation(r, "Invoke")
			s.invoke(w, r, name)
			return
		}
		for _, rt := range routes {
			if rt.sub == sub && rt.method == r.Method {
				s.do(w, r, rt.op, rt.status, rt.h(s, name))
				return
			}
		}
	}
	writeError(w, errorf(http.StatusNotFound, "UnknownOperationException",
		"localaws Lambda does not serve %s %s", r.Method, r.URL.Path))
}

type op func(r *http.Request, body []byte) (any, error)

// do runs a JSON operation and writes its result with the given status.
func (s *Service) do(w http.ResponseWriter, r *http.Request, name string, status int, h op) {
	awsproto.SetOperation(r, name)
	body, err := awsproto.ReadBody(r)
	if err != nil {
		writeError(w, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err))
		return
	}
	out, err := h(r, body)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("X-Amzn-Requestid", awsproto.NewID())
	if status == http.StatusNoContent || out == nil {
		w.WriteHeader(status)
		return
	}
	buf, err := json.Marshal(out)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(buf) //nolint:errcheck // the client went away; nothing to do
}

// named resolves the function a path names before running h.
func (s *Service) named(name string, h func(r *http.Request, f *function, body []byte) (any, error)) op {
	return func(r *http.Request, body []byte) (any, error) {
		f, err := s.lookup(r, name)
		if err != nil {
			return nil, err
		}
		return h(r, f, body)
	}
}

var arnName = regexp.MustCompile(`^arn:aws[a-z-]*:lambda:([a-z0-9-]+):\d{12}:function:([A-Za-z0-9_-]+)(?::(.+))?$`)

// lookup finds a function by name, partial or full ARN; only $LATEST
// exists, so a qualifier other than it is not found.
func (s *Service) lookup(r *http.Request, name string) (*function, error) {
	region := awsproto.Region(r)
	qualifier := r.URL.Query().Get("Qualifier")
	if m := arnName.FindStringSubmatch(name); m != nil {
		region, name = m[1], m[2]
		if m[3] != "" {
			qualifier = m[3]
		}
	} else if n, q, ok := strings.Cut(name, ":"); ok {
		name, qualifier = n, q
	}
	s.mu.Lock()
	f := s.funcs[region+"|"+name]
	s.mu.Unlock()
	if f == nil || (qualifier != "" && qualifier != latest) {
		return nil, notFound(awsproto.ARN("lambda", region, "function:"+name))
	}
	return f, nil
}

func notFound(arn string) error {
	return errorf(http.StatusNotFound, "ResourceNotFoundException", "Function not found: %s", arn)
}

// ---- operations ----

type functionInput struct {
	FunctionName, Runtime, Handler, Role, Description *string
	Timeout, MemorySize                               *int
	Environment                                       *struct{ Variables map[string]string }
	Code                                              *struct{ ZipFile []byte }
	PackageType                                       *string
	Tags                                              map[string]string
}

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (s *Service) createFunction(r *http.Request, body []byte) (any, error) {
	var in functionInput
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err)
	}
	if in.FunctionName == nil || !validName.MatchString(*in.FunctionName) {
		return nil, invalid("FunctionName must be 1 to 64 letters, numbers, hyphens or underscores")
	}
	if in.PackageType != nil && *in.PackageType != "Zip" {
		return nil, invalid("localaws runs zip packages only; image packages come with ECR")
	}
	if in.Code == nil || len(in.Code.ZipFile) == 0 {
		return nil, invalid("Code.ZipFile is required (S3 code locations are not supported yet)")
	}
	f := &function{
		Name: *in.FunctionName, Region: awsproto.Region(r), Timeout: defaultTO, Memory: defaultMemory,
		Env: map[string]string{}, Tags: in.Tags,
	}
	if err := apply(f, &in); err != nil {
		return nil, err
	}
	if f.Runtime == "" || f.Role == "" {
		return nil, invalid("Runtime and Role are required")
	}
	if err := setCode(f, in.Code.ZipFile); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := f.Region + "|" + f.Name
	if s.funcs[key] != nil {
		return nil, errorf(http.StatusConflict, "ResourceConflictException", "Function already exist: %s", f.Name)
	}
	if pr, ok := s.exec.(preparer); ok {
		f.State, f.StateReason, f.StateCode = statePending, "The function is being created.", "Creating"
		go s.prepare(pr, key, f.Runtime)
	}
	s.funcs[key] = f
	return f.config(), nil
}

var roleARN = regexp.MustCompile(`^arn:aws[a-z-]*:iam::\d{12}:role/.+$`)

// apply copies the configuration fields of in onto f, validating them.
func apply(f *function, in *functionInput) error {
	if in.Runtime != nil {
		if !contains(Runtimes, *in.Runtime) {
			return invalid("Runtime %q is not supported by localaws; supported: %s", *in.Runtime, strings.Join(Runtimes, ", "))
		}
		f.Runtime = *in.Runtime
	}
	if in.Handler != nil {
		f.Handler = *in.Handler
	}
	if f.Handler == "" && !strings.HasPrefix(f.Runtime, "provided") {
		return invalid("Handler is required for runtime %s", f.Runtime)
	}
	if in.Role != nil {
		if !roleARN.MatchString(*in.Role) {
			return invalid("Role must be an IAM role ARN, such as arn:aws:iam::000000000000:role/my-role")
		}
		f.Role = *in.Role
	}
	if in.Description != nil {
		f.Description = *in.Description
	}
	if err := applyLimits(f, in); err != nil {
		return err
	}
	if err := applyEnv(f, in); err != nil {
		return err
	}
	f.Revision = awsproto.NewID()
	f.Modified = time.Now()
	return nil
}

func applyLimits(f *function, in *functionInput) error {
	if in.Timeout != nil {
		if *in.Timeout < 1 || *in.Timeout > 900 {
			return invalid("Timeout must be between 1 and 900 seconds")
		}
		f.Timeout = *in.Timeout
	}
	if in.MemorySize != nil {
		if *in.MemorySize < 128 || *in.MemorySize > 10240 {
			return invalid("MemorySize must be between 128 and 10240 MB")
		}
		f.Memory = *in.MemorySize
	}
	return nil
}

func applyEnv(f *function, in *functionInput) error {
	if in.Environment != nil {
		f.Env = in.Environment.Variables
		if f.Env == nil {
			f.Env = map[string]string{}
		}
		for k := range f.Env {
			if reserved(k) {
				return invalid("Lambda reserves the environment variable %s", k)
			}
		}
	}
	return nil
}

// reserved reports whether Lambda sets this variable itself.
func reserved(k string) bool {
	switch k {
	case "_HANDLER", "LAMBDA_TASK_ROOT", "LAMBDA_RUNTIME_DIR", "AWS_EXECUTION_ENV", "AWS_LAMBDA_RUNTIME_API",
		"AWS_LAMBDA_FUNCTION_NAME", "AWS_LAMBDA_FUNCTION_VERSION", "AWS_LAMBDA_FUNCTION_MEMORY_SIZE",
		"AWS_LAMBDA_LOG_GROUP_NAME", "AWS_LAMBDA_LOG_STREAM_NAME", "AWS_REGION", "AWS_DEFAULT_REGION",
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN":
		return true
	}
	return false
}

func setCode(f *function, code []byte) error {
	if len(code) > maxZipSize {
		return errorf(
			http.StatusRequestEntityTooLarge,
			"RequestEntityTooLargeException",
			"Request must be smaller than %d bytes",
			maxZipSize,
		)
	}
	if _, err := zip.NewReader(bytes.NewReader(code), int64(len(code))); err != nil {
		return invalid("Could not unzip uploaded file. Please check your file, then try to upload again.")
	}
	sum := sha256.Sum256(code)
	f.Code, f.CodeSha = code, base64.StdEncoding.EncodeToString(sum[:])
	return nil
}

func (s *Service) listFunctions(r *http.Request, _ []byte) (any, error) {
	region := awsproto.Region(r)
	s.mu.Lock()
	var all []*function
	for _, f := range s.funcs {
		if f.Region == region {
			all = append(all, f)
		}
	}
	s.mu.Unlock()
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	start := 0
	if m := r.URL.Query().Get("Marker"); m != "" {
		n, err := strconv.Atoi(m)
		if err != nil || n < 0 || n > len(all) {
			return nil, invalid("Marker is not valid")
		}
		start = n
	}
	limit := 50
	if v := r.URL.Query().Get("MaxItems"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 10000 {
			limit = n
		}
	}
	end := min(start+limit, len(all))
	out := []any{}
	for _, f := range all[start:end] {
		out = append(out, f.config())
	}
	res := map[string]any{"Functions": out}
	if end < len(all) {
		res["NextMarker"] = strconv.Itoa(end)
	}
	return res, nil
}

func (s *Service) getFunction(_ *http.Request, f *function, _ []byte) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tags := f.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	return map[string]any{
		"Configuration": f.config(),
		"Code":          map[string]any{"RepositoryType": "S3"},
		"Tags":          tags,
	}, nil
}

func (s *Service) getConfiguration(_ *http.Request, f *function, _ []byte) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f.config(), nil
}

func (s *Service) deleteFunction(_ *http.Request, f *function, _ []byte) (any, error) {
	key := f.Region + "|" + f.Name
	s.mu.Lock()
	delete(s.funcs, key)
	p := s.pools[key]
	delete(s.pools, key)
	s.mu.Unlock()
	if p != nil {
		p.close()
	}
	return nil, nil //nolint:nilnil // 204 No Content
}

// update replaces a function with a changed copy and retires its warm
// environments, which run the old code or configuration.
func (s *Service) update(f *function, change func(c *function) error) (any, error) {
	s.mu.Lock()
	c := *f
	c.Env = f.Env
	if err := change(&c); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	key := f.Region + "|" + f.Name
	if s.funcs[key] != f {
		s.mu.Unlock()
		return nil, errorf(http.StatusConflict, "ResourceConflictException", "The function was changed concurrently; retry")
	}
	pr, prepares := s.exec.(preparer)
	if prepares && c.Runtime != f.Runtime {
		c.UpdateStatus, c.UpdateReason = "InProgress", "The function is being updated."
	}
	s.funcs[key] = &c
	p := s.pools[key]
	delete(s.pools, key)
	out := c.config()
	s.mu.Unlock()
	if c.UpdateStatus == "InProgress" {
		go s.prepare(pr, key, c.Runtime)
	}
	if p != nil {
		p.close()
	}
	return out, nil
}

func (s *Service) updateConfiguration(_ *http.Request, f *function, body []byte) (any, error) {
	var in functionInput
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err)
	}
	return s.update(f, func(c *function) error { return apply(c, &in) })
}

func (s *Service) updateCode(_ *http.Request, f *function, body []byte) (any, error) {
	var in struct{ ZipFile []byte }
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err)
	}
	if len(in.ZipFile) == 0 {
		return nil, invalid("ZipFile is required (S3 code locations are not supported yet)")
	}
	return s.update(f, func(c *function) error {
		if err := setCode(c, in.ZipFile); err != nil {
			return err
		}
		c.Revision, c.Modified = awsproto.NewID(), time.Now()
		return nil
	})
}

// tags serves ListTags, TagResource and UntagResource on a function ARN.
func (s *Service) tags(w http.ResponseWriter, r *http.Request) {
	arn := strings.TrimPrefix(r.URL.Path, "/2017-03-31/tags/")
	f, err := s.lookup(r, arn)
	if err != nil {
		writeError(w, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.do(w, r, "ListTags", http.StatusOK, func(*http.Request, []byte) (any, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			t := map[string]string{}
			for k, v := range f.Tags {
				t[k] = v
			}
			return map[string]any{"Tags": t}, nil
		})
	case http.MethodPost:
		s.do(w, r, "TagResource", http.StatusNoContent, func(_ *http.Request, body []byte) (any, error) {
			var in struct{ Tags map[string]string }
			if err := json.Unmarshal(body, &in); err != nil {
				return nil, errorf(http.StatusBadRequest, "InvalidRequestContentException", "%v", err)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if f.Tags == nil {
				f.Tags = map[string]string{}
			}
			for k, v := range in.Tags {
				f.Tags[k] = v
			}
			return nil, nil //nolint:nilnil // 204 No Content
		})
	case http.MethodDelete:
		s.do(w, r, "UntagResource", http.StatusNoContent, func(r *http.Request, _ []byte) (any, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			for _, k := range r.URL.Query()["tagKeys"] {
				delete(f.Tags, k)
			}
			return nil, nil //nolint:nilnil // 204 No Content
		})
	default:
		writeError(w, errorf(http.StatusNotFound, "UnknownOperationException", "unsupported method"))
	}
}

// ---- errors ----

func errorf(status int, code, format string, args ...any) *awsproto.Error {
	return awsproto.Errorf(status, code, format, args...)
}

func invalid(format string, args ...any) *awsproto.Error {
	return errorf(http.StatusBadRequest, "InvalidParameterValueException", format, args...)
}

// writeError writes a Lambda error: the code in X-Amzn-ErrorType, which
// the SDKs read, and a {"Type","message"} body.
func writeError(w http.ResponseWriter, err error) {
	var e *awsproto.Error
	if !errors.As(err, &e) {
		e = &awsproto.Error{Status: http.StatusInternalServerError, Code: "ServiceException", Message: err.Error()}
	}
	kind := "User"
	if e.Status >= 500 {
		kind = "Service"
	}
	w.Header().Set("X-Amzn-Errortype", e.Code)
	w.Header().Set("X-Amzn-Requestid", awsproto.NewID())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"Type": kind, "message": e.Message}) //nolint:errcheck // best effort
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// errorPayload is the body Lambda returns for a failed invocation.
func errorPayload(kind, msg string) []byte {
	b, err := json.Marshal(map[string]string{"errorType": kind, "errorMessage": msg})
	if err != nil { // a map of strings always marshals
		return []byte(`{"errorType":"Runtime.Unknown"}`)
	}
	return b
}

const (
	stateActive  = "Active"
	statePending = "Pending"
	stateFailed  = "Failed"
)

// preparer is an Executor that must get a runtime ready (pull its image)
// before functions using it can run. A function is Pending until then.
type preparer interface {
	Prepare(ctx context.Context, runtime string) error
}

// prepare readies a function's runtime and moves the function from
// Pending (or an update from InProgress) to where it ends up.
func (s *Service) prepare(pr preparer, key, runtime string) {
	err := pr.Prepare(context.Background(), runtime)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.funcs[key]
	if cur == nil || cur.Runtime != runtime {
		return // deleted, or changed again; a later prepare reports
	}
	c := *cur
	switch {
	case c.State == statePending && err == nil:
		c.State, c.StateReason, c.StateCode = "", "", ""
	case c.State == statePending:
		c.State, c.StateReason, c.StateCode = stateFailed, err.Error(), "InternalError"
	case err == nil:
		c.UpdateStatus, c.UpdateReason = "", ""
	default:
		c.UpdateStatus, c.UpdateReason = stateFailed, err.Error()
	}
	s.funcs[key] = &c
}

// runnable refuses to invoke a function that is not Active, as Lambda does.
func runnable(f *function) error {
	if f.State == "" || f.State == stateActive {
		return nil
	}
	return errorf(http.StatusConflict, "ResourceConflictException",
		"The operation cannot be performed at this time. The function is currently in the following state: %s", f.State)
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
