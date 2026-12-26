// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// rawHandler logs values unquoted, as a careless handler would, so the
// test sees what the gateway passes rather than what slog's own handlers
// make of it.
type rawHandler struct{ buf *bytes.Buffer }

func (h rawHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h rawHandler) WithAttrs([]slog.Attr) slog.Handler           { return h }
func (h rawHandler) WithGroup(string) slog.Handler                { return h }
func (h rawHandler) Handle(_ context.Context, r slog.Record) error {
	h.buf.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		h.buf.WriteString(" " + a.Key + "=" + a.Value.String())
		return true
	})
	h.buf.WriteString("\n")
	return nil
}

func TestRequestLogIsOneLine(t *testing.T) {
	var buf bytes.Buffer
	g := New([]string{svcS3}, "test", slog.New(rawHandler{&buf}))
	req := httptest.NewRequest(http.MethodGet, "/bucket/key", nil)
	req.URL.Path = "/bucket/a\nlevel=ERROR forged=yes"
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=test/20261226/us-east-1/evil\nservice/aws4_request, SignedHeaders=host, Signature=x")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if lines := strings.Count(strings.TrimSuffix(buf.String(), "\n"), "\n"); lines != 0 {
		t.Errorf("one request logged %d extra lines:\n%s", lines, buf.String())
	}
	if !strings.Contains(buf.String(), "service=unknown") {
		t.Errorf("an unknown signing service is logged as itself:\n%s", buf.String())
	}
}

func TestLogService(t *testing.T) {
	for in, want := range map[string]string{"s3": "s3", "lambda": "lambda", "glacier": "unknown", "s3\nx": "unknown"} {
		if got := logService(in); got != want {
			t.Errorf("logService(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnknownServiceReplyAndLog(t *testing.T) {
	var buf bytes.Buffer
	g := New([]string{svcS3}, "test", slog.New(rawHandler{&buf}))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=test/20261226/us-east-1/sqs/aws4_request, SignedHeaders=host, Signature=x")
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotImplemented || rec.Header().Get("Content-Type") != "application/json" ||
		!strings.Contains(rec.Body.String(), "does not emulate the sqs service") {
		t.Errorf("a request for a disabled service: %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if !strings.Contains(buf.String(), "status=501") || !strings.Contains(buf.String(), "service=sqs") {
		t.Errorf("request log = %q, want status=501 for sqs", buf.String())
	}
}

func TestUnknownServiceNameIsEscapedInTheReply(t *testing.T) {
	rec := httptest.NewRecorder()
	New([]string{svcS3}, "test", slog.New(rawHandler{&bytes.Buffer{}})).unknownService(rec, "evil\nservice=s3")
	var body struct{ Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body.Message, "\n") || !strings.Contains(body.Message, `evil\nservice=s3`) {
		t.Errorf("message = %q, want the line break escaped", body.Message)
	}
}
