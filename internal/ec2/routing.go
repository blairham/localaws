// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package ec2

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

// routeActive is the state of every route: none has a target that can fail.
const routeActive = "active"

// A route's origin: the action that made it.
const (
	originCreateRoute      = "CreateRoute"
	originCreateRouteTable = "CreateRouteTable"
)

// ---- internet gateways ----

type internetGateway struct {
	id, attachedTo string
	tags           []Tag
}

func gatewayNotFound(id string) error {
	return badRequest("InvalidInternetGatewayID.NotFound", "The internetGateway ID '%s' does not exist", id)
}

type attachment struct {
	VPC   string `xml:"vpcId"`
	State string `xml:"state"`
}

type gatewayXML struct {
	Tags        *tagSet      `xml:"tagSet,omitempty"`
	ID          string       `xml:"internetGatewayId"`
	Owner       string       `xml:"ownerId"`
	Attachments []attachment `xml:"attachmentSet>item"`
}

func (igw *internetGateway) xml() gatewayXML {
	out := gatewayXML{ID: igw.id, Owner: awsproto.AccountID, Tags: tagsXML(igw.tags)}
	if igw.attachedTo != "" {
		out.Attachments = []attachment{{VPC: igw.attachedTo, State: stateAvailable}}
	}
	return out
}

func (igw *internetGateway) fields() fields {
	f := fields{
		"internet-gateway-id": {igw.id},
		keyOwnerID:            {awsproto.AccountID},
		"attachment.vpc-id":   nil,
		"attachment.state":    nil,
	}
	if igw.attachedTo != "" {
		f["attachment.vpc-id"] = []string{igw.attachedTo}
		f["attachment.state"] = []string{stateAvailable}
	}
	return f
}

func (s *Service) gatewayParam(r *http.Request, p params) (*region, *internetGateway, error) {
	g := s.region(r)
	id, err := p.required("InternetGatewayId")
	if err != nil {
		return nil, nil, err
	}
	igw, found := g.gateways.byID[id]
	if !found {
		return nil, nil, gatewayNotFound(id)
	}
	return g, igw, nil
}

func (s *Service) createInternetGateway(r *http.Request, p params) (any, error) {
	g := s.region(r)
	igw := &internetGateway{id: newID("igw"), tags: specTags(p, "internet-gateway")}
	g.gateways.put(igw.id, igw)
	return struct {
		Gateway gatewayXML `xml:"internetGateway"`
	}{Gateway: igw.xml()}, nil
}

func (s *Service) describeInternetGateways(r *http.Request, p params) (any, error) {
	g := s.region(r)
	ids := p.list("InternetGatewayId")
	items, next, err := describe(p, &g.gateways, ids, gatewayNotFound, func(igw *internetGateway) view[gatewayXML] {
		return view[gatewayXML]{item: igw.xml(), fields: igw.fields(), tags: igw.tags}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next     string       `xml:"nextToken,omitempty"`
		Gateways []gatewayXML `xml:"internetGatewaySet>item"`
	}{Gateways: items, Next: next}, nil
}

func (s *Service) deleteInternetGateway(r *http.Request, p params) (any, error) {
	g, igw, err := s.gatewayParam(r, p)
	if err != nil {
		return nil, err
	}
	if igw.attachedTo != "" {
		return nil, badRequest(
			"DependencyViolation",
			"The internetGateway '%s' has dependencies and cannot be deleted.",
			igw.id,
		)
	}
	g.gateways.remove(igw.id)
	return succeeded, nil
}

func (s *Service) attachInternetGateway(r *http.Request, p params) (any, error) {
	g, igw, err := s.gatewayParam(r, p)
	if err != nil {
		return nil, err
	}
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	if igw.attachedTo != "" {
		return nil, badRequest(
			"Resource.AlreadyAssociated",
			"resource %s is already attached to network %s",
			igw.id,
			igw.attachedTo,
		)
	}
	for _, other := range g.gateways.all() {
		if other.attachedTo == v.id {
			return nil, invalidParam("Network %s already has an internet gateway attached", v.id)
		}
	}
	igw.attachedTo = v.id
	return succeeded, nil
}

func (s *Service) detachInternetGateway(r *http.Request, p params) (any, error) {
	_, igw, err := s.gatewayParam(r, p)
	if err != nil {
		return nil, err
	}
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	if igw.attachedTo != v.id {
		return nil, badRequest("Gateway.NotAttached", "resource %s is not attached to network %s", igw.id, v.id)
	}
	igw.attachedTo = ""
	return succeeded, nil
}

// ---- route tables ----

type route struct {
	destination, gatewayID, natGatewayID, origin string
}

type association struct {
	id, subnetID, gatewayID string
	main                    bool
}

type routeTable struct {
	id, vpcID    string
	routes       []route
	associations []association
	tags         []Tag
}

func tableNotFound(id string) error {
	return badRequest("InvalidRouteTableID.NotFound", "The routeTable ID '%s' does not exist", id)
}

func removeAssociations(list []association, drop func(association) bool) []association {
	out := list[:0]
	for _, a := range list {
		if !drop(a) {
			out = append(out, a)
		}
	}
	return out
}

type routeXML struct {
	Destination string `xml:"destinationCidrBlock"`
	Gateway     string `xml:"gatewayId,omitempty"`
	NATGateway  string `xml:"natGatewayId,omitempty"`
	State       string `xml:"state"`
	Origin      string `xml:"origin"`
}

type associationState struct {
	State string `xml:"state"`
}

type associationXML struct {
	ID      string           `xml:"routeTableAssociationId"`
	Table   string           `xml:"routeTableId"`
	Subnet  string           `xml:"subnetId,omitempty"`
	Gateway string           `xml:"gatewayId,omitempty"`
	State   associationState `xml:"associationState"`
	Main    bool             `xml:"main"`
}

type tableXML struct {
	Tags         *tagSet          `xml:"tagSet,omitempty"`
	ID           string           `xml:"routeTableId"`
	VPC          string           `xml:"vpcId"`
	Owner        string           `xml:"ownerId"`
	Routes       []routeXML       `xml:"routeSet>item"`
	Associations []associationXML `xml:"associationSet>item"`
	Propagating  []struct{}       `xml:"propagatingVgwSet>item"`
}

func (a association) xml(table string) associationXML {
	return associationXML{
		ID:      a.id,
		Table:   table,
		Subnet:  a.subnetID,
		Gateway: a.gatewayID,
		Main:    a.main,
		State:   associationState{State: stateAssociated},
	}
}

func (rt *routeTable) xml() tableXML {
	out := tableXML{ID: rt.id, VPC: rt.vpcID, Owner: awsproto.AccountID, Tags: tagsXML(rt.tags)}
	for _, ro := range rt.routes {
		out.Routes = append(out.Routes, routeXML{
			Destination: ro.destination, Gateway: ro.gatewayID, NATGateway: ro.natGatewayID,
			State: routeActive, Origin: ro.origin,
		})
	}
	for _, a := range rt.associations {
		out.Associations = append(out.Associations, a.xml(rt.id))
	}
	return out
}

func (rt *routeTable) fields() fields {
	f := fields{
		"route-table-id": {rt.id}, keyVPCID: {rt.vpcID}, keyOwnerID: {awsproto.AccountID},
		"association.main": nil, "association.subnet-id": nil, "association.route-table-association-id": nil,
		"association.route-table-id": nil, "association.gateway-id": nil,
		"route.destination-cidr-block": nil, "route.gateway-id": nil, "route.nat-gateway-id": nil,
		"route.origin": nil, "route.state": nil,
	}
	main := false
	for _, a := range rt.associations {
		main = main || a.main
		f["association.subnet-id"] = append(f["association.subnet-id"], a.subnetID)
		f["association.gateway-id"] = append(f["association.gateway-id"], a.gatewayID)
		f["association.route-table-association-id"] = append(f["association.route-table-association-id"], a.id)
		f["association.route-table-id"] = append(f["association.route-table-id"], rt.id)
	}
	f["association.main"] = []string{strconv.FormatBool(main)}
	for _, ro := range rt.routes {
		f["route.destination-cidr-block"] = append(f["route.destination-cidr-block"], ro.destination)
		f["route.gateway-id"] = append(f["route.gateway-id"], ro.gatewayID)
		f["route.nat-gateway-id"] = append(f["route.nat-gateway-id"], ro.natGatewayID)
		f["route.origin"] = append(f["route.origin"], ro.origin)
		f["route.state"] = append(f["route.state"], routeActive)
	}
	return f
}

func (s *Service) tableParam(r *http.Request, p params) (*region, *routeTable, error) {
	g := s.region(r)
	id, err := p.required("RouteTableId")
	if err != nil {
		return nil, nil, err
	}
	rt, found := g.tables.byID[id]
	if !found {
		return nil, nil, tableNotFound(id)
	}
	return g, rt, nil
}

// routeTarget reads a route's target, checking that a gateway it names exists.
func (g *region) routeTarget(p params) (route, error) {
	ro := route{gatewayID: p.get("GatewayId"), natGatewayID: p.get("NatGatewayId"), origin: originCreateRoute}
	if ro.gatewayID == "" && ro.natGatewayID == "" {
		return route{}, missing("GatewayId")
	}
	if strings.HasPrefix(ro.gatewayID, "igw-") {
		if _, found := g.gateways.byID[ro.gatewayID]; !found {
			return route{}, gatewayNotFound(ro.gatewayID)
		}
	}
	return ro, nil
}

func (s *Service) createRouteTable(r *http.Request, p params) (any, error) {
	g := s.region(r)
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	rt := &routeTable{
		id: newID("rtb"), vpcID: v.id, tags: specTags(p, "route-table"),
		routes: []route{{destination: v.cidr, gatewayID: gatewayLocal, origin: originCreateRouteTable}},
	}
	g.tables.put(rt.id, rt)
	return struct {
		Table tableXML `xml:"routeTable"`
	}{Table: rt.xml()}, nil
}

func (s *Service) describeRouteTables(r *http.Request, p params) (any, error) {
	g := s.region(r)
	items, next, err := describe(p, &g.tables, p.list("RouteTableId"), tableNotFound, func(rt *routeTable) view[tableXML] {
		return view[tableXML]{item: rt.xml(), fields: rt.fields(), tags: rt.tags}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next   string     `xml:"nextToken,omitempty"`
		Tables []tableXML `xml:"routeTableSet>item"`
	}{Tables: items, Next: next}, nil
}

func (s *Service) deleteRouteTable(r *http.Request, p params) (any, error) {
	g, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	if len(rt.associations) > 0 {
		return nil, badRequest("DependencyViolation", "The routeTable '%s' has dependencies and cannot be deleted.", rt.id)
	}
	g.tables.remove(rt.id)
	return succeeded, nil
}

func (s *Service) createRoute(r *http.Request, p params) (any, error) {
	g, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	dest, err := p.required("DestinationCidrBlock")
	if err != nil {
		return nil, err
	}
	if _, err = parseCIDR(dest, 0, 32, "Route"); err != nil {
		return nil, err
	}
	for _, ro := range rt.routes {
		if ro.destination == dest {
			return nil, badRequest("RouteAlreadyExists", "The route identified by %s already exists.", dest)
		}
	}
	ro, err := g.routeTarget(p)
	if err != nil {
		return nil, err
	}
	ro.destination = dest
	rt.routes = append(rt.routes, ro)
	return succeeded, nil
}

func routeNotFound(dest, table string) error {
	return badRequest(
		"InvalidRoute.NotFound",
		"no route with destination-cidr-block %s in route table %s",
		dest,
		table,
	)
}

func (s *Service) replaceRoute(r *http.Request, p params) (any, error) {
	g, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	dest := p.get("DestinationCidrBlock")
	i := slicesIndex(rt.routes, func(ro route) bool { return ro.destination == dest && ro.gatewayID != gatewayLocal })
	if i < 0 {
		return nil, routeNotFound(dest, rt.id)
	}
	ro, err := g.routeTarget(p)
	if err != nil {
		return nil, err
	}
	ro.destination = dest
	rt.routes[i] = ro
	return succeeded, nil
}

func (s *Service) deleteRoute(r *http.Request, p params) (any, error) {
	_, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	dest := p.get("DestinationCidrBlock")
	i := slicesIndex(rt.routes, func(ro route) bool { return ro.destination == dest })
	if i < 0 {
		return nil, routeNotFound(dest, rt.id)
	}
	if rt.routes[i].gatewayID == gatewayLocal {
		return nil, badRequest("InvalidParameterValue", "cannot remove local route %s in route table %s", dest, rt.id)
	}
	rt.routes = append(rt.routes[:i], rt.routes[i+1:]...)
	return succeeded, nil
}

func (s *Service) associateRouteTable(r *http.Request, p params) (any, error) {
	g, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	a := association{id: newID("rtbassoc"), subnetID: p.get("SubnetId"), gatewayID: p.get("GatewayId")}
	if err := g.checkAssociation(rt, a); err != nil {
		return nil, err
	}
	rt.associations = append(rt.associations, a)
	return struct {
		ID    string           `xml:"associationId"`
		State associationState `xml:"associationState"`
	}{ID: a.id, State: associationState{State: stateAssociated}}, nil
}

// checkAssociation checks that a new association names a subnet of the
// table's VPC that has no table yet, or a gateway that exists.
func (g *region) checkAssociation(rt *routeTable, a association) error {
	switch {
	case a.subnetID != "":
		sn, found := g.subnets.byID[a.subnetID]
		if !found {
			return subnetNotFound(a.subnetID)
		}
		if sn.vpcID != rt.vpcID {
			return invalidParam("Route table %s and network %s belong to different networks", rt.id, sn.id)
		}
		for _, other := range g.tables.all() {
			if slices.ContainsFunc(other.associations, func(x association) bool { return x.subnetID == a.subnetID }) {
				return badRequest(
					"Resource.AlreadyAssociated",
					"the specified association for route table %s conflicts with an existing association",
					rt.id,
				)
			}
		}
	case a.gatewayID != "":
		if _, found := g.gateways.byID[a.gatewayID]; !found {
			return gatewayNotFound(a.gatewayID)
		}
	default:
		return missing("SubnetId")
	}
	return nil
}

func associationNotFound(id string) error {
	return badRequest("InvalidAssociationID.NotFound", "The association ID '%s' does not exist", id)
}

func (s *Service) disassociateRouteTable(r *http.Request, p params) (any, error) {
	g := s.region(r)
	id, err := p.required("AssociationId")
	if err != nil {
		return nil, err
	}
	for _, rt := range g.tables.all() {
		i := slicesIndex(rt.associations, func(a association) bool { return a.id == id })
		if i < 0 {
			continue
		}
		if rt.associations[i].main {
			return nil, invalidParam("cannot disassociate the main route table association %s", id)
		}
		rt.associations = removeAssociations(rt.associations, func(x association) bool { return x.id == id })
		return succeeded, nil
	}
	return nil, associationNotFound(id)
}

func (s *Service) replaceRouteTableAssociation(r *http.Request, p params) (any, error) {
	g, rt, err := s.tableParam(r, p)
	if err != nil {
		return nil, err
	}
	id, err := p.required("AssociationId")
	if err != nil {
		return nil, err
	}
	for _, from := range g.tables.all() {
		i := slicesIndex(from.associations, func(a association) bool { return a.id == id })
		if i < 0 {
			continue
		}
		a := from.associations[i]
		from.associations = append(from.associations[:i], from.associations[i+1:]...)
		a.id = newID("rtbassoc")
		rt.associations = append(rt.associations, a)
		if a.main {
			g.vpcs.byID[rt.vpcID].mainTable = rt.id
		}
		return struct {
			ID    string           `xml:"newAssociationId"`
			State associationState `xml:"associationState"`
		}{ID: a.id, State: associationState{State: stateAssociated}}, nil
	}
	return nil, associationNotFound(id)
}

// ---- network ACLs ----

type aclEntry struct {
	protocol string
	action   string
	cidr     string
	number   int
	fromPort int
	toPort   int
	egress   bool
}

type networkACL struct {
	assocIDs  map[string]string
	id        string
	vpcID     string
	entries   []aclEntry
	subnets   []string
	tags      []Tag
	isDefault bool
}

func aclNotFound(id string) error {
	return badRequest("InvalidNetworkAclID.NotFound", "The network ACL '%s' does not exist", id)
}

// newDefaultACL is a VPC's default network ACL: allow everything both ways,
// with the catch-all deny every ACL ends in.
func newDefaultACL(vpcID string) *networkACL {
	acl := newACL(vpcID)
	acl.isDefault = true
	for _, egress := range []bool{false, true} {
		acl.entries = append(
			acl.entries,
			aclEntry{number: 100, protocol: allProtocols, action: "allow", cidr: cidrAnywhere, egress: egress},
		)
	}
	return acl
}

func newACL(vpcID string) *networkACL {
	acl := &networkACL{id: newID("acl"), vpcID: vpcID, assocIDs: map[string]string{}}
	for _, egress := range []bool{false, true} {
		acl.entries = append(
			acl.entries,
			aclEntry{number: 32767, protocol: allProtocols, action: "deny", cidr: cidrAnywhere, egress: egress},
		)
	}
	return acl
}

type portRange struct {
	From int `xml:"from"`
	To   int `xml:"to"`
}

type aclEntryXML struct {
	Ports    *portRange `xml:"portRange,omitempty"`
	Protocol string     `xml:"protocol"`
	Action   string     `xml:"ruleAction"`
	CIDR     string     `xml:"cidrBlock"`
	Number   int        `xml:"ruleNumber"`
	Egress   bool       `xml:"egress"`
}

type aclAssociationXML struct {
	ID     string `xml:"networkAclAssociationId"`
	ACL    string `xml:"networkAclId"`
	Subnet string `xml:"subnetId"`
}

type aclXML struct {
	Tags         *tagSet             `xml:"tagSet,omitempty"`
	ID           string              `xml:"networkAclId"`
	VPC          string              `xml:"vpcId"`
	Owner        string              `xml:"ownerId"`
	Entries      []aclEntryXML       `xml:"entrySet>item"`
	Associations []aclAssociationXML `xml:"associationSet>item"`
	IsDefault    bool                `xml:"default"`
}

// subnetsOf is every subnet the ACL applies to.
func (g *region) subnetsOf(acl *networkACL) []string {
	if !acl.isDefault {
		return acl.subnets
	}
	explicit := map[string]bool{}
	for _, other := range g.acls.all() {
		if other.vpcID == acl.vpcID && !other.isDefault {
			for _, sn := range other.subnets {
				explicit[sn] = true
			}
		}
	}
	var out []string
	for _, sn := range g.subnets.all() {
		if sn.vpcID == acl.vpcID && !explicit[sn.id] {
			out = append(out, sn.id)
		}
	}
	return out
}

func (acl *networkACL) assocID(subnetID string) string {
	if id, has := acl.assocIDs[subnetID]; has {
		return id
	}
	id := newID("aclassoc")
	acl.assocIDs[subnetID] = id
	return id
}

func (g *region) aclXML(acl *networkACL) aclXML {
	out := aclXML{ID: acl.id, VPC: acl.vpcID, IsDefault: acl.isDefault, Owner: awsproto.AccountID, Tags: tagsXML(acl.tags)}
	for _, e := range acl.entries {
		x := aclEntryXML{Number: e.number, Protocol: e.protocol, Action: e.action, Egress: e.egress, CIDR: e.cidr}
		if e.protocol != allProtocols {
			x.Ports = &portRange{From: e.fromPort, To: e.toPort}
		}
		out.Entries = append(out.Entries, x)
	}
	for _, sn := range g.subnetsOf(acl) {
		out.Associations = append(out.Associations, aclAssociationXML{ID: acl.assocID(sn), ACL: acl.id, Subnet: sn})
	}
	return out
}

func (s *Service) createNetworkACL(r *http.Request, p params) (any, error) {
	g := s.region(r)
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	acl := newACL(v.id)
	acl.tags = specTags(p, "network-acl")
	g.acls.put(acl.id, acl)
	return struct {
		ACL aclXML `xml:"networkAcl"`
	}{ACL: g.aclXML(acl)}, nil
}

// aclView is how DescribeNetworkAcls sees an ACL.
func (g *region) aclView(acl *networkACL) view[aclXML] {
	x := g.aclXML(acl)
	f := fields{
		"network-acl-id": {acl.id}, keyVPCID: {acl.vpcID}, "default": {strconv.FormatBool(acl.isDefault)},
		keyOwnerID: {awsproto.AccountID}, "association.subnet-id": nil, "association.association-id": nil,
	}
	for _, a := range x.Associations {
		f["association.subnet-id"] = append(f["association.subnet-id"], a.Subnet)
		f["association.association-id"] = append(f["association.association-id"], a.ID)
	}
	return view[aclXML]{item: x, fields: f, tags: acl.tags}
}

func (s *Service) describeNetworkACLs(r *http.Request, p params) (any, error) {
	g := s.region(r)
	items, next, err := describe(p, &g.acls, p.list("NetworkAclId"), aclNotFound, g.aclView)
	if err != nil {
		return nil, err
	}
	return struct {
		Next string   `xml:"nextToken,omitempty"`
		ACLs []aclXML `xml:"networkAclSet>item"`
	}{ACLs: items, Next: next}, nil
}

func (s *Service) deleteNetworkACL(r *http.Request, p params) (any, error) {
	g := s.region(r)
	id, err := p.required("NetworkAclId")
	if err != nil {
		return nil, err
	}
	acl, found := g.acls.byID[id]
	if !found {
		return nil, aclNotFound(id)
	}
	if acl.isDefault {
		return nil, badRequest("InvalidParameterValue", "cannot delete default network ACL %s", id)
	}
	if len(acl.subnets) > 0 {
		return nil, badRequest("DependencyViolation", "The network ACL '%s' has dependencies and cannot be deleted.", id)
	}
	g.acls.remove(id)
	return succeeded, nil
}

func (s *Service) replaceNetworkACLAssociation(r *http.Request, p params) (any, error) {
	g := s.region(r)
	assoc, err := p.required("AssociationId")
	if err != nil {
		return nil, err
	}
	to, found := g.acls.byID[p.get("NetworkAclId")]
	if !found {
		return nil, aclNotFound(p.get("NetworkAclId"))
	}
	from, sn, found := g.aclAssociation(assoc)
	if !found {
		return nil, associationNotFound(assoc)
	}
	from.subnets = removeString(from.subnets, sn)
	if !to.isDefault {
		to.subnets = append(to.subnets, sn)
	}
	delete(to.assocIDs, sn)
	return struct {
		ID string `xml:"newAssociationId"`
	}{ID: to.assocID(sn)}, nil
}

// aclAssociation is the ACL and subnet of a network ACL association.
func (g *region) aclAssociation(id string) (*networkACL, string, bool) {
	for _, acl := range g.acls.all() {
		for _, sn := range g.subnetsOf(acl) {
			if acl.assocID(sn) == id {
				return acl, sn, true
			}
		}
	}
	return nil, "", false
}

// aclEntryParam is the ACL an entry action names, and the index of the
// entry with its rule number and direction (-1 when there is none).
func (s *Service) aclEntryParam(r *http.Request, p params) (acl *networkACL, n, i int, err error) {
	acl, found := s.region(r).acls.byID[p.get("NetworkAclId")]
	if !found {
		return nil, 0, 0, aclNotFound(p.get("NetworkAclId"))
	}
	n, has := p.int("RuleNumber")
	if !has {
		return nil, 0, 0, missing("RuleNumber")
	}
	egress := p.bool("Egress")
	i = slicesIndex(acl.entries, func(e aclEntry) bool { return e.number == n && e.egress == egress })
	return acl, n, i, nil
}

func (s *Service) createNetworkACLEntry(r *http.Request, p params) (any, error) {
	acl, n, i, err := s.aclEntryParam(r, p)
	if err != nil {
		return nil, err
	}
	if i >= 0 {
		return nil, badRequest("NetworkAclEntryAlreadyExists", "The network acl entry identified by %d already exists.", n)
	}
	e := aclEntry{
		number:   n,
		protocol: p.get("Protocol"),
		action:   p.get("RuleAction"),
		cidr:     p.get("CidrBlock"),
		egress:   p.bool("Egress"),
	}
	if e.protocol != allProtocols {
		e.fromPort, _ = p.int("PortRange.From")
		e.toPort, _ = p.int("PortRange.To")
	}
	acl.entries = append(acl.entries, e)
	return succeeded, nil
}

func (s *Service) deleteNetworkACLEntry(r *http.Request, p params) (any, error) {
	acl, n, i, err := s.aclEntryParam(r, p)
	if err != nil {
		return nil, err
	}
	if i < 0 {
		return nil, badRequest(
			"InvalidNetworkAclEntry.NotFound",
			"The network ACL entry identified by %d does not exist",
			n,
		)
	}
	acl.entries = append(acl.entries[:i], acl.entries[i+1:]...)
	return succeeded, nil
}

// ---- tags ----

type tagDescription struct {
	ResourceID   string `xml:"resourceId"`
	ResourceType string `xml:"resourceType"`
	Key          string `xml:"key"`
	Value        string `xml:"value"`
}

// tagsOf is the tags of a resource by ID, and its resource type.
func (g *region) tagsOf(id string) (*[]Tag, string, bool) {
	if v, has := g.vpcs.byID[id]; has {
		return &v.tags, "vpc", true
	}
	if sn, has := g.subnets.byID[id]; has {
		return &sn.tags, "subnet", true
	}
	if sg, has := g.groups.byID[id]; has {
		return &sg.tags, "security-group", true
	}
	if igw, has := g.gateways.byID[id]; has {
		return &igw.tags, "internet-gateway", true
	}
	if rt, has := g.tables.byID[id]; has {
		return &rt.tags, "route-table", true
	}
	if acl, has := g.acls.byID[id]; has {
		return &acl.tags, "network-acl", true
	}
	return nil, "", false
}

func resourceNotFound(id string) error {
	kind, _, _ := strings.Cut(id, "-")
	code := map[string]string{
		"vpc": "InvalidVpcID.NotFound", "subnet": "InvalidSubnetID.NotFound", "sg": "InvalidGroup.NotFound",
		"igw": "InvalidInternetGatewayID.NotFound", "rtb": "InvalidRouteTableID.NotFound", "acl": "InvalidNetworkAclID.NotFound",
	}[kind]
	if code == "" {
		code = "InvalidID"
	}
	return badRequest(code, "The ID '%s' is not valid", id)
}

func (s *Service) createTags(r *http.Request, p params) (any, error) {
	g := s.region(r)
	ids := p.list("ResourceId")
	if len(ids) == 0 {
		return nil, missing("ResourceId")
	}
	for _, id := range ids {
		if _, _, has := g.tagsOf(id); !has {
			return nil, resourceNotFound(id)
		}
	}
	for _, id := range ids {
		tags, _, _ := g.tagsOf(id)
		for _, t := range p.groups("Tag") {
			*tags = setTag(*tags, Tag{Key: t.get("Key"), Value: t.get("Value")})
		}
	}
	return succeeded, nil
}

func (s *Service) deleteTags(r *http.Request, p params) (any, error) {
	g := s.region(r)
	drop := p.groups("Tag")
	for _, id := range p.list("ResourceId") {
		tags, _, has := g.tagsOf(id)
		if !has {
			return nil, resourceNotFound(id)
		}
		if len(drop) == 0 {
			*tags = nil
			continue
		}
		*tags = slices.DeleteFunc(*tags, func(t Tag) bool { return dropsTag(drop, t) })
	}
	return succeeded, nil
}

// dropsTag says whether any of DeleteTags' Tag.N names t: by key, and by
// value too when one is given.
func dropsTag(drop []params, t Tag) bool {
	for _, d := range drop {
		_, hasValue := d["Value"]
		if d.get("Key") == t.Key && (!hasValue || d.get("Value") == t.Value) {
			return true
		}
	}
	return false
}

func (s *Service) describeTags(r *http.Request, p params) (any, error) {
	g := s.region(r)
	ids := slices.Concat(g.vpcs.order, g.subnets.order, g.groups.order, g.gateways.order, g.tables.order, g.acls.order)
	var all []tagDescription
	for _, id := range ids {
		tags, kind, _ := g.tagsOf(id)
		for _, t := range *tags {
			all = append(all, tagDescription{ResourceID: id, ResourceType: kind, Key: t.Key, Value: t.Value})
		}
	}
	items, next, err := describeAll(p, all, func(d tagDescription) view[tagDescription] {
		return view[tagDescription]{item: d, fields: fields{
			"resource-id": {d.ResourceID}, "resource-type": {d.ResourceType}, "key": {d.Key}, "value": {d.Value},
		}}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next string           `xml:"nextToken,omitempty"`
		Tags []tagDescription `xml:"tagSet>item"`
	}{Tags: items, Next: next}, nil
}
