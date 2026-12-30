// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/localcloud-io/localcloud-aws/eks/kube"
)

const localawsTestFragment = `{"identities":[{"name":"localaws","accessKeyId":"test","secretAccessKey":"test","admin":true}]}`

// localawsObjects are a localaws add-on as awspack makes it, in ns.
func localawsObjects(ns string, withSecret bool) []runtimeObject {
	objs := []runtimeObject{&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: localawsGateway, Namespace: ns,
		Labels: map[string]string{"app.kubernetes.io/name": "gateway", managedByLabel: "localcloud"},
	}}}
	if withSecret {
		objs = append(objs, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: LocalAWSAuthSecret, Namespace: ns},
			Data:       map[string][]byte{localawsFragment: []byte(localawsTestFragment)},
		})
	}
	return objs
}

// The add-on is found in its namespace (the default, or the one the S3
// section names) by its gateway's labels; one too old to share its S3 is
// refused rather than doubled; anything else is no add-on.
func TestFindLocalAWS(t *testing.T) {
	ctx := t.Context()
	c := &kube.Client{CS: fake.NewClientset(localawsObjects(DefaultLocalAWSNamespace, true)...)}
	if la, ok, err := findLocalAWS(ctx, c, ""); err != nil || !ok || la.Namespace != DefaultLocalAWSNamespace {
		t.Errorf("default namespace: %+v %v %v", la, ok, err)
	}
	if _, ok, err := findLocalAWS(ctx, c, "elsewhere"); err != nil || ok {
		t.Errorf("another namespace: %v %v", ok, err)
	}
	c = &kube.Client{CS: fake.NewClientset(localawsObjects("aws", true)...)}
	if la, ok, err := findLocalAWS(ctx, c, "aws"); err != nil || !ok ||
		la.target() != "gateway.aws.svc.cluster.local:4566" {
		t.Errorf("named namespace: %+v %v %v", la, ok, err)
	}
	// The localaws add-on labels its objects managed-by its host's owner,
	// cluster-providers' owner label, rather than the pack's localcloud.
	owned := localawsObjects(DefaultLocalAWSNamespace, true)
	owned[0].(*appsv1.Deployment).Labels[managedByLabel] = "kind-compose" //nolint:forcetypeassert // made above
	c = &kube.Client{CS: fake.NewClientset(owned...)}
	if _, ok, err := findLocalAWS(ctx, c, ""); err != nil || !ok {
		t.Errorf("the add-on installed by a host: %v %v", ok, err)
	}
	c = &kube.Client{CS: fake.NewClientset(localawsObjects(DefaultLocalAWSNamespace, false)...)}
	if _, _, err := findLocalAWS(ctx, c, ""); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Errorf("an add-on without the Secret: %v", err)
	}
	c = &kube.Client{CS: fake.NewClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: localawsGateway, Namespace: DefaultLocalAWSNamespace,
	}})}
	if _, ok, err := findLocalAWS(ctx, c, ""); err != nil || ok {
		t.Errorf("a gateway Deployment that is not the add-on's: %v %v", ok, err)
	}
}

// The merge is localaws's identities first, then each instance's in
// order, with the one session key; two keys are refused.
func TestMergeAuth(t *testing.T) {
	a, err := instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s3Auth(testAdmin, nil, testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeAuth(map[string][]byte{
		"eks-team-a.json": a, "eks-kind-aws.json": b, localawsFragment: []byte(localawsTestFragment),
		localawsAuth: []byte("ignored"), localawsLocked: []byte("x"),
	})
	if err != nil {
		t.Fatal(err)
	}
	goldenFile(t, "s3-auth-merged.golden.json", append(slices.Clone(merged), '\n'))
	var got s3AuthConfig
	if uerr := json.Unmarshal(merged, &got); uerr != nil {
		t.Fatal(uerr)
	}
	names := make([]string, 0, len(got.Identities))
	for _, id := range got.Identities {
		names = append(names, id.Name)
	}
	if want := []string{"localaws", s3AdminName, s3AdminName, "app.api", "app.none"}; !slices.Equal(names, want) {
		t.Errorf("identities %v, want %v", names, want)
	}
	if got.Sessions == nil || got.Sessions.Key != testSessionKey {
		t.Errorf("sessions %+v", got.Sessions)
	}
	other, err := s3Auth(testAdmin, nil, "b3RoZXIta2V5LW90aGVyLWtleS1vdGhlci1rZXktMzI=")
	if err != nil {
		t.Fatal(err)
	}
	if _, merr := mergeAuth(map[string][]byte{"eks-a.json": a, "eks-b.json": other}); merr == nil {
		t.Error("two session keys were merged")
	}
	// localaws alone: its identities, no sessions.
	alone, err := mergeAuth(map[string][]byte{localawsFragment: []byte(localawsTestFragment)})
	if err != nil || !strings.Contains(string(alone), `"test"`) || strings.Contains(string(alone), "sessions") {
		t.Errorf("localaws alone: %s %v", alone, err)
	}
}

// fakeGateway is the localaws gateway (or the S3 stand-in) as eks talks to
// it: its health, with s3Auth following the auth.json the cluster's Secret
// holds as the kubelet and the gateway's reload would, its services, and
// enough of S3 to create and list buckets, for the admin only.
type fakeGateway struct {
	t       *testing.T
	c       *kube.Client
	ns      string
	admin   string
	buckets []string
	mu      sync.Mutex
	s3On    bool
	opened  bool
}

func (g *fakeGateway) state(ctx context.Context) string {
	s, err := g.c.CS.CoreV1().Secrets(g.ns).Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
	if err != nil {
		g.t.Errorf("the fake gateway reads its Secret: %v", err)
		return ""
	}
	raw, ok := s.Data[localawsAuth]
	switch {
	case bytes.Equal(raw, openAuth):
		g.opened = true
		return "open"
	case !ok && s.Data[localawsLocked] != nil:
		return "closed: the auth config is gone"
	case !ok:
		return "open"
	}
	return authState(raw)
}

func (g *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.URL.Path == "/_localaws/health":
		svc := map[string]string{"s3": "disabled"}
		if g.s3On {
			svc["s3"] = "running"
		}
		_ = json.NewEncoder(w).
			Encode(map[string]any{"services": svc, "s3Auth": g.state(r.Context())})
	//nolint:errcheck // test
	case r.URL.Path == "/_localaws/services" && r.Method == http.MethodPost:
		b, _ := io.ReadAll(r.Body) //nolint:errcheck // test
		if string(b) != `{"enable":["s3"]}` {
			g.t.Errorf("services: %s", b)
		}
		g.s3On = true
		_, _ = io.WriteString(w, `{}`) //nolint:errcheck // test
	case !strings.Contains(r.Header.Get("Authorization"), "Credential="+g.admin+"/"):
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`) //nolint:errcheck // test
	case r.Method == http.MethodPut && strings.Count(r.URL.Path, "/") == 1:
		b := strings.TrimPrefix(r.URL.Path, "/")
		if slices.Contains(g.buckets, b) {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `<Error><Code>BucketAlreadyOwnedByYou</Code></Error>`) //nolint:errcheck // test
			return
		}
		g.buckets = append(g.buckets, b)
	case r.Method == http.MethodGet && r.URL.Path == "/":
		type bucket struct {
			Name string `xml:"Name"`
		}
		out := struct {
			XMLName xml.Name `xml:"ListAllMyBucketsResult"`
			Buckets []bucket `xml:"Buckets>Bucket"`
		}{}
		for _, b := range g.buckets {
			out.Buckets = append(out.Buckets, bucket{b})
		}
		_ = xml.NewEncoder(w).Encode(out) //nolint:errcheck // test
	default:
		g.t.Errorf("the fake gateway got %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func (g *fakeGateway) localAWS(endpoint string) *localAWS {
	return &localAWS{Namespace: g.ns, reach: func(context.Context) (string, func(), error) {
		return endpoint, func() {}, nil
	}}
}

// Attaching merges the instance's auth config into the add-on's Secret,
// locks it, turns the gateway's S3 on and waits for the merge; detaching
// the last instance opens S3 explicitly before its fragment goes, and
// detaching any other leaves it locked with the rest.
func TestAttachAndDetach(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset(localawsObjects("aws", true)...)
	c := &kube.Client{CS: cs}
	g := &fakeGateway{t: t, c: c, ns: "aws"}
	srv := httptest.NewServer(g)
	defer srv.Close()
	la := g.localAWS(srv.URL)

	a, err := instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s3Auth(testAdmin, nil, testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	if aerr := la.attach(ctx, io.Discard, c, "team-a", a); aerr != nil {
		t.Fatal(aerr)
	}
	if aerr := la.attach(ctx, io.Discard, c, Namespace, b); aerr != nil {
		t.Fatal(aerr)
	}
	data := func() map[string][]byte {
		t.Helper()
		s, gerr := cs.CoreV1().Secrets("aws").Get(ctx, LocalAWSAuthSecret, metav1.GetOptions{})
		if gerr != nil {
			t.Fatal(gerr)
		}
		return s.Data
	}
	d := data()
	if !g.s3On || d[localawsLocked] == nil || !bytes.Equal(d["eks-team-a.json"], a) ||
		!bytes.Equal(d["eks-kind-aws.json"], b) || string(d[localawsFragment]) != localawsTestFragment {
		t.Fatalf("after attaching: s3 on %v, data %v", g.s3On, keysOf(d))
	}
	want, err := mergeAuth(d)
	if err != nil || !bytes.Equal(d[localawsAuth], want) {
		t.Errorf("auth.json is not the merge: %v", err)
	}

	if err := la.detach(ctx, io.Discard, c, "team-a"); err != nil {
		t.Fatal(err)
	}
	d = data()
	if d["eks-team-a.json"] != nil || d[localawsLocked] == nil || g.opened ||
		strings.Contains(string(d[localawsAuth]), "app.api") {
		t.Errorf("after detaching one of two: data %v, opened %v", keysOf(d), g.opened)
	}
	if err := la.detach(ctx, io.Discard, c, Namespace); err != nil {
		t.Fatal(err)
	}
	d = data()
	if !g.opened || !bytes.Equal(d[localawsAuth], openAuth) || d[localawsLocked] != nil ||
		d["eks-kind-aws.json"] != nil || string(d[localawsFragment]) != localawsTestFragment {
		t.Errorf("after detaching the last: data %v, opened %v", keysOf(d), g.opened)
	}
	// Detaching again, or an instance never attached, changes nothing.
	if err := la.detach(ctx, io.Discard, c, "never"); err != nil {
		t.Error(err)
	}
}

// The last instance out opens S3 before its fragment goes: the gateway is
// never left locked without an auth config, or open while one is meant.
func TestDetachOpensBeforeRemoving(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset(localawsObjects("aws", true)...)
	c := &kube.Client{CS: cs}
	g := &fakeGateway{t: t, c: c, ns: "aws"}
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_localaws/health" {
			s, _ := cs.CoreV1().
				Secrets("aws").
				Get(r.Context(), LocalAWSAuthSecret, metav1.GetOptions{})
				//nolint:errcheck // test
			_, frag := s.Data["eks-team-a.json"]
			seen = append(seen, g.state(r.Context())+" fragment="+map[bool]string{true: "yes", false: "no"}[frag])
		}
		g.ServeHTTP(w, r)
	}))
	defer srv.Close()
	la := g.localAWS(srv.URL)
	a, err := instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := la.attach(ctx, io.Discard, c, "team-a", a); err != nil {
		t.Fatal(err)
	}
	seen = nil
	if err := la.detach(ctx, io.Discard, c, "team-a"); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 || seen[len(seen)-1] != "open fragment=yes" {
		t.Errorf("the gateway saw %v: want open while the fragment was still there", seen)
	}
}

// Buckets are created through the S3 API with the admin's keys once the S3
// checks requests against the auth config written, idempotently, and
// listed after.
func TestEnsureBuckets(t *testing.T) {
	ctx := t.Context()
	cs := fake.NewClientset(localawsObjects("aws", true)...)
	c := &kube.Client{CS: cs}
	g := &fakeGateway{t: t, c: c, ns: "aws", admin: testAdmin.AccessKeyID, buckets: []string{"logs"}}
	srv := httptest.NewServer(g)
	defer srv.Close()
	if err := ensureBuckets(
		ctx,
		srv.URL,
		"open",
		"eu-west-1",
		testAdmin,
		[]string{"logs", "data"},
		time.Minute,
	); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.buckets, []string{"logs", "data"}) {
		t.Errorf("buckets %v", g.buckets)
	}
	// Other keys are refused.
	other := testAdmin
	other.AccessKeyID = "AKIAOTHER"
	if err := ensureBuckets(ctx, srv.URL, "open", "eu-west-1", other, []string{"more"}, time.Minute); err == nil {
		t.Error("buckets created with keys the S3 refuses")
	}
	// A config not yet live is waited for, up to the timeout.
	err := ensureBuckets(ctx, srv.URL, "sha256:never", "eu-west-1", testAdmin, []string{"x"}, 1500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "never took up") {
		t.Errorf("a config never live: %v", err)
	}
}

// A gateway that does not report its auth state cannot be shared: eks says
// so at once rather than waiting.
func TestWaitS3AuthNeedsAReloadingGateway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"services":{"s3":"running"}}`) //nolint:errcheck // test
	}))
	defer srv.Close()
	if err := waitS3Auth(
		t.Context(),
		srv.URL,
		"open",
		time.Minute,
	); err != errNoReload { //nolint:errorlint // the sentinel itself
		t.Errorf("waitS3Auth = %v", err)
	}
}

// Uninstall takes an attached instance out of the add-on's S3, and leaves
// alone one that serves its own.
func TestDetachS3ReadsTheInstance(t *testing.T) {
	ctx := t.Context()
	own := &kube.Client{
		CS: fake.NewClientset(gatewayObjects(Instance{Namespace: "team-a"}, s3TestFile().S3, []byte("{}"))...),
	}
	if err := detachS3(ctx, io.Discard, own, "team-a"); err != nil {
		t.Errorf("an instance with its own S3: %v", err)
	}
	if err := detachS3(ctx, io.Discard, own, "nothing-here"); err != nil {
		t.Errorf("no instance: %v", err)
	}
}
