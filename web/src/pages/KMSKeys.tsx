import {
  CancelKeyDeletionCommand,
  CreateAliasCommand,
  CreateKeyCommand,
  DeleteAliasCommand,
  DescribeKeyCommand,
  DisableKeyCommand,
  DisableKeyRotationCommand,
  EnableKeyCommand,
  EnableKeyRotationCommand,
  GetKeyPolicyCommand,
  GetKeyRotationStatusCommand,
  ListAliasesCommand,
  ListKeysCommand,
  ListResourceTagsCommand,
  PutKeyPolicyCommand,
  RotateKeyOnDemandCommand,
  ScheduleKeyDeletionCommand,
  UpdateKeyDescriptionCommand,
  type AliasListEntry,
  type KeyMetadata,
  type KeySpec,
  type KeyUsageType,
  type ListAliasesCommandOutput,
  type ListKeysCommandOutput,
} from "@aws-sdk/client-kms";
import Button from "@cloudscape-design/components/button";
import ButtonDropdown from "@cloudscape-design/components/button-dropdown";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SegmentedControl from "@cloudscape-design/components/segmented-control";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import TextFilter from "@cloudscape-design/components/text-filter";
import Toggle from "@cloudscape-design/components/toggle";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { formatTime, kms, policyText } from "../aws";
import { Code, Detail, Empty, FormModal, PolicyEditor, jsonError, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export const keyPath = (id: string) => `/kms/keys/${encodeURIComponent(id)}`;

interface Key {
  meta: KeyMetadata;
  aliases: string[];
}

async function listAliases(region: string): Promise<AliasListEntry[]> {
  const out: AliasListEntry[] = [];
  let marker: string | undefined;
  do {
    const page: ListAliasesCommandOutput = await kms(region).send(new ListAliasesCommand({ Marker: marker }));
    out.push(...(page.Aliases ?? []));
    marker = page.Truncated ? page.NextMarker : undefined;
  } while (marker);
  return out;
}

async function listKeys(region: string): Promise<Key[]> {
  const ids: string[] = [];
  let marker: string | undefined;
  do {
    const page: ListKeysCommandOutput = await kms(region).send(new ListKeysCommand({ Marker: marker }));
    ids.push(...(page.Keys ?? []).map((k) => k.KeyId!));
    marker = page.Truncated ? page.NextMarker : undefined;
  } while (marker);
  const aliases = await listAliases(region);
  const metas = await Promise.all(ids.map(async (id) => (await kms(region).send(new DescribeKeyCommand({ KeyId: id }))).KeyMetadata!));
  return metas.map((meta) => ({
    meta,
    aliases: aliases.filter((a) => a.TargetKeyId === meta.KeyId).map((a) => a.AliasName!),
  }));
}

export function KeyState({ state }: { state?: string }) {
  switch (state) {
    case "Enabled":
      return <StatusIndicator type="success">Enabled</StatusIndicator>;
    case "Disabled":
      return <StatusIndicator type="stopped">Disabled</StatusIndicator>;
    case "PendingDeletion":
      return <StatusIndicator type="warning">Pending deletion</StatusIndicator>;
    default:
      return <StatusIndicator type="info">{state ?? "-"}</StatusIndicator>;
  }
}

// What CreateKey accepts, grouped as the KMS console asks: type, then usage.
const specs: { value: KeySpec; label: string; usages: KeyUsageType[] }[] = [
  { value: "SYMMETRIC_DEFAULT", label: "Symmetric (AES-256)", usages: ["ENCRYPT_DECRYPT"] },
  { value: "RSA_2048", label: "RSA 2048", usages: ["ENCRYPT_DECRYPT", "SIGN_VERIFY"] },
  { value: "RSA_3072", label: "RSA 3072", usages: ["ENCRYPT_DECRYPT", "SIGN_VERIFY"] },
  { value: "RSA_4096", label: "RSA 4096", usages: ["ENCRYPT_DECRYPT", "SIGN_VERIFY"] },
  { value: "ECC_NIST_P256", label: "ECC NIST P-256", usages: ["SIGN_VERIFY"] },
  { value: "ECC_NIST_P384", label: "ECC NIST P-384", usages: ["SIGN_VERIFY"] },
  { value: "HMAC_256", label: "HMAC 256", usages: ["GENERATE_VERIFY_MAC"] },
];
const usageLabel: Record<string, string> = {
  ENCRYPT_DECRYPT: "Encrypt and decrypt",
  SIGN_VERIFY: "Sign and verify",
  GENERATE_VERIFY_MAC: "Generate and verify MAC",
};

function CreateKeyModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [spec, setSpec] = useState(specs[0]);
  const [usage, setUsage] = useState<KeyUsageType>("ENCRYPT_DECRYPT");
  const [alias, setAlias] = useState("");
  const [description, setDescription] = useState("");
  const aliasName = alias && !alias.startsWith("alias/") ? `alias/${alias}` : alias;
  return (
    <FormModal
      visible={visible}
      title="Create key"
      submitText="Create key"
      disabled={aliasName.startsWith("alias/aws/")}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          const out = await kms(region).send(new CreateKeyCommand({ KeySpec: spec.value, KeyUsage: usage, Description: description || undefined }));
          if (aliasName) await kms(region).send(new CreateAliasCommand({ AliasName: aliasName, TargetKeyId: out.KeyMetadata!.KeyId }));
          notify("success", `Created key ${aliasName || out.KeyMetadata!.KeyId}.`);
          setAlias("");
          setDescription("");
          onCreated();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Key spec">
        <Select
          selectedOption={spec}
          options={specs}
          onChange={(e) => {
            const s = specs.find((x) => x.value === e.detail.selectedOption.value)!;
            setSpec(s);
            setUsage(s.usages[0]);
          }}
        />
      </FormField>
      <FormField label="Key usage">
        <Select
          selectedOption={{ value: usage, label: usageLabel[usage] }}
          options={spec.usages.map((u) => ({ value: u, label: usageLabel[u] }))}
          onChange={(e) => setUsage(e.detail.selectedOption.value as KeyUsageType)}
        />
      </FormField>
      <FormField label="Alias" description="Optional; a friendly name such as alias/orders. Names under alias/aws/ are reserved.">
        <Input value={alias} placeholder="alias/orders" onChange={(e) => setAlias(e.detail.value)} />
      </FormField>
      <FormField label="Description" description="Optional.">
        <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

function ScheduleDeletionModal(props: { keyId?: string; visible: boolean; onDismiss: () => void; onDone: () => void }) {
  const { region, notify, fail } = useConsole();
  const [days, setDays] = useState("30");
  return (
    <FormModal
      visible={props.visible}
      title="Schedule key deletion"
      submitText="Schedule deletion"
      disabled={!(Number(days) >= 7 && Number(days) <= 30)}
      onDismiss={props.onDismiss}
      onSubmit={async () => {
        try {
          const out = await kms(region).send(new ScheduleKeyDeletionCommand({ KeyId: props.keyId, PendingWindowInDays: Number(days) }));
          notify("success", `The key will be deleted on ${formatTime(out.DeletionDate)}. Until then it can be recovered.`);
          props.onDone();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <div>Data encrypted under a deleted key cannot be recovered. A key pending deletion cannot be used.</div>
      <FormField label="Waiting period (days)" description="7 to 30.">
        <Input type="number" value={days} onChange={(e) => setDays(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

/** keyActions are the enable, disable, delete and recover actions both pages offer. */
function useKeyActions(onChange: () => void) {
  const { region, notify, fail } = useConsole();
  const [deleting, setDeleting] = useState<string | undefined>();
  const run = async (what: () => Promise<unknown>, msg: string) => {
    try {
      await what();
      notify("success", msg);
      onChange();
    } catch (e) {
      fail(e);
    }
  };
  const items = (m?: KeyMetadata) => [
    { id: "enable", text: "Enable", disabled: !m || m.KeyState !== "Disabled" },
    { id: "disable", text: "Disable", disabled: !m || m.KeyState !== "Enabled" },
    { id: "delete", text: "Schedule key deletion", disabled: !m || m.KeyState === "PendingDeletion" },
    { id: "cancel", text: "Cancel key deletion", disabled: !m || m.KeyState !== "PendingDeletion" },
  ];
  const onItem = (id: string, m: KeyMetadata) => {
    if (id === "enable") run(() => kms(region).send(new EnableKeyCommand({ KeyId: m.KeyId })), "Enabled the key.");
    if (id === "disable") run(() => kms(region).send(new DisableKeyCommand({ KeyId: m.KeyId })), "Disabled the key.");
    // A key recovered from pending deletion comes back disabled, as on AWS.
    if (id === "cancel") run(() => kms(region).send(new CancelKeyDeletionCommand({ KeyId: m.KeyId })), "Cancelled deletion; the key is disabled until you enable it.");
    if (id === "delete") setDeleting(m.KeyId);
  };
  const modal = (
    <ScheduleDeletionModal
      keyId={deleting}
      visible={!!deleting}
      onDismiss={() => setDeleting(undefined)}
      onDone={() => {
        setDeleting(undefined);
        onChange();
      }}
    />
  );
  return { items, onItem, modal };
}

export function KMSKeys() {
  useBreadcrumbs([{ text: "Key Management Service", path: "/kms/keys" }]);
  const { region } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [manager, setManager] = useState<"CUSTOMER" | "AWS">("CUSTOMER");
  const [selected, setSelected] = useState<Key[]>([]);
  const [creating, setCreating] = useState(false);
  const { data, loading, reload } = useLoad(() => listKeys(region), []);
  const actions = useKeyActions(() => {
    setSelected([]);
    reload();
  });
  const keys = (data ?? [])
    .filter((k) => (k.meta.KeyManager ?? "CUSTOMER") === manager)
    .filter((k) => matches(filter, k.meta.KeyId, k.meta.Description, ...k.aliases));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${keys.length})`}
            description="Keys that encrypt, sign and generate MACs. localaws does the cryptography for real."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <ButtonDropdown items={actions.items(one?.meta)} disabled={!one || manager === "AWS"} onItemClick={(e) => actions.onItem(e.detail.id, one!.meta)}>
                  Key actions
                </ButtonDropdown>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create key
                </Button>
              </SpaceBetween>
            }
          >
            {manager === "CUSTOMER" ? "Customer managed keys" : "AWS managed keys"}
          </Header>
        }
        loading={loading}
        items={keys}
        trackBy={(k) => k.meta.KeyId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <SpaceBetween direction="horizontal" size="l" alignItems="center">
            <TextFilter filteringText={filter} filteringPlaceholder="Filter keys" onChange={(e) => setFilter(e.detail.filteringText)} />
            <SegmentedControl
              selectedId={manager}
              options={[
                { id: "CUSTOMER", text: "Customer managed" },
                { id: "AWS", text: "AWS managed" },
              ]}
              onChange={(e) => setManager(e.detail.selectedId as "CUSTOMER" | "AWS")}
            />
          </SpaceBetween>
        }
        empty={<Empty title="No keys">{manager === "CUSTOMER" ? "Create a key to encrypt or sign with it." : "None yet."}</Empty>}
        columnDefinitions={[
          { id: "alias", header: "Aliases", cell: (k) => k.aliases.join(", ") || "-" },
          {
            id: "id",
            header: "Key ID",
            cell: (k) => (
              <Link href={href(keyPath(k.meta.KeyId!))} onFollow={follow}>
                {k.meta.KeyId}
              </Link>
            ),
          },
          { id: "status", header: "Status", cell: (k) => <KeyState state={k.meta.KeyState} /> },
          { id: "spec", header: "Key spec", cell: (k) => k.meta.KeySpec },
          { id: "usage", header: "Key usage", cell: (k) => usageLabel[k.meta.KeyUsage ?? ""] ?? k.meta.KeyUsage },
          { id: "description", header: "Description", cell: (k) => k.meta.Description || "-" },
        ]}
      />
      <CreateKeyModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      {actions.modal}
    </>
  );
}

export function KMSKey() {
  const id = useParams().key!;
  const { region, notify, fail } = useConsole();
  const meta = useLoad(async () => (await kms(region).send(new DescribeKeyCommand({ KeyId: id }))).KeyMetadata, [id]);
  const m = meta.data;
  const aliases = useLoad(async () => (await listAliases(region)).filter((a) => a.TargetKeyId === m?.KeyId), [m?.KeyId]);
  const policy = useLoad(async () => policyText((await kms(region).send(new GetKeyPolicyCommand({ KeyId: id, PolicyName: "default" }))).Policy), [id]);
  const symmetric = m?.KeySpec === "SYMMETRIC_DEFAULT";
  const rotation = useLoad(
    async () => (symmetric ? (await kms(region).send(new GetKeyRotationStatusCommand({ KeyId: id }))).KeyRotationEnabled : undefined),
    [id, symmetric],
  );
  const tags = useLoad(async () => (await kms(region).send(new ListResourceTagsCommand({ KeyId: id }))).Tags ?? [], [id]);
  useBreadcrumbs([
    { text: "Key Management Service", path: "/kms/keys" },
    { text: aliases.data?.[0]?.AliasName ?? id, path: keyPath(id) },
  ]);
  const [tab, setTab] = useState("policy");
  const [editingPolicy, setEditingPolicy] = useState<string | null>(null);
  const [editingDesc, setEditingDesc] = useState<string | null>(null);
  const [addingAlias, setAddingAlias] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const actions = useKeyActions(meta.reload);
  const run = async (what: () => Promise<unknown>, msg: string, after: () => void) => {
    try {
      await what();
      notify("success", msg);
      after();
    } catch (e) {
      fail(e);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <ButtonDropdown items={actions.items(m)} disabled={!m || m.KeyManager === "AWS"} onItemClick={(e) => actions.onItem(e.detail.id, m!)}>
            Key actions
          </ButtonDropdown>
        }
      >
        {aliases.data?.[0]?.AliasName ?? id}
      </Header>
      <Container header={<Header variant="h2" actions={<Button onClick={() => setEditingDesc(m?.Description ?? "")}>Edit description</Button>}>General configuration</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Key ID">{m?.KeyId ?? "-"}</Detail>
          <Detail label="Status">
            <KeyState state={m?.KeyState} />
            {m?.DeletionDate && <div>Deletes {formatTime(m.DeletionDate)}</div>}
          </Detail>
          <Detail label="Created">{formatTime(m?.CreationDate)}</Detail>
          <Detail label="Key spec">{m?.KeySpec ?? "-"}</Detail>
          <Detail label="Key usage">{usageLabel[m?.KeyUsage ?? ""] ?? "-"}</Detail>
          <Detail label="Description">{m?.Description || "-"}</Detail>
          <Detail label="ARN">
            {m?.Arn ? <CopyToClipboard variant="inline" textToCopy={m.Arn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
          {m?.EncryptionAlgorithms?.length ? <Detail label="Encryption algorithms">{m.EncryptionAlgorithms.join(", ")}</Detail> : null}
          {m?.SigningAlgorithms?.length ? <Detail label="Signing algorithms">{m.SigningAlgorithms.join(", ")}</Detail> : null}
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "policy",
            label: "Key policy",
            content: (
              <Container header={<Header variant="h2" actions={<Button onClick={() => setEditingPolicy(policy.data ?? "")}>Edit</Button>}>Key policy</Header>}>
                <Code text={policy.data} />
              </Container>
            ),
          },
          {
            id: "aliases",
            label: "Aliases",
            content: (
              <Table
                header={
                  <Header
                    counter={`(${aliases.data?.length ?? 0})`}
                    actions={
                      <SpaceBetween direction="horizontal" size="xs">
                        <Button disabled={!removing} onClick={() => run(() => kms(region).send(new DeleteAliasCommand({ AliasName: removing! })), `Deleted ${removing}.`, () => { setRemoving(null); aliases.reload(); })}>
                          Delete
                        </Button>
                        <Button onClick={() => setAddingAlias("alias/")}>Create alias</Button>
                      </SpaceBetween>
                    }
                  >
                    Aliases
                  </Header>
                }
                items={aliases.data ?? []}
                trackBy="AliasName"
                selectionType="single"
                selectedItems={(aliases.data ?? []).filter((a) => a.AliasName === removing)}
                onSelectionChange={(e) => setRemoving(e.detail.selectedItems[0]?.AliasName ?? null)}
                empty={<Empty title="No aliases" />}
                columnDefinitions={[
                  { id: "name", header: "Alias name", cell: (a) => a.AliasName },
                  { id: "arn", header: "Alias ARN", cell: (a) => a.AliasArn },
                ]}
              />
            ),
          },
          ...(symmetric
            ? [
                {
                  id: "rotation",
                  label: "Key rotation",
                  content: (
                    <Container
                      header={
                        <Header
                          variant="h2"
                          description="Rotation makes new key material; data encrypted under older material still opens."
                          actions={
                            <Button onClick={() => run(() => kms(region).send(new RotateKeyOnDemandCommand({ KeyId: id })), "Rotated the key material.", meta.reload)}>
                              Rotate now
                            </Button>
                          }
                        >
                          Automatic key rotation
                        </Header>
                      }
                    >
                      <Toggle
                        checked={!!rotation.data}
                        onChange={(e) =>
                          run(
                            () => kms(region).send(e.detail.checked ? new EnableKeyRotationCommand({ KeyId: id }) : new DisableKeyRotationCommand({ KeyId: id })),
                            e.detail.checked ? "Enabled yearly rotation." : "Disabled automatic rotation.",
                            rotation.reload,
                          )
                        }
                      >
                        Rotate this key automatically every year
                      </Toggle>
                    </Container>
                  ),
                },
              ]
            : []),
          {
            id: "tags",
            label: "Tags",
            content: (
              <Table
                header={<Header counter={`(${tags.data?.length ?? 0})`}>Tags</Header>}
                items={tags.data ?? []}
                empty={<Empty title="No tags" />}
                columnDefinitions={[
                  { id: "key", header: "Key", cell: (t) => t.TagKey },
                  { id: "value", header: "Value", cell: (t) => t.TagValue },
                ]}
              />
            ),
          },
        ]}
      />
      <FormModal
        visible={editingPolicy !== null}
        title="Edit key policy"
        submitText="Save changes"
        size="large"
        disabled={!!jsonError(editingPolicy ?? "")}
        onDismiss={() => setEditingPolicy(null)}
        onSubmit={() => run(() => kms(region).send(new PutKeyPolicyCommand({ KeyId: id, PolicyName: "default", Policy: editingPolicy! })), "Saved the key policy.", () => { setEditingPolicy(null); policy.reload(); })}
      >
        <PolicyEditor label="Key policy" value={editingPolicy ?? ""} onChange={setEditingPolicy} />
      </FormModal>
      <FormModal
        visible={editingDesc !== null}
        title="Edit description"
        submitText="Save"
        onDismiss={() => setEditingDesc(null)}
        onSubmit={() => run(() => kms(region).send(new UpdateKeyDescriptionCommand({ KeyId: id, Description: editingDesc ?? "" })), "Saved the description.", () => { setEditingDesc(null); meta.reload(); })}
      >
        <FormField label="Description">
          <Input value={editingDesc ?? ""} onChange={(e) => setEditingDesc(e.detail.value)} />
        </FormField>
      </FormModal>
      <FormModal
        visible={addingAlias !== null}
        title="Create alias"
        submitText="Create alias"
        disabled={!addingAlias || addingAlias === "alias/" || !addingAlias.startsWith("alias/") || addingAlias.startsWith("alias/aws/")}
        onDismiss={() => setAddingAlias(null)}
        onSubmit={() => run(() => kms(region).send(new CreateAliasCommand({ AliasName: addingAlias!, TargetKeyId: m?.KeyId })), `Created ${addingAlias}.`, () => { setAddingAlias(null); aliases.reload(); })}
      >
        <FormField label="Alias name" description="Starts with alias/; names under alias/aws/ are reserved.">
          <Input value={addingAlias ?? ""} onChange={(e) => setAddingAlias(e.detail.value)} />
        </FormField>
      </FormModal>
      {actions.modal}
    </SpaceBetween>
  );
}
