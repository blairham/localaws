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

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
	return w
}

func TestConsoleServesTheApp(t *testing.T) {
	h := handler(built)
	cases := []struct {
		path, body, contentType, cache string
		status                         int
	}{
		{Path + "/", "<html>app</html>", "text/html", "no-cache", 200},
		{Path + "/index.html", "<html>app</html>", "text/html", "no-cache", 200},
		{Path + "/s3/buckets/my-bucket", "<html>app</html>", "text/html", "no-cache", 200}, // an app route
		{Path + "/logs/groups/%2Fapp%2Fapi", "<html>app</html>", "text/html", "no-cache", 200},
		{Path + "/assets/index-1.js", "console.log(1)", "text/javascript", "immutable", 200},
		{Path + "/assets/index-1.css", "body{}", "text/css", "immutable", 200},
		{Path + "/favicon.svg", "<svg/>", "image/svg+xml", "no-cache", 200},
		{Path + "/assets/missing.js", "", "", "", 404}, // a missing asset is not the app
	}
	for _, c := range cases {
		w := get(t, h, http.MethodGet, c.path)
		if w.Code != c.status {
			t.Errorf("GET %s = %d, want %d", c.path, w.Code, c.status)
			continue
		}
		if c.status != 200 {
			continue
		}
		if w.Body.String() != c.body ||
			!strings.HasPrefix(w.Header().Get("Content-Type"), c.contentType) ||
			!strings.Contains(w.Header().Get("Cache-Control"), c.cache) {
			t.Errorf("GET %s = %q (%s, %s)", c.path, w.Body, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
		}
	}
}

func TestConsoleRedirectsAndMethods(t *testing.T) {
	h := handler(built)
	if w := get(
		t,
		h,
		http.MethodGet,
		Path,
	); w.Code != http.StatusMovedPermanently ||
		w.Header().Get("Location") != Path+"/" {
		t.Fatalf("GET %s = %d to %q", Path, w.Code, w.Header().Get("Location"))
	}
	if w := get(t, h, http.MethodPost, Path+"/"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", w.Code)
	}
	if w := get(t, h, http.MethodHead, Path+"/"); w.Code != http.StatusOK {
		t.Fatalf("HEAD = %d", w.Code)
	}
}

func TestConsoleNotBuilt(t *testing.T) {
	h := handler(fstest.MapFS{".keep": {}})
	w := get(t, h, http.MethodGet, Path+"/s3/buckets")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "make ui build") {
		t.Fatalf("unbuilt console = %d %q", w.Code, w.Body)
	}
}

func TestEmbeddedConsole(t *testing.T) {
	// Built or not, the embedded console answers its root.
	if w := get(t, Handler(), http.MethodGet, Path+"/"); w.Code != http.StatusOK {
		t.Fatalf("embedded console = %d", w.Code)
	}
}
