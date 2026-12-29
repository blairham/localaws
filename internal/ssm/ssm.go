// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package ssm emulates the Parameter Store of AWS Systems Manager: String,
// StringList and SecureString parameters, versions and history, labels-free
// version selectors (name:3), hierarchies (GetParametersByPath), and tags.
package ssm

import (
	"crypto/cipher"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	typeSecureString = "SecureString"
	fieldName        = "Name"
	fieldDataType    = "DataType"
	fieldModified    = "LastModifiedDate"
	fieldParameters  = "Parameters"
	fieldTier        = "Tier"
	fieldType        = "Type"
	fieldValue       = "Value"
	fieldVersion     = "Version"
)

// Service is the Parameter Store emulator.
type Service struct {
	awsproto.JSONService
	mu     sync.Mutex
	params map[string]*parameter // by region + "|" + name
	seal   cipher.AEAD           // seals SecureString values; see sealed
}

type parameter struct {
	name, region string
	history      []*paramVersion
	tags         []Tag
}

type paramVersion struct {
	Type, Value, Description, KeyID, AllowedPattern, Tier, DataType string
	// Sealed is a SecureString's value as AWS returns it to a caller that
	// does not ask for plaintext: base64 ciphertext, fixed per version.
	Sealed   string
	Version  int64
	Modified time.Time
}

// Tag is a resource tag.
type Tag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

// New returns a Parameter Store emulator.
func New() *Service {
	s := &Service{params: map[string]*parameter{}, seal: newSeal()}
	s.JSONService = awsproto.JSONService{
		Ops: map[string]awsproto.JSONOp{
			"PutParameter":           s.putParameter,
			"GetParameter":           s.getParameter,
			"GetParameters":          s.getParameters,
			"GetParametersByPath":    s.getParametersByPath,
			"GetParameterHistory":    s.getParameterHistory,
			"DeleteParameter":        s.deleteParameter,
			"DeleteParameters":       s.deleteParameters,
			"DescribeParameters":     s.describeParameters,
			"AddTagsToResource":      s.addTags,
			"RemoveTagsFromResource": s.removeTags,
			"ListTagsForResource":    s.listTags,
		},
	}
	return s
}

func notFound(name string) error {
	return awsproto.Errorf(http.StatusBadRequest, "ParameterNotFound", "Parameter %s not found.", name)
}

func epoch(t time.Time) float64 { return float64(t.UnixMilli()) / 1000 }

func (p *parameter) latest() *paramVersion { return p.history[len(p.history)-1] }

func (p *parameter) arn() string {
	return awsproto.ARN("ssm", p.region, "parameter/"+strings.TrimPrefix(p.name, "/"))
}

// resolve splits "name:version" and finds that version. It is called with s.mu held.
func (s *Service) resolve(r *http.Request, ref string) (*parameter, *paramVersion, error) {
	name, sel := ref, ""
	if i := strings.LastIndexByte(ref, ':'); i > 0 && !strings.HasPrefix(ref, "arn:") {
		name, sel = ref[:i], ref[i+1:]
	}
	if strings.HasPrefix(name, "arn:") {
		if i := strings.Index(name, ":parameter"); i >= 0 {
			name = name[i+len(":parameter"):]
		}
	}
	region := awsproto.Region(r)
	var p *parameter
	ok := false
	for _, cand := range []string{name, "/" + name, strings.TrimPrefix(name, "/")} {
		if p, ok = s.params[region+"|"+cand]; ok {
			break
		}
	}
	if !ok {
		return nil, nil, notFound(ref)
	}
	if sel == "" {
		return p, p.latest(), nil
	}
	n, err := strconv.ParseInt(sel, 10, 64)
	if err != nil {
		return nil, nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ParameterVersionLabelNotFound",
			"labels are not supported by localaws: %s",
			ref,
		)
	}
	for _, v := range p.history {
		if v.Version == n {
			return p, v, nil
		}
	}
	return nil, nil, awsproto.Errorf(
		http.StatusBadRequest,
		"ParameterVersionNotFound",
		"Version %d of parameter %s not found.",
		n,
		name,
	)
}

func view(p *parameter, v *paramVersion, selector string, plain bool) map[string]any {
	out := map[string]any{
		fieldName: p.name, fieldType: v.Type, fieldValue: v.shown(plain), fieldVersion: v.Version,
		fieldModified: epoch(v.Modified), "ARN": p.arn(), fieldDataType: v.DataType,
	}
	if selector != "" {
		out["Selector"] = selector
	}
	return out
}

func (s *Service) putParameter(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name, Value, Type, Description, KeyId, AllowedPattern, Tier, DataType string
		Overwrite                                                             bool
		Tags                                                                  []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if in.Name == "" || in.Value == "" {
		return nil, awsproto.Validation("Name and Value are required")
	}
	if in.Tier == "" {
		in.Tier = "Standard"
	}
	if in.DataType == "" {
		in.DataType = "text"
	}
	region := awsproto.Region(r)
	key := region + "|" + in.Name
	s.mu.Lock()
	defer s.mu.Unlock()
	p, exists := s.params[key]
	if exists && !in.Overwrite {
		return nil, awsproto.Errorf(
			http.StatusBadRequest,
			"ParameterAlreadyExists",
			"The parameter already exists. To overwrite this value, set the overwrite option in the request to true.",
		)
	}
	if exists && len(in.Tags) > 0 {
		return nil, awsproto.Validation("Invalid request: tags and overwrite can't be used together.")
	}
	if !exists {
		if in.Type == "" {
			in.Type = "String"
		}
		p = &parameter{name: in.Name, region: region, tags: in.Tags}
		s.params[key] = p
	}
	prev := int64(0)
	if exists {
		last := p.latest()
		prev = last.Version
		if in.Type == "" {
			in.Type = last.Type
		}
		if in.Description == "" {
			in.Description = last.Description
		}
	}
	if in.Type == typeSecureString && in.KeyId == "" {
		in.KeyId = "alias/aws/ssm"
	}
	v := &paramVersion{
		Type:           in.Type,
		Value:          in.Value,
		Description:    in.Description,
		KeyID:          in.KeyId,
		AllowedPattern: in.AllowedPattern,
		Tier:           in.Tier,
		DataType:       in.DataType,
		Version:        prev + 1,
		Modified:       time.Now(),
	}
	if v.Type == typeSecureString {
		v.Sealed = s.sealed(v.Value)
	}
	p.history = append(p.history, v)
	return map[string]any{fieldVersion: v.Version, fieldTier: v.Tier}, nil
}

func (s *Service) getParameter(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name           string
		WithDecryption bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, v, err := s.resolve(r, in.Name)
	if err != nil {
		return nil, err
	}
	sel := ""
	if strings.Contains(in.Name, ":") && !strings.HasPrefix(in.Name, "arn:") {
		sel = in.Name[strings.LastIndexByte(in.Name, ':'):]
	}
	return map[string]any{"Parameter": view(p, v, sel, in.WithDecryption)}, nil
}

func (s *Service) getParameters(r *http.Request, body []byte) (any, error) {
	var in struct {
		Names          []string
		WithDecryption bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found, invalid := []any{}, []string{}
	for _, name := range in.Names {
		p, v, err := s.resolve(r, name)
		if err != nil {
			invalid = append(invalid, name)
			continue
		}
		found = append(found, view(p, v, "", in.WithDecryption))
	}
	return map[string]any{fieldParameters: found, "InvalidParameters": invalid}, nil
}

func (s *Service) getParametersByPath(r *http.Request, body []byte) (any, error) {
	var in struct {
		Path             string
		Recursive        bool
		WithDecryption   bool
		MaxResults       int
		NextToken        string
		ParameterFilters []filter
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(in.Path, "/") {
		return nil, awsproto.Validation(
			"The parameter doesn't meet the parameter name requirements. The parameter name must begin with a forward slash \"/\".",
		)
	}
	prefix := strings.TrimSuffix(in.Path, "/") + "/"
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, p := range s.params {
		if p.region != region || !strings.HasPrefix(p.name, prefix) {
			continue
		}
		if !in.Recursive && strings.Contains(p.name[len(prefix):], "/") {
			continue
		}
		if !matchFilters(p, in.ParameterFilters) {
			continue
		}
		names = append(names, p.name)
	}
	sort.Strings(names)
	page, next := paginate(names, in.NextToken, in.MaxResults, 10)
	out := []any{}
	for _, n := range page {
		p := s.params[region+"|"+n]
		out = append(out, view(p, p.latest(), "", in.WithDecryption))
	}
	res := map[string]any{fieldParameters: out}
	if next != "" {
		res["NextToken"] = next
	}
	return res, nil
}

type filter struct {
	Key, Option string
	Values      []string
}

func matchFilters(p *parameter, filters []filter) bool {
	v := p.latest()
	for _, f := range filters {
		ok := len(f.Values) == 0
		for _, want := range f.Values {
			var got string
			switch f.Key {
			case fieldName:
				got = p.name
			case fieldType:
				got = v.Type
			case "KeyId":
				got = v.KeyID
			case fieldTier:
				got = v.Tier
			case fieldDataType:
				got = v.DataType
			case "Path":
				got = p.name
			default:
				if tag, ok := strings.CutPrefix(f.Key, "tag:"); ok {
					for _, t := range p.tags {
						if t.Key == tag {
							got = t.Value
						}
					}
				} else {
					ok = true
					continue
				}
			}
			switch f.Option {
			case "BeginsWith":
				ok = ok || strings.HasPrefix(got, want) ||
					strings.HasPrefix(strings.TrimPrefix(got, "/"), strings.TrimPrefix(want, "/"))
			case "Contains":
				ok = ok || strings.Contains(got, want)
			case "Recursive", "OneLevel":
				ok = ok || strings.HasPrefix(got, strings.TrimSuffix(want, "/")+"/")
			default:
				ok = ok || got == want || strings.TrimPrefix(got, "/") == strings.TrimPrefix(want, "/")
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// paginate pages a sorted list of names, the token being the first name of the next page.
func paginate(names []string, token string, maxResults, def int) ([]string, string) {
	if token != "" {
		names = names[sort.SearchStrings(names, token):]
	}
	if maxResults <= 0 {
		maxResults = def
	}
	if len(names) > maxResults {
		return names[:maxResults], names[maxResults]
	}
	return names, ""
}

func (s *Service) getParameterHistory(r *http.Request, body []byte) (any, error) {
	var in struct {
		Name           string
		WithDecryption bool
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _, err := s.resolve(r, in.Name)
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, v := range p.history {
		out = append(out, map[string]any{
			fieldName:          p.name,
			fieldType:          v.Type,
			fieldValue:         v.shown(in.WithDecryption),
			fieldVersion:       v.Version,
			"Description":      v.Description,
			fieldModified:      epoch(v.Modified),
			"LastModifiedUser": "arn:aws:iam::" + awsproto.AccountID + ":root",
			fieldTier:          v.Tier,
			fieldDataType:      v.DataType,
			"Labels":           []string{},
			"Policies":         []any{},
		})
	}
	return map[string]any{fieldParameters: out}, nil
}

func (s *Service) deleteParameter(r *http.Request, body []byte) (any, error) {
	var in struct{ Name string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, _, err := s.resolve(r, in.Name)
	if err != nil {
		return nil, err
	}
	delete(s.params, p.region+"|"+p.name)
	return nil, nil
}

func (s *Service) deleteParameters(r *http.Request, body []byte) (any, error) {
	var in struct{ Names []string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	deleted, invalid := []string{}, []string{}
	for _, n := range in.Names {
		p, _, err := s.resolve(r, n)
		if err != nil {
			invalid = append(invalid, n)
			continue
		}
		delete(s.params, p.region+"|"+p.name)
		deleted = append(deleted, n)
	}
	return map[string]any{"DeletedParameters": deleted, "InvalidParameters": invalid}, nil
}

func (s *Service) describeParameters(r *http.Request, body []byte) (any, error) {
	var in struct {
		ParameterFilters []filter
		Filters          []struct {
			Key    string
			Values []string
		}
		MaxResults int
		NextToken  string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	for _, f := range in.Filters {
		in.ParameterFilters = append(in.ParameterFilters, filter{Key: f.Key, Option: "Equals", Values: f.Values})
	}
	region := awsproto.Region(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, p := range s.params {
		if p.region == region && matchFilters(p, in.ParameterFilters) {
			names = append(names, p.name)
		}
	}
	sort.Strings(names)
	page, next := paginate(names, in.NextToken, in.MaxResults, 50)
	out := []any{}
	for _, n := range page {
		p := s.params[region+"|"+n]
		v := p.latest()
		m := map[string]any{
			fieldName:          p.name,
			"ARN":              p.arn(),
			fieldType:          v.Type,
			fieldVersion:       v.Version,
			fieldModified:      epoch(v.Modified),
			"LastModifiedUser": "arn:aws:iam::" + awsproto.AccountID + ":root",
			fieldTier:          v.Tier,
			fieldDataType:      v.DataType,
			"Policies":         []any{},
		}
		if v.Description != "" {
			m["Description"] = v.Description
		}
		if v.KeyID != "" {
			m["KeyId"] = v.KeyID
		}
		if v.AllowedPattern != "" {
			m["AllowedPattern"] = v.AllowedPattern
		}
		out = append(out, m)
	}
	res := map[string]any{fieldParameters: out}
	if next != "" {
		res["NextToken"] = next
	}
	return res, nil
}

func (s *Service) tagged(r *http.Request, resourceType, id string) (*parameter, error) {
	if resourceType != "Parameter" {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidResourceType", "localaws tags only parameters")
	}
	p, _, err := s.resolve(r, id)
	if err != nil {
		return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidResourceId", "The resource ID is not valid.")
	}
	return p, nil
}

func (s *Service) addTags(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceType, ResourceId string
		Tags                     []Tag
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.tagged(r, in.ResourceType, in.ResourceId)
	if err != nil {
		return nil, err
	}
	for _, t := range in.Tags {
		replaced := false
		for i := range p.tags {
			if p.tags[i].Key == t.Key {
				p.tags[i].Value, replaced = t.Value, true
			}
		}
		if !replaced {
			p.tags = append(p.tags, t)
		}
	}
	return nil, nil
}

func (s *Service) removeTags(r *http.Request, body []byte) (any, error) {
	var in struct {
		ResourceType, ResourceId string
		TagKeys                  []string
	}
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.tagged(r, in.ResourceType, in.ResourceId)
	if err != nil {
		return nil, err
	}
	kept := p.tags[:0]
	for _, t := range p.tags {
		drop := false
		for _, k := range in.TagKeys {
			drop = drop || k == t.Key
		}
		if !drop {
			kept = append(kept, t)
		}
	}
	p.tags = kept
	return nil, nil
}

func (s *Service) listTags(r *http.Request, body []byte) (any, error) {
	var in struct{ ResourceType, ResourceId string }
	if err := awsproto.Decode(body, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.tagged(r, in.ResourceType, in.ResourceId)
	if err != nil {
		return nil, err
	}
	tags := p.tags
	if tags == nil {
		tags = []Tag{}
	}
	return map[string]any{"TagList": tags}, nil
}
