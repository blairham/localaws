// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kms

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// grantOperations are the operations a grant may allow.
var grantOperations = []string{
	"Decrypt", "Encrypt", "GenerateDataKey", "GenerateDataKeyWithoutPlaintext", "ReEncryptFrom", "ReEncryptTo",
	"Sign", "Verify", "GetPublicKey", "CreateGrant", "RetireGrant", "DescribeKey", "GenerateDataKeyPair",
	"GenerateDataKeyPairWithoutPlaintext", "GenerateMac", "VerifyMac", "DeriveSharedSecret",
}

type grant struct {
	created     time.Time
	id          string
	token       string
	name        string
	grantee     string
	retiring    string
	operations  []string
	constraints json.RawMessage
}

func (s *Service) grantOps(ops map[string]awsproto.JSONOp) {
	ops["CreateGrant"] = s.createGrant
	ops["ListGrants"] = s.listGrants
	ops["RevokeGrant"] = s.revokeGrant
	ops["RetireGrant"] = s.retireGrant
	ops["ListRetirableGrants"] = s.listRetirableGrants
}

func (s *Service) createGrant(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID             string `json:"KeyId"`
		GranteePrincipal  string
		RetiringPrincipal string
		Name              string
		Operations        []string
		Constraints       json.RawMessage
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if in.GranteePrincipal == "" {
		return nil, validation("GranteePrincipal must not be empty")
	}
	if len(in.Operations) == 0 {
		return nil, validation("Operations must not be empty")
	}
	for _, op := range in.Operations {
		if !slices.Contains(grantOperations, op) {
			return nil, validation("Operation %s is not one a grant can allow", op)
		}
	}
	if k.state == statePendingDeletion {
		return nil, invalidState("%s is pending deletion.", k.arn)
	}
	// A grant with the same name and the same terms is the same grant:
	// CreateGrant with a Name is idempotent, as in KMS.
	if in.Name != "" {
		for _, g := range k.grants {
			if g.name == in.Name && g.grantee == in.GranteePrincipal && slices.Equal(g.operations, in.Operations) {
				return map[string]any{fieldGrantID: g.id, "GrantToken": g.token}, nil
			}
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	g := &grant{
		id:          hex.EncodeToString(raw), // 64 hex digits, the shape of a KMS grant ID
		token:       "AQpAM2" + awsproto.RandomString(120, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"),
		name:        in.Name,
		grantee:     in.GranteePrincipal,
		retiring:    in.RetiringPrincipal,
		operations:  in.Operations,
		constraints: in.Constraints,
		created:     time.Now().UTC(),
	}
	k.grants = append(k.grants, g)
	return map[string]any{fieldGrantID: g.id, "GrantToken": g.token}, nil
}

func grantEntry(k *key, g *grant) map[string]any {
	e := map[string]any{
		fieldKeyID: k.arn, fieldGrantID: g.id, "CreationDate": epoch(g.created), "GranteePrincipal": g.grantee,
		"IssuingAccount": "arn:aws:iam::" + awsproto.AccountID + ":root", "Operations": g.operations,
	}
	if g.name != "" {
		e["Name"] = g.name
	}
	if g.retiring != "" {
		e["RetiringPrincipal"] = g.retiring
	}
	if len(g.constraints) > 0 && string(g.constraints) != "null" {
		e["Constraints"] = g.constraints
	}
	return e
}

func (s *Service) listGrants(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID            string `json:"KeyId"`
		GrantID          string `json:"GrantId"`
		GranteePrincipal string
		Marker           string
		Limit            int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	var entries []map[string]any
	for _, g := range k.grants {
		if (in.GrantID == "" || g.id == in.GrantID) && (in.GranteePrincipal == "" || g.grantee == in.GranteePrincipal) {
			entries = append(entries, grantEntry(k, g))
		}
	}
	entries, next, truncated, err := page(in.Marker, in.Limit, entries)
	if err != nil {
		return nil, err
	}
	return listResult("Grants", append([]map[string]any{}, entries...), next, truncated), nil
}

func noSuchGrant(id string) error {
	return notFound("Grant ID %s not found", id)
}

func removeGrant(k *key, id string) error {
	i := slices.IndexFunc(k.grants, func(g *grant) bool { return g.id == id })
	if i < 0 {
		return noSuchGrant(id)
	}
	k.grants = slices.Delete(k.grants, i, i+1)
	return nil
}

func (s *Service) revokeGrant(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID   string `json:"KeyId"`
		GrantID string `json:"GrantId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	return none, removeGrant(k, in.GrantID)
}

// retireGrant retires a grant by its token, or by key and grant ID.
func (s *Service) retireGrant(r *http.Request, body []byte) (any, error) {
	var in struct {
		GrantToken string
		KeyID      string `json:"KeyId"`
		GrantID    string `json:"GrantId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.GrantToken != "" {
		for _, k := range s.regionKeys(awsproto.Region(r)) {
			for _, g := range k.grants {
				if g.token == in.GrantToken {
					return none, removeGrant(k, g.id)
				}
			}
		}
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidGrantTokenException", "Invalid grant token")
	}
	if in.KeyID == "" || in.GrantID == "" {
		return nil, validation("Specify GrantToken, or both KeyId and GrantId")
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	return none, removeGrant(k, in.GrantID)
}

func (s *Service) listRetirableGrants(r *http.Request, body []byte) (any, error) {
	var in struct {
		RetiringPrincipal string
		Marker            string
		Limit             int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.RetiringPrincipal == "" {
		return nil, validation("RetiringPrincipal must not be empty")
	}
	var entries []map[string]any
	for _, k := range s.regionKeys(awsproto.Region(r)) {
		for _, g := range k.grants {
			if g.retiring == in.RetiringPrincipal {
				entries = append(entries, grantEntry(k, g))
			}
		}
	}
	entries, next, truncated, err := page(in.Marker, in.Limit, entries)
	if err != nil {
		return nil, err
	}
	return listResult("Grants", append([]map[string]any{}, entries...), next, truncated), nil
}
