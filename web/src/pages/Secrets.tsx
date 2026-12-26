import {
  CreateSecretCommand,
  DeleteSecretCommand,
  ListSecretsCommand,
  RestoreSecretCommand,
  type ListSecretsCommandOutput,
  type SecretListEntry,
} from "@aws-sdk/client-secrets-manager";
import Button from "@cloudscape-design/components/button";
import Checkbox from "@cloudscape-design/components/checkbox";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import Toggle from "@cloudscape-design/components/toggle";
import { useState } from "react";

import { formatTime, secrets } from "../aws";
import { Empty, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { SecretValueEditor, emptyValue, valueString, type SecretValue } from "./secretValue";

export const secretPath = (name: string) => `/secretsmanager/secrets/${encodeURIComponent(name)}`;

async function listSecrets(region: string, deleted: boolean): Promise<SecretListEntry[]> {
  const out: SecretListEntry[] = [];
  let token: string | undefined;
  do {
    const page: ListSecretsCommandOutput = await secrets(region).send(
      new ListSecretsCommand({ NextToken: token, IncludePlannedDeletion: deleted, MaxResults: 100 }),
    );
    out.push(...(page.SecretList ?? []));
    token = page.NextToken;
  } while (token);
  return out.sort((a, b) => a.Name!.localeCompare(b.Name!));
}

function CreateSecretModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [value, setValue] = useState<SecretValue>(emptyValue());
  const [busy, setBusy] = useState(false);
  const create = async () => {
    setBusy(true);
    try {
      await secrets(region).send(
        new CreateSecretCommand({ Name: name, Description: description || undefined, SecretString: valueString(value) }),
      );
      notify("success", `Created secret ${name}.`);
      setName("");
      setDescription("");
      setValue(emptyValue());
      onCreated();
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      visible={visible}
      onDismiss={onDismiss}
      size="large"
      header="Store a new secret"
      footer={
        <SpaceBetween direction="horizontal" size="xs" alignItems="end">
          <Button variant="link" onClick={onDismiss}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} disabled={!name} onClick={create}>
            Store
          </Button>
        </SpaceBetween>
      }
    >
      <SpaceBetween size="m">
        <FormField label="Secret name" description="Letters, numbers and /_+=.@- ; a path such as prod/db/password groups secrets.">
          <Input value={name} placeholder="prod/db/password" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <FormField label="Description" description="Optional.">
          <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
        </FormField>
        <SecretValueEditor value={value} onChange={setValue} />
      </SpaceBetween>
    </Modal>
  );
}

export function DeleteSecretModal(props: { name?: string; visible: boolean; onDismiss: () => void; onDeleted: () => void }) {
  const { region, notify, fail } = useConsole();
  const [days, setDays] = useState("7");
  const [force, setForce] = useState(false);
  const [busy, setBusy] = useState(false);
  const valid = force || (Number(days) >= 7 && Number(days) <= 30);
  const remove = async () => {
    setBusy(true);
    try {
      const out = await secrets(region).send(
        new DeleteSecretCommand({
          SecretId: props.name,
          ForceDeleteWithoutRecovery: force || undefined,
          RecoveryWindowInDays: force ? undefined : Number(days),
        }),
      );
      notify("success", force ? `Deleted ${props.name}.` : `${props.name} is scheduled for deletion on ${formatTime(out.DeletionDate)}.`);
      props.onDeleted();
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      visible={props.visible}
      onDismiss={props.onDismiss}
      header="Delete secret"
      footer={
        <SpaceBetween direction="horizontal" size="xs" alignItems="end">
          <Button variant="link" onClick={props.onDismiss}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} disabled={!valid} onClick={remove}>
            {force ? "Delete now" : "Schedule deletion"}
          </Button>
        </SpaceBetween>
      }
    >
      <SpaceBetween size="m">
        <div>
          Delete <b>{props.name}</b>? Until the waiting period ends it can be restored, and nothing can read its value.
        </div>
        <FormField label="Waiting period (days)" description="7 to 30.">
          <Input type="number" value={days} disabled={force} onChange={(e) => setDays(e.detail.value)} />
        </FormField>
        <Checkbox checked={force} onChange={(e) => setForce(e.detail.checked)} description="The secret cannot be restored.">
          Delete immediately, without a waiting period
        </Checkbox>
      </SpaceBetween>
    </Modal>
  );
}

export function SecretStatus({ deleted }: { deleted?: Date }) {
  return deleted ? (
    <StatusIndicator type="warning">Scheduled for deletion {formatTime(deleted)}</StatusIndicator>
  ) : (
    <StatusIndicator type="success">Available</StatusIndicator>
  );
}

export function Secrets() {
  useBreadcrumbs([{ text: "Secrets Manager", path: "/secretsmanager/secrets" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [showDeleted, setShowDeleted] = useState(false);
  const [selected, setSelected] = useState<SecretListEntry[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listSecrets(region, showDeleted), [showDeleted]);
  const items = (data ?? []).filter((s) => matches(filter, s.Name, s.Description));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Credentials, API keys and other secrets, with versions."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                {one?.DeletedDate ? (
                  <Button
                    onClick={async () => {
                      try {
                        await secrets(region).send(new RestoreSecretCommand({ SecretId: one.Name }));
                        notify("success", `Restored ${one.Name}.`);
                        reload();
                      } catch (e) {
                        fail(e);
                      }
                    }}
                  >
                    Restore
                  </Button>
                ) : (
                  <Button disabled={!one} onClick={() => setDeleting(true)}>
                    Delete
                  </Button>
                )}
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Store a new secret
                </Button>
              </SpaceBetween>
            }
          >
            Secrets
          </Header>
        }
        loading={loading}
        loadingText="Loading secrets"
        items={items}
        trackBy="ARN"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <SpaceBetween direction="horizontal" size="l" alignItems="center">
            <TextFilter filteringText={filter} filteringPlaceholder="Filter secrets" onChange={(e) => setFilter(e.detail.filteringText)} />
            <Toggle checked={showDeleted} onChange={(e) => setShowDeleted(e.detail.checked)}>
              Show secrets scheduled for deletion
            </Toggle>
          </SpaceBetween>
        }
        empty={<Empty title="No secrets">Store a secret to see it here.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Secret name",
            cell: (s) => (
              <Link href={href(secretPath(s.Name!))} onFollow={follow}>
                {s.Name}
              </Link>
            ),
          },
          { id: "description", header: "Description", cell: (s) => s.Description ?? "-" },
          { id: "changed", header: "Last changed", cell: (s) => formatTime(s.LastChangedDate) },
          { id: "accessed", header: "Last retrieved", cell: (s) => formatTime(s.LastAccessedDate) },
          ...(showDeleted ? [{ id: "status", header: "Status", cell: (s: SecretListEntry) => <SecretStatus deleted={s.DeletedDate} /> }] : []),
        ]}
      />
      <CreateSecretModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      <DeleteSecretModal
        name={one?.Name}
        visible={deleting}
        onDismiss={() => setDeleting(false)}
        onDeleted={() => {
          setDeleting(false);
          setSelected([]);
          reload();
        }}
      />
    </>
  );
}
