import { CreateVpcCommand, DeleteVpcCommand, DescribeVpcAttributeCommand, type Vpc } from "@aws-sdk/client-ec2";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Tabs from "@cloudscape-design/components/tabs";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { ec2 } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { ResourceTable } from "../ResourceTable";
import {
  byVpc,
  explicitSubnets,
  isMain,
  label,
  listRouteTables,
  listSecurityGroups,
  listSubnets,
  listVpcs,
  nameSpec,
  nameTag,
  routeTablePath,
  ruleCount,
  securityGroupPath,
  vpcCrumb,
  vpcPath,
  yesNo,
} from "./vpcCommon";

const vpcsCrumb = { text: "Your VPCs", path: "/vpc/vpcs" };

export function VpcState({ state }: { state: string | undefined }) {
  return state === "available" ? (
    <StatusIndicator type="success">Available</StatusIndicator>
  ) : (
    <StatusIndicator type="pending">{state ?? "-"}</StatusIndicator>
  );
}

export function VPCs() {
  useBreadcrumbs([vpcCrumb, vpcsCrumb]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<Vpc[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [cidr, setCidr] = useState("10.0.0.0/16");
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listVpcs(region), []);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="vpc-vpcs"
        title="Your VPCs"
        resourceName="VPC"
        description="Isolated networks, each with an IPv4 CIDR block of its own."
        items={data}
        loading={loading}
        trackBy={(v) => v.VpcId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[{ id: "delete", text: "Delete VPC", disabled: !one, disabledReason: "Select a VPC." }]}
        onAction={() => setDeleting(true)}
        create={{ text: "Create VPC", onClick: () => setCreating(true) }}
        empty={<Empty title="No VPCs">Create a VPC to launch resources into.</Empty>}
        columns={[
          { id: "name", header: "Name", value: (v) => nameTag(v.Tags) ?? "", cell: (v) => nameTag(v.Tags) || "-" },
          {
            id: "id",
            header: "VPC ID",
            value: (v) => v.VpcId,
            cell: (v) => (
              <Link href={href(vpcPath(v.VpcId!))} onFollow={follow}>
                {v.VpcId}
              </Link>
            ),
          },
          { id: "state", header: "State", value: (v) => v.State, cell: (v) => <VpcState state={v.State} /> },
          { id: "cidr", header: "IPv4 CIDR", value: (v) => v.CidrBlock, cell: (v) => v.CidrBlock ?? "-" },
          { id: "default", header: "Default VPC", value: (v) => yesNo(v.IsDefault), cell: (v) => yesNo(v.IsDefault) },
          { id: "tenancy", header: "Tenancy", hidden: true, value: (v) => v.InstanceTenancy, cell: (v) => v.InstanceTenancy ?? "-" },
          { id: "owner", header: "Owner ID", hidden: true, value: (v) => v.OwnerId, cell: (v) => v.OwnerId ?? "-" },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create VPC"
        submitText="Create VPC"
        disabled={!cidr.trim()}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            const out = await ec2(region).send(
              new CreateVpcCommand({ CidrBlock: cidr.trim(), TagSpecifications: nameSpec("vpc", name) }),
            );
            notify("success", `Created VPC ${out.Vpc?.VpcId}.`);
            setCreating(false);
            setName("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Name tag" description="Optional. Creates a tag with the key Name.">
          <Input value={name} placeholder="my-vpc" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="IPv4 CIDR" description="A block between /16 and /28, such as 10.0.0.0/16.">
          <Input value={cidr} onChange={(e) => setCidr(e.detail.value)} />
        </FormField>
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete VPC"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await ec2(region).send(new DeleteVpcCommand({ VpcId: one.VpcId }));
            notify("success", `Deleted VPC ${one.VpcId}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete VPC <b>{one && label(one.VpcId, one.Tags)}</b>? Its subnets, gateways and security groups must be gone first;
        its main route table, default network ACL and default security group go with it.
      </ConfirmModal>
    </>
  );
}

async function vpcAttribute(region: string, VpcId: string, Attribute: "enableDnsSupport" | "enableDnsHostnames") {
  const o = await ec2(region).send(new DescribeVpcAttributeCommand({ VpcId, Attribute }));
  return (Attribute === "enableDnsSupport" ? o.EnableDnsSupport : o.EnableDnsHostnames)?.Value;
}

/** VPC is a VPC's details, with what it holds in tabs. */
export function VPC() {
  const id = useParams().vpc!;
  const { region } = useConsole();
  const follow = useFollow();
  const vpc = useLoad(async () => (await listVpcs(region, byVpc(id)))[0], [id]);
  const v = vpc.data;
  useBreadcrumbs([vpcCrumb, vpcsCrumb, { text: id, path: vpcPath(id) }]);
  const dns = useLoad(
    async () => ({
      support: await vpcAttribute(region, id, "enableDnsSupport"),
      hostnames: await vpcAttribute(region, id, "enableDnsHostnames"),
    }),
    [id],
  );
  const subnets = useLoad(() => listSubnets(region, byVpc(id)), [id]);
  const tables = useLoad(() => listRouteTables(region, byVpc(id)), [id]);
  const groups = useLoad(() => listSecurityGroups(region, byVpc(id)), [id]);
  const main = tables.data?.find(isMain);
  const defaultGroup = groups.data?.find((g) => g.GroupName === "default");
  const [tab, setTab] = useState("subnets");
  const reload = () => [vpc, dns, subnets, tables, groups].forEach((l) => l.reload());

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />}>
        {v ? `${id}${nameTag(v.Tags) ? ` / ${nameTag(v.Tags)}` : ""}` : id}
      </Header>
      <Container header={<Header variant="h2">Details</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="VPC ID">{id}</Detail>
          <Detail label="State">{v ? <VpcState state={v.State} /> : "-"}</Detail>
          <Detail label="IPv4 CIDR">{v?.CidrBlock ?? "-"}</Detail>
          <Detail label="Default VPC">{v ? yesNo(v.IsDefault) : "-"}</Detail>
          <Detail label="DNS resolution">{dns.data ? (dns.data.support ? "Enabled" : "Disabled") : "-"}</Detail>
          <Detail label="DNS hostnames">{dns.data ? (dns.data.hostnames ? "Enabled" : "Disabled") : "-"}</Detail>
          <Detail label="Main route table">
            {main ? (
              <Link href={href(routeTablePath(main.RouteTableId!))} onFollow={follow}>
                {main.RouteTableId}
              </Link>
            ) : (
              "-"
            )}
          </Detail>
          <Detail label="Default security group">
            {defaultGroup ? (
              <Link href={href(securityGroupPath(defaultGroup.GroupId!))} onFollow={follow}>
                {defaultGroup.GroupId}
              </Link>
            ) : (
              "-"
            )}
          </Detail>
          <Detail label="Tenancy">{v?.InstanceTenancy ?? "-"}</Detail>
          <Detail label="DHCP option set">{v?.DhcpOptionsId ?? "-"}</Detail>
          <Detail label="Owner ID">{v?.OwnerId ?? "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "subnets",
            label: "Subnets",
            content: (
              <ResourceTable
                id="vpc-detail-subnets"
                title="Subnets"
                resourceName="subnet"
                variant="container"
                items={subnets.data}
                loading={subnets.loading}
                trackBy={(s) => s.SubnetId!}
                onRefresh={subnets.reload}
                columns={[
                  { id: "name", header: "Name", value: (s) => nameTag(s.Tags) ?? "", cell: (s) => nameTag(s.Tags) || "-" },
                  { id: "id", header: "Subnet ID", value: (s) => s.SubnetId, cell: (s) => s.SubnetId },
                  { id: "cidr", header: "IPv4 CIDR", value: (s) => s.CidrBlock, cell: (s) => s.CidrBlock },
                  { id: "az", header: "Availability Zone", value: (s) => s.AvailabilityZone, cell: (s) => s.AvailabilityZone },
                  {
                    id: "available",
                    header: "Available IPv4 addresses",
                    value: (s) => s.AvailableIpAddressCount,
                    cell: (s) => s.AvailableIpAddressCount ?? "-",
                  },
                ]}
              />
            ),
          },
          {
            id: "route-tables",
            label: "Route tables",
            content: (
              <ResourceTable
                id="vpc-detail-route-tables"
                title="Route tables"
                resourceName="route table"
                variant="container"
                items={tables.data}
                loading={tables.loading}
                trackBy={(t) => t.RouteTableId!}
                onRefresh={tables.reload}
                columns={[
                  { id: "name", header: "Name", value: (t) => nameTag(t.Tags) ?? "", cell: (t) => nameTag(t.Tags) || "-" },
                  {
                    id: "id",
                    header: "Route table ID",
                    value: (t) => t.RouteTableId,
                    cell: (t) => (
                      <Link href={href(routeTablePath(t.RouteTableId!))} onFollow={follow}>
                        {t.RouteTableId}
                      </Link>
                    ),
                  },
                  { id: "main", header: "Main", value: (t) => yesNo(isMain(t)), cell: (t) => yesNo(isMain(t)) },
                  { id: "routes", header: "Routes", value: (t) => t.Routes?.length ?? 0, cell: (t) => t.Routes?.length ?? 0 },
                  {
                    id: "assoc",
                    header: "Explicit subnet associations",
                    value: (t) => explicitSubnets(t).length,
                    cell: (t) => explicitSubnets(t).length,
                  },
                ]}
              />
            ),
          },
          {
            id: "security-groups",
            label: "Security groups",
            content: (
              <ResourceTable
                id="vpc-detail-security-groups"
                title="Security groups"
                resourceName="security group"
                variant="container"
                items={groups.data}
                loading={groups.loading}
                trackBy={(g) => g.GroupId!}
                onRefresh={groups.reload}
                columns={[
                  {
                    id: "id",
                    header: "Security group ID",
                    value: (g) => g.GroupId,
                    cell: (g) => (
                      <Link href={href(securityGroupPath(g.GroupId!))} onFollow={follow}>
                        {g.GroupId}
                      </Link>
                    ),
                  },
                  { id: "name", header: "Security group name", value: (g) => g.GroupName, cell: (g) => g.GroupName },
                  { id: "description", header: "Description", value: (g) => g.Description, cell: (g) => g.Description || "-" },
                  { id: "in", header: "Inbound rules", value: (g) => ruleCount(g.IpPermissions), cell: (g) => ruleCount(g.IpPermissions) },
                  {
                    id: "out",
                    header: "Outbound rules",
                    value: (g) => ruleCount(g.IpPermissionsEgress),
                    cell: (g) => ruleCount(g.IpPermissionsEgress),
                  },
                ]}
              />
            ),
          },
        ]}
      />
    </SpaceBetween>
  );
}
