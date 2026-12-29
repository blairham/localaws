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

// regionNames is the regions DescribeRegions lists, all enabled.
var regionNames = []string{
	"af-south-1", "ap-east-1", "ap-northeast-1", "ap-northeast-2", "ap-northeast-3", "ap-south-1",
	"ap-south-2", "ap-southeast-1", "ap-southeast-2", "ap-southeast-3", "ap-southeast-4",
	"ca-central-1", "eu-central-1", "eu-central-2", "eu-north-1", "eu-south-1", "eu-south-2",
	"eu-west-1", "eu-west-2", "eu-west-3", "il-central-1", "me-central-1", "me-south-1",
	"sa-east-1", "us-east-1", "us-east-2", "us-west-1", "us-west-2",
}

// region is one region's networking.
type region struct {
	name       string
	defaultVPC string
	vpcs       ordered[*vpc]
	subnets    ordered[*subnet]
	groups     ordered[*securityGroup]
	gateways   ordered[*internetGateway]
	tables     ordered[*routeTable]
	acls       ordered[*networkACL]
}

// region is the region a request is signed for, with its default VPC made
// on first use.
func (s *Service) region(r *http.Request) *region {
	name := awsproto.Region(r)
	if g, ok := s.regions[name]; ok {
		return g
	}
	g := &region{
		name:     name,
		vpcs:     newOrdered[*vpc](),
		subnets:  newOrdered[*subnet](),
		groups:   newOrdered[*securityGroup](),
		gateways: newOrdered[*internetGateway](),
		tables:   newOrdered[*routeTable](),
		acls:     newOrdered[*networkACL](),
	}
	s.regions[name] = g
	g.makeDefaultVPC()
	return g
}

// makeDefaultVPC makes what a new account has in every region: a VPC on
// 172.31.0.0/16 with a public /20 subnet in each availability zone, an
// internet gateway, and a main route table that routes to it.
func (g *region) makeDefaultVPC() {
	v := g.newVPC("172.31.0.0/16", nil)
	v.isDefault = true
	v.dnsHostnames = true
	g.defaultVPC = v.id
	igw := &internetGateway{id: newID("igw"), attachedTo: v.id}
	g.gateways.put(igw.id, igw)
	main := g.tables.byID[v.mainTable]
	main.routes = append(main.routes, route{destination: cidrAnywhere, gatewayID: igw.id, origin: originCreateRoute})
	for i, az := range zonesOf(g.name) {
		sn := g.newSubnet(v, "172.31."+strconv.Itoa(i*16)+".0/20", az, nil)
		sn.defaultForAZ = true
		sn.mapPublicIP = true
	}
}

// zone is an availability zone.
type zone struct {
	name, id string
}

// zonesOf is a region's availability zones: six in us-east-1, three
// elsewhere, with zone IDs in the region's own short form (use1-az1).
func zonesOf(region string) []zone {
	n := 3
	if region == "us-east-1" {
		n = 6
	}
	short := shortRegion(region)
	out := make([]zone, n)
	for i := range n {
		out[i] = zone{name: region + string(rune('a'+i)), id: short + "-az" + strconv.Itoa(i+1)}
	}
	return out
}

// shortRegion is the abbreviation zone IDs use: us-east-1 is use1,
// ap-northeast-1 apne1.
func shortRegion(region string) string {
	parts := strings.Split(region, "-")
	if len(parts) != 3 {
		return region
	}
	dir := map[string]string{
		"east": "e", "west": "w", "north": "n", "south": "s", "central": "c",
		"northeast": "ne", "northwest": "nw", "southeast": "se", "southwest": "sw",
	}[parts[1]]
	return parts[0] + dir + parts[2]
}

func (g *region) zone(name, id string) (zone, error) {
	zones := zonesOf(g.name)
	if name == "" && id == "" {
		return zones[0], nil
	}
	for _, z := range zones {
		if z.name == name || z.id == id {
			return z, nil
		}
	}
	return zone{}, invalidParam(
		"Value (%s) for parameter availabilityZone is invalid. Subnets can currently only be created in the following availability zones: %s.",
		name+id,
		zoneNames(zones),
	)
}

func zoneNames(zones []zone) string {
	names := make([]string, len(zones))
	for i, z := range zones {
		names[i] = z.name
	}
	return strings.Join(names, ", ")
}

// ---- regions, zones, account attributes ----

type regionInfo struct {
	Name     string `xml:"regionName"`
	Endpoint string `xml:"regionEndpoint"`
	OptIn    string `xml:"optInStatus"`
}

type zoneInfo struct {
	Name               string `xml:"zoneName"`
	ID                 string `xml:"zoneId"`
	State              string `xml:"zoneState"`
	Region             string `xml:"regionName"`
	GroupName          string `xml:"groupName"`
	NetworkBorderGroup string `xml:"networkBorderGroup"`
	OptIn              string `xml:"optInStatus"`
	Type               string `xml:"zoneType"`
}

type attributeValue struct {
	Value string `xml:"attributeValue"`
}

type accountAttribute struct {
	Name   string           `xml:"attributeName"`
	Values []attributeValue `xml:"attributeValueSet>item"`
}

// named is the names a request lists (all of them when none is listed).
func named(names, want []string) []string {
	if len(want) == 0 {
		return names
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if anyMatch(want, []string{n}) {
			out = append(out, n)
		}
	}
	return out
}

func (s *Service) describeRegions(_ *http.Request, p params) (any, error) {
	out, err := filtered(filters(p), named(regionNames, p.list("RegionName")), func(name string) view[regionInfo] {
		endpoint := "ec2." + name + ".amazonaws.com"
		return view[regionInfo]{
			item: regionInfo{Name: name, Endpoint: endpoint, OptIn: optInNotRequired},
			fields: fields{
				"region-name":   {name},
				"endpoint":      {endpoint},
				"opt-in-status": {optInNotRequired},
			},
		}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Regions []regionInfo `xml:"regionInfo>item"`
	}{Regions: out}, nil
}

func (s *Service) describeAvailabilityZones(r *http.Request, p params) (any, error) {
	name := awsproto.Region(r)
	names, ids := p.list("ZoneName"), p.list("ZoneId")
	zones := zonesOf(name)
	if len(names) > 0 || len(ids) > 0 {
		zones = slices.DeleteFunc(zones, func(z zone) bool {
			return !anyMatch(names, []string{z.name}) && !anyMatch(ids, []string{z.id})
		})
	}
	out, err := filtered(filters(p), zones, func(z zone) view[zoneInfo] {
		info := zoneInfo{
			Name: z.name, ID: z.id, State: stateAvailable, Region: name, GroupName: name,
			NetworkBorderGroup: name, OptIn: optInNotRequired, Type: "availability-zone",
		}
		return view[zoneInfo]{item: info, fields: fields{
			"zone-name": {z.name}, "zone-id": {z.id}, "state": {stateAvailable}, "region-name": {name},
			"group-name": {name}, "zone-type": {info.Type}, "opt-in-status": {info.OptIn},
			"network-border-group": {name},
		}}
	})
	if err != nil {
		return nil, err
	}
	return struct {
		Zones []zoneInfo `xml:"availabilityZoneInfo>item"`
	}{Zones: out}, nil
}

func (s *Service) describeAccountAttributes(r *http.Request, p params) (any, error) {
	g := s.region(r)
	value := func(v string) []attributeValue { return []attributeValue{{Value: v}} }
	all := []accountAttribute{
		{Name: "supported-platforms", Values: value("VPC")},
		{Name: "default-vpc", Values: value(g.defaultVPC)},
		{Name: "max-instances", Values: value("20")},
		{Name: "vpc-max-security-groups-per-interface", Values: value("5")},
		{Name: "max-elastic-ips", Values: value("5")},
		{Name: "vpc-max-elastic-ips", Values: value("5")},
	}
	want := p.list("AttributeName")
	var out []accountAttribute
	for _, a := range all {
		if len(want) == 0 || anyMatch(want, []string{a.Name}) {
			out = append(out, a)
		}
	}
	return struct {
		Attributes []accountAttribute `xml:"accountAttributeSet>item"`
	}{Attributes: out}, nil
}
