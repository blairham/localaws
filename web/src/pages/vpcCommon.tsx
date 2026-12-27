import {
  DescribeAvailabilityZonesCommand,
  DescribeInternetGatewaysCommand,
  DescribeRouteTablesCommand,
  DescribeSecurityGroupRulesCommand,
  DescribeSecurityGroupsCommand,
  DescribeSubnetsCommand,
  DescribeVpcsCommand,
  type AvailabilityZone,
  type Filter,
  type InternetGateway,
  type IpPermission,
  type ResourceType,
  type RouteTable,
  type SecurityGroup,
  type SecurityGroupRule,
  type Subnet,
  type Tag,
  type TagSpecification,
  type Vpc,
} from "@aws-sdk/client-ec2";
import FormField from "@cloudscape-design/components/form-field";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";

import { ec2 } from "../aws";
import { href, useFollow, useLoad } from "../context";

// The VPC pages run on localaws's "ec2" service, as the VPC console runs on
// the EC2 API.

export const vpcCrumb = { text: "VPC", path: "/vpc" };

export const vpcPath = (id: string) => `/vpc/vpcs/${encodeURIComponent(id)}`;
export const routeTablePath = (id: string) => `/vpc/route-tables/${encodeURIComponent(id)}`;
export const securityGroupPath = (id: string) => `/vpc/security-groups/${encodeURIComponent(id)}`;

/** nameTag is a resource's Name tag, or nothing. */
export const nameTag = (tags: Tag[] | undefined) => tags?.find((t) => t.Key === "Name")?.Value;

/** label is a resource's Name tag if it has one, else its ID. */
export const label = (id: string | undefined, tags: Tag[] | undefined) => nameTag(tags) || id || "-";

export const yesNo = (b: boolean | undefined) => (b ? "Yes" : "No");

/** nameSpec tags a new resource with a Name, as the console's "Name tag" field does. */
export function nameSpec(type: ResourceType, name: string): TagSpecification[] | undefined {
  const n = name.trim();
  return n ? [{ ResourceType: type, Tags: [{ Key: "Name", Value: n }] }] : undefined;
}

export const byVpc = (vpcId: string): Filter[] => [{ Name: "vpc-id", Values: [vpcId] }];

/** all follows an EC2 describe's NextToken to the end. */
async function all<T>(page: (token?: string) => Promise<{ items?: T[]; next?: string }>): Promise<T[]> {
  const out: T[] = [];
  let token: string | undefined;
  for (let i = 0; i < 1000; i++) {
    const p = await page(token);
    out.push(...(p.items ?? []));
    token = p.next;
    if (!token) break;
  }
  return out;
}

export const listVpcs = (region: string, Filters?: Filter[]): Promise<Vpc[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(new DescribeVpcsCommand({ Filters, NextToken }));
    return { items: o.Vpcs, next: o.NextToken };
  });

export const listSubnets = (region: string, Filters?: Filter[]): Promise<Subnet[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(new DescribeSubnetsCommand({ Filters, NextToken }));
    return { items: o.Subnets, next: o.NextToken };
  });

export const listRouteTables = (region: string, Filters?: Filter[]): Promise<RouteTable[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(new DescribeRouteTablesCommand({ Filters, NextToken }));
    return { items: o.RouteTables, next: o.NextToken };
  });

export const listInternetGateways = (region: string, Filters?: Filter[]): Promise<InternetGateway[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(new DescribeInternetGatewaysCommand({ Filters, NextToken }));
    return { items: o.InternetGateways, next: o.NextToken };
  });

export const listSecurityGroups = (region: string, Filters?: Filter[]): Promise<SecurityGroup[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(new DescribeSecurityGroupsCommand({ Filters, NextToken }));
    return { items: o.SecurityGroups, next: o.NextToken };
  });

export const listSecurityGroupRules = (region: string, groupId: string): Promise<SecurityGroupRule[]> =>
  all(async (NextToken) => {
    const o = await ec2(region).send(
      new DescribeSecurityGroupRulesCommand({ Filters: [{ Name: "group-id", Values: [groupId] }], NextToken }),
    );
    return { items: o.SecurityGroupRules, next: o.NextToken };
  });

export const listZones = async (region: string): Promise<AvailabilityZone[]> =>
  (await ec2(region).send(new DescribeAvailabilityZonesCommand({}))).AvailabilityZones ?? [];

/** isMain says whether a route table is its VPC's main one. */
export const isMain = (rt: RouteTable) => !!rt.Associations?.some((a) => a.Main);

/** explicitSubnets is the subnets a route table is explicitly associated with. */
export const explicitSubnets = (rt: RouteTable) => (rt.Associations ?? []).filter((a) => !a.Main && a.SubnetId);

/** ruleCount is how many rules a group's permissions hold: one per source. */
export const ruleCount = (perms: IpPermission[] | undefined) =>
  (perms ?? []).reduce(
    (n, p) =>
      n + (p.IpRanges?.length ?? 0) + (p.Ipv6Ranges?.length ?? 0) + (p.UserIdGroupPairs?.length ?? 0) + (p.PrefixListIds?.length ?? 0),
    0,
  );

/** VpcLink links a VPC ID to its details. */
export function VpcLink({ id }: { id: string | undefined }) {
  const follow = useFollow();
  if (!id) return <>-</>;
  return (
    <Link href={href(vpcPath(id))} onFollow={follow}>
      {id}
    </Link>
  );
}

/** VpcSelect picks one of the region's VPCs. */
export function VpcSelect(props: { region: string; value: string; onChange: (id: string) => void; description?: string }) {
  const vpcs = useLoad(() => listVpcs(props.region), [props.region]);
  const options = (vpcs.data ?? []).map((v) => ({
    value: v.VpcId!,
    label: v.VpcId!,
    description: [nameTag(v.Tags), v.CidrBlock].filter(Boolean).join(" | "),
  }));
  return (
    <FormField label="VPC" description={props.description}>
      <Select
        ariaLabel="VPC"
        placeholder="Choose a VPC"
        statusType={vpcs.loading ? "loading" : "finished"}
        loadingText="Loading VPCs"
        selectedOption={options.find((o) => o.value === props.value) ?? null}
        options={options}
        onChange={(e) => props.onChange(e.detail.selectedOption.value ?? "")}
      />
    </FormField>
  );
}
