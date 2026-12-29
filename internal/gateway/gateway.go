// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package gateway serves every emulated service on one port, as LocalStack's
// edge port does, routing each request to its service by the X-Amz-Target
// header, the SigV4 credential scope, or the query Action. It also serves the
// /_localaws endpoints: health, and reset.
package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
	"github.com/localcloud-io/localcloud-aws/internal/console"
	"github.com/localcloud-io/localcloud-aws/internal/dynamodb"
	"github.com/localcloud-io/localcloud-aws/internal/ec2"
	"github.com/localcloud-io/localcloud-aws/internal/elasticache"
	"github.com/localcloud-io/localcloud-aws/internal/engines"
	"github.com/localcloud-io/localcloud-aws/internal/events"
	"github.com/localcloud-io/localcloud-aws/internal/iam"
	"github.com/localcloud-io/localcloud-aws/internal/kafka"
	"github.com/localcloud-io/localcloud-aws/internal/kinesis"
	"github.com/localcloud-io/localcloud-aws/internal/kms"
	"github.com/localcloud-io/localcloud-aws/internal/lambda"
	"github.com/localcloud-io/localcloud-aws/internal/logs"
	"github.com/localcloud-io/localcloud-aws/internal/rds"
	"github.com/localcloud-io/localcloud-aws/internal/s3"
	"github.com/localcloud-io/localcloud-aws/internal/secretsmanager"
	"github.com/localcloud-io/localcloud-aws/internal/sns"
	"github.com/localcloud-io/localcloud-aws/internal/sqs"
	"github.com/localcloud-io/localcloud-aws/internal/ssm"
	"github.com/localcloud-io/localcloud-aws/internal/sts"
)

// The services' names: their SigV4 signing names, and what -services takes.
const (
	svcDynamoDB       = "dynamodb"
	svcEC2            = "ec2"
	svcElastiCache    = "elasticache"
	svcEvents         = "events"
	svcIAM            = "iam"
	svcKafka          = "kafka"
	svcKinesis        = "kinesis"
	svcKMS            = "kms"
	svcLambda         = "lambda"
	svcLogs           = "logs"
	svcRDS            = "rds"
	svcS3             = "s3"
	svcSecretsManager = "secretsmanager"
	svcSNS            = "sns"
	svcSQS            = "sqs"
	svcSSM            = "ssm"
	svcSTS            = "sts"
)

// Services lists every service localaws emulates, in display order.
var Services = []string{
	svcDynamoDB,
	svcEC2,
	svcElastiCache,
	svcEvents,
	svcIAM,
	svcKafka,
	svcKinesis,
	svcKMS,
	svcLambda,
	svcLogs,
	svcRDS,
	svcS3,
	svcSecretsManager,
	svcSNS,
	svcSQS,
	svcSSM,
	svcSTS,
}

// Gateway is the edge router.
type Gateway struct {
	version string
	started time.Time
	log     *slog.Logger

	console http.Handler

	// s3 is what S3 is made with: a data directory, an authenticator.
	s3 s3.Options

	mu       sync.RWMutex
	enabled  map[string]bool // the services running; see Enable and Disable
	handlers map[string]http.Handler
	queue    *sqs.Service // shared by SQS and SNS; see sharedQueue

	// engines runs the data services' engines (RDS's databases, ...).
	engines engines.Engines
}

// Option configures a Gateway.
type Option func(*Gateway)

// WithEngines runs the data services' engines (RDS, ElastiCache, MSK) on
// drv. Without it they run on engines.None, which refuses every engine:
// the control planes answer, and a Create says what is missing.
func WithEngines(drv engines.Engines) Option {
	return func(g *Gateway) { g.engines = drv }
}

// WithS3 makes S3 with o: a data directory to keep objects in across
// restarts, and an authenticator to require signed, authorized requests.
// Open, not New, reports a data directory S3 cannot use.
func WithS3(o s3.Options) Option {
	return func(g *Gateway) { g.s3 = o }
}

// New returns a gateway serving the named services (all of them if none are named).
func New(enabled []string, version string, log *slog.Logger, opts ...Option) *Gateway {
	g := &Gateway{
		enabled: map[string]bool{}, version: version, started: time.Now(), log: log, console: console.Handler(),
		engines: engines.None(),
	}
	for _, o := range opts {
		o(g)
	}
	if len(enabled) == 0 {
		enabled = Services
	}
	for _, s := range enabled {
		g.enabled[s] = true
	}
	g.handlers = map[string]http.Handler{}
	for name := range g.enabled {
		g.handlers[name] = g.build(name)
	}
	return g
}

// Open is New for a gateway that must fail to start rather than serve
// errors: it fails when S3 cannot use its data directory.
func Open(enabled []string, version string, log *slog.Logger, opts ...Option) (*Gateway, error) {
	var probe Gateway
	for _, o := range opts {
		o(&probe)
	}
	if probe.s3.DataDir != "" && (len(enabled) == 0 || slices.Contains(enabled, svcS3)) {
		if _, err := s3.Open(probe.s3); err != nil {
			return nil, err
		}
	}
	return New(enabled, version, log, opts...), nil
}

// Reset discards every service's state.
func (g *Gateway) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, h := range g.handlers {
		g.discard(h)
	}
	g.queue = nil
	g.handlers = map[string]http.Handler{}
	for name := range g.enabled {
		g.handlers[name] = g.build(name)
	}
}

// ResetServices discards the named services' state alone. Each must be
// enabled; none is reset unless all are.
func (g *Gateway) ResetServices(names ...string) error {
	if err := known(names); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, n := range names {
		if !g.enabled[n] {
			return fmt.Errorf("service %s is not enabled", n)
		}
	}
	// SQS's queues are shared with SNS, which delivers into them: emptying
	// them means a new queue store, and an SNS built on it.
	if slices.Contains(names, svcSQS) {
		g.queue = nil
		if g.enabled[svcSNS] && !slices.Contains(names, svcSNS) {
			names = append(names, svcSNS)
		}
	}
	for _, n := range names {
		g.discard(g.handlers[n])
		g.handlers[n] = g.build(n)
	}
	return nil
}

// ServiceReset is the optional body of POST /_localaws/reset: the services
// to reset, or every one when it is empty.
type ServiceReset struct {
	Services []string `json:"services,omitempty"`
}

// build makes a fresh service. Only enabled services are ever built, so a
// service nobody asked for costs nothing; a service with heavy backing
// resources must likewise start them here, not before. It is called with
// g.mu held.
func (g *Gateway) build(name string) http.Handler {
	switch name {
	case svcDynamoDB:
		return dynamodb.New()
	case svcEC2:
		return ec2.New()
	case svcElastiCache:
		// Engines start on create, never here; Close deletes them.
		return elasticache.New(g.engines)
	case svcEvents:
		return events.New(g.deliverEvent)
	case svcIAM:
		return iam.New()
	case svcKafka:
		// Engines start on CreateCluster, never here; Close deletes them.
		return kafka.New(g.engines)
	case svcKinesis:
		return kinesis.New()
	case svcKMS:
		return kms.New()
	case svcLambda:
		return lambda.New(lambda.NewProcessExecutor())
	case svcLogs:
		return logs.New()
	case svcRDS:
		// Engines start on CreateDBInstance, never here; Close (disable,
		// reset) deletes them.
		return rds.New(g.engines)
	case svcS3:
		svc, err := s3.Open(g.s3)
		if err != nil {
			// Open checks the directory before a gateway starts, so this is
			// the disk failing since; every S3 request then says so.
			g.log.Error("starting S3", "error", err)
			return failing{err}
		}
		return svc
	case svcSecretsManager:
		return secretsmanager.New()
	case svcSNS:
		return sns.New(g.sharedQueue())
	case svcSQS:
		return g.sharedQueue()
	case svcSSM:
		return ssm.New()
	case svcSTS:
		return sts.New()
	}
	panic("gateway: no constructor for service " + name)
}

// sharedQueue is the SQS that SNS delivers into, made when the first of the
// two is enabled, so the queues an SNS topic sends to are the ones SQS
// clients see. It is called with g.mu held.
func (g *Gateway) sharedQueue() *sqs.Service {
	if g.queue == nil {
		g.queue = sqs.New()
	}
	return g.queue
}

// Enable starts services that are not running, with empty state. Unknown
// names change nothing and are an error.
func (g *Gateway) Enable(names ...string) error {
	if err := known(names); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, name := range names {
		if !g.enabled[name] {
			g.enabled[name] = true
			g.handlers[name] = g.build(name)
		}
	}
	return nil
}

// Disable stops services and discards their state. SQS's queues outlive
// SQS while SNS is enabled, since SNS delivers into them.
func (g *Gateway) Disable(names ...string) error {
	if err := known(names); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, name := range names {
		delete(g.enabled, name)
		g.discard(g.handlers[name])
		delete(g.handlers, name)
	}
	if !g.enabled[svcSQS] && !g.enabled[svcSNS] {
		g.queue = nil
	}
	return nil
}

// UnknownServiceError names a service localaws does not have.
type UnknownServiceError struct{ Name string }

func (e *UnknownServiceError) Error() string {
	return fmt.Sprintf("unknown service %q (see `localaws services`)", e.Name)
}

func known(names []string) error {
	for _, n := range names {
		if !slices.Contains(Services, n) {
			return &UnknownServiceError{Name: n}
		}
	}
	return nil
}

// targetPrefixes maps X-Amz-Target prefixes to services.
var targetPrefixes = map[string]string{
	"DynamoDB_20120810": svcDynamoDB,
	"AmazonSQS":         svcSQS,
	"secretsmanager":    svcSecretsManager,
	"AmazonSSM":         svcSSM,
	"TrentService":      svcKMS,
	"Logs_20140328":     svcLogs,
	"AWSEvents":         svcEvents,
	"Kinesis_20131202":  svcKinesis,
}

var queryActions = map[string]string{
	"GetCallerIdentity":         "sts",
	"AssumeRole":                "sts",
	"AssumeRoleWithWebIdentity": "sts",
	"GetSessionToken":           "sts",
	"CreateTopic":               "sns",
	"DeleteTopic":               "sns",
	"ListTopics":                "sns",
	"Publish":                   "sns",
	"PublishBatch":              "sns",
	"Subscribe":                 "sns",
	"Unsubscribe":               "sns",
	"ListSubscriptions":         "sns",
	"ListSubscriptionsByTopic":  "sns",
	"GetTopicAttributes":        "sns",
	"SetTopicAttributes":        "sns",
	"GetSubscriptionAttributes": "sns",
	"SetSubscriptionAttributes": "sns",
	"ConfirmSubscription":       "sns",
}

// serviceOf works out which service a request is for.
func serviceOf(r *http.Request) string {
	if target := r.Header.Get("X-Amz-Target"); target != "" {
		prefix, _, _ := strings.Cut(target, ".")
		if svc, ok := targetPrefixes[prefix]; ok {
			return svc
		}
	}
	if svc := awsproto.SigningService(r); svc != "" {
		return svc
	}
	// Unsigned query-protocol calls (curl, SNS unsubscribe links).
	if a := r.URL.Query().Get("Action"); a != "" {
		if svc, ok := queryActions[a]; ok {
			return svc
		}
	}
	if r.Method == http.MethodPost &&
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if err := awsproto.ParseForm(r); err == nil {
			if svc, ok := queryActions[r.Form.Get("Action")]; ok {
				return svc
			}
		}
	}
	return "s3"
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (w *recorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *recorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	// Responses are JSON or XML that can echo request data; a browser must
	// never sniff one as HTML.
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "ETag, x-amz-request-id, x-amz-version-id, x-amzn-requestid")
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "HEAD, GET, PUT, POST, DELETE, OPTIONS, PATCH")
		h.Set("Access-Control-Allow-Headers", "*")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusOK)
		return
	}
	if console.IsPageLoad(r) || r.URL.Path == console.Path || strings.HasPrefix(r.URL.Path, console.Path+"/") {
		g.console.ServeHTTP(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/_localaws/") || strings.HasPrefix(r.URL.Path, "/_localstack/") {
		g.serveInternal(w, r)
		return
	}

	start := time.Now()
	svc := serviceOf(r)
	ctx, op := awsproto.WithOperation(r.Context())
	r = r.WithContext(ctx)
	g.mu.RLock()
	handler, ok := g.handlers[svc]
	g.mu.RUnlock()
	var status int
	if ok {
		rec := &recorder{ResponseWriter: w}
		handler.ServeHTTP(rec, r)
		status = rec.status
	} else {
		// Written directly, not through a recorder: the status logged below is
		// this constant, not a value read back from a response carrying
		// request data.
		status = http.StatusNotImplemented
		g.unknownService(w, svc)
	}
	if status == 0 {
		status = http.StatusOK
	}
	level := slog.LevelInfo
	if status >= 500 {
		level = slog.LevelError
	}
	g.log.Log(
		r.Context(),
		level,
		"request",
		"service",
		logService(svc),
		"operation",
		logSafe(*op),
		"status",
		status,
		"method",
		logSafe(r.Method),
		"path",
		logSafe(r.URL.Path),
		"duration",
		time.Since(start).Round(time.Microsecond),
	)
}

// Health is the body of GET /_localaws/health.
type Health struct {
	Version  string            `json:"version"`
	Uptime   string            `json:"uptime"`
	Services map[string]string `json:"services"`
	// S3Auth is what S3 checks requests against when its auth config is
	// reloaded (-auth sigv4 or auto): "open", "sha256:<hex>" of the config
	// file in use, or "closed: <reason>" while it refuses every request.
	S3Auth string `json:"s3Auth,omitempty"`
}

// authStater is an Authenticator that says what it checks against.
type authStater interface{ AuthState() string }

func (g *Gateway) health() Health {
	out := Health{
		Version:  g.version,
		Uptime:   time.Since(g.started).Round(time.Second).String(),
		Services: map[string]string{},
	}
	if a, ok := g.s3.Auth.(authStater); ok {
		out.S3Auth = a.AuthState()
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, s := range Services {
		if _, ok := g.handlers[s]; ok {
			out.Services[s] = "running"
		} else {
			out.Services[s] = "disabled"
		}
	}
	return out
}

func (g *Gateway) serveInternal(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path[strings.IndexByte(r.URL.Path[1:], '/')+1:]
	w.Header().Set("Content-Type", "application/json")
	switch {
	case path == "/health" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		_ = json.NewEncoder(w).Encode(g.health())
	case path == "/services" && r.Method == http.MethodGet:
		g.writeJSON(w, http.StatusOK, map[string]any{"services": g.health().Services})
	case path == "/services" && r.Method == http.MethodPost:
		g.changeServices(w, r)
	case path == "/reset" && r.Method == http.MethodPost:
		g.reset(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	}
}

// Enabled returns the enabled services, sorted.
func (g *Gateway) Enabled() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []string
	for s := range g.enabled {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// ServiceChange is the body of POST /_localaws/services: services to start
// and services to stop (and discard the state of).
type ServiceChange struct {
	Enable  []string `json:"enable,omitempty"`
	Disable []string `json:"disable,omitempty"`
}

func (g *Gateway) changeServices(w http.ResponseWriter, r *http.Request) {
	var c ServiceChange
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil {
		g.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body must be JSON: " + err.Error()})
		return
	}
	// Check every name before changing anything, so a typo changes nothing.
	err := known(append(slices.Clone(c.Enable), c.Disable...))
	if err == nil {
		err = g.Enable(c.Enable...)
	}
	if err == nil {
		err = g.Disable(c.Disable...)
	}
	if err != nil {
		g.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	g.log.Info("services changed", "enabled", strings.Join(c.Enable, ","), "disabled", strings.Join(c.Disable, ","))
	g.writeJSON(w, http.StatusOK, map[string]any{"services": g.health().Services})
}

func (g *Gateway) reset(w http.ResponseWriter, r *http.Request) {
	var c ServiceReset
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err == nil && len(bytes.TrimSpace(body)) > 0 {
		err = json.Unmarshal(body, &c)
	}
	if err != nil {
		g.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the body must be JSON: " + err.Error()})
		return
	}
	if len(c.Services) == 0 {
		g.Reset()
	} else if err := g.ResetServices(c.Services...); err != nil {
		g.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	g.log.Info("state reset", "services", strings.Join(c.Services, ","))
	g.writeJSON(w, http.StatusOK, map[string]string{"status": "reset"})
}

// writeJSON writes v as an internal endpoint's answer.
func (g *Gateway) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.log.Debug("writing response", "error", err)
	}
}

// release stops what a service started (Lambda's function runtimes), for
// a service that is disabled or reset. It is called with g.mu held.
func (g *Gateway) release(h http.Handler) {
	if c, ok := h.(io.Closer); ok {
		if err := c.Close(); err != nil {
			g.log.Warn("stopping a service", "error", err)
		}
	}
}

// discard releases a service and deletes what it keeps beyond the process
// (S3's data directory), for a reset or a disable: the state it discards
// must not come back with the next gateway. It is called with g.mu held.
func (g *Gateway) discard(h http.Handler) {
	g.release(h)
	if d, ok := h.(interface{ Discard() error }); ok {
		if err := d.Discard(); err != nil {
			g.log.Warn("discarding a service's state", "error", err)
		}
	}
}

// failing answers every request with the error a service failed to start with.
type failing struct{ err error }

func (f failing) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusInternalServerError)
	// The status is already sent; a write that fails has no one left to tell.
	_, _ = fmt.Fprintf( //nolint:errcheck // see above
		w,
		`<?xml version="1.0" encoding="UTF-8"?>`+"\n"+`<Error><Code>InternalError</Code><Message>%s</Message></Error>`,
		awsproto.EscapeXML(f.err.Error()),
	)
}

// Close stops what every service started; the gateway serves nothing
// useful afterwards.
func (g *Gateway) Close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, h := range g.handlers {
		g.release(h)
		delete(g.handlers, name)
	}
	return nil
}

// logService is the name a request's service is logged under: one of
// Services, never the raw text of the request's credential scope, which
// comes from its Authorization header.
func logService(name string) string {
	if i := slices.Index(Services, name); i >= 0 {
		return Services[i]
	}
	return "unknown"
}

// logSafe escapes line breaks in request data, so a crafted path or
// operation cannot forge a line of the log whatever the log handler.
func logSafe(s string) string {
	s = strings.ReplaceAll(s, "\n", `\n`)
	return strings.ReplaceAll(s, "\r", `\r`)
}

// unknownService answers a request for a service that is not running.
func (g *Gateway) unknownService(w http.ResponseWriter, svc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	// The name is the caller's, so its line breaks are escaped: CodeQL's taint
	// tracking follows anything written here into the logged status (#16).
	msg := map[string]string{
		"__type":  "InternalFailure",
		"message": "localaws does not emulate the " + logSafe(svc) + " service (or it is not enabled)",
	}
	if err := json.NewEncoder(w).Encode(msg); err != nil {
		g.log.Debug("writing response", "error", err)
	}
}

// deliverEvent hands an EventBridge event to its target, found by the
// service in the target's ARN: SQS through the shared queue service, SNS
// through the running SNS. A FIFO target gets the event ID as its
// deduplication ID; a standard one gets none, which SQS would refuse.
func (g *Gateway) deliverEvent(arn, body, groupID, dedupID string) error {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 {
		return fmt.Errorf("target %s is not an ARN", arn)
	}
	if !strings.HasSuffix(arn, ".fifo") {
		dedupID = ""
	}
	g.mu.RLock()
	queue := g.queue
	topics, isSNS := g.handlers[svcSNS].(*sns.Service)
	g.mu.RUnlock()
	switch parts[2] {
	case svcSQS:
		if queue == nil {
			return errors.New("SQS is not running")
		}
		return queue.Deliver(arn, body, nil, groupID, dedupID)
	case svcSNS:
		if !isSNS {
			return errors.New("SNS is not running")
		}
		return topics.Publish(arn, body, groupID, dedupID)
	}
	return fmt.Errorf("localaws EventBridge does not deliver to %s targets yet", parts[2])
}
