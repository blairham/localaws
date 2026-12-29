// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/localcloud-io/localcloud-aws/eks/config"
	"github.com/localcloud-io/localcloud-aws/eks/kube"
	"github.com/localcloud-io/localcloud-aws/eks/podidentity"
)

// testSessionKey is base64 of 32 'a' bytes, not a real key: low enough in
// entropy that the golden auth configs holding it are no secret to gitleaks.
const testSessionKey = "YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE="

var sessionFlags = []string{
	"-session-key-file=/etc/localiam/session.key", "-session-issuer=" + podidentity.SessionIssuer,
}

// The session key is made on the first install and kept by every later one:
// a new key would invalidate every credential pods hold.
func TestSharedConfigKeepsTheSessionKey(t *testing.T) {
	f := &config.File{Name: "dev", Region: "us-east-1"}
	first, err := sharedConfig(context.Background(), &kube.Client{CS: fake.NewClientset()}, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.SessionKey) < 44 || first.ClusterName != "dev" {
		t.Fatalf("first install: key %q cluster %q", first.SessionKey, first.ClusterName)
	}
	c := &kube.Client{CS: fake.NewClientset(podIdentitySecret(t, first))}
	again, err := sharedConfig(context.Background(), c, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.SessionKey != first.SessionKey {
		t.Error("a re-install made a new session key")
	}
}

// A kind-aws cluster's S3 verifies the agent's sessions with the cluster's
// key and holds one policy, the base every session names; the grants are
// each session's own session policy. So its auth config names no
// association at all, and is pinned by a golden file.
func TestS3AuthHoldsNoAssociation(t *testing.T) {
	f := &config.File{S3: &config.S3{Buckets: []string{"logs"}, Port: 8333, Storage: "1Gi"}}
	cfg := &podidentity.Config{SessionKey: testSessionKey, Admin: &testAdmin, Associations: []podidentity.Association{
		{ID: "a-reader", Namespace: "app", ServiceAccount: "reader", S3: &config.S3Access{Read: []string{"logs"}}},
	}}
	secret := func() []byte {
		t.Helper()
		objs, err := s3Objects(f, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			if s, ok := o.(*corev1.Secret); ok {
				return s.Data[s3AuthFile]
			}
		}
		t.Fatal("no auth config")
		return nil
	}
	b := secret()
	goldenFile(t, "s3-auth-cluster.golden.json", append(slices.Clone(b), '\n'))
	var got s3AuthConfig
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Sessions == nil || got.Sessions.Issuer != podidentity.SessionIssuer || got.Sessions.Key != testSessionKey ||
		len(got.Sessions.Policies) != 1 || got.Sessions.Policies[podidentity.BasePolicy] == nil {
		t.Errorf("sessions %+v", got.Sessions)
	}
	if len(got.Identities) != 1 || got.Identities[0].Name != s3AdminName || !got.Identities[0].Admin {
		t.Errorf("identities %+v, want the admin alone", got.Identities)
	}
	cfg.Associations = nil
	if string(secret()) != string(b) {
		t.Error("the auth config changes with the associations")
	}
}

// The STS stand-in and RDS IAM's localiam verify sessions with the key; a
// services instance (no key) is unchanged.
func TestLocalIAMVerifiesSessions(t *testing.T) {
	f, _ := iamTestFile()
	with, err := stsObjects(DefaultInstance(), servicePrincipals(f), testSessionKey)
	if err != nil {
		t.Fatal(err)
	}
	without, err := stsObjects(DefaultInstance(), servicePrincipals(f), "")
	if err != nil {
		t.Fatal(err)
	}
	d, s := stsDeployment(t, with)
	d0, s0 := stsDeployment(t, without)
	args := d.Spec.Template.Spec.Containers[0].Args
	if !slices.Contains(args, sessionFlags[0]) || !slices.Contains(args, sessionFlags[1]) ||
		string(s.Data[sessionKeyFile]) != testSessionKey {
		t.Errorf("sts args %v, key %q", args, s.Data[sessionKeyFile])
	}
	if slices.Contains(d0.Spec.Template.Spec.Containers[0].Args, sessionFlags[0]) || s0.Data[sessionKeyFile] != nil {
		t.Error("without a key the stand-in still verifies sessions")
	}

	fr, r := iamTestFile()
	objs, err := withLocalIAM(DefaultInstance(), fr, r, iamTestKeys(), testSessionKey, rdsObjects(DefaultInstance(), r))
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		switch v := o.(type) {
		case *appsv1.StatefulSet:
			for _, c := range v.Spec.Template.Spec.Containers {
				if c.Name == "localiam-server" && !slices.Contains(c.Args, sessionFlags[0]) {
					t.Errorf("localiam-server args %v", c.Args)
				}
			}
		case *corev1.Secret:
			if v.Name == r.ServiceName()+"-localiam" && string(v.Data[sessionKeyFile]) != testSessionKey {
				t.Errorf("localiam Secret has no session key")
			}
		}
	}
}
