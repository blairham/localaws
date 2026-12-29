// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package iam

import (
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// principal is what users, groups and roles share: the policies on them.
type principal struct {
	inline   map[string]string // policy name -> document
	attached []string          // managed policy ARNs, in attach order
}

func newPrincipal() principal { return principal{inline: map[string]string{}} }

type user struct {
	entity
	principal
	groups []string
}

type group struct {
	entity
	principal
	users []string
}

type role struct {
	assume      string
	description string
	entity
	principal
	maxSession int
}

type profile struct {
	entity
	roles []string
}

type accessKey struct {
	created time.Time
	id      string
	secret  string
	status  string
	user    string
}

type userXML struct {
	Path       string `xml:"Path"`
	UserName   string `xml:"UserName"`
	UserID     string `xml:"UserId"`
	Arn        string `xml:"Arn"`
	CreateDate string `xml:"CreateDate"`
	Tags       []Tag  `xml:"Tags>member,omitempty"`
}

func (u *user) xml() userXML {
	return userXML{
		Path: u.path, UserName: u.name, UserID: u.id, Arn: u.arn, CreateDate: isoTime(u.created), Tags: u.tags,
	}
}

type groupXML struct {
	Path       string `xml:"Path"`
	GroupName  string `xml:"GroupName"`
	GroupID    string `xml:"GroupId"`
	Arn        string `xml:"Arn"`
	CreateDate string `xml:"CreateDate"`
}

func (g *group) xml() groupXML {
	return groupXML{Path: g.path, GroupName: g.name, GroupID: g.id, Arn: g.arn, CreateDate: isoTime(g.created)}
}

type roleXML struct {
	Path                     string `xml:"Path"`
	RoleName                 string `xml:"RoleName"`
	RoleID                   string `xml:"RoleId"`
	Arn                      string `xml:"Arn"`
	CreateDate               string `xml:"CreateDate"`
	AssumeRolePolicyDocument string `xml:"AssumeRolePolicyDocument,omitempty"`
	Description              string `xml:"Description,omitempty"`
	Tags                     []Tag  `xml:"Tags>member,omitempty"`
	MaxSessionDuration       int    `xml:"MaxSessionDuration"`
}

func (r *role) xml() roleXML {
	return roleXML{
		Path: r.path, RoleName: r.name, RoleID: r.id, Arn: r.arn, CreateDate: isoTime(r.created),
		AssumeRolePolicyDocument: encodeDoc(r.assume), Description: r.description,
		MaxSessionDuration: r.maxSession, Tags: r.tags,
	}
}

type profileXML struct {
	Path                string    `xml:"Path"`
	InstanceProfileName string    `xml:"InstanceProfileName"`
	InstanceProfileID   string    `xml:"InstanceProfileId"`
	Arn                 string    `xml:"Arn"`
	CreateDate          string    `xml:"CreateDate"`
	Roles               []roleXML `xml:"Roles>member"`
	Tags                []Tag     `xml:"Tags>member,omitempty"`
}

func (s *Service) profileXML(p *profile) profileXML {
	out := profileXML{
		Path: p.path, InstanceProfileName: p.name, InstanceProfileID: p.id, Arn: p.arn,
		CreateDate: isoTime(p.created), Roles: []roleXML{}, Tags: p.tags,
	}
	for _, rn := range p.roles {
		if r, ok := s.roles[rn]; ok {
			out.Roles = append(out.Roles, r.xml())
		}
	}
	return out
}

type keyXML struct {
	UserName        string `xml:"UserName"`
	AccessKeyID     string `xml:"AccessKeyId"`
	Status          string `xml:"Status"`
	SecretAccessKey string `xml:"SecretAccessKey,omitempty"`
	CreateDate      string `xml:"CreateDate"`
}

func (s *Service) principalOps(ops map[string]awsproto.QueryOp) {
	ops["CreateUser"] = s.createUser
	ops["GetUser"] = s.getUser
	ops["ListUsers"] = s.listUsers
	ops["UpdateUser"] = s.updateUser
	ops["DeleteUser"] = s.deleteUser
	ops["CreateAccessKey"] = s.createAccessKey
	ops["ListAccessKeys"] = s.listAccessKeys
	ops["UpdateAccessKey"] = s.updateAccessKey
	ops["DeleteAccessKey"] = s.deleteAccessKey
	ops["GetAccessKeyLastUsed"] = s.getAccessKeyLastUsed

	ops["CreateGroup"] = s.createGroup
	ops["GetGroup"] = s.getGroup
	ops["ListGroups"] = s.listGroups
	ops["UpdateGroup"] = s.updateGroup
	ops["DeleteGroup"] = s.deleteGroup
	ops["AddUserToGroup"] = s.addUserToGroup
	ops["RemoveUserFromGroup"] = s.removeUserFromGroup
	ops["ListGroupsForUser"] = s.listGroupsForUser

	ops["CreateRole"] = s.createRole
	ops["GetRole"] = s.getRole
	ops["ListRoles"] = s.listRoles
	ops["UpdateRole"] = s.updateRole
	ops["UpdateRoleDescription"] = s.updateRoleDescription
	ops["UpdateAssumeRolePolicy"] = s.updateAssumeRolePolicy
	ops["DeleteRole"] = s.deleteRole

	ops["CreateInstanceProfile"] = s.createInstanceProfile
	ops["GetInstanceProfile"] = s.getInstanceProfile
	ops["ListInstanceProfiles"] = s.listInstanceProfiles
	ops["DeleteInstanceProfile"] = s.deleteInstanceProfile
	ops["AddRoleToInstanceProfile"] = s.addRoleToInstanceProfile
	ops["RemoveRoleFromInstanceProfile"] = s.removeRoleFromInstanceProfile
	ops["ListInstanceProfilesForRole"] = s.listInstanceProfilesForRole

	s.tagOps(ops, "User", "UserName", func(n string) (*entity, error) {
		if u, ok := s.users[n]; ok {
			return &u.entity, nil
		}
		return nil, noSuch("user", n)
	})
	s.tagOps(ops, "Role", "RoleName", func(n string) (*entity, error) {
		if r, ok := s.roles[n]; ok {
			return &r.entity, nil
		}
		return nil, noSuch("role", n)
	})
	s.tagOps(ops, "InstanceProfile", "InstanceProfileName", func(n string) (*entity, error) {
		if p, ok := s.profiles[n]; ok {
			return &p.entity, nil
		}
		return nil, noSuch("instance profile", n)
	})
}

// tagOps registers Tag<Kind>, Untag<Kind> and List<Kind>Tags.
func (s *Service) tagOps(
	ops map[string]awsproto.QueryOp, kind, param string, find func(string) (*entity, error),
) {
	ops["Tag"+kind] = func(r *http.Request) (any, error) {
		e, err := find(r.Form.Get(param))
		if err != nil {
			return nil, err
		}
		e.tags = mergeTags(e.tags, parseTags(r))
		return none, nil
	}
	ops["Untag"+kind] = func(r *http.Request) (any, error) {
		e, err := find(r.Form.Get(param))
		if err != nil {
			return nil, err
		}
		e.tags = removeTags(e.tags, members(r, "TagKeys"))
		return none, nil
	}
	ops["List"+kind+"Tags"] = func(r *http.Request) (any, error) {
		e, err := find(r.Form.Get(param))
		if err != nil {
			return nil, err
		}
		tags, more, marker, err := page(r, e.tags)
		if err != nil {
			return nil, err
		}
		type result struct {
			Marker      string `xml:"Marker,omitempty"`
			Tags        []Tag  `xml:"Tags>member"`
			IsTruncated bool   `xml:"IsTruncated"`
		}
		return result{Tags: append([]Tag{}, tags...), IsTruncated: more, Marker: marker}, nil
	}
}

// ---- users ----

func (s *Service) user(r *http.Request) (*user, error) {
	n := r.Form.Get("UserName")
	u, ok := s.users[n]
	if !ok {
		return nil, noSuch("user", n)
	}
	return u, nil
}

func (s *Service) createUser(r *http.Request) (any, error) {
	n, err := name(r, "UserName", 64)
	if err != nil {
		return nil, err
	}
	if _, ok := s.users[n]; ok {
		return nil, alreadyExists("User", n)
	}
	e, err := newEntity(r, "user", "AIDA", n)
	if err != nil {
		return nil, err
	}
	u := &user{entity: e, principal: newPrincipal()}
	s.users[n] = u
	return struct {
		User userXML `xml:"User"`
	}{u.xml()}, nil
}

func (s *Service) getUser(r *http.Request) (any, error) {
	type result struct {
		User userXML `xml:"User"`
	}
	if r.Form.Get("UserName") == "" {
		// The caller, who is the account's root: localaws checks no credentials.
		return result{userXML{
			Path: "/", UserID: awsproto.AccountID, Arn: "arn:aws:iam::" + awsproto.AccountID + ":root",
			CreateDate: isoTime(time.Unix(0, 0)),
		}}, nil
	}
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	return result{u.xml()}, nil
}

func (s *Service) listUsers(r *http.Request) (any, error) {
	names, more, marker, err := page(r, sortedKeys(r, s.users, func(u *user) string { return u.path }))
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string    `xml:"Marker,omitempty"`
		Users       []userXML `xml:"Users>member"`
		IsTruncated bool      `xml:"IsTruncated"`
	}
	out := result{Users: []userXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.Users = append(out.Users, s.users[n].xml())
	}
	return out, nil
}

func (s *Service) updateUser(r *http.Request) (any, error) {
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	newName := u.name
	if r.Form.Get("NewUserName") != "" {
		if newName, err = name(r, "NewUserName", 64); err != nil {
			return nil, err
		}
		if _, ok := s.users[newName]; ok && newName != u.name {
			return nil, alreadyExists("User", newName)
		}
	}
	newPath := u.path
	if r.Form.Get("NewPath") != "" {
		r.Form.Set("Path", r.Form.Get("NewPath"))
		if newPath, err = pathOf(r); err != nil {
			return nil, err
		}
	}
	old := u.name
	delete(s.users, old)
	u.name, u.path = newName, newPath
	u.arn = "arn:aws:iam::" + awsproto.AccountID + ":user" + newPath + newName
	s.users[newName] = u
	for _, gn := range u.groups {
		g := s.groups[gn]
		g.users[slices.Index(g.users, old)] = newName
	}
	for _, k := range s.keys {
		if k.user == old {
			k.user = newName
		}
	}
	return none, nil
}

func (s *Service) deleteUser(r *http.Request) (any, error) {
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	hasKey := slices.ContainsFunc(mapValues(s.keys), func(k *accessKey) bool { return k.user == u.name })
	if len(u.groups) > 0 || len(u.attached) > 0 || len(u.inline) > 0 || hasKey {
		return nil, deleteConflict("Cannot delete entity, must remove access keys, groups and policies first.")
	}
	delete(s.users, u.name)
	return none, nil
}

func mapValues[K comparable, V any](m map[K]V) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// ---- access keys ----

// keyUser is the user an access-key operation names; without UserName, the
// caller, which localaws cannot tell apart from root, so it is refused.
func (s *Service) keyUser(r *http.Request) (*user, error) {
	if r.Form.Get("UserName") == "" {
		return nil, validation("localaws cannot tell which user is calling: pass UserName")
	}
	return s.user(r)
}

func (s *Service) createAccessKey(r *http.Request) (any, error) {
	u, err := s.keyUser(r)
	if err != nil {
		return nil, err
	}
	n := 0
	for _, k := range s.keys {
		if k.user == u.name {
			n++
		}
	}
	if n >= 2 {
		return nil, awsproto.Errorf(http.StatusConflict, "LimitExceeded",
			"Cannot exceed quota for AccessKeysPerUser: 2")
	}
	k := &accessKey{
		id:      "AKIA" + awsproto.RandomString(16, idAlphabet),
		secret:  awsproto.RandomString(40, secretAlphabet),
		status:  "Active",
		user:    u.name,
		created: time.Now().UTC(),
	}
	s.keys[k.id] = k
	return struct {
		AccessKey keyXML `xml:"AccessKey"`
	}{keyXML{
		UserName: k.user, AccessKeyID: k.id, Status: k.status, SecretAccessKey: k.secret, CreateDate: isoTime(k.created),
	}}, nil
}

func (s *Service) listAccessKeys(r *http.Request) (any, error) {
	u, err := s.keyUser(r)
	if err != nil {
		return nil, err
	}
	var ks []*accessKey
	for _, k := range s.keys {
		if k.user == u.name {
			ks = append(ks, k)
		}
	}
	slices.SortFunc(ks, func(a, b *accessKey) int { return a.created.Compare(b.created) })
	ks, more, marker, err := page(r, ks)
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker            string   `xml:"Marker,omitempty"`
		AccessKeyMetadata []keyXML `xml:"AccessKeyMetadata>member"`
		IsTruncated       bool     `xml:"IsTruncated"`
	}
	out := result{AccessKeyMetadata: []keyXML{}, IsTruncated: more, Marker: marker}
	for _, k := range ks {
		out.AccessKeyMetadata = append(out.AccessKeyMetadata, keyXML{
			UserName: k.user, AccessKeyID: k.id, Status: k.status, CreateDate: isoTime(k.created),
		})
	}
	return out, nil
}

func (s *Service) key(r *http.Request) (*accessKey, error) {
	id := r.Form.Get("AccessKeyId")
	k, ok := s.keys[id]
	if !ok || (r.Form.Get("UserName") != "" && k.user != r.Form.Get("UserName")) {
		return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity", "The Access Key with id %s cannot be found.", id)
	}
	return k, nil
}

func (s *Service) updateAccessKey(r *http.Request) (any, error) {
	k, err := s.key(r)
	if err != nil {
		return nil, err
	}
	switch st := r.Form.Get("Status"); st {
	case "Active", "Inactive":
		k.status = st
	default:
		return nil, validation("Status must be Active or Inactive, not %q", st)
	}
	return none, nil
}

func (s *Service) deleteAccessKey(r *http.Request) (any, error) {
	k, err := s.key(r)
	if err != nil {
		return nil, err
	}
	delete(s.keys, k.id)
	return none, nil
}

func (s *Service) getAccessKeyLastUsed(r *http.Request) (any, error) {
	k, err := s.key(r)
	if err != nil {
		return nil, err
	}
	type lastUsed struct {
		Region      string `xml:"Region"`
		ServiceName string `xml:"ServiceName"`
	}
	return struct {
		UserName          string   `xml:"UserName"`
		AccessKeyLastUsed lastUsed `xml:"AccessKeyLastUsed"`
	}{k.user, lastUsed{"N/A", "N/A"}}, nil
}

// ---- groups ----

func (s *Service) group(r *http.Request) (*group, error) {
	n := r.Form.Get("GroupName")
	g, ok := s.groups[n]
	if !ok {
		return nil, noSuch("group", n)
	}
	return g, nil
}

func (s *Service) createGroup(r *http.Request) (any, error) {
	n, err := name(r, "GroupName", 128)
	if err != nil {
		return nil, err
	}
	if _, ok := s.groups[n]; ok {
		return nil, alreadyExists("Group", n)
	}
	e, err := newEntity(r, "group", "AGPA", n)
	if err != nil {
		return nil, err
	}
	e.tags = nil // groups take no tags
	g := &group{entity: e, principal: newPrincipal()}
	s.groups[n] = g
	return struct {
		Group groupXML `xml:"Group"`
	}{g.xml()}, nil
}

func (s *Service) getGroup(r *http.Request) (any, error) {
	g, err := s.group(r)
	if err != nil {
		return nil, err
	}
	names, more, marker, err := page(r, g.users)
	if err != nil {
		return nil, err
	}
	type result struct {
		Group       groupXML  `xml:"Group"`
		Marker      string    `xml:"Marker,omitempty"`
		Users       []userXML `xml:"Users>member"`
		IsTruncated bool      `xml:"IsTruncated"`
	}
	out := result{Group: g.xml(), Users: []userXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.Users = append(out.Users, s.users[n].xml())
	}
	return out, nil
}

func (s *Service) listGroups(r *http.Request) (any, error) {
	names, more, marker, err := page(r, sortedKeys(r, s.groups, func(g *group) string { return g.path }))
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string     `xml:"Marker,omitempty"`
		Groups      []groupXML `xml:"Groups>member"`
		IsTruncated bool       `xml:"IsTruncated"`
	}
	out := result{Groups: []groupXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.Groups = append(out.Groups, s.groups[n].xml())
	}
	return out, nil
}

func (s *Service) updateGroup(r *http.Request) (any, error) {
	g, err := s.group(r)
	if err != nil {
		return nil, err
	}
	newName := g.name
	if r.Form.Get("NewGroupName") != "" {
		if newName, err = name(r, "NewGroupName", 128); err != nil {
			return nil, err
		}
		if _, ok := s.groups[newName]; ok && newName != g.name {
			return nil, alreadyExists("Group", newName)
		}
	}
	newPath := g.path
	if r.Form.Get("NewPath") != "" {
		r.Form.Set("Path", r.Form.Get("NewPath"))
		if newPath, err = pathOf(r); err != nil {
			return nil, err
		}
	}
	old := g.name
	delete(s.groups, old)
	g.name, g.path = newName, newPath
	g.arn = "arn:aws:iam::" + awsproto.AccountID + ":group" + newPath + newName
	s.groups[newName] = g
	for _, un := range g.users {
		u := s.users[un]
		u.groups[slices.Index(u.groups, old)] = newName
	}
	return none, nil
}

func (s *Service) deleteGroup(r *http.Request) (any, error) {
	g, err := s.group(r)
	if err != nil {
		return nil, err
	}
	if len(g.users) > 0 || len(g.attached) > 0 || len(g.inline) > 0 {
		return nil, deleteConflict("Cannot delete entity, must remove users and policies from group first.")
	}
	delete(s.groups, g.name)
	return none, nil
}

func (s *Service) addUserToGroup(r *http.Request) (any, error) {
	g, err := s.group(r)
	if err != nil {
		return nil, err
	}
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(g.users, u.name) {
		g.users = append(g.users, u.name)
		u.groups = append(u.groups, g.name)
	}
	return none, nil
}

func (s *Service) removeUserFromGroup(r *http.Request) (any, error) {
	g, err := s.group(r)
	if err != nil {
		return nil, err
	}
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(g.users, u.name) {
		return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
			"User %s is not in group %s.", u.name, g.name)
	}
	g.users = slices.DeleteFunc(g.users, func(n string) bool { return n == u.name })
	u.groups = slices.DeleteFunc(u.groups, func(n string) bool { return n == g.name })
	return none, nil
}

func (s *Service) listGroupsForUser(r *http.Request) (any, error) {
	u, err := s.user(r)
	if err != nil {
		return nil, err
	}
	names, more, marker, err := page(r, u.groups)
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string     `xml:"Marker,omitempty"`
		Groups      []groupXML `xml:"Groups>member"`
		IsTruncated bool       `xml:"IsTruncated"`
	}
	out := result{Groups: []groupXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.Groups = append(out.Groups, s.groups[n].xml())
	}
	return out, nil
}

// ---- roles ----

func (s *Service) role(r *http.Request) (*role, error) {
	n := r.Form.Get("RoleName")
	ro, ok := s.roles[n]
	if !ok {
		return nil, noSuch("role", n)
	}
	return ro, nil
}

func maxSession(r *http.Request, def int) (int, error) {
	v := r.Form.Get("MaxSessionDuration")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 3600 || n > 43200 {
		return 0, validation("MaxSessionDuration must be between 3600 and 43200 seconds, not %s", v)
	}
	return n, nil
}

func (s *Service) createRole(r *http.Request) (any, error) {
	n, err := name(r, "RoleName", 64)
	if err != nil {
		return nil, err
	}
	if _, ok := s.roles[n]; ok {
		return nil, alreadyExists("Role", n)
	}
	doc, err := document(r, "AssumeRolePolicyDocument")
	if err != nil {
		return nil, err
	}
	ms, err := maxSession(r, 3600)
	if err != nil {
		return nil, err
	}
	e, err := newEntity(r, "role", "AROA", n)
	if err != nil {
		return nil, err
	}
	ro := &role{
		entity: e, principal: newPrincipal(), assume: doc, description: r.Form.Get("Description"), maxSession: ms,
	}
	s.roles[n] = ro
	return struct {
		Role roleXML `xml:"Role"`
	}{ro.xml()}, nil
}

func (s *Service) getRole(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	return struct {
		Role roleXML `xml:"Role"`
	}{ro.xml()}, nil
}

func (s *Service) listRoles(r *http.Request) (any, error) {
	names, more, marker, err := page(r, sortedKeys(r, s.roles, func(ro *role) string { return ro.path }))
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker      string    `xml:"Marker,omitempty"`
		Roles       []roleXML `xml:"Roles>member"`
		IsTruncated bool      `xml:"IsTruncated"`
	}
	out := result{Roles: []roleXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.Roles = append(out.Roles, s.roles[n].xml())
	}
	return out, nil
}

func (s *Service) updateRole(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	ms, err := maxSession(r, ro.maxSession)
	if err != nil {
		return nil, err
	}
	ro.maxSession = ms
	if _, ok := r.Form["Description"]; ok {
		ro.description = r.Form.Get("Description")
	}
	// UpdateRole, alone among these, has an (empty) result element that the
	// SDKs insist on.
	return struct{}{}, nil
}

func (s *Service) updateRoleDescription(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	ro.description = r.Form.Get("Description")
	return struct {
		Role roleXML `xml:"Role"`
	}{ro.xml()}, nil
}

func (s *Service) updateAssumeRolePolicy(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	doc, err := document(r, "PolicyDocument")
	if err != nil {
		return nil, err
	}
	ro.assume = doc
	return none, nil
}

func (s *Service) deleteRole(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	if len(ro.attached) > 0 || len(ro.inline) > 0 {
		return nil, deleteConflict("Cannot delete entity, must detach all policies first.")
	}
	for _, p := range s.profiles {
		if slices.Contains(p.roles, ro.name) {
			return nil, deleteConflict("Cannot delete entity, must remove roles from instance profile first.")
		}
	}
	delete(s.roles, ro.name)
	return none, nil
}

// ---- instance profiles ----

func (s *Service) profile(r *http.Request) (*profile, error) {
	n := r.Form.Get("InstanceProfileName")
	p, ok := s.profiles[n]
	if !ok {
		return nil, noSuch("instance profile", n)
	}
	return p, nil
}

func (s *Service) createInstanceProfile(r *http.Request) (any, error) {
	n, err := name(r, "InstanceProfileName", 128)
	if err != nil {
		return nil, err
	}
	if _, ok := s.profiles[n]; ok {
		return nil, alreadyExists("Instance Profile", n)
	}
	e, err := newEntity(r, "instance-profile", "AIPA", n)
	if err != nil {
		return nil, err
	}
	p := &profile{entity: e}
	s.profiles[n] = p
	return struct {
		InstanceProfile profileXML `xml:"InstanceProfile"`
	}{s.profileXML(p)}, nil
}

func (s *Service) getInstanceProfile(r *http.Request) (any, error) {
	p, err := s.profile(r)
	if err != nil {
		return nil, err
	}
	return struct {
		InstanceProfile profileXML `xml:"InstanceProfile"`
	}{s.profileXML(p)}, nil
}

func (s *Service) listProfiles(r *http.Request, names []string) (any, error) {
	names, more, marker, err := page(r, names)
	if err != nil {
		return nil, err
	}
	type result struct {
		Marker           string       `xml:"Marker,omitempty"`
		InstanceProfiles []profileXML `xml:"InstanceProfiles>member"`
		IsTruncated      bool         `xml:"IsTruncated"`
	}
	out := result{InstanceProfiles: []profileXML{}, IsTruncated: more, Marker: marker}
	for _, n := range names {
		out.InstanceProfiles = append(out.InstanceProfiles, s.profileXML(s.profiles[n]))
	}
	return out, nil
}

func (s *Service) listInstanceProfiles(r *http.Request) (any, error) {
	return s.listProfiles(r, sortedKeys(r, s.profiles, func(p *profile) string { return p.path }))
}

func (s *Service) listInstanceProfilesForRole(r *http.Request) (any, error) {
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, n := range sortedKeys(r, s.profiles, func(*profile) string { return "" }) {
		if slices.Contains(s.profiles[n].roles, ro.name) {
			names = append(names, n)
		}
	}
	return s.listProfiles(r, names)
}

func (s *Service) deleteInstanceProfile(r *http.Request) (any, error) {
	p, err := s.profile(r)
	if err != nil {
		return nil, err
	}
	if len(p.roles) > 0 {
		return nil, deleteConflict("Cannot delete entity, must remove roles from instance profile first.")
	}
	delete(s.profiles, p.name)
	return none, nil
}

func (s *Service) addRoleToInstanceProfile(r *http.Request) (any, error) {
	p, err := s.profile(r)
	if err != nil {
		return nil, err
	}
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	if len(p.roles) > 0 {
		return nil, awsproto.Errorf(http.StatusConflict, "LimitExceeded",
			"Cannot exceed quota for InstanceSessionsPerInstanceProfile: 1")
	}
	p.roles = append(p.roles, ro.name)
	return none, nil
}

func (s *Service) removeRoleFromInstanceProfile(r *http.Request) (any, error) {
	p, err := s.profile(r)
	if err != nil {
		return nil, err
	}
	ro, err := s.role(r)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(p.roles, ro.name) {
		return nil, awsproto.Errorf(http.StatusNotFound, "NoSuchEntity",
			"Role %s is not in instance profile %s.", ro.name, p.name)
	}
	p.roles = slices.DeleteFunc(p.roles, func(n string) bool { return n == ro.name })
	return none, nil
}
