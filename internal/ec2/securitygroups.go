// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package ec2

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	allProtocols = "-1"
	keyGroupID   = "group-id"
)

type securityGroup struct {
	id, name, description, vpcID string
	tags                         []Tag
	rules                        []*rule
}

// rule is one security group rule: a protocol and port range with exactly
// one source (or, for egress, destination).
type rule struct {
	id, protocol              string
	cidr, cidrV6, sourceGroup string
	prefixList, description   string
	fromPort, toPort          int
	egress                    bool
}

func groupNotFound(id string) error {
	return badRequest("InvalidGroup.NotFound", "The security group '%s' does not exist", id)
}

// newGroup makes a security group with the egress rule every new VPC
// group starts with: everything to anywhere.
func (g *region) newGroup(vpcID, name, description string, tags []Tag) *securityGroup {
	sg := &securityGroup{id: newID("sg"), name: name, description: description, vpcID: vpcID, tags: tags}
	sg.rules = []*rule{
		{id: newID("sgr"), protocol: allProtocols, fromPort: -1, toPort: -1, cidr: cidrAnywhere, egress: true},
	}
	g.groups.put(sg.id, sg)
	return sg
}

// same says whether two rules allow the same traffic.
func (r *rule) same(o *rule) bool {
	return r.egress == o.egress && r.protocol == o.protocol && r.fromPort == o.fromPort && r.toPort == o.toPort &&
		r.cidr == o.cidr && r.cidrV6 == o.cidrV6 && r.sourceGroup == o.sourceGroup && r.prefixList == o.prefixList
}

// ---- wire shapes ----

type groupPair struct {
	User        string `xml:"userId"`
	Group       string `xml:"groupId"`
	Description string `xml:"description,omitempty"`
}

type ipRange struct {
	CIDR        string `xml:"cidrIp"`
	Description string `xml:"description,omitempty"`
}

type ipv6Range struct {
	CIDR        string `xml:"cidrIpv6"`
	Description string `xml:"description,omitempty"`
}

type prefixListID struct {
	ID          string `xml:"prefixListId"`
	Description string `xml:"description,omitempty"`
}

// permission is EC2's grouping of rules: one protocol and port range with
// every source that shares them.
type permission struct {
	Protocol    string         `xml:"ipProtocol"`
	From        *int           `xml:"fromPort,omitempty"`
	To          *int           `xml:"toPort,omitempty"`
	Groups      []groupPair    `xml:"groups>item"`
	IPRanges    []ipRange      `xml:"ipRanges>item"`
	IPv6Ranges  []ipv6Range    `xml:"ipv6Ranges>item"`
	PrefixLists []prefixListID `xml:"prefixListIds>item"`
}

type groupXML struct {
	Tags        *tagSet      `xml:"tagSet,omitempty"`
	Owner       string       `xml:"ownerId"`
	ID          string       `xml:"groupId"`
	Name        string       `xml:"groupName"`
	Description string       `xml:"groupDescription"`
	VPC         string       `xml:"vpcId"`
	ARN         string       `xml:"securityGroupArn"`
	Ingress     []permission `xml:"ipPermissions>item"`
	Egress      []permission `xml:"ipPermissionsEgress>item"`
}

type referencedGroup struct {
	Group string `xml:"groupId"`
	User  string `xml:"userId"`
}

type ruleXML struct {
	Tags        *tagSet          `xml:"tagSet,omitempty"`
	Referenced  *referencedGroup `xml:"referencedGroupInfo,omitempty"`
	Description string           `xml:"description,omitempty"`
	GroupID     string           `xml:"groupId"`
	GroupOwner  string           `xml:"groupOwnerId"`
	Protocol    string           `xml:"ipProtocol"`
	ARN         string           `xml:"securityGroupRuleArn"`
	ID          string           `xml:"securityGroupRuleId"`
	CIDR        string           `xml:"cidrIpv4,omitempty"`
	CIDRV6      string           `xml:"cidrIpv6,omitempty"`
	PrefixList  string           `xml:"prefixListId,omitempty"`
	To          int              `xml:"toPort"`
	From        int              `xml:"fromPort"`
	IsEgress    bool             `xml:"isEgress"`
}

func ports(r *rule) (from, to *int) {
	if r.protocol == allProtocols {
		return nil, nil
	}
	f, t := r.fromPort, r.toPort
	return &f, &t
}

// permissions groups rules by protocol and ports, in the order first seen.
func permissions(rules []*rule, egress bool) []permission {
	var out []permission
	index := map[[3]string]int{}
	for _, r := range rules {
		if r.egress != egress {
			continue
		}
		key := [3]string{r.protocol, strconv.Itoa(r.fromPort), strconv.Itoa(r.toPort)}
		i, seen := index[key]
		if !seen {
			from, to := ports(r)
			out = append(out, permission{Protocol: r.protocol, From: from, To: to})
			i = len(out) - 1
			index[key] = i
		}
		p := &out[i]
		switch {
		case r.cidr != "":
			p.IPRanges = append(p.IPRanges, ipRange{CIDR: r.cidr, Description: r.description})
		case r.cidrV6 != "":
			p.IPv6Ranges = append(p.IPv6Ranges, ipv6Range{CIDR: r.cidrV6, Description: r.description})
		case r.sourceGroup != "":
			p.Groups = append(p.Groups, groupPair{User: awsproto.AccountID, Group: r.sourceGroup, Description: r.description})
		case r.prefixList != "":
			p.PrefixLists = append(p.PrefixLists, prefixListID{ID: r.prefixList, Description: r.description})
		}
	}
	return out
}

func (sg *securityGroup) xml(regionName string) groupXML {
	return groupXML{
		Owner: awsproto.AccountID, ID: sg.id, Name: sg.name, Description: sg.description, VPC: sg.vpcID,
		ARN:     awsproto.ARN("ec2", regionName, "security-group/"+sg.id),
		Ingress: permissions(sg.rules, false), Egress: permissions(sg.rules, true), Tags: tagsXML(sg.tags),
	}
}

func (r *rule) xml(sg *securityGroup, regionName string) ruleXML {
	out := ruleXML{
		ID: r.id, GroupID: sg.id, GroupOwner: awsproto.AccountID, IsEgress: r.egress, Protocol: r.protocol,
		From: r.fromPort, To: r.toPort, CIDR: r.cidr, CIDRV6: r.cidrV6, PrefixList: r.prefixList,
		Description: r.description, ARN: awsproto.ARN("ec2", regionName, "security-group-rule/"+r.id),
	}
	if r.sourceGroup != "" {
		out.Referenced = &referencedGroup{Group: r.sourceGroup, User: awsproto.AccountID}
	}
	return out
}

func (sg *securityGroup) fields() fields {
	f := fields{
		keyGroupID: {sg.id}, "group-name": {sg.name}, "description": {sg.description}, keyVPCID: {sg.vpcID},
		keyOwnerID: {awsproto.AccountID},
	}
	for _, r := range sg.rules {
		prefix := "ip-permission."
		if r.egress {
			prefix = "egress.ip-permission."
		}
		f[prefix+"protocol"] = append(f[prefix+"protocol"], r.protocol)
		f[prefix+"from-port"] = append(f[prefix+"from-port"], strconv.Itoa(r.fromPort))
		f[prefix+"to-port"] = append(f[prefix+"to-port"], strconv.Itoa(r.toPort))
		f[prefix+keyCIDRShort] = append(f[prefix+keyCIDRShort], r.cidr)
		f[prefix+"ipv6-cidr"] = append(f[prefix+"ipv6-cidr"], r.cidrV6)
		f[prefix+"group-id"] = append(f[prefix+"group-id"], r.sourceGroup)
		f[prefix+"prefix-list-id"] = append(f[prefix+"prefix-list-id"], r.prefixList)
	}
	for _, k := range []string{"protocol", "from-port", "to-port", keyCIDRShort, "ipv6-cidr", "group-id", "prefix-list-id"} {
		for _, prefix := range []string{"ip-permission.", "egress.ip-permission."} {
			if _, has := f[prefix+k]; !has {
				f[prefix+k] = nil
			}
		}
	}
	return f
}

// ---- parsing rules ----

// parsePermissions reads IpPermissions.N into one rule per source.
func (g *region) parsePermissions(p params, egress bool) ([]*rule, error) {
	var out []*rule
	for _, perm := range p.groups("IpPermissions") {
		rules, err := g.parsePermission(perm, egress)
		if err != nil {
			return nil, err
		}
		out = append(out, rules...)
	}
	if len(out) == 0 {
		return nil, missing("IpPermissions")
	}
	return out, nil
}

// parsePermission reads one IpPermissions.N into one rule per source.
func (g *region) parsePermission(perm params, egress bool) ([]*rule, error) {
	proto := perm.get("IpProtocol")
	if proto == "" {
		return nil, missing("IpPermissions.IpProtocol")
	}
	proto = protocolName(proto)
	from, to, err := portRangeOf(perm, proto)
	if err != nil {
		return nil, err
	}
	base := rule{protocol: proto, fromPort: from, toPort: to, egress: egress}
	var out []*rule
	add := func(x params, set func(r *rule)) {
		r := base
		r.id = newID("sgr")
		r.description = x.get("Description")
		set(&r)
		out = append(out, &r)
	}
	for _, x := range perm.groups("IpRanges") {
		add(x, func(r *rule) { r.cidr = x.get("CidrIp") })
	}
	for _, x := range perm.groups("Ipv6Ranges") {
		add(x, func(r *rule) { r.cidrV6 = x.get("CidrIpv6") })
	}
	// The SDKs send source groups as Groups; UserIdGroupPairs is the older name.
	for _, x := range append(perm.groups("Groups"), perm.groups("UserIdGroupPairs")...) {
		id := x.get("GroupId")
		if _, exists := g.groups.byID[id]; !exists {
			return nil, groupNotFound(id)
		}
		add(x, func(r *rule) { r.sourceGroup = id })
	}
	for _, x := range perm.groups("PrefixListIds") {
		add(x, func(r *rule) { r.prefixList = x.get("PrefixListId") })
	}
	return out, nil
}

// protocolName is an IpProtocol as EC2 answers with it.
func protocolName(proto string) string {
	switch proto {
	case "all", "-1":
		return allProtocols
	case "6":
		return "tcp"
	case "17":
		return "udp"
	case "1":
		return "icmp"
	}
	return proto
}

// portRangeOf is a permission's ports: -1 to -1 for every protocol.
func portRangeOf(perm params, proto string) (from, to int, err error) {
	if proto == allProtocols {
		return -1, -1, nil
	}
	f, okFrom := perm.int("FromPort")
	t, okTo := perm.int("ToPort")
	if !okFrom || !okTo {
		return 0, 0, invalidParam("Invalid value for portRange. Must specify both from and to ports with TCP/UDP.")
	}
	if (proto == "tcp" || proto == "udp") && (f < 0 || t > 65535 || f > t) {
		return 0, 0, invalidParam("Invalid TCP/UDP port range: %d-%d", f, t)
	}
	return f, t, nil
}

func (s *Service) groupParam(r *http.Request, p params) (*securityGroup, error) {
	g := s.region(r)
	if id := p.get("GroupId"); id != "" {
		sg, found := g.groups.byID[id]
		if !found {
			return nil, groupNotFound(id)
		}
		return sg, nil
	}
	name := p.get("GroupName")
	if name == "" {
		return nil, missing("GroupId")
	}
	for _, sg := range g.groups.all() {
		if sg.name == name && sg.vpcID == g.defaultVPC {
			return sg, nil
		}
	}
	return nil, groupNotFound(name)
}

func (s *Service) createSecurityGroup(r *http.Request, p params) (any, error) {
	g := s.region(r)
	name, err := p.required("GroupName")
	if err != nil {
		return nil, err
	}
	desc, err := p.required("GroupDescription")
	if err != nil {
		return nil, err
	}
	vpcID := p.get("VpcId")
	if vpcID == "" {
		vpcID = g.defaultVPC
	}
	if _, found := g.vpcs.byID[vpcID]; !found {
		return nil, vpcNotFound(vpcID)
	}
	if name == valueDefault {
		return nil, badRequest("InvalidGroup.Reserved", "The security group 'default' is reserved")
	}
	for _, sg := range g.groups.all() {
		if sg.vpcID == vpcID && sg.name == name {
			return nil, badRequest("InvalidGroup.Duplicate", "The security group '%s' already exists for VPC '%s'", name, vpcID)
		}
	}
	sg := g.newGroup(vpcID, name, desc, specTags(p, "security-group"))
	return struct {
		Tags *tagSet `xml:"tagSet,omitempty"`
		ID   string  `xml:"groupId"`
		ARN  string  `xml:"securityGroupArn"`
	}{
		Tags: tagsXML(sg.tags),
		ID:   sg.id,
		ARN:  awsproto.ARN("ec2", g.name, "security-group/"+sg.id),
	}, nil
}

func (s *Service) describeSecurityGroups(r *http.Request, p params) (any, error) {
	g := s.region(r)
	sgs, err := selected(&g.groups, p.list("GroupId"), groupNotFound)
	if err != nil {
		return nil, err
	}
	if names := p.list("GroupName"); len(names) > 0 {
		sgs = slices.DeleteFunc(sgs, func(sg *securityGroup) bool { return !anyMatch(names, []string{sg.name}) })
	}
	items, next, err := describeAll(p, sgs, func(sg *securityGroup) view[groupXML] {
		return view[groupXML]{item: sg.xml(g.name), fields: sg.fields(), tags: sg.tags}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next   string     `xml:"nextToken,omitempty"`
		Groups []groupXML `xml:"securityGroupInfo>item"`
	}{Groups: items, Next: next}, nil
}

func (s *Service) deleteSecurityGroup(r *http.Request, p params) (any, error) {
	g := s.region(r)
	sg, err := s.groupParam(r, p)
	if err != nil {
		return nil, err
	}
	if sg.name == valueDefault {
		return nil, badRequest(
			"CannotDelete",
			"the specified group: \"%s\" name: \"default\" cannot be deleted by a user",
			sg.id,
		)
	}
	if g.referenced(sg) {
		return nil, badRequest("DependencyViolation", "resource %s has a dependent object", sg.id)
	}
	g.groups.remove(sg.id)
	return succeeded, nil
}

// referenced says whether another group's rule names sg as its source.
func (g *region) referenced(sg *securityGroup) bool {
	for _, other := range g.groups.all() {
		if other.id == sg.id {
			continue
		}
		if slices.ContainsFunc(other.rules, func(ru *rule) bool { return ru.sourceGroup == sg.id }) {
			return true
		}
	}
	return false
}

func (s *Service) authorizeIngress(r *http.Request, p params) (any, error) {
	return s.authorize(r, p, false)
}

func (s *Service) authorizeEgress(r *http.Request, p params) (any, error) {
	return s.authorize(r, p, true)
}

func (s *Service) revokeIngress(r *http.Request, p params) (any, error) { return s.revoke(r, p, false) }

func (s *Service) revokeEgress(r *http.Request, p params) (any, error) { return s.revoke(r, p, true) }

type authorizeXML struct {
	Rules  []ruleXML `xml:"securityGroupRuleSet>item"`
	Return bool      `xml:"return"`
}

func (s *Service) authorize(r *http.Request, p params, egress bool) (any, error) {
	g := s.region(r)
	sg, err := s.groupParam(r, p)
	if err != nil {
		return nil, err
	}
	rules, err := g.parsePermissions(p, egress)
	if err != nil {
		return nil, err
	}
	if err := sg.checkNew(rules); err != nil {
		return nil, err
	}
	sg.rules = append(sg.rules, rules...)
	out := make([]ruleXML, len(rules))
	for i, nr := range rules {
		out[i] = nr.xml(sg, g.name)
	}
	return authorizeXML{Rules: out, Return: true}, nil
}

// checkNew is the InvalidPermission.Duplicate for the first new rule the
// group already has.
func (sg *securityGroup) checkNew(rules []*rule) error {
	for _, nr := range rules {
		if slices.ContainsFunc(sg.rules, nr.same) {
			return badRequest(
				"InvalidPermission.Duplicate",
				"the specified rule \"peer: %s, %s, ALLOW\" already exists",
				nr.cidr+nr.cidrV6+nr.sourceGroup+nr.prefixList,
				nr.protocol,
			)
		}
	}
	return nil
}

func (s *Service) revoke(r *http.Request, p params, egress bool) (any, error) {
	g := s.region(r)
	sg, err := s.groupParam(r, p)
	if err != nil {
		return nil, err
	}
	var gone []*rule
	if ids := p.list("SecurityGroupRuleId"); len(ids) > 0 {
		gone, err = sg.rulesByID(ids, egress)
	} else {
		gone, err = g.rulesLike(sg, p, egress)
	}
	if err != nil {
		return nil, err
	}
	sg.rules = slices.DeleteFunc(sg.rules, func(x *rule) bool { return slices.Contains(gone, x) })
	return succeeded, nil
}

// rulesByID is the group's rules with the given IDs.
func (sg *securityGroup) rulesByID(ids []string, egress bool) ([]*rule, error) {
	out := make([]*rule, 0, len(ids))
	for _, id := range ids {
		i := slicesIndex(sg.rules, func(x *rule) bool { return x.id == id && x.egress == egress })
		if i < 0 {
			return nil, badRequest(
				"InvalidSecurityGroupRuleId.NotFound",
				"The security group rule ID '%s' does not exist",
				id,
			)
		}
		out = append(out, sg.rules[i])
	}
	return out, nil
}

// rulesLike is the group's rules that allow what IpPermissions describes.
func (g *region) rulesLike(sg *securityGroup, p params, egress bool) ([]*rule, error) {
	rules, err := g.parsePermissions(p, egress)
	if err != nil {
		return nil, err
	}
	out := make([]*rule, 0, len(rules))
	for _, want := range rules {
		i := slicesIndex(sg.rules, want.same)
		if i < 0 {
			return nil, badRequest("InvalidPermission.NotFound", "The specified rule does not exist in this security group.")
		}
		out = append(out, sg.rules[i])
	}
	return out, nil
}

// groupRule is a rule with the group it belongs to.
type groupRule struct {
	group *securityGroup
	rule  *rule
}

func (s *Service) describeSecurityGroupRules(r *http.Request, p params) (any, error) {
	g := s.region(r)
	ids := p.list("SecurityGroupRuleId")
	var all []groupRule
	for _, sg := range g.groups.all() {
		for _, ru := range sg.rules {
			if len(ids) == 0 || anyMatch(ids, []string{ru.id}) {
				all = append(all, groupRule{group: sg, rule: ru})
			}
		}
	}
	out, err := filtered(filters(p), all, func(gr groupRule) view[ruleXML] {
		return view[ruleXML]{
			item:   gr.rule.xml(gr.group, g.name),
			fields: fields{keyGroupID: {gr.group.id}, "security-group-rule-id": {gr.rule.id}},
		}
	})
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 && len(out) == 0 {
		return nil, badRequest(
			"InvalidSecurityGroupRuleId.NotFound",
			"The security group rule ID '%s' does not exist",
			ids[0],
		)
	}
	items, next, err := page(out, p)
	if err != nil {
		return nil, err
	}
	return struct {
		Next  string    `xml:"nextToken,omitempty"`
		Rules []ruleXML `xml:"securityGroupRuleSet>item"`
	}{Rules: items, Next: next}, nil
}

func slicesIndex[T any](list []T, f func(T) bool) int {
	for i, x := range list {
		if f(x) {
			return i
		}
	}
	return -1
}
