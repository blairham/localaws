// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/blairham/localiam/verify"
)

// kindAWSConfig is an -auth-config as kind-aws writes one: an admin, a key
// scoped by s3Actions' grants, and sessions under kind-aws's base policy.
func kindAWSConfig(t *testing.T) *AuthConfig {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	raw := `{
  "identities": [
    {"name": "admin", "accessKeyId": "AKIAADMIN", "secretAccessKey": "s1", "admin": true},
    {"name": "scoped", "accessKeyId": "AKIASCOPED", "secretAccessKey": "s2", "read": ["r"], "write": ["w"]},
    {"name": "custom", "accessKeyId": "AKIACUSTOM", "secretAccessKey": "s3",
     "policy": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::c/*"}]}}
  ],
  "sessions": {"issuer": "kind-aws", "key": "` + key + `",
    "policies": {"kind-aws-pod-identity": {"Version": "2012-10-17", "Statement": [
      {"Effect": "Allow", "Action": ["s3:*"], "Resource": ["arn:aws:s3:::*", "arn:aws:s3:::*/*"]}]}}}
}`
	c, err := ParseAuthConfig([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every policy document the config makes, from grants and kind-aws's base
// policy, parses under localiam's rules, and grants what it says.
func TestAuthConfigPoliciesParse(t *testing.T) {
	a, err := NewAuthenticator(kindAWSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	la, ok := a.(*localiamAuth)
	if !ok {
		t.Fatalf("NewAuthenticator = %T", a)
	}
	scoped := la.identities["AKIASCOPED"]
	for _, c := range []struct {
		action, resource string
		want             bool
	}{
		{"s3:GetObject", "arn:aws:s3:::r/k", true},
		{"s3:ListBucket", "arn:aws:s3:::r", true},
		{"s3:PutObject", "arn:aws:s3:::r/k", false},
		{"s3:PutObject", "arn:aws:s3:::w/k", true},
		{"s3:DeleteObject", "arn:aws:s3:::w/k", true},
		{"s3:GetObject", "arn:aws:s3:::other/k", false},
		{"s3:CreateBucket", "arn:aws:s3:::w", false},
	} {
		if got := scoped.Allowed(c.action, c.resource); got != c.want {
			t.Errorf("scoped %s on %s = %v, want %v", c.action, c.resource, got, c.want)
		}
	}
	if !la.identities["AKIAADMIN"].Allowed("s3:CreateBucket", "arn:aws:s3:::any") {
		t.Error("the admin may not create a bucket")
	}
	if !la.identities["AKIACUSTOM"].Allowed("s3:GetObject", "arn:aws:s3:::c/k") ||
		la.identities["AKIACUSTOM"].Allowed("s3:PutObject", "arn:aws:s3:::c/k") {
		t.Error("the custom policy is not what it says")
	}
}

// A session is allowed what both its base policy and its session policy
// allow; a session policy localiam cannot parse allows nothing.
func TestSessionPolicy(t *testing.T) {
	a, err := NewAuthenticator(kindAWSConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	la, ok := a.(*localiamAuth)
	if !ok {
		t.Fatalf("NewAuthenticator = %T", a)
	}
	grant, err := GrantPolicy([]string{"r"}, []string{"w"})
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"kind-aws-pod-identity"}
	good := la.session(&verify.SessionClaims{Policies: base, SessionPolicy: string(grant)})
	if !good.Allowed("s3:PutObject", "arn:aws:s3:::w/k") || good.Allowed("s3:PutObject", "arn:aws:s3:::r/k") {
		t.Error("the session policy does not narrow the base policy")
	}
	if la.session(&verify.SessionClaims{Policies: []string{"unknown"}, SessionPolicy: string(grant)}).
		Allowed("s3:GetObject", "arn:aws:s3:::r/k") {
		t.Error("a session whose base policy is unknown is allowed")
	}
	for name, spol := range map[string]string{
		"not JSON":        `{`,
		"empty Action":    `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":[],"Resource":"*"}]}`,
		"unknown element": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*","Bogus":1}]}`,
		"a Condition":     `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*","Condition":{"Bool":{"aws:SecureTransport":"true"}}}]}`,
	} {
		if la.session(&verify.SessionClaims{Policies: base, SessionPolicy: spol}).
			Allowed("s3:GetObject", "arn:aws:s3:::r/k") {
			t.Errorf("a session policy with %s allows a request", name)
		}
	}
}
