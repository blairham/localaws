// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package gateway serves every emulated service on one port, as LocalStack's
// edge port does, routing each request to its service by the X-Amz-Target
// header, the SigV4 credential scope, or the query Action. It also serves the
// /_localaws endpoints: health, and reset.
package gateway

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/blairham/localaws/internal/awsproto"
	"github.com/blairham/localaws/internal/console"
	"github.com/blairham/localaws/internal/dynamodb"
	"github.com/blairham/localaws/internal/iam"
	"github.com/blairham/localaws/internal/kms"
	"github.com/blairham/localaws/internal/logs"
	"github.com/blairham/localaws/internal/s3"
	"github.com/blairham/localaws/internal/secretsmanager"
	"github.com/blairham/localaws/internal/sns"
	"github.com/blairham/localaws/internal/sqs"
	"github.com/blairham/localaws/internal/ssm"
	"github.com/blairham/localaws/internal/sts"
)

// The services' names: their SigV4 signing names, and what -services takes.
const (
	svcDynamoDB       = "dynamodb"
	svcIAM            = "iam"
	svcKMS            = "kms"
	svcLogs           = "logs"
	svcS3             = "s3"
	svcSecretsManager = "secretsmanager"
	svcSNS            = "sns"
	svcSQS            = "sqs"
	svcSSM            = "ssm"
	svcSTS            = "sts"
)

// Services lists every service localaws emulates, in display order.
var Services = []string{svcDynamoDB, svcIAM, svcKMS, svcLogs, svcS3, svcSecretsManager, svcSNS, svcSQS, svcSSM, svcSTS}

// Gateway is the edge router.
type Gateway struct {
	enabled map[string]bool
	version string
	started time.Time
	log     *slog.Logger

	console http.Handler

	mu       sync.RWMutex
	handlers map[string]http.Handler
}

// New returns a gateway serving the named services (all of them if none are named).
func New(enabled []string, version string, log *slog.Logger) *Gateway {
	g := &Gateway{
		enabled: map[string]bool{}, version: version, started: time.Now(), log: log, console: console.Handler(),
	}
	if len(enabled) == 0 {
		enabled = Services
	}
	for _, s := range enabled {
		g.enabled[s] = true
	}
	g.Reset()
	return g
}

// Reset discards every service's state.
func (g *Gateway) Reset() {
	q := sqs.New()
	h := map[string]http.Handler{
		svcDynamoDB:       dynamodb.New(),
		svcIAM:            iam.New(),
		svcKMS:            kms.New(),
		svcLogs:           logs.New(),
		svcS3:             s3.New(),
		svcSecretsManager: secretsmanager.New(),
		svcSNS:            sns.New(q),
		svcSQS:            q,
		svcSSM:            ssm.New(),
		svcSTS:            sts.New(),
	}
	for name := range h {
		if !g.enabled[name] {
			delete(h, name)
		}
	}
	g.mu.Lock()
	g.handlers = h
	g.mu.Unlock()
}

// targetPrefixes maps X-Amz-Target prefixes to services.
var targetPrefixes = map[string]string{
	"DynamoDB_20120810": svcDynamoDB,
	"AmazonSQS":         svcSQS,
	"secretsmanager":    svcSecretsManager,
	"AmazonSSM":         svcSSM,
	"TrentService":      svcKMS,
	"Logs_20140328":     svcLogs,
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
	rec := &recorder{ResponseWriter: w}

	g.mu.RLock()
	handler, ok := g.handlers[svc]
	g.mu.RUnlock()
	if !ok {
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(http.StatusNotImplemented)
		msg := map[string]string{
			"__type":  "InternalFailure",
			"message": "localaws does not emulate the " + svc + " service (or it is not enabled)",
		}
		if err := json.NewEncoder(rec).Encode(msg); err != nil {
			g.log.Debug("writing response", "error", err)
		}
	} else {
		handler.ServeHTTP(rec, r)
	}
	status := rec.status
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
		svc,
		"operation",
		*op,
		"status",
		status,
		"method",
		r.Method,
		"path",
		r.URL.Path,
		"duration",
		time.Since(start).Round(time.Microsecond),
	)
}

// Health is the body of GET /_localaws/health.
type Health struct {
	Version  string            `json:"version"`
	Uptime   string            `json:"uptime"`
	Services map[string]string `json:"services"`
}

func (g *Gateway) health() Health {
	out := Health{
		Version:  g.version,
		Uptime:   time.Since(g.started).Round(time.Second).String(),
		Services: map[string]string{},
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
	case path == "/reset" && r.Method == http.MethodPost:
		g.Reset()
		g.log.Info("state reset")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "reset"})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	}
}

// Enabled returns the enabled services, sorted.
func (g *Gateway) Enabled() []string {
	var out []string
	for s := range g.enabled {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
