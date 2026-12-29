// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rds

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

func (s *Service) groupOps(ops map[string]awsproto.QueryOp) {
	ops["CreateDBSubnetGroup"] = s.createSubnetGroup
	ops["DescribeDBSubnetGroups"] = s.describeSubnetGroups
	ops["ModifyDBSubnetGroup"] = s.modifySubnetGroup
	ops["DeleteDBSubnetGroup"] = s.deleteSubnetGroup
	ops["CreateDBParameterGroup"] = s.createParamGroup
	ops["DescribeDBParameterGroups"] = s.describeParamGroups
	ops["ModifyDBParameterGroup"] = s.modifyParamGroup
	ops["ResetDBParameterGroup"] = s.resetParamGroup
	ops["DescribeDBParameters"] = s.describeParameters
	ops["DeleteDBParameterGroup"] = s.deleteParamGroup
}

// ---- DB subnet groups ----

// subnetGroup is a DB subnet group. Its subnets are stored as named: the
// engines run where the driver puts them, not in a VPC.
type subnetGroup struct {
	name, arn, description string
	subnets                []string
	tags                   []Tag
}

type dbSubnetGroup struct {
	DBSubnetGroupName        string
	DBSubnetGroupDescription string
	DBSubnetGroupArn         string
	SubnetGroupStatus        string
	Subnets                  []subnet `xml:"Subnets>Subnet"`
}

type subnet struct {
	SubnetIdentifier       string
	SubnetStatus           string
	SubnetAvailabilityZone struct{ Name string }
}

func (g *subnetGroup) wire() dbSubnetGroup {
	out := dbSubnetGroup{
		DBSubnetGroupName:        g.name,
		DBSubnetGroupDescription: g.description,
		DBSubnetGroupArn:         g.arn,
		SubnetGroupStatus:        "Complete",
	}
	region := strings.SplitN(g.arn, ":", 5)[3]
	for i, id := range g.subnets {
		sn := subnet{SubnetIdentifier: id, SubnetStatus: "Active"}
		sn.SubnetAvailabilityZone.Name = region + string(rune('a'+i%3))
		out.Subnets = append(out.Subnets, sn)
	}
	return out
}

// subnetGroupNamePattern is RDS's rule for subnet group names: letters,
// digits, periods, underscores, spaces and hyphens.
var subnetGroupNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._ -]{1,255}$`)

func subnetGroupNotFound(name string) error {
	return awsproto.Errorf(http.StatusNotFound, "DBSubnetGroupNotFoundFault", "DBSubnetGroup %s not found.", name)
}

func subnetGroupResult(g *subnetGroup) any {
	return struct{ DBSubnetGroup dbSubnetGroup }{g.wire()}
}

func (s *Service) createSubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("DBSubnetGroupName"))
	if !subnetGroupNamePattern.MatchString(name) || name == "default" {
		return nil, invalidValue("The parameter DBSubnetGroupName is not a valid name: it may hold only letters, " +
			"digits, periods, underscores, spaces and hyphens, and must not be default.")
	}
	if _, ok := reg.subnetGroups[name]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "DBSubnetGroupAlreadyExists",
			"The DB subnet group '%s' already exists.", name)
	}
	desc := r.Form.Get("DBSubnetGroupDescription")
	if desc == "" {
		return nil, invalidValue("The parameter DBSubnetGroupDescription must be provided and must not be blank.")
	}
	subnets := list(r, "SubnetIds", "SubnetIdentifier")
	if len(subnets) == 0 {
		return nil, invalidValue("The parameter SubnetIds must be provided and must not be empty.")
	}
	tags, err := parseTags(r)
	if err != nil {
		return nil, err
	}
	g := &subnetGroup{
		name: name, description: desc, subnets: subnets, tags: tags,
		arn: awsproto.ARN(Name, awsproto.Region(r), "subgrp:"+name),
	}
	reg.subnetGroups[name] = g
	return subnetGroupResult(g), nil
}

func (s *Service) describeSubnetGroups(r *http.Request) (any, error) {
	reg := s.region(r)
	want := strings.ToLower(r.Form.Get("DBSubnetGroupName"))
	out := []dbSubnetGroup{}
	for _, name := range sortedKeys(reg.subnetGroups) {
		if want == "" || want == name {
			out = append(out, reg.subnetGroups[name].wire())
		}
	}
	if want != "" && len(out) == 0 {
		return nil, subnetGroupNotFound(want)
	}
	return struct {
		DBSubnetGroups []dbSubnetGroup `xml:"DBSubnetGroups>DBSubnetGroup"`
	}{out}, nil
}

func (s *Service) modifySubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("DBSubnetGroupName"))
	g, ok := reg.subnetGroups[name]
	if !ok {
		return nil, subnetGroupNotFound(name)
	}
	subnets := list(r, "SubnetIds", "SubnetIdentifier")
	if len(subnets) == 0 {
		return nil, invalidValue("The parameter SubnetIds must be provided and must not be empty.")
	}
	g.subnets = subnets
	if d := r.Form.Get("DBSubnetGroupDescription"); d != "" {
		g.description = d
	}
	return subnetGroupResult(g), nil
}

func (s *Service) deleteSubnetGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("DBSubnetGroupName"))
	if _, ok := reg.subnetGroups[name]; !ok {
		return nil, subnetGroupNotFound(name)
	}
	for _, in := range s.live(r, reg) {
		if in.subnetGroup == name {
			return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidDBSubnetGroupStateFault",
				"Cannot delete the subnet group '%s' because at least one database instance: %s is still using it.",
				name, in.id)
		}
	}
	delete(reg.subnetGroups, name)
	return none, nil
}

// ---- DB parameter groups ----

// paramGroup is a DB parameter group: its parameters are stored and
// reported, not applied to the instances that use it.
type paramGroup struct {
	params                         map[string]string
	name, arn, family, description string
	tags                           []Tag
}

type dbParameterGroup struct {
	DBParameterGroupName   string
	DBParameterGroupFamily string
	Description            string
	DBParameterGroupArn    string
}

func (g *paramGroup) wire() dbParameterGroup {
	return dbParameterGroup{
		DBParameterGroupName: g.name, DBParameterGroupFamily: g.family,
		Description: g.description, DBParameterGroupArn: g.arn,
	}
}

func paramGroupNotFound(name string) error {
	return awsproto.Errorf(http.StatusNotFound, "DBParameterGroupNotFound",
		"DBParameterGroup not found: %s", name)
}

// defaultGroup is the default parameter group a name names
// (default.postgres16), which every region has without creating it.
func defaultGroup(r *http.Request, name string) (*paramGroup, bool) {
	fam, ok := strings.CutPrefix(name, "default.")
	if !ok || engineOfFamily(fam) == "" {
		return nil, false
	}
	return &paramGroup{
		name: name, family: fam, description: "Default parameter group for " + fam,
		arn: awsproto.ARN(Name, awsproto.Region(r), "pg:"+name),
	}, true
}

// paramGroup is the group a name names: created, or a default.
func (s *Service) paramGroup(r *http.Request, reg *region, name string) (*paramGroup, error) {
	if g, ok := reg.paramGroups[name]; ok {
		return g, nil
	}
	if g, ok := defaultGroup(r, name); ok {
		return g, nil
	}
	return nil, paramGroupNotFound(name)
}

// checkParamGroupFor checks that an instance of engine and version can use
// the group a name names.
func (s *Service) checkParamGroupFor(reg *region, name, engine, version string) error {
	var fam string
	if g, ok := reg.paramGroups[name]; ok {
		fam = g.family
	} else if f, ok := strings.CutPrefix(name, "default."); ok && engineOfFamily(f) != "" {
		fam = f
	} else {
		return paramGroupNotFound(name)
	}
	if want := family(engine, version); fam != want {
		return invalidCombination("The parameter group %s with DBParameterGroupFamily %s cannot be used for "+
			"this instance. Please use a Parameter Group with DBParameterGroupFamily %s", name, fam, want)
	}
	return nil
}

func (s *Service) createParamGroup(r *http.Request) (any, error) {
	reg := s.region(r)
	name := r.Form.Get("DBParameterGroupName")
	if err := checkIdentifier("DBParameterGroupName", name, 255); err != nil {
		return nil, err
	}
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "default") {
		return nil, invalidValue("The parameter DBParameterGroupName must not begin with default.")
	}
	if _, ok := reg.paramGroups[name]; ok {
		return nil, awsproto.Errorf(http.StatusBadRequest, "DBParameterGroupAlreadyExists",
			"Parameter group %s already exists", name)
	}
	fam := r.Form.Get("DBParameterGroupFamily")
	if engineOfFamily(fam) == "" {
		return nil, invalidValue("DBParameterGroupFamily %s is not a valid family: one of %s.",
			fam, strings.Join(families(), ", "))
	}
	desc := r.Form.Get("Description")
	if desc == "" {
		return nil, invalidValue("The parameter Description must be provided and must not be blank.")
	}
	tags, err := parseTags(r)
	if err != nil {
		return nil, err
	}
	g := &paramGroup{
		name: name, family: fam, description: desc, tags: tags, params: map[string]string{},
		arn: awsproto.ARN(Name, awsproto.Region(r), "pg:"+name),
	}
	reg.paramGroups[name] = g
	return struct{ DBParameterGroup dbParameterGroup }{g.wire()}, nil
}

func (s *Service) describeParamGroups(r *http.Request) (any, error) {
	reg := s.region(r)
	want := strings.ToLower(r.Form.Get("DBParameterGroupName"))
	out := []dbParameterGroup{}
	if want != "" {
		g, err := s.paramGroup(r, reg, want)
		if err != nil {
			return nil, err
		}
		out = append(out, g.wire())
	} else {
		for _, name := range sortedKeys(reg.paramGroups) {
			out = append(out, reg.paramGroups[name].wire())
		}
	}
	return struct {
		DBParameterGroups []dbParameterGroup `xml:"DBParameterGroups>DBParameterGroup"`
	}{out}, nil
}

// changeable is a group the caller may change: one it created.
func (s *Service) changeable(r *http.Request) (*paramGroup, error) {
	reg := s.region(r)
	name := strings.ToLower(r.Form.Get("DBParameterGroupName"))
	if _, ok := defaultGroup(r, name); ok {
		return nil, invalidValue("Default parameter groups cannot be modified.")
	}
	g, ok := reg.paramGroups[name]
	if !ok {
		return nil, paramGroupNotFound(name)
	}
	return g, nil
}

func (s *Service) modifyParamGroup(r *http.Request) (any, error) {
	g, err := s.changeable(r)
	if err != nil {
		return nil, err
	}
	params := awsproto.IndexedParams(r.Form, "Parameters.Parameter")
	if len(params) == 0 {
		return nil, invalidValue("The parameter Parameters must be provided and must not be empty.")
	}
	for _, p := range params {
		if p["ParameterName"] == "" {
			return nil, invalidValue("A parameter's ParameterName must not be empty.")
		}
	}
	for _, p := range params {
		g.params[p["ParameterName"]] = p["ParameterValue"]
	}
	return struct{ DBParameterGroupName string }{g.name}, nil
}

func (s *Service) resetParamGroup(r *http.Request) (any, error) {
	g, err := s.changeable(r)
	if err != nil {
		return nil, err
	}
	all, _, err := boolParam(r, "ResetAllParameters")
	if err != nil {
		return nil, err
	}
	if all {
		clear(g.params)
	}
	for _, p := range awsproto.IndexedParams(r.Form, "Parameters.Parameter") {
		delete(g.params, p["ParameterName"])
	}
	return struct{ DBParameterGroupName string }{g.name}, nil
}

type parameter struct {
	ParameterName  string
	ParameterValue string
	Source         string
	ApplyType      string
	ApplyMethod    string
	IsModifiable   bool
}

func (s *Service) describeParameters(r *http.Request) (any, error) {
	reg := s.region(r)
	g, err := s.paramGroup(r, reg, strings.ToLower(r.Form.Get("DBParameterGroupName")))
	if err != nil {
		return nil, err
	}
	out := []parameter{}
	if src := r.Form.Get("Source"); src == "" || src == "user" {
		for _, name := range sortedKeys(g.params) {
			out = append(out, parameter{
				ParameterName: name, ParameterValue: g.params[name], Source: "user",
				ApplyType: "dynamic", ApplyMethod: "immediate", IsModifiable: true,
			})
		}
	}
	return struct {
		Parameters []parameter `xml:"Parameters>Parameter"`
	}{out}, nil
}

func (s *Service) deleteParamGroup(r *http.Request) (any, error) {
	g, err := s.changeable(r)
	if err != nil {
		return nil, err
	}
	reg := s.region(r)
	for _, in := range s.live(r, reg) {
		if in.paramGroup == g.name {
			return nil, awsproto.Errorf(http.StatusBadRequest, "InvalidDBParameterGroupState",
				"One or more database instances are still members of this parameter group %s, so the group "+
					"cannot be deleted", g.name)
		}
	}
	delete(reg.paramGroups, g.name)
	return none, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
