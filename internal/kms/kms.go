// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kms emulates AWS KMS with real cryptography: symmetric keys
// encrypt with AES-256-GCM (the encryption context bound as additional
// authenticated data), asymmetric keys encrypt and sign with RSA and ECDSA,
// and HMAC keys make and verify MACs, so what localaws encrypts decrypts and
// what it signs verifies, with the standard library on the other side.
//
// Keys are regional, as in AWS. Aliases under alias/aws/ name AWS managed
// keys, which are created the first time they are used, as AWS creates them
// when a service first encrypts with one. Key policies and grants are stored
// and listed but never enforced.
package kms

import (
	"crypto"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// Key states.
const (
	stateEnabled         = "Enabled"
	stateDisabled        = "Disabled"
	statePendingDeletion = "PendingDeletion"
)

// Response members several operations share, and the only key policy name.
const (
	fieldKeyID          = "KeyId"
	fieldCiphertextBlob = "CiphertextBlob"
	fieldGrantID        = "GrantId"
	defaultPolicyName   = "default"
)

// Key specs and usages.
const (
	specSymmetric    = "SYMMETRIC_DEFAULT"
	usageEncrypt     = "ENCRYPT_DECRYPT"
	usageSign        = "SIGN_VERIFY"
	usageMAC         = "GENERATE_VERIFY_MAC"
	awsAliasPrefix   = "alias/aws/"
	aliasPrefix      = "alias/"
	defaultLimit     = 100
	defaultPolicyFmt = `{"Version":"2012-10-17","Id":"key-default-1","Statement":[{"Sid":"Enable IAM User Permissions",` +
		`"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::%s:root"},"Action":"kms:*","Resource":"*"}]}`
)

// Service is the KMS emulator.
type Service struct {
	awsproto.JSONService
	keys    map[string]*key
	aliases map[string]*alias
	mu      sync.Mutex
}

type key struct {
	created             time.Time
	signer              crypto.Signer
	deletion            *time.Time
	policy              string
	region              string
	usage               string
	state               string
	manager             string
	id                  string
	description         string
	spec                string
	arn                 string
	rotations           []time.Time
	tags                []Tag
	material            [][]byte
	grants              []*grant
	rotationPeriod      int
	pendingWindowInDays int
	rotation            bool
}

type alias struct {
	created time.Time
	updated time.Time
	name    string
	region  string
	target  string
}

// Tag is a KMS tag, which names its fields TagKey and TagValue.
type Tag struct {
	TagKey   string `json:"TagKey"`
	TagValue string `json:"TagValue"`
}

// New returns a KMS emulator.
func New() *Service {
	s := &Service{keys: map[string]*key{}, aliases: map[string]*alias{}}
	ops := map[string]awsproto.JSONOp{
		"CreateKey":            s.createKey,
		"DescribeKey":          s.describeKey,
		"ListKeys":             s.listKeys,
		"EnableKey":            s.enableKey,
		"DisableKey":           s.disableKey,
		"ScheduleKeyDeletion":  s.scheduleKeyDeletion,
		"CancelKeyDeletion":    s.cancelKeyDeletion,
		"UpdateKeyDescription": s.updateKeyDescription,
		"GetKeyPolicy":         s.getKeyPolicy,
		"PutKeyPolicy":         s.putKeyPolicy,
		"ListKeyPolicies":      s.listKeyPolicies,
		"EnableKeyRotation":    s.enableKeyRotation,
		"DisableKeyRotation":   s.disableKeyRotation,
		"GetKeyRotationStatus": s.getKeyRotationStatus,
		"RotateKeyOnDemand":    s.rotateKeyOnDemand,
		"ListKeyRotations":     s.listKeyRotations,
		"TagResource":          s.tagResource,
		"UntagResource":        s.untagResource,
		"ListResourceTags":     s.listResourceTags,
		"CreateAlias":          s.createAlias,
		"UpdateAlias":          s.updateAlias,
		"DeleteAlias":          s.deleteAlias,
		"ListAliases":          s.listAliases,
	}
	s.cryptoOps(ops)
	s.grantOps(ops)
	for name, op := range ops {
		ops[name] = s.locked(op)
	}
	s.JSONService = awsproto.JSONService{Ops: ops}
	return s
}

func (s *Service) locked(op awsproto.JSONOp) awsproto.JSONOp {
	return func(r *http.Request, body []byte) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return op(r, body)
	}
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// ---- errors ----

func validation(format string, args ...any) error { return awsproto.Validation(format, args...) }

func notFound(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "NotFoundException", format, args...)
}

func invalidState(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "KMSInvalidStateException", format, args...)
}

func unsupported(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "UnsupportedOperationException", format, args...)
}

// ---- finding keys ----

// resolve finds the key a KeyId names: a key ID, a key ARN, an alias name
// or an alias ARN. An alias under alias/aws/ that does not exist yet is
// created, with its AWS managed key, as AWS does on first use.
func (s *Service) resolve(r *http.Request, keyID string) (*key, error) {
	region := awsproto.Region(r)
	if keyID == "" {
		return nil, validation("1 validation error detected: Value null at 'keyId' failed to satisfy constraint: " +
			"Member must not be null")
	}
	ref := keyID
	if strings.HasPrefix(ref, "arn:") {
		parts := strings.SplitN(ref, ":", 6)
		if len(parts) != 6 || parts[2] != "kms" {
			return nil, notFound("Invalid arn %s", keyID)
		}
		region, ref = parts[3], parts[5]
		ref = strings.TrimPrefix(ref, "key/")
	}
	if strings.HasPrefix(ref, aliasPrefix) {
		a, ok := s.aliases[region+"/"+ref]
		if !ok {
			if !strings.HasPrefix(ref, awsAliasPrefix) {
				return nil, notFound("Alias %s is not found.", awsproto.ARN("kms", region, ref))
			}
			a = s.awsManagedKey(region, ref)
		}
		ref = a.target
	}
	k, ok := s.keys[region+"/"+ref]
	if !ok {
		return nil, notFound("Key '%s' does not exist", awsproto.ARN("kms", region, "key/"+ref))
	}
	return k, nil
}

// awsManagedKey creates the AWS managed key an alias/aws/ alias names.
func (s *Service) awsManagedKey(region, name string) *alias {
	k := s.newKey(region, specSymmetric, usageEncrypt)
	k.manager = "AWS"
	k.description = "Default key that protects my " + strings.TrimPrefix(name, awsAliasPrefix) +
		" data when no other key is defined"
	k.rotation, k.rotationPeriod = true, 365
	s.keys[region+"/"+k.id] = k
	now := time.Now().UTC()
	a := &alias{name: name, region: region, target: k.id, created: now, updated: now}
	s.aliases[region+"/"+name] = a
	return a
}

// usable is a key that is enabled: what every cryptographic operation needs.
func usable(k *key) error {
	switch k.state {
	case stateDisabled:
		return awsproto.Errorf(http.StatusBadRequest, "DisabledException", "%s is disabled.", k.arn)
	case statePendingDeletion:
		return invalidState("%s is pending deletion.", k.arn)
	}
	return nil
}

func wantUsage(k *key, usage string) error {
	if k.usage != usage {
		return awsproto.Errorf(http.StatusBadRequest, "InvalidKeyUsageException",
			"%s key usage is %s which is not valid for this operation.", k.arn, k.usage)
	}
	return nil
}

func customerKey(k *key) error {
	if k.manager == "AWS" {
		return awsproto.Errorf(http.StatusBadRequest, "AccessDeniedException",
			"%s is an AWS managed key, which cannot be changed.", k.arn)
	}
	return nil
}

// ---- key metadata ----

type keyMetadata struct {
	DeletionDate          *float64 `json:"DeletionDate,omitempty"`
	PendingDeletionWindow *int     `json:"PendingDeletionWindowInDays,omitempty"`
	CustomerMasterKeySpec string   `json:"CustomerMasterKeySpec"`
	KeyID                 string   `json:"KeyId"`
	KeySpec               string   `json:"KeySpec"`
	Description           string   `json:"Description"`
	KeyUsage              string   `json:"KeyUsage"`
	KeyState              string   `json:"KeyState"`
	Arn                   string   `json:"Arn"`
	AWSAccountID          string   `json:"AWSAccountId"`
	Origin                string   `json:"Origin"`
	KeyManager            string   `json:"KeyManager"`
	EncryptionAlgorithms  []string `json:"EncryptionAlgorithms,omitempty"`
	SigningAlgorithms     []string `json:"SigningAlgorithms,omitempty"`
	MacAlgorithms         []string `json:"MacAlgorithms,omitempty"`
	CreationDate          float64  `json:"CreationDate"`
	Enabled               bool     `json:"Enabled"`
	MultiRegion           bool     `json:"MultiRegion"`
}

func (k *key) metadata() keyMetadata {
	m := keyMetadata{
		AWSAccountID: awsproto.AccountID, KeyID: k.id, Arn: k.arn, CreationDate: epoch(k.created),
		Enabled: k.state == stateEnabled, Description: k.description, KeyUsage: k.usage, KeyState: k.state,
		Origin: "AWS_KMS", KeyManager: k.manager, CustomerMasterKeySpec: k.spec, KeySpec: k.spec,
	}
	if k.deletion != nil {
		d := epoch(*k.deletion)
		m.DeletionDate = &d
		m.PendingDeletionWindow = &k.pendingWindowInDays
	}
	switch k.usage {
	case usageEncrypt:
		m.EncryptionAlgorithms = encryptionAlgorithms(k.spec)
	case usageSign:
		m.SigningAlgorithms = signingAlgorithms(k.spec)
	case usageMAC:
		m.MacAlgorithms = []string{macAlgorithm(k.spec)}
	}
	return m
}

// ---- key lifecycle ----

func (s *Service) newKey(region, spec, usage string) *key {
	id := awsproto.NewID()
	now := time.Now().UTC()
	k := &key{
		id: id, arn: awsproto.ARN("kms", region, "key/"+id), region: region, spec: spec, usage: usage,
		state: stateEnabled, manager: "CUSTOMER", created: now, rotationPeriod: 365,
		policy: strings.Replace(defaultPolicyFmt, "%s", awsproto.AccountID, 1),
	}
	return k
}

func (s *Service) createKey(r *http.Request, body []byte) (any, error) {
	var in struct {
		Description           string
		KeySpec               string
		CustomerMasterKeySpec string
		KeyUsage              string
		Policy                string
		Origin                string
		Tags                  []Tag
		MultiRegion           bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	spec := in.KeySpec
	if spec == "" {
		spec = in.CustomerMasterKeySpec
	}
	if spec == "" {
		spec = specSymmetric
	}
	if in.Origin != "" && in.Origin != "AWS_KMS" {
		return nil, unsupported("localaws makes only AWS_KMS keys, not %s", in.Origin)
	}
	if in.MultiRegion {
		return nil, unsupported("localaws does not make multi-Region keys")
	}
	usage, err := usageFor(spec, in.KeyUsage)
	if err != nil {
		return nil, err
	}
	k := s.newKey(awsproto.Region(r), spec, usage)
	k.description = in.Description
	k.tags = mergeTags(nil, in.Tags)
	if in.Policy != "" {
		if !json.Valid([]byte(in.Policy)) {
			return nil, awsproto.Errorf(http.StatusBadRequest, "MalformedPolicyDocumentException",
				"The new key policy will not allow you to update the key policy in the future.")
		}
		k.policy = in.Policy
	}
	if err := newMaterial(k); err != nil {
		return nil, err
	}
	s.keys[k.region+"/"+k.id] = k
	return map[string]any{"KeyMetadata": k.metadata()}, nil
}

type keyIDInput struct {
	KeyID string `json:"KeyId"`
}

// keyFrom decodes a body with a KeyId and finds the key.
func (s *Service) keyFrom(r *http.Request, body []byte) (*key, error) {
	var in keyIDInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	return s.resolve(r, in.KeyID)
}

func (s *Service) describeKey(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	return map[string]any{"KeyMetadata": k.metadata()}, nil
}

// page cuts items to a request's Marker and Limit.
func page[T any](marker string, limit int, items []T) (out []T, next string, truncated bool, err error) {
	start := 0
	if marker != "" {
		n, convErr := strconv.Atoi(marker)
		if convErr != nil || n < 0 || n > len(items) {
			return nil, "", false, awsproto.Errorf(http.StatusBadRequest, "InvalidMarkerException",
				"Invalid marker %q", marker)
		}
		start = n
	}
	if limit == 0 {
		limit = defaultLimit
	}
	if limit < 1 || limit > 1000 {
		return nil, "", false, validation("Limit must be between 1 and 1000, not %d", limit)
	}
	end := min(start+limit, len(items))
	if end < len(items) {
		return items[start:end], strconv.Itoa(end), true, nil
	}
	return items[start:end], "", false, nil
}

type listInput struct {
	Marker string
	Limit  int
}

func (s *Service) regionKeys(region string) []*key {
	var ks []*key
	for _, k := range s.keys {
		if k.region == region {
			ks = append(ks, k)
		}
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].id < ks[j].id })
	return ks
}

func (s *Service) listKeys(r *http.Request, body []byte) (any, error) {
	var in listInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	ks, next, truncated, err := page(in.Marker, in.Limit, s.regionKeys(awsproto.Region(r)))
	if err != nil {
		return nil, err
	}
	type entry struct {
		KeyID  string `json:"KeyId"`
		KeyArn string `json:"KeyArn"`
	}
	out := make([]entry, 0, len(ks))
	for _, k := range ks {
		out = append(out, entry{KeyID: k.id, KeyArn: k.arn})
	}
	return listResult("Keys", out, next, truncated), nil
}

func listResult(name string, items any, next string, truncated bool) map[string]any {
	res := map[string]any{name: items, "Truncated": truncated}
	if next != "" {
		res["NextMarker"] = next
	}
	return res
}

func (s *Service) enableKey(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if k.state == statePendingDeletion {
		return nil, invalidState("%s is pending deletion.", k.arn)
	}
	k.state = stateEnabled
	return none, nil
}

func (s *Service) disableKey(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if k.state == statePendingDeletion {
		return nil, invalidState("%s is pending deletion.", k.arn)
	}
	k.state = stateDisabled
	return none, nil
}

// none is the result of an operation whose response is an empty object.
var none any

func (s *Service) scheduleKeyDeletion(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID               string `json:"KeyId"`
		PendingWindowInDays int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	days := in.PendingWindowInDays
	if days == 0 {
		days = 30
	}
	if days < 7 || days > 30 {
		return nil, validation("PendingWindowInDays must be between 7 and 30, not %d", days)
	}
	if k.state == statePendingDeletion {
		return nil, invalidState("%s is pending deletion.", k.arn)
	}
	when := time.Now().UTC().AddDate(0, 0, days)
	k.state, k.deletion, k.pendingWindowInDays = statePendingDeletion, &when, days
	return map[string]any{
		fieldKeyID: k.arn, "DeletionDate": epoch(when), "KeyState": k.state, "PendingWindowInDays": days,
	}, nil
}

// cancelKeyDeletion returns a key to Disabled, as KMS does: it is not
// re-enabled until EnableKey.
func (s *Service) cancelKeyDeletion(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if k.state != statePendingDeletion {
		return nil, invalidState("%s is not pending deletion.", k.arn)
	}
	k.state, k.deletion, k.pendingWindowInDays = stateDisabled, nil, 0
	return map[string]any{fieldKeyID: k.arn}, nil
}

func (s *Service) updateKeyDescription(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID       string `json:"KeyId"`
		Description string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	k.description = in.Description
	return none, nil
}

// ---- key policies ----

func (s *Service) getKeyPolicy(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID      string `json:"KeyId"`
		PolicyName string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if in.PolicyName != "" && in.PolicyName != defaultPolicyName {
		return nil, notFound("No such policy exists: %s", in.PolicyName)
	}
	return map[string]any{"Policy": k.policy, "PolicyName": defaultPolicyName}, nil
}

func (s *Service) putKeyPolicy(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID      string `json:"KeyId"`
		PolicyName string
		Policy     string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if in.PolicyName != "" && in.PolicyName != defaultPolicyName {
		return nil, validation("PolicyName must be default, not %s", in.PolicyName)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(in.Policy), &doc); err != nil {
		return nil, awsproto.Errorf(http.StatusBadRequest, "MalformedPolicyDocumentException",
			"The policy is not valid JSON.")
	}
	k.policy = in.Policy
	return none, nil
}

func (s *Service) listKeyPolicies(r *http.Request, body []byte) (any, error) {
	if _, err := s.keyFrom(r, body); err != nil {
		return nil, err
	}
	return map[string]any{"PolicyNames": []string{defaultPolicyName}, "Truncated": false}, nil
}

// ---- rotation ----

func (s *Service) enableKeyRotation(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID                string `json:"KeyId"`
		RotationPeriodInDays int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if k.spec != specSymmetric {
		return nil, unsupported("%s is not a symmetric encryption key, so it cannot rotate.", k.arn)
	}
	if err := usable(k); err != nil {
		return nil, err
	}
	period := in.RotationPeriodInDays
	if period == 0 {
		period = 365
	}
	if period < 90 || period > 2560 {
		return nil, validation("RotationPeriodInDays must be between 90 and 2560, not %d", period)
	}
	k.rotation, k.rotationPeriod = true, period
	return none, nil
}

func (s *Service) disableKeyRotation(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if k.spec != specSymmetric {
		return nil, unsupported("%s is not a symmetric encryption key, so it cannot rotate.", k.arn)
	}
	k.rotation = false
	return none, nil
}

func (s *Service) getKeyRotationStatus(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if k.spec != specSymmetric {
		return nil, unsupported("%s is not a symmetric encryption key, so it cannot rotate.", k.arn)
	}
	out := map[string]any{fieldKeyID: k.arn, "KeyRotationEnabled": k.rotation}
	if k.rotation {
		out["RotationPeriodInDays"] = k.rotationPeriod
		out["NextRotationDate"] = epoch(k.created.AddDate(0, 0, k.rotationPeriod))
	}
	return out, nil
}

// rotateKeyOnDemand adds new key material. Ciphertexts made with older
// material still decrypt: each one names the material it was made with.
func (s *Service) rotateKeyOnDemand(r *http.Request, body []byte) (any, error) {
	k, err := s.keyFrom(r, body)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	if k.spec != specSymmetric {
		return nil, unsupported("%s is not a symmetric encryption key, so it cannot rotate.", k.arn)
	}
	if err := usable(k); err != nil {
		return nil, err
	}
	if err := newMaterial(k); err != nil {
		return nil, err
	}
	k.rotations = append(k.rotations, time.Now().UTC())
	return map[string]any{fieldKeyID: k.arn}, nil
}

func (s *Service) listKeyRotations(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID  string `json:"KeyId"`
		Marker string
		Limit  int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if k.spec != specSymmetric {
		return nil, unsupported("%s is not a symmetric encryption key, so it cannot rotate.", k.arn)
	}
	rs, next, truncated, err := page(in.Marker, in.Limit, k.rotations)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rs))
	for _, t := range rs {
		out = append(out, map[string]any{fieldKeyID: k.arn, "RotationDate": epoch(t), "RotationType": "ON_DEMAND"})
	}
	return listResult("Rotations", out, next, truncated), nil
}

// ---- tags ----

func mergeTags(have, add []Tag) []Tag {
	for _, t := range add {
		i := slices.IndexFunc(have, func(h Tag) bool { return h.TagKey == t.TagKey })
		if i >= 0 {
			have[i].TagValue = t.TagValue
		} else {
			have = append(have, t)
		}
	}
	return have
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID string `json:"KeyId"`
		Tags  []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	k.tags = mergeTags(k.tags, in.Tags)
	return none, nil
}

func (s *Service) untagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID   string `json:"KeyId"`
		TagKeys []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	k.tags = slices.DeleteFunc(k.tags, func(t Tag) bool { return slices.Contains(in.TagKeys, t.TagKey) })
	return none, nil
}

func (s *Service) listResourceTags(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID  string `json:"KeyId"`
		Marker string
		Limit  int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	k, err := s.resolve(r, in.KeyID)
	if err != nil {
		return nil, err
	}
	tags, next, truncated, err := page(in.Marker, in.Limit, k.tags)
	if err != nil {
		return nil, err
	}
	return listResult("Tags", append([]Tag{}, tags...), next, truncated), nil
}

// ---- aliases ----

func checkAliasName(name string) error {
	if !strings.HasPrefix(name, aliasPrefix) || len(name) <= len(aliasPrefix) || len(name) > 256 {
		return awsproto.Errorf(http.StatusBadRequest, "InvalidAliasNameException",
			"Alias must start with the prefix \"alias/\". Please see "+
				"https://docs.aws.amazon.com/kms/latest/developerguide/kms-alias.html")
	}
	if strings.HasPrefix(name, awsAliasPrefix) {
		return awsproto.Errorf(http.StatusBadRequest, "NotAuthorizedException",
			"Alias must not begin with \"alias/aws/\", which is reserved for AWS managed keys.")
	}
	for _, c := range name[len(aliasPrefix):] {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("/_-", c) {
			return awsproto.Errorf(http.StatusBadRequest, "InvalidAliasNameException",
				"Alias %s contains characters other than letters, numbers, /, _ and -.", name)
		}
	}
	return nil
}

// target is the key an alias may point at: a key ID or key ARN, never
// another alias, and a customer managed key.
func (s *Service) target(r *http.Request, keyID string) (*key, error) {
	if strings.Contains(keyID, "alias/") {
		return nil, validation("TargetKeyId must be a key ID or key ARN, not an alias: %s", keyID)
	}
	k, err := s.resolve(r, keyID)
	if err != nil {
		return nil, err
	}
	if err := customerKey(k); err != nil {
		return nil, err
	}
	return k, nil
}

func (s *Service) createAlias(r *http.Request, body []byte) (any, error) {
	var in struct {
		AliasName   string
		TargetKeyID string `json:"TargetKeyId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := checkAliasName(in.AliasName); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	if _, ok := s.aliases[region+"/"+in.AliasName]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "AlreadyExistsException",
			"An alias with the name %s already exists", awsproto.ARN("kms", region, in.AliasName))
	}
	k, err := s.target(r, in.TargetKeyID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	s.aliases[region+"/"+in.AliasName] = &alias{
		name: in.AliasName, region: region, target: k.id, created: now, updated: now,
	}
	return none, nil
}

func (s *Service) existingAlias(r *http.Request, name string) (*alias, error) {
	region := awsproto.Region(r)
	a, ok := s.aliases[region+"/"+name]
	if !ok {
		return nil, notFound("Alias %s is not found.", awsproto.ARN("kms", region, name))
	}
	return a, nil
}

func (s *Service) updateAlias(r *http.Request, body []byte) (any, error) {
	var in struct {
		AliasName   string
		TargetKeyID string `json:"TargetKeyId"`
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := checkAliasName(in.AliasName); err != nil {
		return nil, err
	}
	a, err := s.existingAlias(r, in.AliasName)
	if err != nil {
		return nil, err
	}
	k, err := s.target(r, in.TargetKeyID)
	if err != nil {
		return nil, err
	}
	old := s.keys[a.region+"/"+a.target]
	if old != nil && (old.spec != k.spec || old.usage != k.usage) {
		return nil, validation("An alias can only be moved to a key of the same type and usage.")
	}
	a.target, a.updated = k.id, time.Now().UTC()
	return none, nil
}

func (s *Service) deleteAlias(r *http.Request, body []byte) (any, error) {
	var in struct{ AliasName string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if err := checkAliasName(in.AliasName); err != nil {
		return nil, err
	}
	a, err := s.existingAlias(r, in.AliasName)
	if err != nil {
		return nil, err
	}
	delete(s.aliases, a.region+"/"+a.name)
	return none, nil
}

func (s *Service) listAliases(r *http.Request, body []byte) (any, error) {
	var in struct {
		KeyID  string `json:"KeyId"`
		Marker string
		Limit  int
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	var only string
	if in.KeyID != "" {
		k, err := s.resolve(r, in.KeyID)
		if err != nil {
			return nil, err
		}
		only = k.id
	}
	var as []*alias
	for _, a := range s.aliases {
		if a.region == region && (only == "" || a.target == only) {
			as = append(as, a)
		}
	}
	sort.Slice(as, func(i, j int) bool { return as[i].name < as[j].name })
	as, next, truncated, err := page(in.Marker, in.Limit, as)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(as))
	for _, a := range as {
		out = append(out, map[string]any{
			"AliasName": a.name, "AliasArn": awsproto.ARN("kms", a.region, a.name), "TargetKeyId": a.target,
			"CreationDate": epoch(a.created), "LastUpdatedDate": epoch(a.updated),
		})
	}
	return listResult("Aliases", out, next, truncated), nil
}
