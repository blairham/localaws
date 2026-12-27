import {
  AuthorizeSecurityGroupEgressCommand,
  AuthorizeSecurityGroupIngressCommand,
  CreateSecurityGroupCommand,
  DeleteSecurityGroupCommand,
  RevokeSecurityGroupEgressCommand,
  RevokeSecurityGroupIngressCommand,
  type IpPermission,
  type SecurityGroup as SecurityGroupT,
  type SecurityGroupRule,
} from "@aws-sdk/client-ec2";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Tabs from "@cloudscape-design/components/tabs";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { ec2 } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { ResourceTable } from "../ResourceTable";
import {
  label,
  listSecurityGroupRules,
  listSecurityGroups,
  nameSpec,
  nameTag,
  ruleCount,
  securityGroupPath,
  vpcCrumb,
  VpcLink,
  VpcSelect,
} from "./vpcCommon";

const groupsCrumb = { text: "Security groups", path: "/vpc/security-groups" };

export function SecurityGroups() {
  useBreadcrumbs([vpcCrumb, groupsCrumb]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<SecurityGroupT[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [vpc, setVpc] = useState("");
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listSecurityGroups(region), []);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="vpc-security-groups"
        title="Security groups"
        resourceName="security group"
        description="Stateful firewalls: the traffic a group's members may receive and send."
        items={data}
        loading={loading}
        trackBy={(g) => g.GroupId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[
          {
            id: "delete",
            text: "Delete security group",
            disabled: !one || one.GroupName === "default",
            disabledReason: one ? "A VPC's default security group goes with the VPC." : "Select a security group.",
          },
        ]}
        onAction={() => setDeleting(true)}
        create={{ text: "Create security group", onClick: () => setCreating(true) }}
        empty={<Empty title="No security groups" />}
        columns={[
          { id: "name", header: "Name", value: (g) => nameTag(g.Tags) ?? "", cell: (g) => nameTag(g.Tags) || "-" },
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
          { id: "group-name", header: "Security group name", value: (g) => g.GroupName, cell: (g) => g.GroupName },
          { id: "vpc", header: "VPC ID", value: (g) => g.VpcId, cell: (g) => <VpcLink id={g.VpcId} /> },
          { id: "description", header: "Description", value: (g) => g.Description, cell: (g) => g.Description || "-" },
          { id: "in", header: "Inbound rules count", value: (g) => ruleCount(g.IpPermissions), cell: (g) => ruleCount(g.IpPermissions) },
          {
            id: "out",
            header: "Outbound rules count",
            value: (g) => ruleCount(g.IpPermissionsEgress),
            cell: (g) => ruleCount(g.IpPermissionsEgress),
          },
          { id: "owner", header: "Owner", hidden: true, value: (g) => g.OwnerId, cell: (g) => g.OwnerId ?? "-" },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create security group"
        submitText="Create security group"
        disabled={!name.trim() || !description.trim() || !vpc}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            const out = await ec2(region).send(
              new CreateSecurityGroupCommand({
                GroupName: name.trim(),
                Description: description.trim(),
                VpcId: vpc,
                TagSpecifications: nameSpec("security-group", name),
              }),
            );
            notify("success", `Created security group ${out.GroupId}.`);
            setCreating(false);
            setName("");
            setDescription("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Security group name" description="Unique within its VPC.">
          <Input value={name} placeholder="web" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="Description">
          <Input value={description} placeholder="Allows HTTPS from anywhere" onChange={(e) => setDescription(e.detail.value)} />
        </FormField>
        <VpcSelect region={region} value={vpc} onChange={setVpc} />
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete security group"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await ec2(region).send(new DeleteSecurityGroupCommand({ GroupId: one.GroupId }));
            notify("success", `Deleted security group ${one.GroupId}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete security group <b>{one && `${one.GroupId} (${one.GroupName})`}</b>?
      </ConfirmModal>
    </>
  );
}

const protocols = [
  { value: "tcp", label: "TCP" },
  { value: "udp", label: "UDP" },
  { value: "icmp", label: "ICMP" },
  { value: "-1", label: "All traffic" },
];

export const protocolLabel = (p: string | undefined) =>
  p === "-1" ? "All traffic" : (protocols.find((x) => x.value === p)?.label ?? p ?? "-");

export function portRange(r: SecurityGroupRule): string {
  if (r.IpProtocol === "-1" || r.FromPort === undefined || r.FromPort === -1) return "All";
  return r.FromPort === r.ToPort ? String(r.FromPort) : `${r.FromPort} - ${r.ToPort}`;
}

const ipVersion = (r: SecurityGroupRule) => (r.CidrIpv4 ? "IPv4" : r.CidrIpv6 ? "IPv6" : "-");

const peer = (r: SecurityGroupRule) =>
  r.CidrIpv4 ?? r.CidrIpv6 ?? r.ReferencedGroupInfo?.GroupId ?? r.PrefixListId ?? "-";

/** parsePorts reads "443" or "8000-8080" as a port range, or nothing if it is not one. */
function parsePorts(s: string): [number, number] | undefined {
  const m = s.trim().match(/^(\d+)(?:\s*-\s*(\d+))?$/);
  if (!m) return undefined;
  const from = Number(m[1]);
  const to = m[2] ? Number(m[2]) : from;
  return from <= to && to <= 65535 ? [from, to] : undefined;
}

/** SecurityGroup is a group's details and its inbound and outbound rules. */
export function SecurityGroup() {
  const id = useParams().id!;
  const { region, notify, fail } = useConsole();
  const group = useLoad(async () => (await listSecurityGroups(region, [{ Name: "group-id", Values: [id] }]))[0], [id]);
  const rules = useLoad(() => listSecurityGroupRules(region, id), [id]);
  const g = group.data;
  useBreadcrumbs([vpcCrumb, groupsCrumb, { text: id, path: securityGroupPath(id) }]);
  const [tab, setTab] = useState("inbound");
  const reload = () => {
    group.reload();
    rules.reload();
  };

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />}>
        {g ? `${id} - ${g.GroupName}` : id}
      </Header>
      <Container header={<Header variant="h2">Details</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="Security group name">{g?.GroupName ?? "-"}</Detail>
          <Detail label="Security group ID">{id}</Detail>
          <Detail label="Description">{g?.Description || "-"}</Detail>
          <Detail label="VPC ID">
            <VpcLink id={g?.VpcId} />
          </Detail>
          <Detail label="Name">{g ? label(undefined, g.Tags) : "-"}</Detail>
          <Detail label="Owner">{g?.OwnerId ?? "-"}</Detail>
          <Detail label="Inbound rules count">{g ? ruleCount(g.IpPermissions) : "-"}</Detail>
          <Detail label="Outbound rules count">{g ? ruleCount(g.IpPermissionsEgress) : "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "inbound",
            label: "Inbound rules",
            content: <Rules groupId={id} egress={false} rules={rules.data} loading={rules.loading} onChange={reload} region={region} notify={notify} fail={fail} />,
          },
          {
            id: "outbound",
            label: "Outbound rules",
            content: <Rules groupId={id} egress rules={rules.data} loading={rules.loading} onChange={reload} region={region} notify={notify} fail={fail} />,
          },
        ]}
      />
    </SpaceBetween>
  );
}

function Rules(props: {
  groupId: string;
  egress: boolean;
  rules: SecurityGroupRule[] | undefined;
  loading: boolean;
  region: string;
  onChange: () => void;
  notify: ReturnType<typeof useConsole>["notify"];
  fail: (e: unknown) => void;
}) {
  const { groupId, egress, region, notify, fail } = props;
  const kind = egress ? "outbound" : "inbound";
  const items = props.rules?.filter((r) => !!r.IsEgress === egress);
  const [selected, setSelected] = useState<SecurityGroupRule[]>([]);
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [protocol, setProtocol] = useState("tcp");
  const [ports, setPorts] = useState("");
  const [cidr, setCidr] = useState("0.0.0.0/0");
  const [description, setDescription] = useState("");
  const needsPorts = protocol === "tcp" || protocol === "udp";
  const range = needsPorts ? parsePorts(ports) : ([-1, -1] as [number, number]);

  return (
    <>
      <ResourceTable
        id={`vpc-sg-rules-${kind}`}
        title={egress ? "Outbound rules" : "Inbound rules"}
        resourceName={`${kind} rule`}
        variant="container"
        items={items}
        loading={props.loading}
        trackBy={(r) => r.SecurityGroupRuleId!}
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={props.onChange}
        actions={[{ id: "delete", text: "Delete rules", disabled: !selected.length, disabledReason: "Select rules." }]}
        onAction={() => setDeleting(true)}
        create={{ text: "Add rule", onClick: () => setAdding(true) }}
        empty={<Empty title={`No ${kind} rules`}>{egress ? "The group's members can send nothing." : "The group's members accept no traffic."}</Empty>}
        columns={[
          { id: "id", header: "Security group rule ID", value: (r) => r.SecurityGroupRuleId, cell: (r) => r.SecurityGroupRuleId },
          { id: "version", header: "IP version", value: ipVersion, cell: ipVersion },
          { id: "protocol", header: "Type", value: (r) => protocolLabel(r.IpProtocol), cell: (r) => protocolLabel(r.IpProtocol) },
          { id: "ports", header: "Port range", value: portRange, cell: portRange },
          { id: "peer", header: egress ? "Destination" : "Source", value: peer, cell: peer },
          { id: "description", header: "Description", value: (r) => r.Description ?? "", cell: (r) => r.Description || "-" },
        ]}
      />
      <FormModal
        visible={adding}
        title={`Add ${kind} rule`}
        submitText="Add rule"
        disabled={!range || !cidr.trim()}
        onDismiss={() => setAdding(false)}
        onSubmit={async () => {
          if (!range) return;
          const v6 = cidr.includes(":");
          const desc = description.trim() || undefined;
          const perm: IpPermission = {
            IpProtocol: protocol,
            FromPort: protocol === "-1" ? undefined : range[0],
            ToPort: protocol === "-1" ? undefined : range[1],
            IpRanges: v6 ? undefined : [{ CidrIp: cidr.trim(), Description: desc }],
            Ipv6Ranges: v6 ? [{ CidrIpv6: cidr.trim(), Description: desc }] : undefined,
          };
          try {
            const input = { GroupId: groupId, IpPermissions: [perm] };
            if (egress) await ec2(region).send(new AuthorizeSecurityGroupEgressCommand(input));
            else await ec2(region).send(new AuthorizeSecurityGroupIngressCommand(input));
            notify("success", `Added an ${kind} rule.`);
            setAdding(false);
            setPorts("");
            setDescription("");
            props.onChange();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Protocol">
          <Select
            ariaLabel="Protocol"
            selectedOption={protocols.find((p) => p.value === protocol)!}
            options={protocols}
            onChange={(e) => setProtocol(e.detail.selectedOption.value!)}
          />
        </FormField>
        {needsPorts && (
          <FormField label="Port range" description="One port, such as 443, or a range, such as 8000-8080." errorText={ports && !range ? "Not a port or a range of ports." : undefined}>
            <Input value={ports} placeholder="443" onChange={(e) => setPorts(e.detail.value)} />
          </FormField>
        )}
        <FormField label={egress ? "Destination" : "Source"} description="An IPv4 or IPv6 CIDR block.">
          <Input value={cidr} onChange={(e) => setCidr(e.detail.value)} />
        </FormField>
        <FormField label="Description" description="Optional.">
          <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
        </FormField>
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title={`Delete ${kind} rules`}
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            const input = { GroupId: groupId, SecurityGroupRuleIds: selected.map((r) => r.SecurityGroupRuleId!) };
            if (egress) await ec2(region).send(new RevokeSecurityGroupEgressCommand(input));
            else await ec2(region).send(new RevokeSecurityGroupIngressCommand(input));
            notify("success", `Deleted ${selected.length} ${kind} rule${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            props.onChange();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.length === 1 ? <b>{selected[0].SecurityGroupRuleId}</b> : `${selected.length} rules`}?
      </ConfirmModal>
    </>
  );
}
