// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
)

// AuthConfig is the gateway's -auth-config file: who may call S3, and what
// each may do.
//
//	{
//	  "identities": [
//	    {"name": "admin", "accessKeyId": "AKIA...", "secretAccessKey": "...", "admin": true},
//	    {"name": "app", "accessKeyId": "AKIA...", "secretAccessKey": "...",
//	     "read": ["assets"], "write": ["uploads"]},
//	    {"name": "custom", "accessKeyId": "AKIA...", "secretAccessKey": "...",
//	     "policy": {"Version": "2012-10-17", "Statement": [...]}}
//	  ],
//	  "sessions": {
//	    "issuer": "kind-aws", "key": "<base64, 32 bytes or more>",
//	    "policies": {"kind-aws-pod-identity": {"Version": "2012-10-17", "Statement": [...]}}
//	  }
//	}
//
// An identity's read buckets let it get and list them, its write buckets
// also put and delete, as a kind-aws services instance grants an
// association; admin allows everything; policy is an IAM policy document
// used as it is. These combine: the identity is allowed what any allows.
//
// sessions verifies stateless Pod Identity session tokens: HS256 JWTs signed
// with key and naming issuer, whose credentials are derived from their
// session id (kind-aws addons/podidentity/session.go). A session is allowed
// what both the policies its pol claim names (from policies here; default
// deny) and its session policy (spol) allow, as STS has it.
type AuthConfig struct {
	Sessions   *AuthSessions  `json:"sessions,omitempty"`
	Identities []AuthIdentity `json:"identities"`
}

// AuthIdentity is one static access key and what it may do.
type AuthIdentity struct {
	Name            string          `json:"name"`
	AccessKeyID     string          `json:"accessKeyId"`
	SecretAccessKey string          `json:"secretAccessKey"`
	Read            []string        `json:"read,omitempty"`
	Write           []string        `json:"write,omitempty"`
	Policy          json.RawMessage `json:"policy,omitempty"`
	Admin           bool            `json:"admin,omitempty"`
}

// AuthSessions verifies session tokens.
type AuthSessions struct {
	Policies map[string]json.RawMessage `json:"policies,omitempty"`
	Issuer   string                     `json:"issuer"`
	Key      string                     `json:"key"`
}

// minSessionKey is the shortest session key accepted, as SeaweedFS and
// localiam have it.
const minSessionKey = 32

// LoadAuthConfig reads and checks an -auth-config file.
func LoadAuthConfig(path string) (*AuthConfig, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the operator's own config file
	if err != nil {
		return nil, err
	}
	return ParseAuthConfig(raw)
}

// ParseAuthConfig parses and checks an -auth-config document.
func ParseAuthConfig(raw []byte) (*AuthConfig, error) {
	var c AuthConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("auth config: %w", err)
	}
	if len(c.Identities) == 0 && c.Sessions == nil {
		return nil, errors.New("auth config: no identities and no sessions: nothing could ever call S3")
	}
	seen := map[string]bool{}
	for i, id := range c.Identities {
		if id.AccessKeyID == "" || id.SecretAccessKey == "" {
			return nil, fmt.Errorf("auth config: identity %d (%q) needs accessKeyId and secretAccessKey", i, id.Name)
		}
		if seen[id.AccessKeyID] {
			return nil, fmt.Errorf("auth config: access key %s is listed twice", id.AccessKeyID)
		}
		seen[id.AccessKeyID] = true
	}
	if s := c.Sessions; s != nil {
		key, err := base64.StdEncoding.DecodeString(s.Key)
		if err != nil || len(key) < minSessionKey {
			return nil, fmt.Errorf("auth config: sessions.key must be base64 of at least %d bytes", minSessionKey)
		}
		if s.Issuer == "" {
			return nil, errors.New("auth config: sessions.issuer is required")
		}
	}
	return &c, nil
}

// Policies are an identity's IAM policy documents: its admin, read and
// write grants as documents, and its own policy.
func (id AuthIdentity) Policies() ([]json.RawMessage, error) {
	var docs []json.RawMessage
	if id.Admin {
		docs = append(docs, json.RawMessage(
			`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:*"],"Resource":["*"]}]}`,
		))
	}
	if len(id.Read) > 0 || len(id.Write) > 0 {
		doc, err := GrantPolicy(id.Read, id.Write)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	if len(id.Policy) > 0 {
		docs = append(docs, id.Policy)
	}
	return docs, nil
}

// GrantPolicy is the IAM policy document for read and write grants on
// buckets, the one a kind-aws Pod Identity session carries as its session
// policy (podidentity.SessionPolicy): read gets and lists, write also puts
// and deletes, each on the buckets named.
func GrantPolicy(read, write []string) (json.RawMessage, error) {
	type statement struct {
		Effect   string   `json:"Effect"`
		Action   []string `json:"Action"`
		Resource []string `json:"Resource"`
	}
	var stmts []statement
	if all := slices.Concat(read, write); len(all) > 0 {
		stmts = append(stmts, statement{"Allow", []string{"s3:GetObject*", "s3:ListBucket*"}, arns(all, true)})
	}
	if len(write) > 0 {
		stmts = append(stmts, statement{
			"Allow",
			[]string{"s3:PutObject*", "s3:DeleteObject*", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"},
			arns(write, false),
		})
	}
	if len(stmts) == 0 {
		stmts = []statement{{"Deny", []string{"s3:*"}, []string{"*"}}}
	}
	return json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": stmts})
}

func arns(buckets []string, withBuckets bool) []string {
	var out []string
	for _, b := range slices.Compact(slices.Sorted(slices.Values(buckets))) {
		if withBuckets {
			out = append(out, bucketARN(b))
		}
		out = append(out, bucketARN(b)+"/*")
	}
	return out
}
