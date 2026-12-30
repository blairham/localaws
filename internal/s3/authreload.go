// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ReloadingAuth is an Authenticator over an -auth-config file that it reads
// again when the file changes, so its identities, policies and session key
// change without a restart. A Kubernetes Secret mounted as a volume (never
// with subPath) is such a file: the kubelet swaps its contents in place. The
// file is looked at at most once per interval, on the next request (or
// AuthState) after it.
//
// Turning verification on is one-way: once a valid config has been loaded,
// S3 is locked, and nothing but an explicit {"mode": "open"} file (with
// optional set, -auth auto) unlocks it. While locked, a missing, unreadable
// or invalid file fails closed: every request is refused, and AuthState says
// why. The lock is kept three ways, so neither a restart nor a lost volume
// reopens S3 by absence: in memory, in a marker file under the data
// directory (lockFile, when there is one), and in a file named "locked"
// beside the config (which whoever writes the config keeps there, as a
// Secret's key).
//
// Never locked and optional, a missing file is open: every request is
// served, signed or not, as with no -auth. An invalid file fails closed
// whether or not S3 was locked.
type ReloadingAuth struct {
	checked  time.Time
	clock    func() time.Time
	cur      *authState
	log      *slog.Logger
	path     string
	lockFile string
	interval time.Duration
	mu       sync.Mutex
	optional bool
	locked   bool
}

// authState is the config in use: auth nil with refuse "" is open.
type authState struct {
	auth   Authenticator
	refuse string
	state  string
	raw    []byte
}

// AuthStateOpen is AuthState's answer while S3 serves every request.
const AuthStateOpen = "open"

// authStateClosed prefixes AuthState's answer while S3 refuses every
// request, followed by the reason.
const authStateClosed = "closed: "

// ReloadInterval is how often the gateway's ReloadingAuth looks at its file.
const ReloadInterval = 2 * time.Second

// LockFileName is the marker a ReloadingAuth keeps under the gateway's data
// directory while it is locked. S3's reset leaves it alone.
const LockFileName = "auth-locked"

// lockedSibling is the file beside the config that keeps S3 locked.
const lockedSibling = "locked"

// NewReloadingAuth reads path and returns its Authenticator. With optional
// (-auth auto) a missing file is open until S3 is locked; without it
// (-auth sigv4) the file must be there and valid now. lockFile, when not
// empty, is where the lock is kept across restarts.
func NewReloadingAuth(
	path, lockFile string,
	optional bool,
	interval time.Duration,
	log *slog.Logger,
) (*ReloadingAuth, error) {
	a := &ReloadingAuth{path: path, lockFile: lockFile, optional: optional, interval: interval, log: log, clock: time.Now}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if lockFile != "" {
		if _, err := os.Stat(lockFile); err == nil {
			a.locked = true
		}
	}
	a.cur = &authState{state: AuthStateOpen}
	a.reload()
	if !optional && a.cur.auth == nil {
		return nil, errors.New("auth config " + path + ": " + a.cur.refuse)
	}
	a.checked = a.clock()
	return a, nil
}

// AuthConfigState is AuthState's answer while the auth config raw is in use:
// "sha256:" and its hex SHA-256.
func AuthConfigState(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// AuthState says what S3 checks requests against: AuthStateOpen, the
// AuthConfigState of the file in use, or "closed: " and why every request is
// refused, so whoever writes the file can tell when a change is live.
func (a *ReloadingAuth) AuthState() string { return a.state().state }

// state is the config in use, read again from the file once interval has
// passed.
func (a *ReloadingAuth) state() *authState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if now := a.clock(); now.Sub(a.checked) >= a.interval {
		a.checked = now
		a.reload()
	}
	return a.cur
}

// isLocked reports whether S3 is locked, by any of the three guards.
func (a *ReloadingAuth) isLocked() bool {
	if a.locked {
		return true
	}
	_, err := os.Stat(filepath.Join(filepath.Dir(a.path), lockedSibling))
	return err == nil
}

// lock records that a valid config has been loaded.
func (a *ReloadingAuth) lock() {
	a.locked = true
	if a.lockFile == "" {
		return
	}
	if _, err := os.Stat(a.lockFile); err == nil {
		return
	}
	if err := os.WriteFile(
		a.lockFile,
		[]byte("S3 verifies requests: only an explicit open unlocks it\n"),
		0o600,
	); err != nil {
		a.log.Error("keeping the S3 auth lock", "path", a.lockFile, "err", err)
	}
}

// unlock is the explicit open.
func (a *ReloadingAuth) unlock() {
	a.locked = false
	if a.lockFile == "" {
		return
	}
	if err := os.Remove(a.lockFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.log.Error("removing the S3 auth lock", "path", a.lockFile, "err", err)
	}
}

// closed refuses every request, for reason.
func closed(reason string, raw []byte) *authState {
	return &authState{refuse: reason, raw: raw, state: authStateClosed + reason}
}

// reload reads the file again; a.mu is held.
func (a *ReloadingAuth) reload() {
	raw, err := os.ReadFile(a.path)
	var next *authState
	switch {
	case errors.Is(err, fs.ErrNotExist) && a.isLocked():
		next = closed("the auth config is gone, and S3 stays locked until an explicit open", nil)
	case errors.Is(err, fs.ErrNotExist) && a.optional:
		next = &authState{state: AuthStateOpen}
	case errors.Is(err, fs.ErrNotExist):
		next = closed("the auth config is missing", nil)
	case err != nil:
		next = closed("reading the auth config: "+err.Error(), nil)
	case a.cur.raw != nil && bytes.Equal(raw, a.cur.raw):
		return
	default:
		next = a.parse(raw)
	}
	if next.state != a.cur.state {
		if next.refuse != "" {
			a.log.Error("S3 refuses every request", "path", a.path, "reason", next.refuse)
		} else {
			a.log.Info("S3 auth config", "path", a.path, "state", next.state)
		}
	}
	a.cur = next
}

// parse is the state an auth config file stands for, locking or unlocking
// S3 as it says.
func (a *ReloadingAuth) parse(raw []byte) *authState {
	var marker struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(raw, &marker); err == nil && marker.Mode != "" {
		var rest map[string]json.RawMessage
		_ = json.Unmarshal(raw, &rest) //nolint:errcheck // it parsed as an object above
		switch {
		case marker.Mode != "open" || len(rest) != 1:
			return closed(`auth config: "mode" must be "open", alone`, raw)
		case !a.optional:
			return closed(`auth config: -auth sigv4 is never opened; {"mode": "open"} needs -auth auto`, raw)
		}
		a.unlock()
		return &authState{raw: raw, state: AuthStateOpen}
	}
	c, err := ParseAuthConfig(raw)
	if err != nil {
		return closed(err.Error(), raw)
	}
	auth, err := NewAuthenticator(c)
	if err != nil {
		return closed(err.Error(), raw)
	}
	a.lock()
	return &authState{auth: auth, raw: raw, state: AuthConfigState(raw)}
}

// Authenticate implements Authenticator with the config in use.
func (a *ReloadingAuth) Authenticate(r *http.Request, now time.Time) (Principal, error) {
	st := a.state()
	switch {
	case st.refuse != "":
		return nil, &AuthError{Code: codeAccessDenied, Message: "S3 refuses every request: " + st.refuse}
	case st.auth == nil:
		return openPrincipal{}, nil
	}
	return st.auth.Authenticate(r, now)
}

// openPrincipal is anyone, while S3 is open.
type openPrincipal struct{}

func (openPrincipal) Name() string { return "anonymous" }

func (openPrincipal) Allowed(string, string) bool { return true }
