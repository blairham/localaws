import {
  AttachRolePolicyCommand,
  AttachUserPolicyCommand,
  DeleteRolePolicyCommand,
  DeleteUserPolicyCommand,
  DetachRolePolicyCommand,
  DetachUserPolicyCommand,
  GetRolePolicyCommand,
  GetUserPolicyCommand,
  ListAttachedRolePoliciesCommand,
  ListAttachedUserPoliciesCommand,
  ListPoliciesCommand,
  ListRolePoliciesCommand,
  ListUserPoliciesCommand,
  PutRolePolicyCommand,
  PutUserPolicyCommand,
  type AttachedPolicy,
  type Policy,
} from "@aws-sdk/client-iam";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Multiselect from "@cloudscape-design/components/multiselect";
import SegmentedControl from "@cloudscape-design/components/segmented-control";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import { useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { iam, policyText } from "../aws";
import { Code, ConfirmModal, Empty, FormModal, PolicyEditor, jsonError } from "../components";
import { href, useConsole, useFollow, useLoad } from "../context";

export const userPath = (name: string) => `/iam/users/${encodeURIComponent(name)}`;
export const rolePath = (name: string) => `/iam/roles/${encodeURIComponent(name)}`;
export const policyPath = (arn: string) => `/iam/policies/${encodeURIComponent(arn)}`;

export const iamCrumb = { text: "IAM", path: "/iam/users" };

/** IAMNav switches between the IAM pages, as the IAM console's side navigation does. */
export function IAMNav() {
  const navigate = useNavigate();
  const section = useLocation().pathname.split("/")[2] ?? "users";
  return (
    <SegmentedControl
      selectedId={section}
      options={[
        { id: "users", text: "Users" },
        { id: "roles", text: "Roles" },
        { id: "policies", text: "Policies" },
      ]}
      onChange={(e) => navigate(`/iam/${e.detail.selectedId}`)}
    />
  );
}

/** pages collects an IAM list operation's Marker/IsTruncated pages. */
export async function pages<T>(fetch: (marker?: string) => Promise<{ items?: T[]; IsTruncated?: boolean; Marker?: string }>): Promise<T[]> {
  const out: T[] = [];
  let marker: string | undefined;
  do {
    const page = await fetch(marker);
    out.push(...(page.items ?? []));
    marker = page.IsTruncated ? page.Marker : undefined;
  } while (marker);
  return out;
}

export async function listPolicies(scope: "Local" | "All" = "All"): Promise<Policy[]> {
  return pages(async (Marker) => {
    const o = await iam().send(new ListPoliciesCommand({ Scope: scope, Marker }));
    return { items: o.Policies, IsTruncated: o.IsTruncated, Marker: o.Marker };
  });
}

type Principal = "user" | "role";

const ops = {
  user: {
    attached: (n: string, Marker?: string) => new ListAttachedUserPoliciesCommand({ UserName: n, Marker }),
    attach: (n: string, arn: string) => new AttachUserPolicyCommand({ UserName: n, PolicyArn: arn }),
    detach: (n: string, arn: string) => new DetachUserPolicyCommand({ UserName: n, PolicyArn: arn }),
    inline: (n: string, Marker?: string) => new ListUserPoliciesCommand({ UserName: n, Marker }),
    get: (n: string, p: string) => new GetUserPolicyCommand({ UserName: n, PolicyName: p }),
    put: (n: string, p: string, doc: string) => new PutUserPolicyCommand({ UserName: n, PolicyName: p, PolicyDocument: doc }),
    remove: (n: string, p: string) => new DeleteUserPolicyCommand({ UserName: n, PolicyName: p }),
  },
  role: {
    attached: (n: string, Marker?: string) => new ListAttachedRolePoliciesCommand({ RoleName: n, Marker }),
    attach: (n: string, arn: string) => new AttachRolePolicyCommand({ RoleName: n, PolicyArn: arn }),
    detach: (n: string, arn: string) => new DetachRolePolicyCommand({ RoleName: n, PolicyArn: arn }),
    inline: (n: string, Marker?: string) => new ListRolePoliciesCommand({ RoleName: n, Marker }),
    get: (n: string, p: string) => new GetRolePolicyCommand({ RoleName: n, PolicyName: p }),
    put: (n: string, p: string, doc: string) => new PutRolePolicyCommand({ RoleName: n, PolicyName: p, PolicyDocument: doc }),
    remove: (n: string, p: string) => new DeleteRolePolicyCommand({ RoleName: n, PolicyName: p }),
  },
};

// The SDK's command types differ per operation; these helpers send the
// per-principal commands above through one client.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
const send = (cmd: any) => iam().send(cmd) as Promise<any>;

export async function attachedPolicies(kind: Principal, name: string): Promise<AttachedPolicy[]> {
  return pages(async (m) => {
    const o = await send(ops[kind].attached(name, m));
    return { items: o.AttachedPolicies, IsTruncated: o.IsTruncated, Marker: o.Marker };
  });
}

export async function inlinePolicies(kind: Principal, name: string): Promise<string[]> {
  return pages(async (m) => {
    const o = await send(ops[kind].inline(name, m));
    return { items: o.PolicyNames, IsTruncated: o.IsTruncated, Marker: o.Marker };
  });
}

/** detachAll removes every policy from a principal, as deleting one requires. */
export async function detachAll(kind: Principal, name: string) {
  for (const p of await attachedPolicies(kind, name)) await send(ops[kind].detach(name, p.PolicyArn!));
  for (const p of await inlinePolicies(kind, name)) await send(ops[kind].remove(name, p));
}

const starter = JSON.stringify(
  { Version: "2012-10-17", Statement: [{ Effect: "Allow", Action: ["s3:GetObject"], Resource: ["arn:aws:s3:::my-bucket/*"] }] },
  null,
  2,
);

/** Permissions is a user's or role's attached and inline policies, with attach, detach and inline edits. */
export function Permissions({ kind, name }: { kind: Principal; name: string }) {
  const { notify, fail } = useConsole();
  const follow = useFollow();
  const attached = useLoad(() => attachedPolicies(kind, name), [kind, name]);
  const inline = useLoad(async () => {
    const names = await inlinePolicies(kind, name);
    return Promise.all(names.map(async (p) => ({ name: p, doc: policyText((await send(ops[kind].get(name, p))).PolicyDocument) })));
  }, [kind, name]);
  const [selected, setSelected] = useState<AttachedPolicy[]>([]);
  const [attaching, setAttaching] = useState(false);
  const [choices, setChoices] = useState<{ value?: string; label?: string }[]>([]);
  const [all, setAll] = useState<Policy[]>([]);
  const [selInline, setSelInline] = useState<{ name: string; doc: string }[]>([]);
  const [editing, setEditing] = useState<{ name: string; doc: string; isNew: boolean } | null>(null);
  const [removing, setRemoving] = useState(false);
  const have = new Set((attached.data ?? []).map((p) => p.PolicyArn));

  return (
    <SpaceBetween size="l">
      <Table
        header={
          <Header
            counter={`(${attached.data?.length ?? 0})`}
            description="Managed policies attached to this identity."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button
                  disabled={!selected.length}
                  onClick={async () => {
                    try {
                      for (const p of selected) await send(ops[kind].detach(name, p.PolicyArn!));
                      notify("success", `Detached ${selected.length} polic${selected.length === 1 ? "y" : "ies"}.`);
                      setSelected([]);
                      attached.reload();
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  Detach
                </Button>
                <Button
                  variant="primary"
                  onClick={async () => {
                    try {
                      setAll(await listPolicies());
                      setChoices([]);
                      setAttaching(true);
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  Attach policies
                </Button>
              </SpaceBetween>
            }
          >
            Attached policies
          </Header>
        }
        loading={attached.loading}
        items={attached.data ?? []}
        trackBy="PolicyArn"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        empty={<Empty title="No attached policies">Attach a managed policy to grant permissions.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Policy name",
            cell: (p) => (
              <Link href={href(policyPath(p.PolicyArn!))} onFollow={follow}>
                {p.PolicyName}
              </Link>
            ),
          },
          { id: "type", header: "Type", cell: (p) => (p.PolicyArn?.startsWith("arn:aws:iam::aws:") ? "AWS managed" : "Customer managed") },
          { id: "arn", header: "ARN", cell: (p) => p.PolicyArn },
        ]}
      />
      <Table
        header={
          <Header
            counter={`(${inline.data?.length ?? 0})`}
            description="Policies embedded in this identity alone."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button disabled={selInline.length !== 1} onClick={() => setEditing({ ...selInline[0], isNew: false })}>
                  Edit
                </Button>
                <Button disabled={!selInline.length} onClick={() => setRemoving(true)}>
                  Remove
                </Button>
                <Button onClick={() => setEditing({ name: "", doc: starter, isNew: true })}>Create inline policy</Button>
              </SpaceBetween>
            }
          >
            Inline policies
          </Header>
        }
        loading={inline.loading}
        items={inline.data ?? []}
        trackBy="name"
        selectionType="multi"
        selectedItems={selInline}
        onSelectionChange={(e) => setSelInline(e.detail.selectedItems)}
        wrapLines
        empty={<Empty title="No inline policies" />}
        columnDefinitions={[
          { id: "name", header: "Policy name", width: 240, cell: (p) => p.name },
          { id: "doc", header: "Document", cell: (p) => <Code text={p.doc} /> },
        ]}
      />
      <FormModal
        visible={attaching}
        title="Attach policies"
        submitText="Attach"
        disabled={!choices.length}
        onDismiss={() => setAttaching(false)}
        onSubmit={async () => {
          try {
            for (const c of choices) await send(ops[kind].attach(name, c.value!));
            notify("success", `Attached ${choices.length} polic${choices.length === 1 ? "y" : "ies"}.`);
            setAttaching(false);
            attached.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Policies" description="Customer managed policies, and any AWS managed ones localaws has.">
          <Multiselect
            selectedOptions={choices}
            filteringType="auto"
            placeholder="Choose policies"
            options={all.filter((p) => !have.has(p.Arn)).map((p) => ({ value: p.Arn, label: p.PolicyName, description: p.Arn }))}
            onChange={(e) => setChoices([...e.detail.selectedOptions])}
          />
        </FormField>
      </FormModal>
      <FormModal
        visible={editing !== null}
        title={editing?.isNew ? "Create inline policy" : `Edit ${editing?.name}`}
        submitText="Save"
        size="large"
        disabled={!editing?.name || !!jsonError(editing?.doc ?? "")}
        onDismiss={() => setEditing(null)}
        onSubmit={async () => {
          if (!editing) return;
          try {
            await send(ops[kind].put(name, editing.name, editing.doc));
            notify("success", `Saved inline policy ${editing.name}.`);
            setEditing(null);
            setSelInline([]);
            inline.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        {editing?.isNew && (
          <FormField label="Policy name">
            <Input value={editing.name} onChange={(e) => setEditing({ ...editing, name: e.detail.value })} />
          </FormField>
        )}
        {editing && <PolicyEditor label="Policy document" value={editing.doc} onChange={(doc) => setEditing({ ...editing, doc })} />}
      </FormModal>
      <ConfirmModal
        visible={removing}
        title="Remove inline policies"
        confirmText="Remove"
        onDismiss={() => setRemoving(false)}
        onConfirm={async () => {
          try {
            for (const p of selInline) await send(ops[kind].remove(name, p.name));
            notify("success", `Removed ${selInline.length} inline polic${selInline.length === 1 ? "y" : "ies"}.`);
            setSelInline([]);
            inline.reload();
          } catch (e) {
            fail(e);
          }
          setRemoving(false);
        }}
      >
        Remove {selInline.map((p) => p.name).join(", ")}?
      </ConfirmModal>
    </SpaceBetween>
  );
}
