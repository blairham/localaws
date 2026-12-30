// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"github.com/localcloud-io/localcloud-aws/eks/internal/output"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
)

// One S3 per cluster. When the cluster has the localaws add-on (its gateway
// Deployment, as awspack labels it, in LocalAWSNamespace), that gateway
// serves S3 and no S3 of ours runs. Each instance's auth config is a
// fragment, eks-<namespace>.json, in the add-on's s3-auth Secret, beside the
// add-on's own (localaws.json, the keys localaws hands out); auth.json is
// their merge, which the gateway (-auth auto) reads again when it changes.
// Writing it locks the gateway's S3: from then on it verifies every request,
// and a missing auth.json fails closed while "locked" is in the Secret. Only
// the last instance's uninstall opens it again, explicitly, with
// {"mode": "open"}.

const (
	// DefaultLocalAWSNamespace is where the localaws add-on runs unless the
	// S3 section names another.
	DefaultLocalAWSNamespace = "localcloud-aws"
	// LocalAWSAuthSecret is the add-on's Secret its gateway's S3 auth config
	// is in, mounted at its -auth-config's directory.
	LocalAWSAuthSecret = "s3-auth"
	localawsGateway    = "gateway"
	localawsPort       = 4566
	// localawsFragment is the add-on's own identities, its keys.
	localawsFragment = "localaws.json"
	// localawsAuth is the merged auth config the gateway reads.
	localawsAuth = "auth.json"
	// localawsLocked keeps the gateway's S3 locked while auth.json is
	// missing: its presence beside auth.json means closed, not open.
	localawsLocked = "locked"
	// localawsAnnotation, on an instance's s3-config Secret, names the
	// add-on's namespace its S3 is merged into.
	localawsAnnotation = "kind-aws/localaws-namespace"
	// localawsWait is how long a change to auth.json may take to be live:
	// the kubelet's sync of a mounted Secret, then the gateway's re-read.
	localawsWait = 4 * time.Minute
)

// openAuth is the explicit open: the gateway serves every request again.
var openAuth = []byte(`{"mode":"open"}` + "\n")

// localAWS is the cluster's localaws add-on, which serves its S3.
type localAWS struct {
	// reach opens a way to the add-on's gateway; nil is a port forward to
	// its pod. Tests replace it.
	reach     func(ctx context.Context) (endpoint string, stop func(), err error)
	Namespace string
}

// target is the add-on's gateway, as the forward dials it.
func (l *localAWS) target() string {
	return fmt.Sprintf("%s.%s.svc.cluster.local:%d", localawsGateway, l.Namespace, localawsPort)
}

// localawsSelector is the add-on's gateway pod, as awspack labels it. Its
// managed-by label is the pack's (localcloud) or, for the localaws add-on,
// the owner of the host that installed it (cluster-providers' owner label is
// the same key), so the selector leaves it out: the Deployment's name, its
// name label and the s3-auth Secret with localaws.json are what mark it.
const localawsSelector = "app.kubernetes.io/name=" + localawsGateway

// fragmentKey is an instance's fragment in the Secret.
func fragmentKey(ns string) string { return "eks-" + ns + ".json" }

// findLocalAWS is the localaws add-on in ns (empty: the default), and
// whether the cluster has one there. An add-on too old to share its S3 is an
// error: a second S3 would split the cluster's buckets.
func findLocalAWS(ctx context.Context, c *kube.Client, ns string) (*localAWS, bool, error) {
	if ns == "" {
		ns = DefaultLocalAWSNamespace
	}
	d, err := c.CS.AppsV1().Deployments(ns).Get(ctx, localawsGateway, metav1.GetOptions{})
	switch {
	// An identity that may not look there cannot share it either.
	case apierrors.IsNotFound(err), apierrors.IsForbidden(err):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case d.Labels["app.kubernetes.io/name"] != localawsGateway || d.Labels[managedByLabel] == "":
		return nil, false, nil
	}
	s, err := c.CS.CoreV1().Secrets(ns).Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, false, err
	}
	if err != nil || s.Data[localawsFragment] == nil {
		return nil, false, fmt.Errorf("the localaws add-on in namespace %s cannot share its S3 (no %s Secret with %s): "+
			"upgrade it, so that this cluster keeps one S3", ns, LocalAWSAuthSecret, localawsFragment)
	}
	return &localAWS{Namespace: ns}, true, nil
}

// mergeAuth is the auth config the gateway reads: localaws's own fragment
// first, then every instance's, in name order; their identities together,
// and their sessions, which must agree (one cluster has one session key).
func mergeAuth(data map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(data))
	for k := range data {
		if k == localawsFragment || (strings.HasPrefix(k, "eks-") && strings.HasSuffix(k, ".json")) {
			names = append(names, k)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		switch {
		case a == localawsFragment:
			return -1
		case b == localawsFragment:
			return 1
		}
		return strings.Compare(a, b)
	})
	merged := s3AuthConfig{Identities: []s3AuthIdentity{}}
	for _, n := range names {
		var frag s3AuthConfig
		if err := json.Unmarshal(data[n], &frag); err != nil {
			return nil, fmt.Errorf("the %s Secret's %s: %w", LocalAWSAuthSecret, n, err)
		}
		merged.Identities = append(merged.Identities, frag.Identities...)
		switch s := frag.Sessions; {
		case s == nil:
		case merged.Sessions == nil:
			merged.Sessions = &s3AuthSessions{Issuer: s.Issuer, Key: s.Key, Policies: map[string]json.RawMessage{}}
			for k, v := range s.Policies {
				merged.Sessions.Policies[k] = v
			}
		case s.Key != merged.Sessions.Key || s.Issuer != merged.Sessions.Issuer:
			return nil, fmt.Errorf("the %s Secret's %s verifies sessions with another key than the others: "+
				"one cluster has one Pod Identity session key", LocalAWSAuthSecret, n)
		default:
			for k, v := range s.Policies {
				merged.Sessions.Policies[k] = v
			}
		}
	}
	return json.MarshalIndent(merged, "", "  ")
}

// authState is the gateway's s3Auth health answer for an auth config.
func authState(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// updateAuthSecret changes the add-on's Secret's data with edit, retrying
// on a conflict with another writer, and returns the data written.
func (l *localAWS) updateAuthSecret(ctx context.Context, c *kube.Client, edit func(map[string][]byte) error) (
	map[string][]byte, error,
) {
	var data map[string][]byte
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		s, err := c.CS.CoreV1().Secrets(l.Namespace).Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		if eerr := edit(s.Data); eerr != nil {
			return eerr
		}
		data = s.Data
		_, err = c.CS.CoreV1().Secrets(l.Namespace).Update(ctx, s, metav1.UpdateOptions{FieldManager: kube.FieldManager})
		return err
	})
	return data, err
}

// attach merges an instance's auth config into the add-on's, makes sure its
// gateway serves S3, and waits for the merge to be live there.
func (l *localAWS) attach(ctx context.Context, w io.Writer, c *kube.Client, ns string, auth []byte) error {
	data, err := l.updateAuthSecret(ctx, c, func(d map[string][]byte) error {
		d[fragmentKey(ns)] = auth
		merged, err := mergeAuth(d)
		if err != nil {
			return err
		}
		d[localawsAuth] = merged
		d[localawsLocked] = []byte("kind-aws: S3 stays verified until the last instance's uninstall opens it\n")
		return nil
	})
	if err != nil {
		return fmt.Errorf("sharing S3 with the localaws add-on in namespace %s: %w", l.Namespace, err)
	}
	output.Progress(w, "  S3 is the localaws add-on's, in namespace %s", l.Namespace)
	return l.whenLive(ctx, c, authState(data[localawsAuth]), true)
}

// detach removes an instance's auth config from the add-on's. The last one
// out opens the gateway's S3 explicitly, and removes its fragment only once
// the gateway is open: until then a missing auth.json would fail closed.
func (l *localAWS) detach(ctx context.Context, w io.Writer, c *kube.Client, ns string) error {
	s, err := c.CS.CoreV1().Secrets(l.Namespace).Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ok := s.Data[fragmentKey(ns)]; !ok {
		return nil
	}
	others := slices.ContainsFunc(keysOf(s.Data), func(k string) bool {
		return k != fragmentKey(ns) && strings.HasPrefix(k, "eks-") && strings.HasSuffix(k, ".json")
	})
	if others {
		data, uerr := l.updateAuthSecret(ctx, c, func(d map[string][]byte) error {
			delete(d, fragmentKey(ns))
			merged, merr := mergeAuth(d)
			d[localawsAuth] = merged
			return merr
		})
		if uerr != nil {
			return uerr
		}
		output.Progress(w, "  removed this instance's S3 identities from the localaws add-on's")
		return l.whenLive(ctx, c, authState(data[localawsAuth]), false)
	}
	if _, oerr := l.updateAuthSecret(ctx, c, func(d map[string][]byte) error {
		d[localawsAuth] = openAuth
		delete(d, localawsLocked)
		return nil
	}); oerr != nil {
		return oerr
	}
	if werr := l.whenLive(ctx, c, "open", false); werr != nil {
		return werr
	}
	if _, rerr := l.updateAuthSecret(ctx, c, func(d map[string][]byte) error {
		delete(d, fragmentKey(ns))
		return nil
	}); rerr != nil {
		return rerr
	}
	output.Progress(w, "  the localaws add-on's S3 serves every request again")
	return nil
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// whenLive waits, through a port forward to the add-on's gateway, until its
// S3 checks requests against state, turning S3 on first when enable.
func (l *localAWS) whenLive(ctx context.Context, c *kube.Client, state string, enable bool) error {
	reach := l.reach
	if reach == nil {
		reach = func(ctx context.Context) (string, func(), error) {
			return forwardToPod(ctx, c, l.Namespace, localawsSelector, localawsPort)
		}
	}
	endpoint, stop, err := reach(ctx)
	if err != nil {
		return fmt.Errorf("reaching the localaws add-on's gateway: %w", err)
	}
	defer stop()
	if enable {
		if err := enableS3(ctx, endpoint); err != nil {
			return err
		}
	}
	return waitS3Auth(ctx, endpoint, state, localawsWait)
}

// gatewayHealth is the part of the gateway's GET /_localaws/health read here.
type gatewayHealth struct {
	Services map[string]string `json:"services"`
	S3Auth   string            `json:"s3Auth"`
}

func health(ctx context.Context, endpoint string) (gatewayHealth, error) {
	var h gatewayHealth
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/_localaws/health", http.NoBody)
	if err != nil {
		return h, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return h, err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // read to the end below
	if resp.StatusCode != http.StatusOK {
		return h, fmt.Errorf("the gateway's health: %s", resp.Status)
	}
	err = json.NewDecoder(resp.Body).Decode(&h)
	return h, err
}

// enableS3 turns S3 on in the gateway at endpoint, when it is off: the
// add-on may run without it.
func enableS3(ctx context.Context, endpoint string) error {
	h, err := health(ctx, endpoint)
	if err != nil {
		return err
	}
	if h.Services["s3"] == "running" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/_localaws/services",
		bytes.NewReader([]byte(`{"enable":["s3"]}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() //nolint:errcheck // only the status matters
	if resp.StatusCode != http.StatusOK {
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return errors.Join(
			fmt.Errorf("turning S3 on in the localaws gateway: %s %s", resp.Status, bytes.TrimSpace(body)), rerr,
		)
	}
	return nil
}

// errNoReload is a gateway whose health says nothing of its S3 auth: one
// that does not read an auth config again (no -auth sigv4 or auto).
var errNoReload = errors.New("the gateway does not report its S3 auth config (s3Auth in its health): " +
	"it needs -auth auto and the s3-auth Secret mounted, which an upgrade of the localaws add-on gives it")

// waitS3Auth polls the gateway at endpoint until its S3 checks requests
// against state ("open", or authState of the config written).
func waitS3Auth(ctx context.Context, endpoint, state string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last string
	var lastErr error
	for {
		h, err := health(ctx, endpoint)
		switch {
		case err == nil && h.S3Auth == "":
			return errNoReload
		case err == nil && h.S3Auth == state:
			return nil
		case err == nil:
			last = h.S3Auth
		default:
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the gateway's S3 never took up its auth config (want %s, last %q): %w",
				state, last, errors.Join(ctx.Err(), lastErr))
		case <-time.After(time.Second):
		}
	}
}
