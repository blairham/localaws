// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package iam emulates AWS IAM's control plane: users and their access keys,
// groups, roles, instance profiles, managed and inline policies, and tags.
// Nothing is enforced: a policy is stored, versioned and attached exactly as
// IAM would, but no request is ever checked against one.
//
// IAM is global: every resource is in the account, whatever region a
// request is signed for, and its ARNs have no region.
package iam

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	// awsManagedPrefix is the ARN prefix of the policies AWS owns, which any
	// account can attach and none can change.
	awsManagedPrefix = "arn:aws:iam::aws:policy"
	idAlphabet       = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	secretAlphabet   = idAlphabet + "abcdefghijklmnopqrstuvwxyz+/"
	defaultMaxItems  = 100
	maxPolicyVersion = 5
)

// none is the result of an operation whose response carries no result
// element: QueryService writes the bare response for a nil result.
var none any

// Service is the IAM emulator.
type Service struct {
	awsproto.QueryService
	users    map[string]*user
	groups   map[string]*group
	roles    map[string]*role
	policies map[string]*policy
	profiles map[string]*profile
	keys     map[string]*accessKey
	mu       sync.Mutex
}

// New returns an IAM emulator.
func New() *Service {
	s := &Service{
		users:    map[string]*user{},
		groups:   map[string]*group{},
		roles:    map[string]*role{},
		policies: map[string]*policy{},
		profiles: map[string]*profile{},
		keys:     map[string]*accessKey{},
	}
	ops := map[string]awsproto.QueryOp{}
	s.principalOps(ops)
	s.policyOps(ops)
	for name, op := range ops {
		ops[name] = s.locked(op)
	}
	s.QueryService = awsproto.QueryService{XMLNS: "https://iam.amazonaws.com/doc/2010-05-08/", Ops: ops}
	return s
}

// locked runs op holding the service's lock: IAM's operations touch several
// maps at once (a delete checks attachments, memberships and profiles).
func (s *Service) locked(op awsproto.QueryOp) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return op(r)
	}
}

// entity is what every IAM resource has.
type entity struct {
	name, path, id, arn string
	created             time.Time
	tags                []Tag
}

func newEntity(r *http.Request, kind, idPrefix, name string) (entity, error) {
	p, err := pathOf(r)
	if err != nil {
		return entity{}, err
	}
	return entity{
		name:    name,
		path:    p,
		id:      idPrefix + awsproto.RandomString(17, idAlphabet),
		arn:     "arn:aws:iam::" + awsproto.AccountID + ":" + kind + p + name,
		created: time.Now().UTC(),
		tags:    parseTags(r),
	}, nil
}

// Tag is an IAM tag, as the wire carries it.
type Tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

func parseTags(r *http.Request) []Tag {
	var tags []Tag
	for _, t := range awsproto.IndexedParams(r.Form, "Tags.member") {
		tags = mergeTags(tags, []Tag{{Key: t["Key"], Value: t["Value"]}})
	}
	return tags
}

func mergeTags(have, add []Tag) []Tag {
	for _, t := range add {
		i := slices.IndexFunc(have, func(h Tag) bool { return h.Key == t.Key })
		if i >= 0 {
			have[i].Value = t.Value
		} else {
			have = append(have, t)
		}
	}
	return have
}

func removeTags(have []Tag, keys []string) []Tag {
	return slices.DeleteFunc(have, func(t Tag) bool { return slices.Contains(keys, t.Key) })
}

// members is a list parameter: Prefix.member.1, Prefix.member.2, ...
func members(r *http.Request, prefix string) []string {
	params := awsproto.IndexedParams(r.Form, prefix+".member")
	out := make([]string, 0, len(params))
	for _, m := range params {
		out = append(out, m[""])
	}
	return out
}

// fields marshals as one element per pair, in order: the shape of the
// results whose element names depend on the kind of principal
// (UserName, GroupName or RoleName).
type fields [][2]string

// MarshalXML implements xml.Marshaler.
func (f fields) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	if err := e.EncodeToken(start); err != nil {
		return err
	}
	for _, kv := range f {
		if err := e.EncodeElement(kv[1], xml.StartElement{Name: xml.Name{Local: kv[0]}}); err != nil {
			return err
		}
	}
	return e.EncodeToken(start.End())
}

var (
	nameRE = regexp.MustCompile(`^[\w+=,.@-]+$`)
	pathRE = regexp.MustCompile(`^/([\x21-\x7E]*/)?$`)
)

// name is a required name parameter, checked as IAM checks names.
func name(r *http.Request, param string, maxLen int) (string, error) {
	v := r.Form.Get(param)
	if v == "" {
		return "", validation("1 validation error detected: Value null at '%s' failed to satisfy constraint: "+
			"Member must not be null", lowerFirst(param))
	}
	if len(v) > maxLen || !nameRE.MatchString(v) {
		return "", validation("1 validation error detected: Value '%s' at '%s' failed to satisfy constraint: "+
			"Member must satisfy regular expression pattern: [\\w+=,.@-]+ and have length at most %d",
			v, lowerFirst(param), maxLen)
	}
	return v, nil
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func pathOf(r *http.Request) (string, error) {
	p := r.Form.Get("Path")
	if p == "" {
		return "/", nil
	}
	if len(p) > 512 || !pathRE.MatchString(p) {
		return "", validation("The specified value for path is invalid. It must begin and end with / and "+
			"contain only alphanumeric characters and/or / characters. (%s)", p)
	}
	return p, nil
}

// document is a required policy document parameter: a JSON object.
func document(r *http.Request, param string) (string, error) {
	doc := r.Form.Get(param)
	if doc == "" {
		return "", validation("1 validation error detected: Value null at '%s' failed to satisfy constraint: "+
			"Member must not be null", lowerFirst(param))
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(doc), &obj); err != nil {
		return "", awsproto.Errorf(http.StatusBadRequest, "MalformedPolicyDocument",
			"This policy contains invalid Json")
	}
	if _, ok := obj["Statement"]; !ok {
		return "", awsproto.Errorf(http.StatusBadRequest, "MalformedPolicyDocument",
			"Syntax errors in policy.")
	}
	return doc, nil
}

// encodeDoc is a policy document as IAM returns it: percent-encoded, as
// RFC 3986 encodes it (a space is %20).
func encodeDoc(doc string) string {
	return strings.ReplaceAll(url.QueryEscape(doc), "+", "%20")
}

func isoTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// page cuts items to the request's Marker and MaxItems, returning whether
// more remain and the marker that resumes after this page.
func page[T any](r *http.Request, items []T) ([]T, bool, string, error) {
	start := 0
	if m := r.Form.Get("Marker"); m != "" {
		n, err := strconv.Atoi(m)
		if err != nil || n < 0 || n > len(items) {
			return nil, false, "", validation("Invalid Marker: %s", m)
		}
		start = n
	}
	limit := defaultMaxItems
	if v := r.Form.Get("MaxItems"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			return nil, false, "", validation("Invalid MaxItems: %s (1 to 1000)", v)
		}
		limit = n
	}
	end := min(start+limit, len(items))
	if end < len(items) {
		return items[start:end], true, strconv.Itoa(end), nil
	}
	return items[start:end], false, "", nil
}

// sortedKeys is a map's keys, sorted, filtered by the request's PathPrefix
// when path says what each key's path is.
func sortedKeys[V any](r *http.Request, m map[string]V, path func(V) string) []string {
	prefix := r.Form.Get("PathPrefix")
	keys := make([]string, 0, len(m))
	for k, v := range m {
		if prefix == "" || strings.HasPrefix(path(v), prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func validation(format string, args ...any) error {
	return awsproto.Errorf(http.StatusBadRequest, "ValidationError", format, args...)
}

func noSuch(kind, name string) error {
	return awsproto.Errorf(http.StatusNotFound, "NoSuchEntity", "The %s with name %s cannot be found.", kind, name)
}

func alreadyExists(kind, name string) error {
	return awsproto.Errorf(http.StatusConflict, "EntityAlreadyExists", "%s with name %s already exists.", kind, name)
}

func deleteConflict(format string, args ...any) error {
	return awsproto.Errorf(http.StatusConflict, "DeleteConflict", format, args...)
}
