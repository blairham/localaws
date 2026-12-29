// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/blairham/localiam/policy"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
)

func s3TestFile() *config.File {
	const role = "arn:aws:iam::111122223333:role/r"
	return &config.File{
		Region: "eu-west-1",
		S3:     &config.S3{Buckets: []string{"logs", "data"}, Port: 9000, Storage: "1Gi", Image: "localcloud-aws:test"},
		PodIdentity: []config.Association{
			{Namespace: "app", ServiceAccount: "api", RoleARN: role, S3: &config.S3Access{
				Read: []string{"logs"}, Write: []string{"data"},
			}},
			{Namespace: "app", ServiceAccount: "none", RoleARN: role},
		},
	}
}

func s3TestKeys() iamKeys {
	return iamKeys{
		"app/api":  {AccessKeyID: "AKIAAPI", SecretAccessKey: "sa"},
		"app/none": {AccessKeyID: "AKIANONE", SecretAccessKey: "sn"},
	}
}

var testAdmin = podidentity.Keys{AccessKeyID: "KINDAWSADMINtest", SecretAccessKey: "adminsecret"}

// goldenFile compares got with testdata/name, rewriting it when
// UPDATE_GOLDEN is set.
func goldenFile(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // the test's own golden file
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("%s changed (UPDATE_GOLDEN=1 rewrites it):\n%s", path, got)
	}
}

// A services instance's auth config: its admin, every association's static
// keys allowed its grants, and the sessions on a kind-aws cluster.
func TestInstanceAuthIsGolden(t *testing.T) {
	b, err := instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	goldenFile(t, "s3-auth-instance.golden.json", append(b, '\n'))
	b, err = instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), "")
	if err != nil {
		t.Fatal(err)
	}
	var c s3AuthConfig
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.Sessions != nil || len(c.Identities) != 3 {
		t.Errorf("without a session key: %d identities, sessions %+v", len(c.Identities), c.Sessions)
	}
}

// identityDocs are an auth config identity's policy documents, parsed by
// localiam as the gateway parses them: admin allows every S3 action.
func identityDocs(t *testing.T, id s3AuthIdentity) []*policy.Document {
	t.Helper()
	var raw []byte
	switch {
	case id.Admin:
		raw = []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["*"]}]}`)
	case len(id.Policy) > 0:
		raw = id.Policy
	default:
		t.Fatalf("identity %s allows nothing at all", id.Name)
	}
	d, err := policy.ParseDocument(raw)
	if err != nil {
		t.Fatalf("identity %s: %v", id.Name, err)
	}
	return []*policy.Document{d}
}

// Each static key is allowed exactly what kind-aws's SeaweedFS allowed it
// (s3Actions: Read and List on its read and write buckets, Write on its
// write buckets): read gets and lists, write also puts and deletes, nothing
// on any other bucket and no bucket administration; no grants, nothing. The
// sessions' base allows every S3 action, as SeaweedFS's did.
func TestGrantsBecomeExactlyKindAWSsPolicies(t *testing.T) {
	b, err := instanceAuth(s3TestFile(), testAdmin, s3TestKeys(), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	var c s3AuthConfig
	if uerr := json.Unmarshal(b, &c); uerr != nil {
		t.Fatal(uerr)
	}
	byName := map[string][]*policy.Document{}
	for _, id := range c.Identities {
		byName[id.Name] = identityDocs(t, id)
	}
	type check struct {
		action, resource string
		want             bool
	}
	read := func(b string) []check {
		return []check{
			{"s3:GetObject", "arn:aws:s3:::" + b + "/k", true},
			{"s3:GetObjectTagging", "arn:aws:s3:::" + b + "/k", true},
			{"s3:ListBucket", "arn:aws:s3:::" + b, true},
			{"s3:ListBucketVersions", "arn:aws:s3:::" + b, true},
		}
	}
	write := func(b string, want bool) []check {
		return []check{
			{"s3:PutObject", "arn:aws:s3:::" + b + "/k", want},
			{"s3:DeleteObject", "arn:aws:s3:::" + b + "/k", want},
			{"s3:AbortMultipartUpload", "arn:aws:s3:::" + b + "/k", want},
		}
	}
	never := []check{
		{"s3:GetObject", "arn:aws:s3:::other/k", false},
		{"s3:ListBucket", "arn:aws:s3:::other", false},
		{"s3:PutObject", "arn:aws:s3:::other/k", false},
		{"s3:CreateBucket", "arn:aws:s3:::data", false},
		{"s3:DeleteBucket", "arn:aws:s3:::data", false},
		{"s3:PutBucketPolicy", "arn:aws:s3:::data", false},
		{"s3:ListAllMyBuckets", "*", false},
	}
	api := slices.Concat(read("logs"), read("data"), write("data", true), write("logs", false), never)
	none := slices.Concat(never, write("data", false))
	for _, ch := range read("data") {
		none = append(none, check{ch.action, ch.resource, false})
	}
	for name, checks := range map[string][]check{"app.api": api, "app.none": none} {
		docs, ok := byName[name]
		if !ok {
			t.Fatalf("no identity %s", name)
		}
		for _, ch := range checks {
			if got := policy.Evaluate(ch.action, ch.resource, docs...) == policy.Allow; got != ch.want {
				t.Errorf("%s %s on %s: allowed %v, want %v", name, ch.action, ch.resource, got, ch.want)
			}
		}
	}
	for _, ch := range []check{{"s3:CreateBucket", "arn:aws:s3:::any", true}, {"s3:ListAllMyBuckets", "*", true}} {
		if policy.Evaluate(ch.action, ch.resource, byName[s3AdminName]...) != policy.Allow {
			t.Errorf("the admin may not %s", ch.action)
		}
	}
	// A session of app/api: the base and its session policy, intersected.
	base, err := policy.ParseDocument(c.Sessions.Policies[podidentity.BasePolicy])
	if err != nil {
		t.Fatal(err)
	}
	spol, err := podidentity.SessionPolicy(s3TestFile().PodIdentity[0].S3)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := policy.ParseDocument([]byte(spol))
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range api {
		got := policy.Authorize(ch.action, ch.resource, []*policy.Document{base}, []*policy.Document{sd}) == policy.Allow
		if got != ch.want {
			t.Errorf("a session: %s on %s allowed %v, want %v", ch.action, ch.resource, got, ch.want)
		}
	}
	if c.Sessions.Issuer != podidentity.SessionIssuer || c.Sessions.Key != testSessionKey {
		t.Errorf("sessions %+v", c.Sessions)
	}
}

// An instance's S3 is in its namespace and fits its cluster: the gateway
// image (never moved under the Docker Hub mirror), its storage class and
// scheduling, no load balancer class, the auth config mounted as a
// directory. A kind-aws cluster's is published through its own class.
func TestGatewayFitsTheInstance(t *testing.T) {
	in := Instance{
		Namespace: "team-a", ImageRegistry: "mirror/hub.io", StorageClass: "gp3",
		NodeSelector: map[string]string{"pool": "data"},
		Tolerations:  []corev1.Toleration{{Key: "data", Operator: corev1.TolerationOpExists}},
	}
	s := s3TestFile().S3
	for _, o := range gatewayObjects(in, s, []byte("{}")) {
		m, ok := o.(metav1.Object)
		if !ok {
			t.Fatalf("unexpected %T", o)
		}
		if m.GetNamespace() != "team-a" || !slices.Contains(serviceComponents, m.GetLabels()[componentLabel]) {
			t.Errorf("%T %s/%s labels %v: uninstall would leave it", o, m.GetNamespace(), m.GetName(), m.GetLabels())
		}
		switch x := o.(type) {
		case *corev1.Secret:
			if string(x.Data[s3AuthFile]) != "{}" || len(x.Data) != 1 || x.Annotations != nil {
				t.Errorf("config %v %v", x.Data, x.Annotations)
			}
		case *corev1.PersistentVolumeClaim:
			if x.Name != "s3-data" || x.Spec.StorageClassName == nil || *x.Spec.StorageClassName != "gp3" {
				t.Errorf("claim %s storageClassName %v", x.Name, x.Spec.StorageClassName)
			}
		case *corev1.Service:
			if x.Name != "s3" || x.Spec.Type != "" || x.Spec.LoadBalancerClass != nil || x.Spec.Ports[0].Port != 9000 ||
				x.Spec.Ports[0].TargetPort.IntValue() != s3InternalPort {
				t.Errorf("service %s %+v", x.Name, x.Spec)
			}
		case *appsv1.Deployment:
			p := x.Spec.Template.Spec
			ct := p.Containers[0]
			if ct.Image != "localcloud-aws:test" || p.NodeSelector["pool"] != "data" || len(p.Tolerations) != 1 {
				t.Errorf("pod %s %v %v", ct.Image, p.NodeSelector, p.Tolerations)
			}
			want := "-listen :8333 -services s3 -log-format json -data-dir /data/localcloud-aws " +
				"-auth sigv4 -auth-config /etc/localcloud-aws/auth.json"
			if a := strings.Join(ct.Args, " "); a != want {
				t.Errorf("args %s\nwant %s", a, want)
			}
			for _, m := range ct.VolumeMounts {
				if m.SubPath != "" {
					t.Errorf("mount %s has a subPath: the kubelet would never update it", m.Name)
				}
			}
			if *p.SecurityContext.RunAsUser != gatewayUID || *p.SecurityContext.FSGroup != gatewayUID {
				t.Errorf("security context %+v", p.SecurityContext)
			}
		}
	}
	for _, o := range gatewayObjects(DefaultInstance(), s, []byte("{}")) {
		switch x := o.(type) {
		case *corev1.PersistentVolumeClaim:
			if x.Spec.StorageClassName != nil {
				t.Errorf("a kind-aws cluster's storageClassName %q, want none", *x.Spec.StorageClassName)
			}
		case *corev1.Service:
			if x.Spec.Type != corev1.ServiceTypeLoadBalancer || x.Spec.LoadBalancerClass == nil ||
				*x.Spec.LoadBalancerClass != config.OwnClass {
				t.Errorf("a kind-aws cluster's service %+v", x.Spec)
			}
		}
	}
}

// With the localaws add-on, the stand-in keeps its Service and becomes a
// forward to that add-on's gateway; no claim is applied, and the auth config
// names the add-on's namespace.
func TestForwardKeepsTheService(t *testing.T) {
	s := s3TestFile().S3
	in := Instance{Namespace: "team-a"}
	own, fwd := gatewayObjects(in, s, []byte("{}")), forwardObjects(in, s, []byte("{}"), &localAWS{Namespace: "aws"})
	svc := func(objs []runtimeObject) *corev1.Service {
		for _, o := range objs {
			if x, ok := o.(*corev1.Service); ok {
				return x
			}
		}
		t.Fatal("no Service")
		return nil
	}
	if !equalJSON(t, svc(own), svc(fwd)) {
		t.Error("the Service changes with the localaws add-on: endpoints would change")
	}
	for _, o := range fwd {
		switch x := o.(type) {
		case *corev1.PersistentVolumeClaim:
			t.Error("a claim with the localaws add-on")
		case *corev1.Secret:
			if x.Annotations[localawsAnnotation] != "aws" {
				t.Errorf("annotations %v", x.Annotations)
			}
		case *appsv1.Deployment:
			want := "forward -listen :8333 -to gateway.aws.svc.cluster.local:4566"
			if a := strings.Join(x.Spec.Template.Spec.Containers[0].Args, " "); a != want {
				t.Errorf("args %s, want %s", a, want)
			}
			if x.Name != s3Name || !equalJSON(t, x.Spec.Selector, s3Deployment(in, s).Spec.Selector) {
				t.Errorf("deployment %s selector %v", x.Name, x.Spec.Selector)
			}
		}
	}
}

// The image is the release's of a release build, localcloud-aws:dev
// otherwise, and the S3 section's when it names one.
func TestS3Image(t *testing.T) {
	for v, want := range map[string]string{
		"v0.4.1": S3ReleaseImage + ":0.4.1", "v0.4.1-rc.1": S3DevImage, "(devel)": S3DevImage, "": S3DevImage,
	} {
		bi := &debug.BuildInfo{
			Main: debug.Module{Path: "example.com/tool"},
			Deps: []*debug.Module{{Path: modulePath, Version: v}},
		}
		if got := s3ImageFor(bi); got != want {
			t.Errorf("version %q: %s, want %s", v, got, want)
		}
	}
	if s3ImageFor(nil) != S3DevImage {
		t.Error("no build info")
	}
	if s3Image(&config.S3{Image: "mine:1"}) != "mine:1" {
		t.Error("the section's image is not used")
	}
}

// s3 sync and s3 env read what install left: its admin's keys (the same a
// second install keeps), the Service's port and the file's region. An
// instance SeaweedFS served keeps its admin's keys.
func TestInstanceS3ReadsWhatInstallLeft(t *testing.T) {
	f, in := s3TestFile(), Instance{Namespace: "team-a"}
	auth, err := instanceAuth(f, testAdmin, iamKeys{"app/api": {AccessKeyID: "AKIAAPI", SecretAccessKey: "sa"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(append(gatewayObjects(in, f.S3, auth), stateObject(in, f, false, nil))...)
	c := &kube.Client{CS: cs}

	s, err := InstanceS3(t.Context(), c, "team-a")
	if err != nil {
		t.Fatal(err)
	}
	if s.Admin != testAdmin || s.Region != "eu-west-1" || s.Port != 9000 || s.Namespace != "team-a" {
		t.Errorf("access %+v ", s)
	}
	if got, gerr := instanceS3Endpoint(t.Context(), c, "team-a"); gerr != nil ||
		got != "http://s3.team-a.svc.cluster.local:9000" {
		t.Errorf("endpoint %q, %v", got, gerr)
	}

	if _, err := InstanceS3(t.Context(), c, "team-b"); err == nil || !strings.Contains(err.Error(), "no S3 stand-in") {
		t.Errorf("an instance without S3: %v", err)
	}
	if _, err := InstanceS3(t.Context(), c, Namespace); err == nil || !strings.Contains(err.Error(), "own instance") {
		t.Errorf("a kind-aws cluster's: %v", err)
	}
	seaweed := `{"identities":[{"name":"kind-aws-admin","credentials":[{"accessKey":"OLD","secretKey":"oldsecret"}],` +
		`"actions":["Admin"]}]}`
	old := &kube.Client{CS: fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: "team-a"},
		Data:       map[string][]byte{seaweedIdentitiesFile: []byte(seaweed), "iam.json": []byte("{}")},
	})}
	if a, found, err := instanceS3Admin(t.Context(), old, "team-a"); err != nil || !found ||
		a != (podidentity.Keys{AccessKeyID: "OLD", SecretAccessKey: "oldsecret"}) {
		t.Errorf("SeaweedFS's admin: %+v %v %v", a, found, err)
	}
	for _, data := range []map[string][]byte{
		{s3AuthFile: []byte("not json")},
		{seaweedIdentitiesFile: []byte("not json")},
		{s3AuthFile: []byte(`{"identities":[]}`)},
	} {
		cs = fake.NewClientset(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: s3ConfigSecret, Namespace: "team-a"}, Data: data,
		})
		// New keys here would lock out whatever holds the old.
		if _, _, err := instanceS3Admin(t.Context(), &kube.Client{CS: cs}, "team-a"); err == nil {
			t.Errorf("an unreadable admin key (%v) was taken for none", data)
		}
	}
}

// The state names the buckets and region only for an instance with S3.
func TestStateRecordsTheBuckets(t *testing.T) {
	f, in := s3TestFile(), Instance{Namespace: "team-a"}
	d := stateObject(in, f, true, nil).Data
	if d[stateBuckets] != "logs\ndata" || d[stateRegion] != "eu-west-1" {
		t.Errorf("state %v", d)
	}
	f.S3 = nil
	if d := stateObject(in, f, true, nil).Data; len(d) != 2 {
		t.Errorf("state without S3 %v", d)
	}
}

// A forward goes to a pod that serves: not one starting, nor the one a
// re-install is replacing.
func TestPodReady(t *testing.T) {
	ready := corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
		{Type: corev1.PodReady, Status: corev1.ConditionTrue},
	}}}
	if !podReady(ready) {
		t.Error("a ready pod is not")
	}
	now := metav1.Now()
	leaving := ready
	leaving.DeletionTimestamp = &now
	if podReady(leaving) || podReady(corev1.Pod{}) {
		t.Error("a pod leaving or starting counts as ready")
	}
}
