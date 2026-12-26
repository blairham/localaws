import {
  CreateRoleCommand,
  DeleteRoleCommand,
  GetRoleCommand,
  ListInstanceProfilesForRoleCommand,
  ListRolesCommand,
  RemoveRoleFromInstanceProfileCommand,
  UpdateAssumeRolePolicyCommand,
  UpdateRoleCommand,
  type Role,
} from "@aws-sdk/client-iam";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { accountId, formatTime, iam, policyText } from "../aws";
import { Code, ConfirmModal, Detail, Empty, FormModal, PolicyEditor, jsonError, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { IAMNav, Permissions, detachAll, iamCrumb, pages, rolePath } from "./iamCommon";

const trust = (principal: Record<string, string>) =>
  JSON.stringify({ Version: "2012-10-17", Statement: [{ Effect: "Allow", Principal: principal, Action: "sts:AssumeRole" }] }, null, 2);

// The trusted entities the IAM console offers first.
const trustTemplates = [
  { value: "lambda", label: "AWS service: Lambda", doc: trust({ Service: "lambda.amazonaws.com" }) },
  { value: "ec2", label: "AWS service: EC2", doc: trust({ Service: "ec2.amazonaws.com" }) },
  { value: "ecs", label: "AWS service: ECS tasks", doc: trust({ Service: "ecs-tasks.amazonaws.com" }) },
  { value: "account", label: "This account", doc: trust({ AWS: `arn:aws:iam::${accountId}:root` }) },
];

async function listRoles(): Promise<Role[]> {
  return pages(async (Marker) => {
    const o = await iam().send(new ListRolesCommand({ Marker }));
    return { items: o.Roles, IsTruncated: o.IsTruncated, Marker: o.Marker };
  });
}

async function deleteRole(name: string) {
  await detachAll("role", name);
  for (const p of (await iam().send(new ListInstanceProfilesForRoleCommand({ RoleName: name }))).InstanceProfiles ?? []) {
    await iam().send(new RemoveRoleFromInstanceProfileCommand({ RoleName: name, InstanceProfileName: p.InstanceProfileName }));
  }
  await iam().send(new DeleteRoleCommand({ RoleName: name }));
}

/** trustedBy summarizes who may assume a role, as the IAM console's role list does. */
function trustedBy(doc?: string): string {
  try {
    const p = JSON.parse(policyText(doc));
    const who = (p.Statement ?? []).flatMap((s: { Principal?: Record<string, string | string[]> | string }) =>
      typeof s.Principal === "string" ? [s.Principal] : Object.values(s.Principal ?? {}).flat(),
    );
    return who.join(", ") || "-";
  } catch {
    return "-";
  }
}

export function IAMRoles() {
  useBreadcrumbs([iamCrumb, { text: "Roles", path: "/iam/roles" }]);
  const { notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Role[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [template, setTemplate] = useState(trustTemplates[0]);
  const [doc, setDoc] = useState(trustTemplates[0].doc);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(listRoles, []);
  const roles = (data ?? []).filter((r) => matches(filter, r.RoleName, r.Arn)).sort((a, b) => a.RoleName!.localeCompare(b.RoleName!));

  return (
    <SpaceBetween size="m">
      <IAMNav />
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Identities that services, workloads and other accounts assume."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!selected.length} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create role
                </Button>
              </SpaceBetween>
            }
          >
            Roles
          </Header>
        }
        loading={loading}
        items={roles}
        trackBy="RoleName"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Search roles" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No roles" />}
        columnDefinitions={[
          {
            id: "name",
            header: "Role name",
            cell: (r) => (
              <Link href={href(rolePath(r.RoleName!))} onFollow={follow}>
                {r.RoleName}
              </Link>
            ),
          },
          { id: "trusted", header: "Trusted entities", cell: (r) => trustedBy(r.AssumeRolePolicyDocument) },
          { id: "description", header: "Description", cell: (r) => r.Description || "-" },
          { id: "created", header: "Created", cell: (r) => formatTime(r.CreateDate) },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create role"
        submitText="Create role"
        size="large"
        disabled={!name || !!jsonError(doc)}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            await iam().send(new CreateRoleCommand({ RoleName: name, Description: description || undefined, AssumeRolePolicyDocument: doc }));
            notify("success", `Created role ${name}.`);
            setCreating(false);
            setName("");
            setDescription("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Role name">
          <Input value={name} placeholder="my-function-role" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="Description" description="Optional.">
          <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
        </FormField>
        <FormField label="Trusted entity" description="Starts the trust policy below; edit it freely.">
          <Select
            selectedOption={template}
            options={trustTemplates}
            onChange={(e) => {
              const t = trustTemplates.find((x) => x.value === e.detail.selectedOption.value)!;
              setTemplate(t);
              setDoc(t.doc);
            }}
          />
        </FormField>
        <PolicyEditor label="Trust policy" value={doc} onChange={setDoc} />
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete roles"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const r of selected) await deleteRole(r.RoleName!);
            notify("success", `Deleted ${selected.length} role${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.map((r) => r.RoleName).join(", ")}? Their policies go with them.
      </ConfirmModal>
    </SpaceBetween>
  );
}

export function IAMRole() {
  const name = useParams().role!;
  useBreadcrumbs([iamCrumb, { text: "Roles", path: "/iam/roles" }, { text: name, path: rolePath(name) }]);
  const { notify, fail } = useConsole();
  const navigate = useNavigate();
  const role = useLoad(async () => (await iam().send(new GetRoleCommand({ RoleName: name }))).Role, [name]);
  const [tab, setTab] = useState("permissions");
  const [editingTrust, setEditingTrust] = useState<string | null>(null);
  const [editingDesc, setEditingDesc] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const r = role.data;

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button onClick={() => setDeleting(true)}>Delete</Button>}>
        {name}
      </Header>
      <Container header={<Header variant="h2" actions={<Button onClick={() => setEditingDesc(r?.Description ?? "")}>Edit</Button>}>Summary</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="ARN">
            {r?.Arn ? <CopyToClipboard variant="inline" textToCopy={r.Arn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
          <Detail label="Description">{r?.Description || "-"}</Detail>
          <Detail label="Created">{formatTime(r?.CreateDate)}</Detail>
          <Detail label="Maximum session duration">{r?.MaxSessionDuration ? `${r.MaxSessionDuration / 3600} hour(s)` : "-"}</Detail>
          <Detail label="Role ID">{r?.RoleId ?? "-"}</Detail>
          <Detail label="Path">{r?.Path ?? "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          { id: "permissions", label: "Permissions", content: <Permissions kind="role" name={name} /> },
          {
            id: "trust",
            label: "Trust relationships",
            content: (
              <Container
                header={
                  <Header variant="h2" actions={<Button onClick={() => setEditingTrust(policyText(r?.AssumeRolePolicyDocument))}>Edit trust policy</Button>}>
                    Trusted entities
                  </Header>
                }
              >
                <Code text={policyText(r?.AssumeRolePolicyDocument)} />
              </Container>
            ),
          },
        ]}
      />
      <FormModal
        visible={editingTrust !== null}
        title="Edit trust policy"
        submitText="Update policy"
        size="large"
        disabled={!!jsonError(editingTrust ?? "")}
        onDismiss={() => setEditingTrust(null)}
        onSubmit={async () => {
          try {
            await iam().send(new UpdateAssumeRolePolicyCommand({ RoleName: name, PolicyDocument: editingTrust! }));
            notify("success", "Updated the trust policy.");
            setEditingTrust(null);
            role.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <PolicyEditor label="Trust policy" value={editingTrust ?? ""} onChange={setEditingTrust} />
      </FormModal>
      <FormModal
        visible={editingDesc !== null}
        title="Edit description"
        submitText="Save"
        onDismiss={() => setEditingDesc(null)}
        onSubmit={async () => {
          try {
            await iam().send(new UpdateRoleCommand({ RoleName: name, Description: editingDesc ?? "" }));
            notify("success", "Saved the description.");
            setEditingDesc(null);
            role.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Description">
          <Input value={editingDesc ?? ""} onChange={(e) => setEditingDesc(e.detail.value)} />
        </FormField>
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete role"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await deleteRole(name);
            notify("success", `Deleted role ${name}.`);
            navigate("/iam/roles");
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete <b>{name}</b>? Its policies go with it, and it leaves any instance profile.
      </ConfirmModal>
    </SpaceBetween>
  );
}
