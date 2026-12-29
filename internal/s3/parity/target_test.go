// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package parity

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/logging"

	"github.com/localcloud-io/localcloud-aws/internal/gateway"
	s3svc "github.com/localcloud-io/localcloud-aws/internal/s3"
)

// The buckets the scoped identity and the sessions are granted: read on
// readBucket, write (and read) on writeBucket. Any other bucket is outside.
const (
	readBucket  = "parity-read"
	writeBucket = "parity-write"
)

// creds are an access key, its secret, and a session token if any.
type creds struct{ key, secret, token string }

// target is what the suite runs against.
type target struct {
	tlsConfig   *tls.Config
	restart     func(t *testing.T)
	admin       creds
	scoped      creds
	name        string
	endpoint    string
	tlsEndpoint string
	region      string
	issuer      string
	sessionKey  []byte
	auth        bool
}

var (
	targetOnce sync.Once
	theTarget  *target
	errTarget  error
)

// getTarget is the suite's target, made once for every case.
func getTarget(t *testing.T) *target {
	t.Helper()
	targetOnce.Do(func() {
		if os.Getenv("S3_PARITY_ENDPOINT") != "" {
			theTarget, errTarget = envTarget()
		} else {
			theTarget, errTarget = inProcessTarget()
		}
		if errTarget == nil {
			errTarget = theTarget.startTLSProxy()
		}
	})
	if errTarget != nil {
		t.Fatal(errTarget)
	}
	return theTarget
}

// cleanups run when the test binary ends (TestMain), for what getTarget made.
var cleanups []func()

func TestMain(m *testing.M) {
	code := m.Run()
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
	os.Exit(code)
}

func envTarget() (*target, error) {
	tg := &target{
		name:     envOr("S3_PARITY_TARGET", "gateway"),
		endpoint: strings.TrimRight(os.Getenv("S3_PARITY_ENDPOINT"), "/"),
		region:   envOr("S3_PARITY_REGION", "us-east-1"),
		admin:    creds{key: os.Getenv("S3_PARITY_ADMIN_KEY"), secret: os.Getenv("S3_PARITY_ADMIN_SECRET")},
		scoped:   creds{key: os.Getenv("S3_PARITY_SCOPED_KEY"), secret: os.Getenv("S3_PARITY_SCOPED_SECRET")},
		issuer:   envOr("S3_PARITY_SESSION_ISSUER", "kind-aws"),
		auth:     os.Getenv("S3_PARITY_AUTH") != "0",
	}
	if tg.admin.key == "" || tg.admin.secret == "" {
		return nil, errors.New("S3_PARITY_ENDPOINT needs S3_PARITY_ADMIN_KEY and S3_PARITY_ADMIN_SECRET")
	}
	if k := os.Getenv("S3_PARITY_SESSION_KEY"); k != "" {
		key, err := base64.StdEncoding.DecodeString(k)
		if err != nil {
			return nil, errors.New("S3_PARITY_SESSION_KEY is not base64")
		}
		tg.sessionKey = key
	}
	if cmd := os.Getenv("S3_PARITY_RESTART"); cmd != "" {
		tg.restart = func(t *testing.T) {
			t.Helper()
			out, err := exec.CommandContext(context.Background(), "sh", "-c", cmd).CombinedOutput()
			if err != nil {
				t.Fatalf("restarting the target: %v\n%s", err, out)
			}
			tg.waitReady(t)
		}
	}
	return tg, nil
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func randomText(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// inProcessTarget is a gateway serving S3 alone, on a fresh data directory,
// with SigV4 auth from a config like the one CI gives the built gateway.
func inProcessTarget() (*target, error) {
	dir, err := os.MkdirTemp("", "s3parity-data-")
	if err != nil {
		return nil, err
	}
	cleanups = append(cleanups, func() { _ = os.RemoveAll(dir) })
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	tg := &target{
		name:       "in-process",
		region:     "us-east-1",
		admin:      creds{key: "AKIA" + randomText(16), secret: randomText(40)},
		scoped:     creds{key: "AKIA" + randomText(16), secret: randomText(40)},
		sessionKey: key,
		issuer:     "kind-aws",
	}
	cfg, err := json.Marshal(tg.authConfig())
	if err != nil {
		return nil, err
	}
	ac, err := s3svc.ParseAuthConfig(cfg)
	if err != nil {
		return nil, err
	}
	auth, err := s3svc.NewAuthenticator(ac)
	if err != nil {
		return nil, err
	}
	opts := s3svc.Options{DataDir: dir, Auth: auth}
	tg.auth = true
	log := slog.New(slog.DiscardHandler)
	gw, err := gateway.Open([]string{"s3"}, "parity", log, gateway.WithS3(opts))
	if err != nil {
		return nil, err
	}
	h := &swappable{h: gw}
	srv := httptest.NewServer(h)
	cleanups = append(cleanups, func() { srv.Close(); h.close() })
	tg.endpoint = localhostURL(srv.URL)
	// A restart is a new gateway on the same directory: everything it
	// serves afterwards comes from what the old one wrote.
	tg.restart = func(t *testing.T) {
		t.Helper()
		h.swap(t, func() (http.Handler, error) {
			return gateway.Open([]string{"s3"}, "parity", log, gateway.WithS3(opts))
		})
	}
	return tg, nil
}

// authConfig is the gateway -auth-config the target's identities make;
// scripts/s3-parity.sh writes the same for CI's targets.
func (tg *target) authConfig() s3svc.AuthConfig {
	return s3svc.AuthConfig{
		Identities: []s3svc.AuthIdentity{
			{Name: "admin", AccessKeyID: tg.admin.key, SecretAccessKey: tg.admin.secret, Admin: true},
			{
				Name: "scoped", AccessKeyID: tg.scoped.key, SecretAccessKey: tg.scoped.secret,
				Read: []string{readBucket}, Write: []string{writeBucket},
			},
		},
		Sessions: &s3svc.AuthSessions{
			Issuer: tg.issuer, Key: base64.StdEncoding.EncodeToString(tg.sessionKey),
			Policies: map[string]json.RawMessage{basePolicy: json.RawMessage(
				`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["arn:aws:s3:::*","arn:aws:s3:::*/*"]}]}`,
			)},
		},
	}
}

// swappable serves the current gateway, which a restart replaces.
type swappable struct {
	h  http.Handler
	mu sync.RWMutex
}

func (s *swappable) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	h := s.h
	s.mu.RUnlock()
	h.ServeHTTP(w, r)
}

func (s *swappable) swap(t *testing.T, next func() (http.Handler, error)) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.h.(interface{ Close() error }); ok {
		_ = c.Close()
	}
	h, err := next()
	if err != nil {
		t.Fatalf("restarting the gateway: %v", err)
	}
	s.h = h
}

func (s *swappable) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.h.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}

// localhostURL names an httptest URL's host localhost, so virtual-hosted
// requests go to <bucket>.localhost.
func localhostURL(raw string) string {
	u, _ := url.Parse(raw)
	u.Host = "localhost:" + u.Port()
	return u.String()
}

// startTLSProxy puts the target behind a TLS reverse proxy in this process,
// keeping each request's Host, which its signature covers.
func (tg *target) startTLSProxy() error {
	up, err := url.Parse(tg.endpoint)
	if err != nil {
		return err
	}
	dialAddr := tg.dialAddr()
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(up)
			r.Out.Host = r.In.Host
		},
		Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, dialAddr)
		}},
		ErrorLog: nil,
	}
	srv := httptest.NewTLSServer(proxy)
	cleanups = append(cleanups, srv.Close)
	tg.tlsEndpoint = "https://localhost:" + mustPort(srv.URL)
	tr, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		return errors.New("httptest's TLS client has no *http.Transport")
	}
	tg.tlsConfig = &tls.Config{
		RootCAs:    tr.TLSClientConfig.RootCAs,
		MinVersion: tls.VersionTLS12,
	}
	return nil
}

func mustPort(raw string) string {
	u, _ := url.Parse(raw)
	return u.Port()
}

// dialAddr is where every connection to the target goes, whatever host the
// request names (bucket.localhost for virtual-hosted requests).
func (tg *target) dialAddr() string {
	u, _ := url.Parse(tg.endpoint)
	host := u.Hostname()
	if host == "localhost" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, u.Port())
}

// httpClient dials the target (or, for TLS, the proxy) for every host name.
func (tg *target) httpClient(useTLS bool) *http.Client {
	endpoint := tg.endpoint
	if useTLS {
		endpoint = tg.tlsEndpoint
	}
	u, _ := url.Parse(endpoint)
	addr := net.JoinHostPort("127.0.0.1", u.Port())
	if !useTLS {
		addr = tg.dialAddr()
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		MaxIdleConnsPerHost: 16,
	}
	if useTLS {
		cfg := tg.tlsConfig.Clone()
		cfg.ServerName = "example.com" // httptest's certificate names example.com and 127.0.0.1
		tr.TLSClientConfig = cfg
	}
	return &http.Client{Transport: tr, Timeout: 2 * time.Minute}
}

// clientOpts vary a client.
type clientOpts struct {
	tls         bool
	virtualHost bool
}

// client is an SDK client signing with c.
func (tg *target) client(t *testing.T, c creds, o clientOpts, more ...func(*s3.Options)) *s3.Client {
	t.Helper()
	endpoint := tg.endpoint
	if o.tls {
		endpoint = tg.tlsEndpoint
	}
	cfg := aws.Config{
		Region:           tg.region,
		Credentials:      credentials.NewStaticCredentialsProvider(c.key, c.secret, c.token),
		HTTPClient:       tg.httpClient(o.tls),
		Logger:           tg.logger(t),
		RetryMaxAttempts: 2,
		// What config.LoadDefaultConfig resolves to, which every SDK user
		// gets: a checksum on every upload that supports one (CRC32 unless
		// chosen), and every download validated against the one answered.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenSupported,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
	}
	return s3.NewFromConfig(cfg, append([]func(*s3.Options){func(so *s3.Options) {
		so.BaseEndpoint = aws.String(endpoint)
		so.UsePathStyle = !o.virtualHost
	}}, more...)...)
}

// logger fails a case on any SDK warning (an unverifiable checksum, for
// one) from the gateway; the oracle's are logged.
func (tg *target) logger(t *testing.T) logging.Logger {
	t.Helper()
	return logging.LoggerFunc(func(c logging.Classification, format string, v ...any) {
		if c != logging.Warn {
			return
		}
		if tg.name == "seaweedfs" {
			t.Logf("SDK warning (oracle): "+format, v...)
			return
		}
		t.Errorf("SDK warning: "+format, v...)
	})
}

// adminClient signs as the admin, over plain HTTP, path-style.
func (tg *target) adminClient(t *testing.T) *s3.Client {
	t.Helper()
	return tg.client(t, tg.admin, clientOpts{})
}

// waitReady waits for the target to answer ListBuckets after a restart.
func (tg *target) waitReady(t *testing.T) {
	t.Helper()
	c := tg.adminClient(t)
	deadline := time.Now().Add(90 * time.Second)
	for {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := c.ListBuckets(rctx, &s3.ListBucketsInput{})
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the target did not come back: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// oracleQuirk reports whether the target is the oracle, logging reason: a
// check SeaweedFS itself fails is skipped there alone, and the gateway must
// still pass it.
func (tg *target) oracleQuirk(t *testing.T, reason string) bool {
	t.Helper()
	if tg.name != "seaweedfs" {
		return false
	}
	t.Logf("skipped on SeaweedFS (oracle): %s", reason)
	return true
}

// oracleSkip skips a whole case on the oracle alone, with the reason
// SeaweedFS fails it; the gateway must still pass it.
func (tg *target) oracleSkip(t *testing.T, reason string) {
	t.Helper()
	if tg.name == "seaweedfs" {
		t.Skip("SeaweedFS (oracle): " + reason)
	}
}

// needAuth skips a case about refusals on a target that refuses nothing.
func (tg *target) needAuth(t *testing.T) {
	t.Helper()
	if !tg.auth {
		t.Skip("the target checks no signatures (S3_PARITY_AUTH=0)")
	}
}
