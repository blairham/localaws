// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// do sends one unsigned request to s and returns the response.
func do(t *testing.T, s http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func mustStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body.String())
	}
}

func openDir(t *testing.T, dir string) *Service {
	t.Helper()
	s, err := Open(Options{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// files lists every regular file under dir, relative to it.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDiskStoreSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	s := openDir(t, dir)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt", ""), http.StatusOK)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt/dir/k.txt", "hello"), http.StatusOK)
	mustStatus(
		t,
		do(
			t,
			s,
			http.MethodPut,
			"/bkt?versioning",
			`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`,
		),
		http.StatusOK,
	)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt/v.txt", "one"), http.StatusOK)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt/v.txt", "two"), http.StatusOK)

	s2 := openDir(t, dir)
	w := do(t, s2, http.MethodGet, "/bkt/dir/k.txt", "")
	mustStatus(t, w, http.StatusOK)
	if w.Body.String() != "hello" {
		t.Fatalf("after reopen: %q", w.Body.String())
	}
	w = do(t, s2, http.MethodGet, "/bkt?versions", "")
	// dir/k.txt's null version, and v.txt's two.
	if strings.Count(w.Body.String(), "<Version>") != 3 {
		t.Fatalf("versions after reopen: %s", w.Body.String())
	}
	w = do(t, s2, http.MethodGet, "/bkt?versioning", "")
	if !strings.Contains(w.Body.String(), "<Status>Enabled</Status>") {
		t.Fatalf("versioning after reopen: %s", w.Body.String())
	}
}

// No key, however crafted, becomes a path: every file the store writes is
// under the data directory, named by a hash or an id.
func TestDiskStoreKeysNeverBecomePaths(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	s := openDir(t, dir)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt", ""), http.StatusOK)
	for _, key := range []string{"../../escape", "..%2F..%2Fescape", "a/../../../escape", "%00nul", "/abs/escape"} {
		w := do(t, s, http.MethodPut, "/bkt/"+key, "x")
		if w.Code != http.StatusOK && w.Code != http.StatusBadRequest {
			t.Fatalf("PUT %q = %d", key, w.Code)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "data" {
		t.Fatalf("the store wrote outside its directory: %v", entries)
	}
	for _, f := range files(t, dir) {
		if strings.Contains(f, "escape") || strings.Contains(f, "..") {
			t.Fatalf("a key named a file: %s", f)
		}
	}
	// A bucket name that is not one is refused before it can be a directory.
	for _, name := range []string{"..", "a..b", "UPPER"} {
		if w := do(t, s, http.MethodPut, "/"+name, ""); w.Code == http.StatusOK {
			t.Fatalf("bucket %q was created", name)
		}
	}
}

func TestDiskStoreDiscardClearsTheDirectory(t *testing.T) {
	dir := t.TempDir()
	s := openDir(t, dir)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt", ""), http.StatusOK)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt/k", "data"), http.StatusOK)
	mustStatus(t, do(t, s, http.MethodPost, "/bkt/up?uploads", ""), http.StatusOK)
	if err := s.Discard(); err != nil {
		t.Fatal(err)
	}
	if left := files(t, dir); len(left) != 0 {
		t.Fatalf("files left after Discard: %v", left)
	}
	mustStatus(t, do(t, openDir(t, dir), http.MethodGet, "/bkt/k", ""), http.StatusNotFound)
	mustStatus(t, do(t, s, http.MethodGet, "/bkt/k", ""), http.StatusNotFound)
}

// Writes go through tmp and a rename; a file left there by a crash is
// removed on open, and nothing refers to it.
func TestDiskStoreClearsUnfinishedWrites(t *testing.T) {
	dir := t.TempDir()
	openDir(t, dir)
	stray := filepath.Join(dir, "tmp", "w-crashed")
	if err := os.WriteFile(stray, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	openDir(t, dir)
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatalf("an unfinished write survived reopening: %v", err)
	}
}

// Overwriting and deleting free the bytes they replace.
func TestDiskStoreDropsReplacedBlobs(t *testing.T) {
	dir := t.TempDir()
	s := openDir(t, dir)
	mustStatus(t, do(t, s, http.MethodPut, "/bkt", ""), http.StatusOK)
	for range 3 {
		mustStatus(t, do(t, s, http.MethodPut, "/bkt/k", "again"), http.StatusOK)
	}
	blobs, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 1 {
		t.Fatalf("%d blobs for one object", len(blobs))
	}
	mustStatus(t, do(t, s, http.MethodDelete, "/bkt/k", ""), http.StatusNoContent)
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 {
		t.Fatalf("%d blobs after delete", len(blobs))
	}
}

func TestBadChecksumIsRefused(t *testing.T) {
	s := New()
	mustStatus(t, do(t, s, http.MethodPut, "/bkt", ""), http.StatusOK)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/bkt/k", strings.NewReader("data"))
	req.Header.Set("X-Amz-Checksum-Crc64nvme", "AAAAAAAAAAA=")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	mustStatus(t, w, http.StatusBadRequest)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/bkt/k", strings.NewReader("data"))
	req.Header.Set("X-Amz-Content-Sha256", strings.Repeat("0", 64))
	w = httptest.NewRecorder()
	s.ServeHTTP(w, req)
	mustStatus(t, w, http.StatusBadRequest)
	mustStatus(t, do(t, s, http.MethodGet, "/bkt/k", ""), http.StatusNotFound)
}
