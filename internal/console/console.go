// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package console serves the localaws web console: a single-page app built
// from web/ (React and Cloudscape) into dist/ and embedded in the binary.
// It calls localaws's AWS APIs as any SDK does, so the server needs nothing
// from it but these files.
package console

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// Path is where the gateway serves the console.
const Path = "/_localaws/ui"

// dist holds the built console; in a tree where it has not been built it
// holds only .keep, and the console serves a page saying how to build it.
//
//go:embed all:dist
var dist embed.FS

// Handler serves the embedded console.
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
		if r.URL.Path == Path {
			http.Redirect(w, r, Path+"/", http.StatusMovedPermanently)
			return
		}
		if _, err := fs.Stat(fsys, "index.html"); err != nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(notBuilt)) //nolint:errcheck // a failed write to the client has nowhere to go
			return
		}
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, Path), "/")
		info, err := fs.Stat(fsys, name)
		switch {
		case name != "" && err == nil && !info.IsDir() && strings.HasPrefix(name, "assets/"):
			// Vite names assets by content hash, so they never change.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case name != "" && err == nil && !info.IsDir():
			w.Header().Set("Cache-Control", "no-cache")
		case strings.HasPrefix(name, "assets/"):
			http.NotFound(w, r)
			return
		default:
			// Any other path is a route of the app: it routes in the browser.
			name = "index.html"
			w.Header().Set("Cache-Control", "no-cache")
		}
		serveFile(w, r, fsys, name)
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
