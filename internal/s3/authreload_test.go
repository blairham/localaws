// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// signed is a ListBuckets request signed with the key pair, as of now.
func signed(t *testing.T, ak, sk string, now time.Time) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://s3.test/", http.NoBody)
	r.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	err := v4.NewSigner().SignHTTP(t.Context(), aws.Credentials{AccessKeyID: ak, SecretAccessKey: sk},
		r, "UNSIGNED-PAYLOAD", "s3", "us-east-1", now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func unsigned(t *testing.T) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://s3.test/", http.NoBody)
}

func identityConfig(ak, sk string) string {
	return `{"identities":[{"name":"` + ak + `","accessKeyId":"` + ak + `","secretAccessKey":"` + sk + `","admin":true}]}`
}

// authFixture is a ReloadingAuth on a config in a temporary directory, its
// lock under a data directory, with a clock the test moves.
type authFixture struct {
	t        *testing.T
	a        *ReloadingAuth
	now      time.Time
	path     string
	lockFile string
	optional bool
}

func newAuthFixture(t *testing.T, optional bool) *authFixture {
	t.Helper()
	dir := t.TempDir()
	return &authFixture{
		t: t, now: time.Now(), optional: optional,
		path: filepath.Join(dir, "secret", "auth.json"), lockFile: filepath.Join(dir, "data", LockFileName),
	}
}

// start makes (or, a restart, makes again) the ReloadingAuth.
func (f *authFixture) start() error {
	f.t.Helper()
	for _, d := range []string{filepath.Dir(f.path), filepath.Dir(f.lockFile)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.t.Fatal(err)
		}
	}
	a, err := NewReloadingAuth(f.path, f.lockFile, f.optional, ReloadInterval, nil)
	if err != nil {
		return err
	}
	a.clock = func() time.Time { return f.now }
	a.checked = f.now
	f.a = a
	return nil
}

func (f *authFixture) mustStart() {
	f.t.Helper()
	if err := f.start(); err != nil {
		f.t.Fatal(err)
	}
}

// write puts content in the config file, and lets the interval pass.
func (f *authFixture) write(content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.now = f.now.Add(ReloadInterval)
}

func (f *authFixture) remove() {
	f.t.Helper()
	if err := os.Remove(f.path); err != nil {
		f.t.Fatal(err)
	}
	f.now = f.now.Add(ReloadInterval)
}

// code is the S3 error code r is refused with, "" when it is let through.
func (f *authFixture) code(r *http.Request) string {
	f.t.Helper()
	_, err := f.a.Authenticate(r, f.now)
	var ae *AuthError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &ae):
		return ae.Code
	case errors.Is(err, ErrAnonymous):
		return "anonymous"
	}
	f.t.Fatalf("Authenticate: %v", err)
	return ""
}

func (f *authFixture) wantOpen(when string) {
	f.t.Helper()
	if got := f.code(unsigned(f.t)); got != "" || f.a.AuthState() != AuthStateOpen {
		f.t.Errorf("%s: unsigned refused %q, state %q; want open", when, got, f.a.AuthState())
	}
}

func (f *authFixture) wantClosed(when string) {
	f.t.Helper()
	if got := f.code(signed(f.t, "AKIAONE", "secret1", f.now)); got != codeAccessDenied ||
		!strings.HasPrefix(f.a.AuthState(), authStateClosed) {
		f.t.Errorf("%s: a known key got %q, state %q; want every request refused", when, got, f.a.AuthState())
	}
	if got := f.code(unsigned(f.t)); got != codeAccessDenied {
		f.t.Errorf("%s: unsigned got %q; want refused", when, got)
	}
}

const one = `{"identities":[{"name":"one","accessKeyId":"AKIAONE","secretAccessKey":"secret1","admin":true}]}`

// enable is -auth auto with a valid config loaded: verifying, and locked.
func (f *authFixture) enable() {
	f.t.Helper()
	f.mustStart()
	f.write(one)
	if got, want := f.a.AuthState(), AuthConfigState([]byte(one)); got != want {
		f.t.Fatalf("state %q, want %q", got, want)
	}
	if got := f.code(signed(f.t, "AKIAONE", "secret1", f.now)); got != "" {
		f.t.Fatalf("AKIAONE refused: %q", got)
	}
	if got := f.code(unsigned(f.t)); got == "" {
		f.t.Fatal("unsigned let through once configured")
	}
}

// Never configured, -auth auto is open: today's behavior.
func TestReloadingAuthNeverConfiguredIsOpen(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.mustStart()
	f.wantOpen("never configured")
	f.now = f.now.Add(ReloadInterval)
	f.wantOpen("never configured, later")
}

func TestReloadingAuthDeletedFileFailsClosed(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	f.remove()
	f.wantClosed("file deleted")
}

func TestReloadingAuthRestartWithoutFileFailsClosed(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	f.mustStart()
	f.wantClosed("restarted with the file gone")
}

// With the data directory lost (an emptyDir on a new node), the locked
// file beside the config still keeps S3 closed.
func TestReloadingAuthLockedSiblingFailsClosed(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.path), lockedSibling), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.lockFile); err != nil {
		t.Fatal(err)
	}
	f.mustStart()
	f.wantClosed("restarted with the data directory and the file gone, locked beside it")
}

func TestReloadingAuthInvalidFileFailsClosed(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	f.write(`{"identities": [`)
	f.wantClosed("invalid file")
	// And invalid at start, never configured: closed too.
	g := newAuthFixture(t, true)
	g.write(`{}`)
	g.mustStart()
	g.wantClosed("invalid at start")
}

// Only the explicit open reopens S3, and it clears the lock: a restart and
// a later missing file stay open.
func TestReloadingAuthExplicitOpen(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	f.write(`{"mode": "open"}`)
	f.wantOpen("explicit open")
	if _, err := os.Stat(f.lockFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock file is still there: %v", err)
	}
	f.remove()
	f.wantOpen("explicit open, then the file removed")
	f.mustStart()
	f.wantOpen("explicit open, then a restart")
	// A mode beside identities is not an open.
	f.write(`{"mode": "open", "identities": []}`)
	f.wantClosed("mode beside identities")
}

// Its config changes take effect without a restart.
func TestReloadingAuthFollowsChanges(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, true)
	f.enable()
	f.write(identityConfig("AKIATWO", "secret2"))
	if got := f.code(signed(t, "AKIAONE", "secret1", f.now)); got != "InvalidAccessKeyId" {
		t.Errorf("AKIAONE after its removal: %q", got)
	}
	if got := f.code(signed(t, "AKIATWO", "secret2", f.now)); got != "" {
		t.Errorf("AKIATWO refused: %q", got)
	}
	// Not looked at again before the interval has passed.
	if err := os.WriteFile(f.path, []byte(one), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.code(signed(t, "AKIATWO", "secret2", f.now)); got != "" {
		t.Errorf("AKIATWO refused before the interval passed: %q", got)
	}
}

// -auth sigv4: the file must be there and valid at start, it is never
// opened, and a missing file later fails closed.
func TestReloadingAuthRequired(t *testing.T) {
	t.Parallel()
	f := newAuthFixture(t, false)
	if err := f.start(); err == nil {
		t.Error("a missing file was accepted")
	}
	f.write(`{}`)
	if err := f.start(); err == nil {
		t.Error("a bad file was accepted")
	}
	f.write(`{"mode": "open"}`)
	if err := f.start(); err == nil {
		t.Error("an open file was accepted")
	}
	f.write(one)
	f.mustStart()
	f.write(`{"mode": "open"}`)
	f.wantClosed("-auth sigv4 told to open")
	f.write(one)
	f.remove()
	f.wantClosed("-auth sigv4 with the file gone")
}

// A Secret volume's update: the kubelet writes a new timestamped directory
// and swaps the ..data symlink the file's own symlink goes through.
func TestReloadingAuthFollowsSecretVolumeSwap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name, "auth.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, "..data_tmp")
		if err := os.Symlink(name, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
	}
	write("..v1", identityConfig("AKIAONE", "secret1"))
	if err := os.Symlink(filepath.Join("..data", "auth.json"), filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	a, err := NewReloadingAuth(filepath.Join(dir, "auth.json"), "", true, ReloadInterval, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.clock = func() time.Time { return now }
	a.checked = now
	write("..v2", identityConfig("AKIATWO", "secret2"))
	now = now.Add(ReloadInterval)
	if _, err := a.Authenticate(signed(t, "AKIATWO", "secret2", now), now); err != nil {
		t.Errorf("after the swap: %v", err)
	}
}
