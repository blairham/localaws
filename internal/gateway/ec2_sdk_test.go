// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package gateway_test

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

func filter(name string, values ...string) ec2types.Filter {
	return ec2types.Filter{Name: aws.String(name), Values: values}
}

func TestEC2DefaultVPC(t *testing.T) {
	cfg, _ := setup(t)
	c := ec2.NewFromConfig(cfg)

	vpcs := must(
		c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: []ec2types.Filter{filter("is-default", "true")}}),
	)(
		t,
	).Vpcs
	if len(vpcs) != 1 || *vpcs[0].CidrBlock != "172.31.0.0/16" || !*vpcs[0].IsDefault ||
		vpcs[0].State != ec2types.VpcStateAvailable {
		t.Fatalf("default VPCs = %+v", vpcs)
	}
	def := *vpcs[0].VpcId

	attrs := must(c.DescribeAccountAttributes(ctx, &ec2.DescribeAccountAttributesInput{
		AttributeNames: []ec2types.AccountAttributeName{ec2types.AccountAttributeNameDefaultVpc},
	}))(t).AccountAttributes
	if len(attrs) != 1 || *attrs[0].AttributeValues[0].AttributeValue != def {
		t.Fatalf("default-vpc attribute = %+v, want %s", attrs, def)
	}

	zones := must(c.DescribeAvailabilityZones(ctx, &ec2.DescribeAvailabilityZonesInput{}))(t).AvailabilityZones
	if len(zones) != 6 || *zones[0].ZoneName != "us-east-1a" || *zones[0].ZoneId != "use1-az1" {
		t.Fatalf("zones = %+v", zones)
	}
	regions := must(c.DescribeRegions(ctx, &ec2.DescribeRegionsInput{RegionNames: []string{"eu-west-1"}}))(t).Regions
	if len(regions) != 1 || *regions[0].Endpoint != "ec2.eu-west-1.amazonaws.com" {
		t.Fatalf("regions = %+v", regions)
	}

	// A public /20 in each zone, read two pages at a time.
	var subnets []ec2types.Subnet
	pages := ec2.NewDescribeSubnetsPaginator(c, &ec2.DescribeSubnetsInput{
		Filters: []ec2types.Filter{filter("vpc-id", def)}, MaxResults: aws.Int32(5),
	})
	n := 0
	for pages.HasMorePages() {
		subnets = append(subnets, must(pages.NextPage(ctx))(t).Subnets...)
		n++
	}
	if n != 2 || len(subnets) != 6 || *subnets[1].CidrBlock != "172.31.16.0/20" || !*subnets[1].DefaultForAz ||
		!*subnets[1].MapPublicIpOnLaunch || *subnets[1].AvailableIpAddressCount != 4091 {
		t.Fatalf("default subnets over %d pages = %+v", n, subnets)
	}

	// The default route table sends 0.0.0.0/0 to the attached internet gateway.
	igws := must(c.DescribeInternetGateways(ctx, &ec2.DescribeInternetGatewaysInput{
		Filters: []ec2types.Filter{filter("attachment.vpc-id", def)},
	}))(t).InternetGateways
	if len(igws) != 1 {
		t.Fatalf("default gateways = %+v", igws)
	}
	main := must(c.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{
		Filters: []ec2types.Filter{filter("vpc-id", def), filter("association.main", "true")},
	}))(t).RouteTables
	if len(main) != 1 || len(main[0].Routes) != 2 || *main[0].Routes[1].GatewayId != *igws[0].InternetGatewayId {
		t.Fatalf("main route table = %+v", main)
	}

	// Another region has its own default VPC.
	west := ec2.NewFromConfig(cfg, func(o *ec2.Options) { o.Region = "us-west-2" })
	wv := must(west.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{}))(t).Vpcs
	if len(wv) != 1 || *wv[0].VpcId == def {
		t.Fatalf("us-west-2 VPCs = %+v", wv)
	}
	wz := must(west.DescribeAvailabilityZones(ctx, &ec2.DescribeAvailabilityZonesInput{}))(t).AvailabilityZones
	if len(wz) != 3 || *wz[2].ZoneId != "usw2-az3" {
		t.Fatalf("us-west-2 zones = %+v", wz)
	}

	_, err := c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{DryRun: aws.Bool(true)})
	wantCode(t, err, "DryRunOperation")
	_, err = c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: []ec2types.Filter{filter("no-such-filter", "x")}})
	wantCode(t, err, "InvalidParameterValue")
}

func TestEC2Network(t *testing.T) {
	cfg, _ := setup(t)
	c := ec2.NewFromConfig(cfg)

	_, err := c.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.0.0.0/8")})
	wantCode(t, err, "InvalidVpc.Range")
	v := must(c.CreateVpc(ctx, &ec2.CreateVpcInput{
		CidrBlock: aws.String("10.0.0.0/16"),
		TagSpecifications: []ec2types.TagSpecification{{
			ResourceType: ec2types.ResourceTypeVpc,
			Tags:         []ec2types.Tag{{Key: aws.String("Name"), Value: aws.String("app")}},
		}},
	}))(t).Vpc
	vpcID := *v.VpcId
	if v.IsDefault == nil || *v.IsDefault || len(v.Tags) != 1 || *v.CidrBlockAssociationSet[0].CidrBlock != "10.0.0.0/16" {
		t.Fatalf("created VPC = %+v", v)
	}
	byTag := must(
		c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{Filters: []ec2types.Filter{filter("tag:Name", "ap*")}}),
	)(
		t,
	).Vpcs
	if len(byTag) != 1 || *byTag[0].VpcId != vpcID {
		t.Fatalf("VPCs tagged ap* = %+v", byTag)
	}

	// DNS hostnames need DNS support.
	must(
		c.ModifyVpcAttribute(
			ctx,
			&ec2.ModifyVpcAttributeInput{
				VpcId:              &vpcID,
				EnableDnsHostnames: &ec2types.AttributeBooleanValue{Value: aws.Bool(true)},
			},
		),
	)(
		t,
	)
	attr := must(
		c.DescribeVpcAttribute(
			ctx,
			&ec2.DescribeVpcAttributeInput{VpcId: &vpcID, Attribute: ec2types.VpcAttributeNameEnableDnsHostnames},
		),
	)(
		t,
	)
	if !*attr.EnableDnsHostnames.Value {
		t.Fatalf("enableDnsHostnames = %+v", attr.EnableDnsHostnames)
	}
	must(
		c.ModifyVpcAttribute(
			ctx,
			&ec2.ModifyVpcAttributeInput{
				VpcId:              &vpcID,
				EnableDnsHostnames: &ec2types.AttributeBooleanValue{Value: aws.Bool(false)},
			},
		),
	)(
		t,
	)
	must(
		c.ModifyVpcAttribute(
			ctx,
			&ec2.ModifyVpcAttributeInput{
				VpcId:            &vpcID,
				EnableDnsSupport: &ec2types.AttributeBooleanValue{Value: aws.Bool(false)},
			},
		),
	)(
		t,
	)
	_, err = c.ModifyVpcAttribute(
		ctx,
		&ec2.ModifyVpcAttributeInput{
			VpcId:              &vpcID,
			EnableDnsHostnames: &ec2types.AttributeBooleanValue{Value: aws.Bool(true)},
		},
	)
	wantCode(t, err, "InvalidParameterValue")

	// Subnets stay inside the VPC and apart from each other.
	sn := must(
		c.CreateSubnet(
			ctx,
			&ec2.CreateSubnetInput{
				VpcId:            &vpcID,
				CidrBlock:        aws.String("10.0.1.0/24"),
				AvailabilityZone: aws.String("us-east-1b"),
			},
		),
	)(
		t,
	).Subnet
	if *sn.AvailabilityZoneId != "use1-az2" || *sn.AvailableIpAddressCount != 251 || *sn.MapPublicIpOnLaunch ||
		*sn.SubnetArn != "arn:aws:ec2:us-east-1:000000000000:subnet/"+*sn.SubnetId {
		t.Fatalf("created subnet = %+v", sn)
	}
	_, err = c.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: &vpcID, CidrBlock: aws.String("10.0.1.128/25")})
	wantCode(t, err, "InvalidSubnet.Conflict")
	_, err = c.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: &vpcID, CidrBlock: aws.String("10.1.0.0/24")})
	wantCode(t, err, "InvalidSubnet.Range")
	_, err = c.CreateSubnet(
		ctx,
		&ec2.CreateSubnetInput{VpcId: aws.String("vpc-0000"), CidrBlock: aws.String("10.0.2.0/24")},
	)
	wantCode(t, err, "InvalidVpcID.NotFound")
	must(
		c.ModifySubnetAttribute(
			ctx,
			&ec2.ModifySubnetAttributeInput{
				SubnetId:            sn.SubnetId,
				MapPublicIpOnLaunch: &ec2types.AttributeBooleanValue{Value: aws.Bool(true)},
			},
		),
	)(
		t,
	)
	got := must(c.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: []string{*sn.SubnetId}}))(t).Subnets
	if !*got[0].MapPublicIpOnLaunch {
		t.Fatalf("mapPublicIpOnLaunch not set: %+v", got[0])
	}

	// The new subnet falls under the VPC's default network ACL.
	acls := must(c.DescribeNetworkAcls(ctx, &ec2.DescribeNetworkAclsInput{
		Filters: []ec2types.Filter{filter("vpc-id", vpcID), filter("default", "true")},
	}))(t).NetworkAcls
	if len(acls) != 1 || len(acls[0].Associations) != 1 || *acls[0].Associations[0].SubnetId != *sn.SubnetId ||
		len(acls[0].Entries) != 4 {
		t.Fatalf("default ACL = %+v", acls)
	}

	// An internet gateway, a route to it, and the subnet associated.
	igw := must(c.CreateInternetGateway(ctx, &ec2.CreateInternetGatewayInput{}))(t).InternetGateway
	must(
		c.AttachInternetGateway(
			ctx,
			&ec2.AttachInternetGatewayInput{InternetGatewayId: igw.InternetGatewayId, VpcId: &vpcID},
		),
	)(
		t,
	)
	other := must(c.CreateInternetGateway(ctx, &ec2.CreateInternetGatewayInput{}))(t).InternetGateway
	_, err = c.AttachInternetGateway(
		ctx,
		&ec2.AttachInternetGatewayInput{InternetGatewayId: other.InternetGatewayId, VpcId: &vpcID},
	)
	wantCode(t, err, "InvalidParameterValue")
	rt := must(c.CreateRouteTable(ctx, &ec2.CreateRouteTableInput{VpcId: &vpcID}))(t).RouteTable
	must(
		c.CreateRoute(
			ctx,
			&ec2.CreateRouteInput{
				RouteTableId:         rt.RouteTableId,
				DestinationCidrBlock: aws.String("0.0.0.0/0"),
				GatewayId:            igw.InternetGatewayId,
			},
		),
	)(
		t,
	)
	_, err = c.CreateRoute(
		ctx,
		&ec2.CreateRouteInput{
			RouteTableId:         rt.RouteTableId,
			DestinationCidrBlock: aws.String("0.0.0.0/0"),
			GatewayId:            igw.InternetGatewayId,
		},
	)
	wantCode(t, err, "RouteAlreadyExists")
	assoc := must(
		c.AssociateRouteTable(ctx, &ec2.AssociateRouteTableInput{RouteTableId: rt.RouteTableId, SubnetId: sn.SubnetId}),
	)(
		t,
	)
	_, err = c.AssociateRouteTable(
		ctx,
		&ec2.AssociateRouteTableInput{RouteTableId: rt.RouteTableId, SubnetId: sn.SubnetId},
	)
	wantCode(t, err, "Resource.AlreadyAssociated")
	public := must(c.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{
		Filters: []ec2types.Filter{filter("association.subnet-id", *sn.SubnetId)},
	}))(t).RouteTables
	if len(public) != 1 || *public[0].RouteTableId != *rt.RouteTableId || len(public[0].Routes) != 2 ||
		*public[0].Routes[0].GatewayId != "local" || *public[0].Associations[0].RouteTableAssociationId != *assoc.AssociationId {
		t.Fatalf("subnet's route table = %+v", public)
	}

	// Security groups: rules grouped by protocol and ports, as EC2 writes them.
	web := must(
		c.CreateSecurityGroup(
			ctx,
			&ec2.CreateSecurityGroupInput{GroupName: aws.String("web"), Description: aws.String("web tier"), VpcId: &vpcID},
		),
	)(
		t,
	)
	app := must(
		c.CreateSecurityGroup(
			ctx,
			&ec2.CreateSecurityGroupInput{GroupName: aws.String("app"), Description: aws.String("app tier"), VpcId: &vpcID},
		),
	)(
		t,
	)
	_, err = c.CreateSecurityGroup(
		ctx,
		&ec2.CreateSecurityGroupInput{GroupName: aws.String("web"), Description: aws.String("again"), VpcId: &vpcID},
	)
	wantCode(t, err, "InvalidGroup.Duplicate")
	ingress := must(c.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{
		GroupId: web.GroupId,
		IpPermissions: []ec2types.IpPermission{
			{
				IpProtocol: aws.String("tcp"),
				FromPort:   aws.Int32(443),
				ToPort:     aws.Int32(443),
				IpRanges: []ec2types.IpRange{
					{CidrIp: aws.String("0.0.0.0/0"), Description: aws.String("https")},
					{CidrIp: aws.String("10.0.0.0/16")},
				},
			},
		},
	}))(t)
	if !*ingress.Return || len(ingress.SecurityGroupRules) != 2 || *ingress.SecurityGroupRules[0].CidrIpv4 != "0.0.0.0/0" {
		t.Fatalf("authorize = %+v", ingress)
	}
	must(c.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{
		GroupId: app.GroupId,
		IpPermissions: []ec2types.IpPermission{{
			IpProtocol: aws.String("tcp"), FromPort: aws.Int32(8080), ToPort: aws.Int32(8080),
			UserIdGroupPairs: []ec2types.UserIdGroupPair{{GroupId: web.GroupId}},
		}},
	}))(t)
	_, err = c.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{
		GroupId: web.GroupId,
		IpPermissions: []ec2types.IpPermission{
			{
				IpProtocol: aws.String("tcp"),
				FromPort:   aws.Int32(443),
				ToPort:     aws.Int32(443),
				IpRanges:   []ec2types.IpRange{{CidrIp: aws.String("0.0.0.0/0")}},
			},
		},
	})
	wantCode(t, err, "InvalidPermission.Duplicate")
	groups := must(
		c.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{GroupIds: []string{*web.GroupId}}),
	)(
		t,
	).SecurityGroups
	if len(groups) != 1 || len(groups[0].IpPermissions) != 1 || len(groups[0].IpPermissions[0].IpRanges) != 2 ||
		*groups[0].IpPermissions[0].IpRanges[0].Description != "https" || len(groups[0].IpPermissionsEgress) != 1 ||
		*groups[0].IpPermissionsEgress[0].IpProtocol != "-1" || groups[0].IpPermissionsEgress[0].FromPort != nil {
		t.Fatalf("web group = %+v", groups)
	}
	inVPC := must(
		c.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{Filters: []ec2types.Filter{filter("vpc-id", vpcID)}}),
	)(
		t,
	).SecurityGroups
	if len(inVPC) != 3 || *inVPC[0].GroupName != "default" {
		t.Fatalf("groups in VPC = %+v", inVPC)
	}
	rules := must(
		c.DescribeSecurityGroupRules(
			ctx,
			&ec2.DescribeSecurityGroupRulesInput{Filters: []ec2types.Filter{filter("group-id", *web.GroupId)}},
		),
	)(
		t,
	).SecurityGroupRules
	if len(rules) != 3 {
		t.Fatalf("web rules = %+v", rules)
	}

	// The VPC cannot go while it holds anything, nor web while app refers to it.
	_, err = c.DeleteVpc(ctx, &ec2.DeleteVpcInput{VpcId: &vpcID})
	wantCode(t, err, "DependencyViolation")
	_, err = c.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: web.GroupId})
	wantCode(t, err, "DependencyViolation")
	must(c.RevokeSecurityGroupIngress(ctx, &ec2.RevokeSecurityGroupIngressInput{
		GroupId: app.GroupId,
		IpPermissions: []ec2types.IpPermission{{
			IpProtocol: aws.String("tcp"), FromPort: aws.Int32(8080), ToPort: aws.Int32(8080),
			UserIdGroupPairs: []ec2types.UserIdGroupPair{{GroupId: web.GroupId}},
		}},
	}))(t)
	must(
		c.RevokeSecurityGroupIngress(
			ctx,
			&ec2.RevokeSecurityGroupIngressInput{
				GroupId:              web.GroupId,
				SecurityGroupRuleIds: []string{*ingress.SecurityGroupRules[1].SecurityGroupRuleId},
			},
		),
	)(
		t,
	)
	left := must(
		c.DescribeSecurityGroupRules(
			ctx,
			&ec2.DescribeSecurityGroupRulesInput{Filters: []ec2types.Filter{filter("group-id", *web.GroupId)}},
		),
	)(
		t,
	).SecurityGroupRules
	if len(left) != 2 {
		t.Fatalf("web rules after revoke = %+v", left)
	}
	for _, id := range []*string{web.GroupId, app.GroupId} {
		must(c.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{GroupId: id}))(t)
	}

	// Tags on any resource, found and removed through the tag API.
	must(
		c.CreateTags(
			ctx,
			&ec2.CreateTagsInput{
				Resources: []string{*sn.SubnetId, *rt.RouteTableId},
				Tags:      []ec2types.Tag{{Key: aws.String("tier"), Value: aws.String("public")}},
			},
		),
	)(
		t,
	)
	tags := must(c.DescribeTags(ctx, &ec2.DescribeTagsInput{Filters: []ec2types.Filter{filter("key", "tier")}}))(t).Tags
	if len(tags) != 2 || tags[0].ResourceType != ec2types.ResourceTypeSubnet ||
		tags[1].ResourceType != ec2types.ResourceTypeRouteTable {
		t.Fatalf("tier tags = %+v", tags)
	}
	must(
		c.DeleteTags(
			ctx,
			&ec2.DeleteTagsInput{Resources: []string{*sn.SubnetId}, Tags: []ec2types.Tag{{Key: aws.String("tier")}}},
		),
	)(
		t,
	)
	if n := len(
		must(c.DescribeTags(ctx, &ec2.DescribeTagsInput{Filters: []ec2types.Filter{filter("key", "tier")}}))(t).Tags,
	); n != 1 {
		t.Fatalf("tier tags after delete = %d", n)
	}
	_, err = c.CreateTags(
		ctx,
		&ec2.CreateTagsInput{Resources: []string{"subnet-0000"}, Tags: []ec2types.Tag{{Key: aws.String("k")}}},
	)
	wantCode(t, err, "InvalidSubnetID.NotFound")

	// Taken apart in order, the VPC goes, and its defaults with it.
	must(c.DisassociateRouteTable(ctx, &ec2.DisassociateRouteTableInput{AssociationId: assoc.AssociationId}))(t)
	must(c.DeleteRouteTable(ctx, &ec2.DeleteRouteTableInput{RouteTableId: rt.RouteTableId}))(t)
	must(c.DeleteSubnet(ctx, &ec2.DeleteSubnetInput{SubnetId: sn.SubnetId}))(t)
	_, err = c.DeleteInternetGateway(ctx, &ec2.DeleteInternetGatewayInput{InternetGatewayId: igw.InternetGatewayId})
	wantCode(t, err, "DependencyViolation")
	must(
		c.DetachInternetGateway(
			ctx,
			&ec2.DetachInternetGatewayInput{InternetGatewayId: igw.InternetGatewayId, VpcId: &vpcID},
		),
	)(
		t,
	)
	must(c.DeleteVpc(ctx, &ec2.DeleteVpcInput{VpcId: &vpcID}))(t)
	_, err = c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{VpcIds: []string{vpcID}})
	wantCode(t, err, "InvalidVpcID.NotFound")
	gone := must(
		c.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{Filters: []ec2types.Filter{filter("vpc-id", vpcID)}}),
	)(
		t,
	).SecurityGroups
	if len(gone) != 0 {
		t.Fatalf("groups left in a deleted VPC = %+v", gone)
	}
}
