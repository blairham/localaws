// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package iam

import (
	"crypto/sha256"
	"encoding/base32"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

type policy struct {
	updated     time.Time
	description string
	defaultV    string
	entity
	versions []*version
	nextV    int
}

type version struct {
	created time.Time
	id      string
	doc     string
}

type policyXML struct {
	PolicyName                    string `xml:"PolicyName"`
	PolicyID                      string `xml:"PolicyId"`
	Arn                           string `xml:"Arn"`
	Path                          string `xml:"Path"`
	DefaultVersionID              string `xml:"DefaultVersionId"`
	Description                   string `xml:"Description,omitempty"`
	CreateDate                    string `xml:"CreateDate"`
	UpdateDate                    string `xml:"UpdateDate"`
	Tags                          []Tag  `xml:"Tags>member,omitempty"`
	AttachmentCount               int    `xml:"AttachmentCount"`
	PermissionsBoundaryUsageCount int    `xml:"PermissionsBoundaryUsageCount"`
	IsAttachable                  bool   `xml:"IsAttachable"`
}

func (s *Service) policyXML(p *policy) policyXML {
	return policyXML{
		PolicyName: p.name, PolicyID: p.id, Arn: p.arn, Path: p.path, DefaultVersionID: p.defaultV,
		AttachmentCount: s.attachments(p.arn), IsAttachable: true, Description: p.description,
		CreateDate: isoTime(p.created), UpdateDate: isoTime(p.updated), Tags: p.tags,
	}
}

type versionXML struct {
	Document         string `xml:"Document,omitempty"`
	VersionID        string `xml:"VersionId"`
	CreateDate       string `xml:"CreateDate"`
	IsDefaultVersion bool   `xml:"IsDefaultVersion"`
}

// kind is one of the three principals policies go on, with the names its
// operations and parameters use.
type kind struct {
	find  func(name string) (*principal, error)
	title string
	param string
	noun  string
}

func (s *Service) kinds() []kind {
	return []kind{
		{title: "User", param: "UserName", noun: "user", find: func(n string) (*principal, error) {
			if u, ok := s.users[n]; ok {
				return &u.principal, nil
			}
			return nil, noSuch("user", n)
		}},
		{title: "Group", param: "GroupName", noun: "group", find: func(n string) (*principal, error) {
			if g, ok := s.groups[n]; ok {
				return &g.principal, nil
			}
			return nil, noSuch("group", n)
		}},
		{title: "Role", param: "RoleName", noun: "role", find: func(n string) (*principal, error) {
			if ro, ok := s.roles[n]; ok {
				return &ro.principal, nil
			}
			return nil, noSuch("role", n)
		}},
	}
}

func (s *Service) policyOps(ops map[string]awsproto.QueryOp) {
	ops["CreatePolicy"] = s.createPolicy
	ops["GetPolicy"] = s.getPolicy
	ops["ListPolicies"] = s.listPolicies
	ops["DeletePolicy"] = s.deletePolicy
	ops["CreatePolicyVersion"] = s.createPolicyVersion
	ops["GetPolicyVersion"] = s.getPolicyVersion
	ops["ListPolicyVersions"] = s.listPolicyVersions
	ops["DeletePolicyVersion"] = s.deletePolicyVersion
	ops["SetDefaultPolicyVersion"] = s.setDefaultPolicyVersion
	ops["ListEntitiesForPolicy"] = s.listEntitiesForPolicy
	s.tagOps(ops, "Policy", "PolicyArn", func(arn string) (*entity, error) {
		p, err := s.localPolicy(arn)
		if err != nil {
			return nil, err
		}
		return &p.entity, nil
	})
	for _, k := range s.kinds() {
		ops["Attach"+k.title+"Policy"] = s.attach(k)
		ops["Detach"+k.title+"Policy"] = s.detach(k)
		ops["ListAttached"+k.title+"Policies"] = s.listAttached(k)
		ops["Put"+k.title+"Policy"] = s.putInline(k)
		ops["Get"+k.title+"Policy"] = s.getInline(k)
		ops["Delete"+k.title+"Policy"] = s.deleteInline(k)
		ops["List"+k.title+"Policies"] = s.listInline(k)
	}
}

func noSuchPolicy(arn string) error {
	return awsproto.Errorf(http.StatusNotFound, "NoSuchEntity", "Policy %s does not exist or is not attachable.", arn)
}

func (s *Service) localPolicy(arn string) (*policy, error) {
	if p, ok := s.policies[arn]; ok {
		return p, nil
	}
	return nil, noSuchPolicy(arn)
}

// awsManaged is an AWS managed policy, as far as localaws knows one: any
// ARN under arn:aws:iam::aws:policy/ is taken to exist, since localaws
// does not carry AWS's catalog, and its document is not known.
func awsManaged(arn string) (*policy, bool) {
	rest, ok := strings.CutPrefix(arn, awsManagedPrefix)
	if !ok || !strings.HasPrefix(rest, "/") || strings.HasSuffix(rest, "/") {
		return nil, false
	}
	i := strings.LastIndexByte(rest, '/')
	epoch := time.Date(2015, 2, 6, 18, 39, 46, 0, time.UTC)
	return &policy{
		entity: entity{
			name: rest[i+1:], path: rest[:i+1], arn: arn, created: epoch,
			id: stableID("ANPA", arn),
		},
		defaultV: "v1",
		updated:  epoch,
	}, true
}

// stableID is an IAM-shaped ID derived from key, so the same AWS managed
// policy has the same ID on every call.
func stableID(prefix, key string) string {
	sum := sha256.Sum256([]byte(key))
	return prefix + base32.StdEncoding.EncodeToString(sum[:])[:17]
}

// anyPolicy is a local or AWS managed policy.
func (s *Service) anyPolicy(arn string) (*policy, error) {
	if p, ok := s.policies[arn]; ok {
		return p, nil
	}
	if p, ok := awsManaged(arn); ok {
		return p, nil
	}
	return nil, noSuchPolicy(arn)
}

// attachments counts the principals a policy is attached to.
func (s *Service) attachments(arn string) int {
	n := 0
	for _, u := range s.users {
		if slices.Contains(u.attached, arn) {
			n++
		}
	}
	for _, g := range s.groups {
		if slices.Contains(g.attached, arn) {
			n++
		}
	}
	for _, ro := range s.roles {
		if slices.Contains(ro.attached, arn) {
			n++
		}
	}
	return n
}

func (s *Service) createPolicy(r *http.Request) (any, error) {
	n, err := name(r, "PolicyName", 128)
	if err != nil {
		return nil, err
	}
	doc, err := document(r, "PolicyDocument")
	if err != nil {
		return nil, err
	}
	e, err := newEntity(r, "policy", "ANPA", n)
	if err != nil {
		return nil, err
	}
	if _, ok := s.policies[e.arn]; ok {
		return nil, awsproto.Errorf(http.StatusConflict, "EntityAlreadyExists",
			"A policy called %s already exists. Duplicate names are not allowed.", n)
	}
	p := &policy{
		entity: e, description: r.Form.Get("Description"), defaultV: "v1", nextV: 2, updated: e.created,
		versions: []*version{{id: "v1", doc: doc, created: e.created}},
	}
	s.policies[p.arn] = p
	return struct {
		Policy policyXML `xml:"Policy"`
	}{s.policyXML(p)}, nil
}

func (s *Service) getPolicy(r *http.Request) (any, error) {
	p, err := s.anyPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	return struct {
		Policy policyXML `xml:"Policy"`
	}{s.policyXML(p)}, nil
}

// listPolicies lists the account's own policies. AWS managed policies are
// not listed (Scope=AWS is empty): localaws does not carry their catalog.
func (s *Service) listPolicies(r *http.Request) (any, error) {
	scope := r.Form.Get("Scope")
	switch scope {
	case "", "All", "Local", "AWS":
	default:
		return nil, validation("Scope must be All, AWS or Local, not %q", scope)
	}
	onlyAttached := r.Form.Get("OnlyAttached") == "true"
	var arns []string
	if scope != "AWS" {
		for _, arn := range sortedKeys(r, s.policies, func(p *policy) string { return p.path }) {
			if !onlyAttached || s.attachments(arn) > 0 {
				arns = append(arns, arn)
			}
		}
	}
	arns, more, marker, err := page(r, arns)
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string      `xml:"Marker,omitempty"`
		Policies    []policyXML `xml:"Policies>member"`
		IsTruncated bool        `xml:"IsTruncated"`
	}
	out := result{Policies: []policyXML{}, IsTruncated: more, Marker: marker}
	for _, arn := range arns {
		out.Policies = append(out.Policies, s.policyXML(s.policies[arn]))
	}
	return out, nil
}

func (s *Service) deletePolicy(r *http.Request) (any, error) {
	p, err := s.localPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	if s.attachments(p.arn) > 0 {
		return nil, deleteConflict("Cannot delete a policy attached to entities.")
	}
	if len(p.versions) > 1 {
		return nil, deleteConflict("This policy has more than one version. Before you delete a policy, " +
			"you must delete the policy's versions. The default version is deleted with the policy.")
	}
	delete(s.policies, p.arn)
	return none, nil
}

func (s *Service) createPolicyVersion(r *http.Request) (any, error) {
	p, err := s.localPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	doc, err := document(r, "PolicyDocument")
	if err != nil {
		return nil, err
	}
	if len(p.versions) >= maxPolicyVersion {
		return nil, awsproto.Errorf(http.StatusConflict, "LimitExceeded",
			"A managed policy can have up to %d versions. Before you create a new version, "+
				"you must delete an existing version.", maxPolicyVersion)
	}
	v := &version{id: "v" + strconv.Itoa(p.nextV), doc: doc, created: time.Now().UTC()}
	p.nextV++
	p.versions = append(p.versions, v)
	if r.Form.Get("SetAsDefault") == "true" {
		p.defaultV = v.id
	}
	p.updated = v.created
	return struct {
		PolicyVersion versionXML `xml:"PolicyVersion"`
	}{versionXML{VersionID: v.id, IsDefaultVersion: p.defaultV == v.id, CreateDate: isoTime(v.created)}}, nil
}

func (p *policy) version(id string) (*version, error) {
	for _, v := range p.versions {
		if v.id == id {
			return v, nil
		}
	}
	return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
		"Policy %s version %s does not exist or is not attachable.", p.arn, id)
}

func (s *Service) getPolicyVersion(r *http.Request) (any, error) {
	arn := r.Form.Get("PolicyArn")
	p, err := s.localPolicy(arn)
	if err != nil {
		if _, ok := awsManaged(arn); ok {
			return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
				"localaws does not hold the documents of AWS managed policies (%s)", arn)
		}
		return nil, err
	}
	v, err := p.version(r.Form.Get("VersionId"))
	if err != nil {
		return nil, err
	}
	return struct {
		PolicyVersion versionXML `xml:"PolicyVersion"`
	}{versionXML{
		Document: encodeDoc(v.doc), VersionID: v.id, IsDefaultVersion: p.defaultV == v.id, CreateDate: isoTime(v.created),
	}}, nil
}

func (s *Service) listPolicyVersions(r *http.Request) (any, error) {
	p, err := s.localPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	vs := slices.Clone(p.versions)
	slices.Reverse(vs) // newest first, as IAM lists them
	vs, more, marker, err := page(r, vs)
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string       `xml:"Marker,omitempty"`
		Versions    []versionXML `xml:"Versions>member"`
		IsTruncated bool         `xml:"IsTruncated"`
	}
	out := result{Versions: []versionXML{}, IsTruncated: more, Marker: marker}
	for _, v := range vs {
		out.Versions = append(out.Versions,
			versionXML{VersionID: v.id, IsDefaultVersion: p.defaultV == v.id, CreateDate: isoTime(v.created)})
	}
	return out, nil
}

func (s *Service) deletePolicyVersion(r *http.Request) (any, error) {
	p, err := s.localPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	v, err := p.version(r.Form.Get("VersionId"))
	if err != nil {
		return nil, err
	}
	if v.id == p.defaultV {
		return nil, deleteConflict("Cannot delete the default version of a policy.")
	}
	p.versions = slices.DeleteFunc(p.versions, func(x *version) bool { return x == v })
	return none, nil
}

func (s *Service) setDefaultPolicyVersion(r *http.Request) (any, error) {
	p, err := s.localPolicy(r.Form.Get("PolicyArn"))
	if err != nil {
		return nil, err
	}
	v, err := p.version(r.Form.Get("VersionId"))
	if err != nil {
		return nil, err
	}
	p.defaultV = v.id
	p.updated = time.Now().UTC()
	return none, nil
}

func (s *Service) listEntitiesForPolicy(r *http.Request) (any, error) {
	arn := r.Form.Get("PolicyArn")
	if _, err := s.anyPolicy(arn); err != nil {
		return nil, err
	}
	filter := r.Form.Get("EntityFilter")
	type groupRef struct {
		GroupName string `xml:"GroupName"`
		GroupID   string `xml:"GroupId"`
	}
	type userRef struct {
		UserName string `xml:"UserName"`
		UserID   string `xml:"UserId"`
	}
	type roleRef struct {
		RoleName string `xml:"RoleName"`
		RoleID   string `xml:"RoleId"`
	}
	type result struct {
		PolicyGroups []groupRef `xml:"PolicyGroups>member"`
		PolicyUsers  []userRef  `xml:"PolicyUsers>member"`
		PolicyRoles  []roleRef  `xml:"PolicyRoles>member"`
		IsTruncated  bool       `xml:"IsTruncated"`
	}
	out := result{PolicyGroups: []groupRef{}, PolicyUsers: []userRef{}, PolicyRoles: []roleRef{}}
	want := func(kind string) bool { return filter == "" || filter == kind }
	if want("User") {
		for _, u := range attachedTo(s.users, arn, func(u *user) []string { return u.attached }) {
			out.PolicyUsers = append(out.PolicyUsers, userRef{UserName: u.name, UserID: u.id})
		}
	}
	if want("Group") {
		for _, g := range attachedTo(s.groups, arn, func(g *group) []string { return g.attached }) {
			out.PolicyGroups = append(out.PolicyGroups, groupRef{GroupName: g.name, GroupID: g.id})
		}
	}
	if want("Role") {
		for _, ro := range attachedTo(s.roles, arn, func(ro *role) []string { return ro.attached }) {
			out.PolicyRoles = append(out.PolicyRoles, roleRef{RoleName: ro.name, RoleID: ro.id})
		}
	}
	return out, nil
}

// attachedTo is the principals in m that have arn attached, by name.
func attachedTo[V any](m map[string]V, arn string, attached func(V) []string) []V {
	names := make([]string, 0, len(m))
	for n, v := range m {
		if slices.Contains(attached(v), arn) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	out := make([]V, 0, len(names))
	for _, n := range names {
		out = append(out, m[n])
	}
	return out
}

// ---- attached (managed) policies ----

func (s *Service) attach(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		p, err := s.anyPolicy(r.Form.Get("PolicyArn"))
		if err != nil {
			return nil, err
		}
		if !slices.Contains(pr.attached, p.arn) {
			pr.attached = append(pr.attached, p.arn)
		}
		return none, nil
	}
}

func (s *Service) detach(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		arn := r.Form.Get("PolicyArn")
		if !slices.Contains(pr.attached, arn) {
			return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity", "Policy %s was not found.", arn)
		}
		pr.attached = slices.DeleteFunc(pr.attached, func(a string) bool { return a == arn })
		return none, nil
	}
}

func (s *Service) listAttached(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		arns, more, marker, err := page(r, pr.attached)
		if err != nil {
			return nil, err
		}
		type ref struct {
			PolicyName string `xml:"PolicyName"`
			PolicyArn  string `xml:"PolicyArn"`
		}
		type result struct {
			Marker           string `xml:"Marker,omitempty"`
			AttachedPolicies []ref  `xml:"AttachedPolicies>member"`
			IsTruncated      bool   `xml:"IsTruncated"`
		}
		out := result{AttachedPolicies: []ref{}, IsTruncated: more, Marker: marker}
		for _, arn := range arns {
			out.AttachedPolicies = append(
				out.AttachedPolicies,
				ref{PolicyName: arn[strings.LastIndexByte(arn, '/')+1:], PolicyArn: arn},
			)
		}
		return out, nil
	}
}

// ---- inline policies ----

func (s *Service) putInline(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		n, err := name(r, "PolicyName", 128)
		if err != nil {
			return nil, err
		}
		doc, err := document(r, "PolicyDocument")
		if err != nil {
			return nil, err
		}
		pr.inline[n] = doc
		return none, nil
	}
}

func (s *Service) getInline(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		owner := r.Form.Get(k.param)
		pr, err := k.find(owner)
		if err != nil {
			return nil, err
		}
		n := r.Form.Get("PolicyName")
		doc, ok := pr.inline[n]
		if !ok {
			return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
				"The %s policy with name %s cannot be found.", k.noun, n)
		}
		return fields{{k.param, owner}, {"PolicyName", n}, {"PolicyDocument", encodeDoc(doc)}}, nil
	}
}

func (s *Service) deleteInline(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		n := r.Form.Get("PolicyName")
		if _, ok := pr.inline[n]; !ok {
			return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
				"The %s policy with name %s cannot be found.", k.noun, n)
		}
		delete(pr.inline, n)
		return none, nil
	}
}

func (s *Service) listInline(k kind) awsproto.QueryOp {
	return func(r *http.Request) (any, error) {
		pr, err := k.find(r.Form.Get(k.param))
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(pr.inline))
		for n := range pr.inline {
			names = append(names, n)
		}
		sort.Strings(names)
		names, more, marker, err := page(r, names)
		if err != nil {
			return nil, err
		}
		type result struct {
			Marker      string   `xml:"Marker,omitempty"`
			PolicyNames []string `xml:"PolicyNames>member"`
			IsTruncated bool     `xml:"IsTruncated"`
		}
		return result{PolicyNames: append([]string{}, names...), IsTruncated: more, Marker: marker}, nil
	}
}
