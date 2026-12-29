// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package secretsmanager emulates AWS Secrets Manager: secrets with string or
// binary values, versions and staging labels (AWSCURRENT, AWSPREVIOUS), tags,
// and deletion with a recovery window.
package secretsmanager

import (
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// Response members used by several operations.
const (
	keyVersionID     = "VersionId"
	keyVersionStages = "VersionStages"
	keyCreatedDate   = "CreatedDate"
)

// Service is the Secrets Manager emulator.
type Service struct {
	awsproto.JSONService
	mu      sync.Mutex
	secrets map[string]*secret // by region + "/" + name
}

type secret struct {
	arn, name, region, description, kmsKeyID string
	created, changed, accessed               time.Time
	deleted                                  *time.Time
	tags                                     []Tag
	versions                                 map[string]*version
}

type version struct {
	id      string
	str     *string
	bin     []byte
	stages  []string
	created time.Time
}

// Tag is a resource tag.
type Tag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

// New returns a Secrets Manager emulator.
func New() *Service {
	s := &Service{secrets: map[string]*secret{}}
	s.JSONService = awsproto.JSONService{
		Ops: map[string]awsproto.JSONOp{
			"CreateSecret":         s.createSecret,
			"GetSecretValue":       s.getSecretValue,
			"BatchGetSecretValue":  s.batchGetSecretValue,
			"PutSecretValue":       s.putSecretValue,
			"UpdateSecret":         s.updateSecret,
			"DescribeSecret":       s.describeSecret,
			"ListSecrets":          s.listSecrets,
			"ListSecretVersionIds": s.listSecretVersionIDs,
			"DeleteSecret":         s.deleteSecret,
			"RestoreSecret":        s.restoreSecret,
			"TagResource":          s.tagResource,
			"UntagResource":        s.untagResource,
			"GetRandomPassword":    s.getRandomPassword,
			"GetResourcePolicy":    s.getResourcePolicy,
			"PutResourcePolicy":    s.putResourcePolicy,
			"DeleteResourcePolicy": s.putResourcePolicy,
		},
	}
	return s
}

func notFound() error {
	return awsproto.Errorf(
		http.StatusBadRequest,
		"ResourceNotFoundException",
		"Secrets Manager can't find the specified secret.",
	)
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

// find resolves a SecretId (name or ARN). It is called with s.mu held.
func (s *Service) find(r *http.Request, id string) (*secret, error) {
	region := awsproto.Region(r)
	if strings.HasPrefix(id, "arn:") {
		for _, sec := range s.secrets {
			if sec.arn == id || strings.HasPrefix(sec.arn, id+"-") {
				return sec, nil
			}
		}
		return nil, notFound()
	}
	if sec, ok := s.secrets[region+"/"+id]; ok {
		return sec, nil
	}
	return nil, notFound()
}

func (s *Service) findLive(r *http.Request, id string) (*secret, error) {
	sec, err := s.find(r, id)
	if err != nil {
		return nil, err
	}
	if sec.deleted != nil {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"InvalidRequestException",
			"You can't perform this operation on the secret because it was marked for deletion.",
		)
	}
	return sec, nil
}

func (sec *secret) current() *version {
	for _, v := range sec.versions {
		if hasStage(v, "AWSCURRENT") {
			return v
		}
	}
	return nil
}

func hasStage(v *version, stage string) bool {
	for _, s := range v.stages {
		if s == stage {
			return true
		}
	}
	return false
}

// addVersion makes a new AWSCURRENT version, moving AWSPREVIOUS along.
func (sec *secret) addVersion(id string, str *string, bin []byte, stages []string) *version {
	if id == "" {
		id = awsproto.NewID()
	}
	if len(stages) == 0 {
		stages = []string{"AWSCURRENT"}
	}
	isCurrent := false
	for _, st := range stages {
		isCurrent = isCurrent || st == "AWSCURRENT"
	}
	if isCurrent {
		for _, v := range sec.versions {
			v.stages = without(v.stages, "AWSPREVIOUS")
			if hasStage(v, "AWSCURRENT") {
				v.stages = append(without(v.stages, "AWSCURRENT"), "AWSPREVIOUS")
			}
		}
	}
	v := &version{id: id, str: str, bin: bin, stages: stages, created: time.Now()}
	sec.versions[id] = v
	// Versions with no stage left are dropped, as AWS eventually does.
	for vid, old := range sec.versions {
		if len(old.stages) == 0 {
			delete(sec.versions, vid)
		}
	}
	sec.changed = v.created
	return v
}

func without(list []string, s string) []string {
	out := list[:0:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

type valueInput struct {
	SecretId           string
	Name               string
	Description        *string
	KmsKeyId           *string
	SecretString       *string
	SecretBinary       []byte
	ClientRequestToken string
	VersionStages      []string
	Tags               []Tag
}

func (s *Service) createSecret(r *http.Request, body []byte) (any, error) {
	var in valueInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Name == "" {
		return nil, awsproto.Validation("Name is required")
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.secrets[region+"/"+in.Name]; ok {
		if existing.deleted != nil {
			return nil, awsproto.Errorf(
				http.StatusBadRequest,
				"InvalidRequestException",
				"You can't create this secret because a secret with this name is already scheduled for deletion.",
			)
		}
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ResourceExistsException",
			"The operation failed because the secret %s already exists.",
			in.Name,
		)
	}
	now := time.Now()
	sec := &secret{
		arn: awsproto.ARN(
			"secretsmanager",
			region,
			"secret:"+in.Name+"-"+awsproto.RandomString(6, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"),
		),
		name:     in.Name,
		region:   region,
		created:  now,
		changed:  now,
		tags:     in.Tags,
		versions: map[string]*version{},
	}
	if in.Description != nil {
		sec.description = *in.Description
	}
	if in.KmsKeyId != nil {
		sec.kmsKeyID = *in.KmsKeyId
	}
	out := map[string]any{"ARN": sec.arn, "Name": sec.name}
	if in.SecretString != nil || in.SecretBinary != nil {
		v := sec.addVersion(in.ClientRequestToken, in.SecretString, in.SecretBinary, nil)
		out[keyVersionID] = v.id
	}
	s.secrets[region+"/"+in.Name] = sec
	return out, nil
}

func (s *Service) value(sec *secret, versionID, stage string) (map[string]any, error) {
	var v *version
	switch {
	case versionID != "":
		v = sec.versions[versionID]
	case stage != "":
		for _, cand := range sec.versions {
			if hasStage(cand, stage) {
				v = cand
			}
		}
	default:
		v = sec.current()
	}
	if v == nil {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ResourceNotFoundException",
			"Secrets Manager can't find the specified secret value for staging label: AWSCURRENT",
		)
	}
	sec.accessed = time.Now()
	out := map[string]any{
		"ARN":            sec.arn,
		"Name":           sec.name,
		keyVersionID:     v.id,
		keyVersionStages: v.stages,
		keyCreatedDate:   epoch(v.created),
	}
	if v.str != nil {
		out["SecretString"] = *v.str
	}
	if v.bin != nil {
		out["SecretBinary"] = v.bin
	}
	return out, nil
}

func (s *Service) getSecretValue(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretId, VersionId, VersionStage string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.findLive(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	return s.value(sec, in.VersionId, in.VersionStage)
}

func (s *Service) batchGetSecretValue(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretIdList []string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	values, errs := []any{}, []any{}
	for _, id := range in.SecretIdList {
		sec, err := s.findLive(r, id)
		if err == nil {
			var v map[string]any
			if v, err = s.value(sec, "", ""); err == nil {
				values = append(values, v)
				continue
			}
		}
		e := err.(*awsproto.Error)
		errs = append(errs, map[string]string{"SecretId": id, "ErrorCode": e.Code, "Message": e.Message})
	}
	return map[string]any{"SecretValues": values, "Errors": errs}, nil
}

func (s *Service) putSecretValue(r *http.Request, body []byte) (any, error) {
	var in valueInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.findLive(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	if v, ok := sec.versions[in.ClientRequestToken]; ok && in.ClientRequestToken != "" {
		return map[string]any{"ARN": sec.arn, "Name": sec.name, keyVersionID: v.id, keyVersionStages: v.stages}, nil
	}
	v := sec.addVersion(in.ClientRequestToken, in.SecretString, in.SecretBinary, in.VersionStages)
	return map[string]any{"ARN": sec.arn, "Name": sec.name, keyVersionID: v.id, keyVersionStages: v.stages}, nil
}

func (s *Service) updateSecret(r *http.Request, body []byte) (any, error) {
	var in valueInput
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.findLive(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	if in.Description != nil {
		sec.description = *in.Description
	}
	if in.KmsKeyId != nil {
		sec.kmsKeyID = *in.KmsKeyId
	}
	sec.changed = time.Now()
	out := map[string]any{"ARN": sec.arn, "Name": sec.name}
	if in.SecretString != nil || in.SecretBinary != nil {
		out[keyVersionID] = sec.addVersion(in.ClientRequestToken, in.SecretString, in.SecretBinary, nil).id
	}
	return out, nil
}

func (sec *secret) describe() map[string]any {
	stages := map[string][]string{}
	for id, v := range sec.versions {
		stages[id] = v.stages
	}
	out := map[string]any{
		"ARN": sec.arn, "Name": sec.name, keyCreatedDate: epoch(sec.created), "LastChangedDate": epoch(sec.changed),
		"VersionIdsToStages": stages, "Tags": sec.tags, "RotationEnabled": false,
	}
	if sec.tags == nil {
		out["Tags"] = []Tag{}
	}
	if sec.description != "" {
		out["Description"] = sec.description
	}
	if sec.kmsKeyID != "" {
		out["KmsKeyId"] = sec.kmsKeyID
	}
	if !sec.accessed.IsZero() {
		out["LastAccessedDate"] = epoch(sec.accessed.Truncate(24 * time.Hour))
	}
	if sec.deleted != nil {
		out["DeletedDate"] = epoch(*sec.deleted)
	}
	return out
}

func (s *Service) describeSecret(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretId string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	return sec.describe(), nil
}

func (s *Service) listSecrets(r *http.Request, body []byte) (any, error) {
	var in struct {
		IncludePlannedDeletion bool
		Filters                []struct {
			Key    string
			Values []string
		}
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	list := []map[string]any{}
	names := []string{}
	byName := map[string]*secret{}
	for _, sec := range s.secrets {
		if sec.region != region || (sec.deleted != nil && !in.IncludePlannedDeletion) {
			continue
		}
		if !matchesFilters(sec, in.Filters) {
			continue
		}
		names = append(names, sec.name)
		byName[sec.name] = sec
	}
	sort.Strings(names)
	for _, n := range names {
		d := byName[n].describe()
		d["SecretVersionsToStages"] = d["VersionIdsToStages"]
		delete(d, "VersionIdsToStages")
		list = append(list, d)
	}
	return map[string]any{"SecretList": list}, nil
}

func matchesFilters(sec *secret, filters []struct {
	Key    string
	Values []string
},
) bool {
	for _, f := range filters {
		ok := false
		for _, v := range f.Values {
			neg := strings.HasPrefix(v, "!")
			v = strings.TrimPrefix(v, "!")
			var hit bool
			switch f.Key {
			case "name":
				hit = strings.HasPrefix(sec.name, v)
			case "description":
				hit = strings.Contains(sec.description, v)
			case "tag-key":
				for _, t := range sec.tags {
					hit = hit || strings.HasPrefix(t.Key, v)
				}
			case "tag-value":
				for _, t := range sec.tags {
					hit = hit || strings.HasPrefix(t.Value, v)
				}
			case "all":
				hit = strings.Contains(sec.name, v) || strings.Contains(sec.description, v)
			default:
				hit = true
			}
			ok = ok || hit != neg
		}
		if !ok {
			return false
		}
	}
	return true
}

func (s *Service) listSecretVersionIDs(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretId string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	versions := []map[string]any{}
	for _, v := range sec.versions {
		versions = append(
			versions,
			map[string]any{keyVersionID: v.id, keyVersionStages: v.stages, keyCreatedDate: epoch(v.created)},
		)
	}
	return map[string]any{"ARN": sec.arn, "Name": sec.name, "Versions": versions}, nil
}

func (s *Service) deleteSecret(r *http.Request, body []byte) (any, error) {
	var in struct {
		SecretId                   string
		RecoveryWindowInDays       int
		ForceDeleteWithoutRecovery bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if in.ForceDeleteWithoutRecovery {
		delete(s.secrets, sec.region+"/"+sec.name)
		return map[string]any{"ARN": sec.arn, "Name": sec.name, "DeletionDate": epoch(now)}, nil
	}
	days := in.RecoveryWindowInDays
	if days == 0 {
		days = 30
	}
	sec.deleted = &now
	return map[string]any{"ARN": sec.arn, "Name": sec.name, "DeletionDate": epoch(now.AddDate(0, 0, days))}, nil
}

func (s *Service) restoreSecret(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretId string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	sec.deleted = nil
	return map[string]any{"ARN": sec.arn, "Name": sec.name}, nil
}

func (s *Service) tagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		SecretId string
		Tags     []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	for _, t := range in.Tags {
		replaced := false
		for i := range sec.tags {
			if sec.tags[i].Key == t.Key {
				sec.tags[i].Value, replaced = t.Value, true
			}
		}
		if !replaced {
			sec.tags = append(sec.tags, t)
		}
	}
	return nil, nil
}

func (s *Service) untagResource(r *http.Request, body []byte) (any, error) {
	var in struct {
		SecretId string
		TagKeys  []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	kept := sec.tags[:0]
	for _, t := range sec.tags {
		drop := false
		for _, k := range in.TagKeys {
			drop = drop || k == t.Key
		}
		if !drop {
			kept = append(kept, t)
		}
	}
	sec.tags = kept
	return nil, nil
}

func (s *Service) getRandomPassword(_ *http.Request, body []byte) (any, error) {
	var in struct {
		PasswordLength                                                                       int
		ExcludeCharacters                                                                    string
		ExcludeNumbers, ExcludePunctuation, ExcludeUppercase, ExcludeLowercase, IncludeSpace bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.PasswordLength == 0 {
		in.PasswordLength = 32
	}
	var alphabet strings.Builder
	add := func(skip bool, chars string) {
		if !skip {
			alphabet.WriteString(chars)
		}
	}
	add(in.ExcludeLowercase, "abcdefghijklmnopqrstuvwxyz")
	add(in.ExcludeUppercase, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	add(in.ExcludeNumbers, "0123456789")
	add(in.ExcludePunctuation, "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~")
	add(!in.IncludeSpace, " ")
	chars := alphabet.String()
	for _, c := range in.ExcludeCharacters {
		chars = strings.ReplaceAll(chars, string(c), "")
	}
	if chars == "" {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidParameterException", "every character is excluded")
	}
	return map[string]string{"RandomPassword": awsproto.RandomString(in.PasswordLength, chars)}, nil
}

func (s *Service) getResourcePolicy(r *http.Request, body []byte) (any, error) {
	var in struct{ SecretId string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sec, err := s.find(r, in.SecretId)
	if err != nil {
		return nil, err
	}
	return map[string]string{"ARN": sec.arn, "Name": sec.name}, nil
}

func (s *Service) putResourcePolicy(r *http.Request, body []byte) (any, error) {
	return s.getResourcePolicy(r, body)
}
