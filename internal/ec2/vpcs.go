// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package ec2

import (
	"net/http"
	"net/netip"
	"strconv"

	"github.com/localcloud-io/localcloud-aws/internal/awsproto"
)

const (
	stateAvailable = "available"
	keyVPCID       = "vpc-id"
	keyState       = "state"
	keyOwnerID     = "owner-id"
	keyCIDR        = "cidr-block"
)

type vpc struct {
	id, cidr     string
	cidrAssoc    string
	tenancy      string
	mainTable    string
	defaultGroup string
	defaultACL   string
	tags         []Tag
	isDefault    bool
	dnsSupport   bool
	dnsHostnames bool
	usageMetrics bool
}

func vpcNotFound(id string) error {
	return badRequest("InvalidVpcID.NotFound", "The vpc ID '%s' does not exist", id)
}

// parseCIDR parses an IPv4 CIDR block whose prefix is within [lo, hi].
func parseCIDR(s string, lo, hi int, what string) (netip.Prefix, error) {
	pfx, err := netip.ParsePrefix(s)
	if err != nil || !pfx.Addr().Is4() {
		return netip.Prefix{}, invalidParam(
			"Value (%s) for parameter cidrBlock is invalid. This is not a valid CIDR block.",
			s,
		)
	}
	if pfx.Masked() != pfx {
		return netip.Prefix{}, invalidParam(
			"Value (%s) for parameter cidrBlock is invalid. This is not a valid CIDR block.",
			s,
		)
	}
	if pfx.Bits() < lo || pfx.Bits() > hi {
		return netip.Prefix{}, badRequest("Invalid"+what+".Range", "The CIDR '%s' is invalid.", s)
	}
	return pfx, nil
}

// newVPC makes a VPC with what every VPC has: a main route table with the
// local route, a default security group and a default network ACL.
func (g *region) newVPC(cidr string, tags []Tag) *vpc {
	v := &vpc{
		id: newID("vpc"), cidr: cidr, cidrAssoc: newID("vpc-cidr-assoc"), tenancy: valueDefault,
		tags: tags, dnsSupport: true,
	}
	g.vpcs.put(v.id, v)
	rt := &routeTable{
		id:     newID("rtb"),
		vpcID:  v.id,
		routes: []route{{destination: cidr, gatewayID: gatewayLocal, origin: originCreateRouteTable}},
	}
	rt.associations = []association{{id: newID("rtbassoc"), main: true}}
	g.tables.put(rt.id, rt)
	v.mainTable = rt.id
	sg := g.newGroup(v.id, valueDefault, "default VPC security group", nil)
	sg.rules = append(
		sg.rules,
		&rule{id: newID("sgr"), protocol: allProtocols, fromPort: -1, toPort: -1, sourceGroup: sg.id},
	)
	v.defaultGroup = sg.id
	acl := newDefaultACL(v.id)
	g.acls.put(acl.id, acl)
	v.defaultACL = acl.id
	return v
}

type cidrBlockState struct {
	State string `xml:"state"`
}

type cidrAssociation struct {
	CIDR  string         `xml:"cidrBlock"`
	ID    string         `xml:"associationId"`
	State cidrBlockState `xml:"cidrBlockState"`
}

type vpcXML struct {
	Tags      *tagSet           `xml:"tagSet,omitempty"`
	ID        string            `xml:"vpcId"`
	Owner     string            `xml:"ownerId"`
	State     string            `xml:"state"`
	CIDR      string            `xml:"cidrBlock"`
	DHCP      string            `xml:"dhcpOptionsId"`
	Tenancy   string            `xml:"instanceTenancy"`
	CIDRs     []cidrAssociation `xml:"cidrBlockAssociationSet>item"`
	IsDefault bool              `xml:"isDefault"`
}

func tagsXML(tags []Tag) *tagSet {
	if len(tags) == 0 {
		return nil
	}
	return &tagSet{Items: tags}
}

func (v *vpc) xml() vpcXML {
	return vpcXML{
		ID: v.id, Owner: awsproto.AccountID, State: stateAvailable, CIDR: v.cidr,
		CIDRs: []cidrAssociation{{CIDR: v.cidr, ID: v.cidrAssoc, State: cidrBlockState{State: stateAssociated}}},
		DHCP:  valueDefault, Tenancy: v.tenancy, IsDefault: v.isDefault, Tags: tagsXML(v.tags),
	}
}

func (v *vpc) fields() fields {
	return fields{
		keyVPCID: {v.id}, keyCIDR: {v.cidr}, keyCIDRShort: {v.cidr}, "cidr-block-association.cidr-block": {v.cidr},
		"cidr-block-association.association-id": {v.cidrAssoc}, "cidr-block-association.state": {stateAssociated},
		keyState: {stateAvailable}, "is-default": {strconv.FormatBool(v.isDefault)}, keyOwnerID: {awsproto.AccountID},
		"dhcp-options-id": {valueDefault}, "instance-tenancy": {v.tenancy},
	}
}

type valueXML struct {
	Value bool `xml:"value"`
}

func (s *Service) createVpc(r *http.Request, p params) (any, error) {
	cidr, err := p.required("CidrBlock")
	if err != nil {
		return nil, err
	}
	if _, err = parseCIDR(cidr, 16, 28, "Vpc"); err != nil {
		return nil, err
	}
	g := s.region(r)
	v := g.newVPC(cidr, specTags(p, "vpc"))
	if t := p.get("InstanceTenancy"); t != "" {
		v.tenancy = t
	}
	return struct {
		VPC vpcXML `xml:"vpc"`
	}{VPC: v.xml()}, nil
}

func (s *Service) describeVpcs(r *http.Request, p params) (any, error) {
	g := s.region(r)
	items, next, err := describe(p, &g.vpcs, p.list("VpcId"), vpcNotFound, func(v *vpc) view[vpcXML] {
		return view[vpcXML]{item: v.xml(), fields: v.fields(), tags: v.tags}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next string   `xml:"nextToken,omitempty"`
		VPCs []vpcXML `xml:"vpcSet>item"`
	}{VPCs: items, Next: next}, nil
}

func (s *Service) deleteVpc(r *http.Request, p params) (any, error) {
	g := s.region(r)
	id, err := p.required("VpcId")
	if err != nil {
		return nil, err
	}
	v, ok := g.vpcs.byID[id]
	if !ok {
		return nil, vpcNotFound(id)
	}
	if err := g.vpcInUse(v); err != nil {
		return nil, err
	}
	g.tables.remove(v.mainTable)
	g.groups.remove(v.defaultGroup)
	g.acls.remove(v.defaultACL)
	g.vpcs.remove(id)
	if g.defaultVPC == id {
		g.defaultVPC = ""
	}
	return succeeded, nil
}

func (s *Service) modifyVpcAttribute(r *http.Request, p params) (any, error) {
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	if b := p.optBool("EnableDnsSupport.Value"); b != nil {
		v.dnsSupport = *b
	}
	if b := p.optBool("EnableDnsHostnames.Value"); b != nil {
		if *b && !v.dnsSupport {
			return nil, badRequest("InvalidParameterValue", "DNS hostnames cannot be enabled while DNS support is disabled.")
		}
		v.dnsHostnames = *b
	}
	if b := p.optBool("EnableNetworkAddressUsageMetrics.Value"); b != nil {
		v.usageMetrics = *b
	}
	return succeeded, nil
}

type vpcAttributeXML struct {
	DNSSupport   *valueXML `xml:"enableDnsSupport,omitempty"`
	DNSHostnames *valueXML `xml:"enableDnsHostnames,omitempty"`
	UsageMetrics *valueXML `xml:"enableNetworkAddressUsageMetrics,omitempty"`
	ID           string    `xml:"vpcId"`
}

func (s *Service) describeVpcAttribute(r *http.Request, p params) (any, error) {
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	out := vpcAttributeXML{ID: v.id}
	switch a := p.get("Attribute"); a {
	case "enableDnsSupport":
		out.DNSSupport = &valueXML{Value: v.dnsSupport}
	case "enableDnsHostnames":
		out.DNSHostnames = &valueXML{Value: v.dnsHostnames}
	case "enableNetworkAddressUsageMetrics":
		out.UsageMetrics = &valueXML{Value: v.usageMetrics}
	case "":
		return nil, missing("Attribute")
	default:
		return nil, invalidParam("Value (%s) for parameter attribute is invalid. Unknown attribute.", a)
	}
	return out, nil
}

func (s *Service) vpcParam(r *http.Request, p params) (*vpc, error) {
	id, err := p.required("VpcId")
	if err != nil {
		return nil, err
	}
	v, ok := s.region(r).vpcs.byID[id]
	if !ok {
		return nil, vpcNotFound(id)
	}
	return v, nil
}

// vpcInUse is the DependencyViolation for a VPC that still has resources
// that are not its own defaults.
func (g *region) vpcInUse(v *vpc) error {
	dependency := func() error {
		return badRequest("DependencyViolation", "The vpc '%s' has dependencies and cannot be deleted.", v.id)
	}
	for _, sn := range g.subnets.all() {
		if sn.vpcID == v.id {
			return dependency()
		}
	}
	for _, sg := range g.groups.all() {
		if sg.vpcID == v.id && sg.id != v.defaultGroup {
			return dependency()
		}
	}
	for _, rt := range g.tables.all() {
		if rt.vpcID == v.id && rt.id != v.mainTable {
			return dependency()
		}
	}
	for _, igw := range g.gateways.all() {
		if igw.attachedTo == v.id {
			return dependency()
		}
	}
	for _, acl := range g.acls.all() {
		if acl.vpcID == v.id && acl.id != v.defaultACL {
			return dependency()
		}
	}
	return nil
}

// ---- subnets ----

type subnet struct {
	id, vpcID, cidr string
	zone            zone
	tags            []Tag
	defaultForAZ    bool
	mapPublicIP     bool
}

func subnetNotFound(id string) error {
	return badRequest("InvalidSubnetID.NotFound", "The subnet ID '%s' does not exist", id)
}

func (g *region) newSubnet(v *vpc, cidr string, z zone, tags []Tag) *subnet {
	sn := &subnet{id: newID("subnet"), vpcID: v.id, cidr: cidr, zone: z, tags: tags}
	g.subnets.put(sn.id, sn)
	return sn
}

type hostnameOptions struct {
	HostnameType string `xml:"hostnameType"`
	ARecord      bool   `xml:"enableResourceNameDnsARecord"`
	AAAARecord   bool   `xml:"enableResourceNameDnsAAAARecord"`
}

type subnetXML struct {
	Tags          *tagSet         `xml:"tagSet,omitempty"`
	Owner         string          `xml:"ownerId"`
	ID            string          `xml:"subnetId"`
	VPC           string          `xml:"vpcId"`
	CIDR          string          `xml:"cidrBlock"`
	Zone          string          `xml:"availabilityZone"`
	State         string          `xml:"state"`
	ZoneID        string          `xml:"availabilityZoneId"`
	ARN           string          `xml:"subnetArn"`
	Hostnames     hostnameOptions `xml:"privateDnsNameOptionsOnLaunch"`
	Available     int             `xml:"availableIpAddressCount"`
	MapCustomerIP bool            `xml:"mapCustomerOwnedIpOnLaunch"`
	AssignIPv6    bool            `xml:"assignIpv6AddressOnCreation"`
	DNS64         bool            `xml:"enableDns64"`
	IPv6Native    bool            `xml:"ipv6Native"`
	DefaultForAZ  bool            `xml:"defaultForAz"`
	MapPublicIP   bool            `xml:"mapPublicIpOnLaunch"`
}

// available is the addresses a subnet has left: EC2 reserves five.
func (sn *subnet) available() int {
	pfx := netip.MustParsePrefix(sn.cidr)
	return 1<<(32-pfx.Bits()) - 5
}

func (sn *subnet) xml(regionName string) subnetXML {
	return subnetXML{
		ID: sn.id, ARN: awsproto.ARN("ec2", regionName, "subnet/"+sn.id), State: stateAvailable, VPC: sn.vpcID,
		CIDR: sn.cidr, Available: sn.available(), Zone: sn.zone.name, ZoneID: sn.zone.id,
		DefaultForAZ: sn.defaultForAZ, MapPublicIP: sn.mapPublicIP, Owner: awsproto.AccountID,
		Hostnames: hostnameOptions{HostnameType: "ip-name"}, Tags: tagsXML(sn.tags),
	}
}

func (sn *subnet) fields() fields {
	return fields{
		"subnet-id": {sn.id}, keyVPCID: {sn.vpcID}, keyCIDR: {sn.cidr}, keyCIDRShort: {sn.cidr}, "cidrBlock": {sn.cidr},
		"availability-zone": {sn.zone.name}, "availabilityZone": {sn.zone.name}, "availability-zone-id": {sn.zone.id},
		"default-for-az": {strconv.FormatBool(sn.defaultForAZ)}, "defaultForAz": {strconv.FormatBool(sn.defaultForAZ)},
		"map-public-ip-on-launch": {strconv.FormatBool(sn.mapPublicIP)}, keyState: {stateAvailable},
		keyOwnerID: {awsproto.AccountID}, "available-ip-address-count": {strconv.Itoa(sn.available())},
	}
}

func (s *Service) createSubnet(r *http.Request, p params) (any, error) {
	g := s.region(r)
	v, err := s.vpcParam(r, p)
	if err != nil {
		return nil, err
	}
	cidr, err := g.subnetCIDR(v, p)
	if err != nil {
		return nil, err
	}
	z, err := g.zone(p.get("AvailabilityZone"), p.get("AvailabilityZoneId"))
	if err != nil {
		return nil, err
	}
	sn := g.newSubnet(v, cidr, z, specTags(p, "subnet"))
	return struct {
		Subnet subnetXML `xml:"subnet"`
	}{Subnet: sn.xml(g.name)}, nil
}

// subnetCIDR is a new subnet's CidrBlock, checked: valid, inside its VPC's
// and clear of the VPC's other subnets.
func (g *region) subnetCIDR(v *vpc, p params) (string, error) {
	cidr, err := p.required("CidrBlock")
	if err != nil {
		return "", err
	}
	pfx, err := parseCIDR(cidr, 16, 28, "Subnet")
	if err != nil {
		return "", err
	}
	if !netip.MustParsePrefix(v.cidr).Contains(pfx.Addr()) || pfx.Bits() < netip.MustParsePrefix(v.cidr).Bits() {
		return "", badRequest("InvalidSubnet.Range", "The CIDR '%s' is invalid.", cidr)
	}
	for _, other := range g.subnets.all() {
		if other.vpcID == v.id && netip.MustParsePrefix(other.cidr).Overlaps(pfx) {
			return "", badRequest("InvalidSubnet.Conflict", "The CIDR '%s' conflicts with another subnet", cidr)
		}
	}
	return cidr, nil
}

func (s *Service) describeSubnets(r *http.Request, p params) (any, error) {
	g := s.region(r)
	items, next, err := describe(p, &g.subnets, p.list("SubnetId"), subnetNotFound, func(sn *subnet) view[subnetXML] {
		return view[subnetXML]{item: sn.xml(g.name), fields: sn.fields(), tags: sn.tags}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Next    string      `xml:"nextToken,omitempty"`
		Subnets []subnetXML `xml:"subnetSet>item"`
	}{Subnets: items, Next: next}, nil
}

func (s *Service) deleteSubnet(r *http.Request, p params) (any, error) {
	g := s.region(r)
	id, err := p.required("SubnetId")
	if err != nil {
		return nil, err
	}
	if _, ok := g.subnets.byID[id]; !ok {
		return nil, subnetNotFound(id)
	}
	for _, rt := range g.tables.all() {
		rt.associations = removeAssociations(rt.associations, func(a association) bool { return a.subnetID == id })
	}
	for _, acl := range g.acls.all() {
		acl.subnets = removeString(acl.subnets, id)
	}
	g.subnets.remove(id)
	return succeeded, nil
}

func (s *Service) modifySubnetAttribute(r *http.Request, p params) (any, error) {
	g := s.region(r)
	id, err := p.required("SubnetId")
	if err != nil {
		return nil, err
	}
	sn, found := g.subnets.byID[id]
	if !found {
		return nil, subnetNotFound(id)
	}
	if b := p.optBool("MapPublicIpOnLaunch.Value"); b != nil {
		sn.mapPublicIP = *b
	}
	return succeeded, nil
}

func removeString(list []string, s string) []string {
	out := list[:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}
