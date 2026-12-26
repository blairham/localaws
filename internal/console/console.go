// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package console serves the localaws web console: a single-page app built
// from web/ (React and Cloudscape) into dist/ and embedded in the binary.
// It calls localaws's AWS APIs as any SDK does, so the server needs nothing
// from it but these files.
//
// The console lives at the root, http://localhost:4566/, and routes with
// the URL fragment (/#/s3/buckets), so the server only ever sees "/": a
// console route can never collide with an S3 path-style bucket. Its assets
// are under Path, which no bucket can be named.
package console

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// Path holds the console's assets; any other URL under it redirects to the
// console route of the same name, so links from before the console moved
// to the root keep working.
const Path = "/_localaws/ui"

// dist holds the built console; in a tree where it has not been built it
// holds only .keep, and the console serves a page saying how to build it.
//
//go:embed all:dist
var dist embed.FS

// IsPageLoad reports whether r is a browser opening the root: an unsigned
// GET of / that accepts HTML. SDKs and the CLI sign every request, so their
// GET / (S3's ListBuckets) never matches.
func IsPageLoad(r *http.Request) bool {
	if r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if r.Header.Get("Authorization") != "" {
		return false
	}
	q := r.URL.Query()
	if q.Has("X-Amz-Signature") || q.Has("X-Amz-Credential") {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Handler serves the embedded console: the page at / and the assets under
// Path.
func Handler() http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at build time; it is always there
	}
	return handler(sub)
}

func handler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		_, err := fs.Stat(fsys, "index.html")
		built := err == nil
		if r.URL.Path == "/" {
			if !built {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(notBuilt)) //nolint:errcheck // a failed write to the client has nowhere to go
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			serveFile(w, r, fsys, "index.html")
			return
		}
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, Path), "/")
		if info, err := fs.Stat(fsys, name); name != "index.html" && err == nil && !info.IsDir() {
			if strings.HasPrefix(name, "assets/") {
				// Vite names assets by content hash, so they never change.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			serveFile(w, r, fsys, name)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
		// An old console URL: send it to the same route at the root, keeping
		// its escaping (a log group /app/api is one segment, %2Fapp%2Fapi).
		route := strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), Path), "/")
		target := "/"
		if route != "" && route != "index.html" {
			target = "/#/" + route
		}
		// target is "/" or "/#/...", a fragment on this origin: never another host.
		http.Redirect(w, r, target, http.StatusMovedPermanently) //nolint:gosec // see above
	})
}

// serveFile serves one file by name, unlike http.ServeFileFS, which
// redirects any request for index.html to its directory.
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	f, err := fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close() //nolint:errcheck // read-only embedded file
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rs, ok := f.(interface {
		Read([]byte) (int, error)
		Seek(int64, int) (int64, error)
	})
	if !ok {
		http.Error(w, "unseekable file", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, name, info.ModTime(), rs)
}

const notBuilt = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>localaws console</title></head>
<body style="font-family: system-ui, sans-serif; max-width: 40em; margin: 4em auto; line-height: 1.5">
<h1>The console is not in this build</h1>
<p>This localaws binary was built without its web console. Build the console, then localaws:</p>
<pre style="background: #f2f3f3; padding: 1em">make ui build</pre>
<p>Release builds and the container image include it. The AWS APIs on this port work either way.</p>
</body></html>
`
