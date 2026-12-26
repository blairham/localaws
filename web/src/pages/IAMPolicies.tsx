import {
  CreatePolicyCommand,
  CreatePolicyVersionCommand,
  DeletePolicyCommand,
  DeletePolicyVersionCommand,
  DetachGroupPolicyCommand,
  DetachRolePolicyCommand,
  DetachUserPolicyCommand,
  GetPolicyCommand,
  GetPolicyVersionCommand,
  ListEntitiesForPolicyCommand,
  ListPolicyVersionsCommand,
  type Policy,
} from "@aws-sdk/client-iam";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SegmentedControl from "@cloudscape-design/components/segmented-control";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { formatTime, iam, policyText } from "../aws";
import { Code, ConfirmModal, Detail, Empty, FormModal, PolicyEditor, jsonError, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { IAMNav, iamCrumb, listPolicies, policyPath, rolePath, userPath } from "./iamCommon";

const starter = JSON.stringify({ Version: "2012-10-17", Statement: [{ Effect: "Allow", Action: [], Resource: [] }] }, null, 2);

const isAWS = (arn?: string) => !!arn?.startsWith("arn:aws:iam::aws:");

async function entities(arn: string) {
  const o = await iam().send(new ListEntitiesForPolicyCommand({ PolicyArn: arn }));
  return [
    ...(o.PolicyUsers ?? []).map((u) => ({ kind: "User", name: u.UserName! })),
    ...(o.PolicyRoles ?? []).map((r) => ({ kind: "Role", name: r.RoleName! })),
    ...(o.PolicyGroups ?? []).map((g) => ({ kind: "Group", name: g.GroupName! })),
  ];
}

/** deletePolicy detaches it everywhere and deletes its other versions, as IAM requires, then the policy. */
async function deletePolicy(arn: string) {
  for (const e of await entities(arn)) {
    if (e.kind === "User") await iam().send(new DetachUserPolicyCommand({ UserName: e.name, PolicyArn: arn }));
    if (e.kind === "Role") await iam().send(new DetachRolePolicyCommand({ RoleName: e.name, PolicyArn: arn }));
    if (e.kind === "Group") await iam().send(new DetachGroupPolicyCommand({ GroupName: e.name, PolicyArn: arn }));
  }
  for (const v of (await iam().send(new ListPolicyVersionsCommand({ PolicyArn: arn }))).Versions ?? []) {
    if (!v.IsDefaultVersion) await iam().send(new DeletePolicyVersionCommand({ PolicyArn: arn, VersionId: v.VersionId }));
  }
  await iam().send(new DeletePolicyCommand({ PolicyArn: arn }));
}

export function IAMPolicies() {
  useBreadcrumbs([iamCrumb, { text: "Policies", path: "/iam/policies" }]);
  const { notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [scope, setScope] = useState<"Local" | "All">("Local");
  const [selected, setSelected] = useState<Policy[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [doc, setDoc] = useState(starter);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listPolicies(scope), [scope]);
  const items = (data ?? []).filter((p) => matches(filter, p.PolicyName, p.Description)).sort((a, b) => a.PolicyName!.localeCompare(b.PolicyName!));

  return (
    <SpaceBetween size="m">
      <IAMNav />
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Managed policies: permissions documents you attach to users and roles."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!selected.length || selected.some((p) => isAWS(p.Arn))} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create policy
                </Button>
              </SpaceBetween>
            }
          >
            Policies
          </Header>
        }
        loading={loading}
        items={items}
        trackBy="Arn"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <SpaceBetween direction="horizontal" size="l" alignItems="center">
            <TextFilter filteringText={filter} filteringPlaceholder="Search policies" onChange={(e) => setFilter(e.detail.filteringText)} />
            <SegmentedControl
              selectedId={scope}
              options={[
                { id: "Local", text: "Customer managed" },
                { id: "All", text: "All" },
              ]}
              onChange={(e) => setScope(e.detail.selectedId as "Local" | "All")}
            />
          </SpaceBetween>
        }
        empty={<Empty title="No policies">Create a policy to attach it to users and roles.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Policy name",
            cell: (p) => (
              <Link href={href(policyPath(p.Arn!))} onFollow={follow}>
                {p.PolicyName}
              </Link>
            ),
          },
          { id: "type", header: "Type", cell: (p) => (isAWS(p.Arn) ? "AWS managed" : "Customer managed") },
          { id: "attached", header: "Attached entities", cell: (p) => p.AttachmentCount ?? 0 },
          { id: "description", header: "Description", cell: (p) => p.Description || "-" },
          { id: "updated", header: "Last updated", cell: (p) => formatTime(p.UpdateDate) },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create policy"
        submitText="Create policy"
        size="large"
        disabled={!name || !!jsonError(doc)}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            await iam().send(new CreatePolicyCommand({ PolicyName: name, Description: description || undefined, PolicyDocument: doc }));
            notify("success", `Created policy ${name}.`);
            setCreating(false);
            setName("");
            setDescription("");
            setDoc(starter);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Policy name">
          <Input value={name} placeholder="read-orders-bucket" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="Description" description="Optional.">
          <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
        </FormField>
        <PolicyEditor label="Policy document" value={doc} onChange={setDoc} />
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete policies"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const p of selected) await deletePolicy(p.Arn!);
            notify("success", `Deleted ${selected.length} polic${selected.length === 1 ? "y" : "ies"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.map((p) => p.PolicyName).join(", ")}? They are detached from every user, role and group first.
      </ConfirmModal>
    </SpaceBetween>
  );
}

export function IAMPolicy() {
  const arn = useParams().policy!;
  const { notify, fail } = useConsole();
  const follow = useFollow();
  const navigate = useNavigate();
  const policy = useLoad(async () => (await iam().send(new GetPolicyCommand({ PolicyArn: arn }))).Policy, [arn]);
  const p = policy.data;
  useBreadcrumbs([iamCrumb, { text: "Policies", path: "/iam/policies" }, { text: p?.PolicyName ?? arn, path: policyPath(arn) }]);
  const doc = useLoad(
    async () =>
      p?.DefaultVersionId
        ? policyText((await iam().send(new GetPolicyVersionCommand({ PolicyArn: arn, VersionId: p.DefaultVersionId }))).PolicyVersion?.Document)
        : "",
    [arn, p?.DefaultVersionId],
  );
  const versions = useLoad(async () => (await iam().send(new ListPolicyVersionsCommand({ PolicyArn: arn }))).Versions ?? [], [arn, p?.DefaultVersionId]);
  const attached = useLoad(() => entities(arn), [arn]);
  const [tab, setTab] = useState("permissions");
  const [editing, setEditing] = useState<string | null>(null);
  const [deleting, setDeleting] = useState(false);
  const aws = isAWS(arn);

  const save = async () => {
    try {
      // A policy keeps at most five versions: make room by dropping the oldest non-default one.
      const vs = versions.data ?? [];
      if (vs.length >= 5) {
        const oldest = vs.filter((v) => !v.IsDefaultVersion).sort((a, b) => +(a.CreateDate ?? 0) - +(b.CreateDate ?? 0))[0];
        if (oldest) await iam().send(new DeletePolicyVersionCommand({ PolicyArn: arn, VersionId: oldest.VersionId }));
      }
      await iam().send(new CreatePolicyVersionCommand({ PolicyArn: arn, PolicyDocument: editing!, SetAsDefault: true }));
      notify("success", "Saved a new default version.");
      setEditing(null);
      policy.reload();
    } catch (e) {
      fail(e);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button disabled={aws} onClick={() => setDeleting(true)}>
              Delete
            </Button>
            <Button variant="primary" disabled={aws || !doc.data} onClick={() => setEditing(doc.data ?? "")}>
              Edit
            </Button>
          </SpaceBetween>
        }
      >
        {p?.PolicyName ?? arn}
      </Header>
      <Container header={<Header variant="h2">Policy details</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Type">{aws ? "AWS managed" : "Customer managed"}</Detail>
          <Detail label="Created">{formatTime(p?.CreateDate)}</Detail>
          <Detail label="Last updated">{formatTime(p?.UpdateDate)}</Detail>
          <Detail label="Description">{p?.Description || "-"}</Detail>
          <Detail label="Default version">{p?.DefaultVersionId ?? "-"}</Detail>
          <Detail label="ARN">
            <CopyToClipboard variant="inline" textToCopy={arn} copySuccessText="Copied" copyErrorText="Could not copy" />
          </Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "permissions",
            label: "Permissions",
            content: (
              <Container header={<Header variant="h2">Permissions defined in this policy</Header>}>
                <Code text={doc.data} />
              </Container>
            ),
          },
          {
            id: "entities",
            label: "Entities attached",
            content: (
              <Table
                header={<Header counter={`(${attached.data?.length ?? 0})`}>Entities attached</Header>}
                loading={attached.loading}
                items={attached.data ?? []}
                empty={<Empty title="Not attached to anything" />}
                columnDefinitions={[
                  {
                    id: "name",
                    header: "Entity name",
                    cell: (e) =>
                      e.kind === "Group" ? (
                        e.name
                      ) : (
                        <Link href={href(e.kind === "User" ? userPath(e.name) : rolePath(e.name))} onFollow={follow}>
                          {e.name}
                        </Link>
                      ),
                  },
                  { id: "kind", header: "Entity type", cell: (e) => e.kind },
                ]}
              />
            ),
          },
          {
            id: "versions",
            label: "Policy versions",
            content: (
              <Table
                header={<Header counter={`(${versions.data?.length ?? 0})`}>Policy versions</Header>}
                loading={versions.loading}
                items={versions.data ?? []}
                empty={<Empty title="No versions" />}
                columnDefinitions={[
                  { id: "id", header: "Version", cell: (v) => `${v.VersionId}${v.IsDefaultVersion ? " (default)" : ""}` },
                  { id: "created", header: "Created", cell: (v) => formatTime(v.CreateDate) },
                ]}
              />
            ),
          },
        ]}
      />
      <FormModal
        visible={editing !== null}
        title="Edit policy"
        submitText="Save changes"
        size="large"
        disabled={!!jsonError(editing ?? "")}
        onDismiss={() => setEditing(null)}
        onSubmit={save}
      >
        <PolicyEditor
          label="Policy document"
          description="Saving makes a new version and sets it as the default; a policy keeps five, so the oldest goes."
          value={editing ?? ""}
          onChange={setEditing}
        />
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete policy"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await deletePolicy(arn);
            notify("success", `Deleted ${p?.PolicyName}.`);
            navigate("/iam/policies");
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete <b>{p?.PolicyName}</b>? It is detached from every user, role and group first.
      </ConfirmModal>
    </SpaceBetween>
  );
}
