// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

var built = fstest.MapFS{
	"index.html":         {Data: []byte("<html>app</html>")},
	"assets/index-1.js":  {Data: []byte("console.log(1)")},
	"assets/index-1.css": {Data: []byte("body{}")},
	"favicon.svg":        {Data: []byte("<svg/>")},
}

func request(t *testing.T, method, target string, header map[string]string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	return r
}

func serve(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, request(t, method, target, nil))
	return w
}

func TestIsPageLoad(t *testing.T) {
	html := "text/html,application/xhtml+xml,*/*;q=0.8"
	cases := []struct {
		header map[string]string
		name   string
		method string
		target string
		want   bool
	}{
		{
			name:   "browser opens the root",
			method: http.MethodGet,
			target: "/",
			header: map[string]string{"Accept": html},
			want:   true,
		},
		{
			name:   "HEAD from a browser",
			method: http.MethodHead,
			target: "/",
			header: map[string]string{"Accept": html},
			want:   true,
		},
		{name: "signed ListBuckets", method: http.MethodGet, target: "/", header: map[string]string{
			"Accept": html, "Authorization": "AWS4-HMAC-SHA256 Credential=x/20261226/us-east-1/s3/aws4_request",
		}},
		{
			name: "presigned", method: http.MethodGet, target: "/?X-Amz-Signature=abc&X-Amz-Credential=x",
			header: map[string]string{"Accept": html},
		},
		{name: "not HTML", method: http.MethodGet, target: "/", header: map[string]string{"Accept": "application/xml"}},
		{name: "no Accept (curl)", method: http.MethodGet, target: "/"},
		{name: "a bucket path", method: http.MethodGet, target: "/my-bucket", header: map[string]string{"Accept": html}},
		{name: "POST", method: http.MethodPost, target: "/", header: map[string]string{"Accept": html}},
	}
	for _, c := range cases {
		if got := IsPageLoad(request(t, c.method, c.target, c.header)); got != c.want {
			t.Errorf("%s: IsPageLoad = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestConsoleServesTheApp(t *testing.T) {
	h := handler(built)
	cases := []struct {
		path, body, contentType, cache string
	}{
		{"/", "<html>app</html>", "text/html", "no-cache"},
		{Path + "/assets/index-1.js", "console.log(1)", "text/javascript", "immutable"},
		{Path + "/assets/index-1.css", "body{}", "text/css", "immutable"},
		{Path + "/favicon.svg", "<svg/>", "image/svg+xml", "no-cache"},
	}
	for _, c := range cases {
		w := serve(t, h, http.MethodGet, c.path)
		if w.Code != http.StatusOK || w.Body.String() != c.body ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), c.contentType) ||
			!strings.Contains(w.Header().Get("Cache-Control"), c.cache) {
			t.Errorf(
				"GET %s = %d %q (%s, %s)",
				c.path,
				w.Code,
				w.Body,
				w.Header().Get("Content-Type"),
				w.Header().Get("Cache-Control"),
			)
		}
	}
	if w := serve(t, h, http.MethodGet, Path+"/assets/missing.js"); w.Code != http.StatusNotFound {
		t.Errorf("a missing asset = %d, want 404", w.Code)
	}
}

func TestOldConsoleURLsRedirect(t *testing.T) {
	h := handler(built)
	for path, want := range map[string]string{
		Path:                               "/",
		Path + "/":                         "/",
		Path + "/index.html":               "/",
		Path + "/s3/buckets":               "/#/s3/buckets",
		Path + "/logs/groups/%2Fapp%2Fapi": "/#/logs/groups/%2Fapp%2Fapi",
	} {
		w := serve(t, h, http.MethodGet, path)
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
			t.Errorf("GET %s = %d to %q, want a redirect to %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
}

func TestConsoleMethods(t *testing.T) {
	h := handler(built)
	if w := serve(t, h, http.MethodPost, "/"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", w.Code)
	}
	if w := serve(t, h, http.MethodHead, "/"); w.Code != http.StatusOK {
		t.Fatalf("HEAD = %d", w.Code)
	}
}

func TestConsoleNotBuilt(t *testing.T) {
	w := serve(t, handler(fstest.MapFS{".keep": {}}), http.MethodGet, "/")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "make ui build") {
		t.Fatalf("unbuilt console = %d %q", w.Code, w.Body)
	}
}

func TestEmbeddedConsole(t *testing.T) {
	// Built or not, the embedded console answers the root.
	if w := serve(t, Handler(), http.MethodGet, "/"); w.Code != http.StatusOK {
		t.Fatalf("embedded console = %d", w.Code)
	}
}
