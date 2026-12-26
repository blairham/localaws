import {
  CreateAccessKeyCommand,
  CreateUserCommand,
  DeleteAccessKeyCommand,
  DeleteUserCommand,
  GetUserCommand,
  ListAccessKeysCommand,
  ListGroupsForUserCommand,
  ListUsersCommand,
  RemoveUserFromGroupCommand,
  UpdateAccessKeyCommand,
  type AccessKey,
  type AccessKeyMetadata,
  type User,
} from "@aws-sdk/client-iam";
import Alert from "@cloudscape-design/components/alert";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { formatTime, iam } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { IAMNav, Permissions, detachAll, iamCrumb, pages, userPath } from "./iamCommon";

async function listUsers(): Promise<User[]> {
  return pages(async (Marker) => {
    const o = await iam().send(new ListUsersCommand({ Marker }));
    return { items: o.Users, IsTruncated: o.IsTruncated, Marker: o.Marker };
  });
}

/** deleteUser removes what IAM requires gone first, as the IAM console does, then the user. */
async function deleteUser(name: string) {
  await detachAll("user", name);
  for (const g of (await iam().send(new ListGroupsForUserCommand({ UserName: name }))).Groups ?? []) {
    await iam().send(new RemoveUserFromGroupCommand({ UserName: name, GroupName: g.GroupName }));
  }
  for (const k of (await iam().send(new ListAccessKeysCommand({ UserName: name }))).AccessKeyMetadata ?? []) {
    await iam().send(new DeleteAccessKeyCommand({ UserName: name, AccessKeyId: k.AccessKeyId }));
  }
  await iam().send(new DeleteUserCommand({ UserName: name }));
}

export function IAMUsers() {
  useBreadcrumbs([iamCrumb, { text: "Users", path: "/iam/users" }]);
  const { notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<User[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [path, setPath] = useState("/");
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(listUsers, []);
  const users = (data ?? []).filter((u) => matches(filter, u.UserName, u.Arn)).sort((a, b) => a.UserName!.localeCompare(b.UserName!));

  return (
    <SpaceBetween size="m">
      <IAMNav />
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Identities for people and workloads. localaws records IAM but never enforces it."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!selected.length} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create user
                </Button>
              </SpaceBetween>
            }
          >
            Users
          </Header>
        }
        loading={loading}
        items={users}
        trackBy="UserName"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Search users" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No users" />}
        columnDefinitions={[
          {
            id: "name",
            header: "User name",
            cell: (u) => (
              <Link href={href(userPath(u.UserName!))} onFollow={follow}>
                {u.UserName}
              </Link>
            ),
          },
          { id: "path", header: "Path", cell: (u) => u.Path },
          { id: "created", header: "Created", cell: (u) => formatTime(u.CreateDate) },
          { id: "arn", header: "ARN", cell: (u) => u.Arn },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create user"
        submitText="Create user"
        disabled={!name}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            await iam().send(new CreateUserCommand({ UserName: name, Path: path || "/" }));
            notify("success", `Created user ${name}.`);
            setCreating(false);
            setName("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="User name">
          <Input value={name} placeholder="ci-deployer" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="Path" description="Optional; groups identities, such as /engineering/.">
          <Input value={path} onChange={(e) => setPath(e.detail.value)} />
        </FormField>
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete users"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const u of selected) await deleteUser(u.UserName!);
            notify("success", `Deleted ${selected.length} user${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.map((u) => u.UserName).join(", ")}? Their policies, group memberships and access keys go with them.
      </ConfirmModal>
    </SpaceBetween>
  );
}

function AccessKeys({ user }: { user: string }) {
  const { notify, fail } = useConsole();
  const keys = useLoad(async () => (await iam().send(new ListAccessKeysCommand({ UserName: user }))).AccessKeyMetadata ?? [], [user]);
  const [selected, setSelected] = useState<AccessKeyMetadata[]>([]);
  const [created, setCreated] = useState<AccessKey | null>(null);
  const one = selected.length === 1 ? selected[0] : undefined;
  const act = async (what: () => Promise<unknown>, msg: string) => {
    try {
      await what();
      notify("success", msg);
      setSelected([]);
      keys.reload();
    } catch (e) {
      fail(e);
    }
  };
  return (
    <SpaceBetween size="m">
      {created && (
        <Alert type="success" dismissible onDismiss={() => setCreated(null)} header="Access key created">
          This is the only time the secret access key is shown.
          <ColumnLayout columns={2} variant="text-grid">
            <Detail label="Access key ID">
              <CopyToClipboard variant="inline" textToCopy={created.AccessKeyId!} copySuccessText="Copied" copyErrorText="Could not copy" />
            </Detail>
            <Detail label="Secret access key">
              <CopyToClipboard variant="inline" textToCopy={created.SecretAccessKey!} copySuccessText="Copied" copyErrorText="Could not copy" />
            </Detail>
          </ColumnLayout>
        </Alert>
      )}
      <Table
        header={
          <Header
            counter={`(${keys.data?.length ?? 0})`}
            description="localaws accepts any credentials, so these are for code that reads its own keys."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button
                  disabled={!one}
                  onClick={() =>
                    act(
                      () =>
                        iam().send(
                          new UpdateAccessKeyCommand({
                            UserName: user,
                            AccessKeyId: one!.AccessKeyId,
                            Status: one!.Status === "Active" ? "Inactive" : "Active",
                          }),
                        ),
                      one!.Status === "Active" ? "Deactivated the key." : "Activated the key.",
                    )
                  }
                >
                  {one?.Status === "Inactive" ? "Activate" : "Deactivate"}
                </Button>
                <Button
                  disabled={!one}
                  onClick={() => act(() => iam().send(new DeleteAccessKeyCommand({ UserName: user, AccessKeyId: one!.AccessKeyId })), "Deleted the key.")}
                >
                  Delete
                </Button>
                <Button
                  variant="primary"
                  onClick={async () => {
                    try {
                      const out = await iam().send(new CreateAccessKeyCommand({ UserName: user }));
                      setCreated(out.AccessKey ?? null);
                      keys.reload();
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  Create access key
                </Button>
              </SpaceBetween>
            }
          >
            Access keys
          </Header>
        }
        loading={keys.loading}
        items={keys.data ?? []}
        trackBy="AccessKeyId"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        empty={<Empty title="No access keys" />}
        columnDefinitions={[
          { id: "id", header: "Access key ID", cell: (k) => k.AccessKeyId },
          {
            id: "status",
            header: "Status",
            cell: (k) => <StatusIndicator type={k.Status === "Active" ? "success" : "stopped"}>{k.Status}</StatusIndicator>,
          },
          { id: "created", header: "Created", cell: (k) => formatTime(k.CreateDate) },
        ]}
      />
    </SpaceBetween>
  );
}

export function IAMUser() {
  const name = useParams().user!;
  useBreadcrumbs([iamCrumb, { text: "Users", path: "/iam/users" }, { text: name, path: userPath(name) }]);
  const { notify, fail } = useConsole();
  const navigate = useNavigate();
  const user = useLoad(async () => (await iam().send(new GetUserCommand({ UserName: name }))).User, [name]);
  const groups = useLoad(async () => (await iam().send(new ListGroupsForUserCommand({ UserName: name }))).Groups ?? [], [name]);
  const [tab, setTab] = useState("permissions");
  const [deleting, setDeleting] = useState(false);
  const u = user.data;

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button onClick={() => setDeleting(true)}>Delete</Button>}>
        {name}
      </Header>
      <Container header={<Header variant="h2">Summary</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="ARN">
            {u?.Arn ? <CopyToClipboard variant="inline" textToCopy={u.Arn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
          <Detail label="Created">{formatTime(u?.CreateDate)}</Detail>
          <Detail label="User ID">{u?.UserId ?? "-"}</Detail>
          <Detail label="Path">{u?.Path ?? "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          { id: "permissions", label: "Permissions", content: <Permissions kind="user" name={name} /> },
          {
            id: "groups",
            label: "Groups",
            content: (
              <Table
                header={<Header counter={`(${groups.data?.length ?? 0})`}>Groups</Header>}
                loading={groups.loading}
                items={groups.data ?? []}
                empty={<Empty title="Not in any group" />}
                columnDefinitions={[
                  { id: "name", header: "Group name", cell: (g) => g.GroupName },
                  { id: "arn", header: "ARN", cell: (g) => g.Arn },
                  { id: "created", header: "Created", cell: (g) => formatTime(g.CreateDate) },
                ]}
              />
            ),
          },
          { id: "keys", label: "Security credentials", content: <AccessKeys user={name} /> },
        ]}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete user"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await deleteUser(name);
            notify("success", `Deleted user ${name}.`);
            navigate("/iam/users");
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete <b>{name}</b>? Its policies, group memberships and access keys go with it.
      </ConfirmModal>
    </SpaceBetween>
  );
}
