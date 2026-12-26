import {
  DeleteParametersCommand,
  DescribeParametersCommand,
  PutParameterCommand,
  type DescribeParametersCommandOutput,
  type ParameterMetadata,
  type ParameterType,
} from "@aws-sdk/client-ssm";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Modal from "@cloudscape-design/components/modal";
import RadioGroup from "@cloudscape-design/components/radio-group";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import Textarea from "@cloudscape-design/components/textarea";
import { useState } from "react";

import { formatTime, ssm } from "../aws";
import { ConfirmModal, Empty, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export const parameterPath = (name: string) => `/ssm/parameters/${encodeURIComponent(name)}`;

async function listParameters(region: string): Promise<ParameterMetadata[]> {
  const out: ParameterMetadata[] = [];
  let token: string | undefined;
  do {
    const page: DescribeParametersCommandOutput = await ssm(region).send(new DescribeParametersCommand({ NextToken: token, MaxResults: 50 }));
    out.push(...(page.Parameters ?? []));
    token = page.NextToken;
  } while (token);
  return out.sort((a, b) => a.Name!.localeCompare(b.Name!));
}

export interface ParameterDraft {
  name: string;
  description: string;
  type: ParameterType;
  value: string;
}

/** ParameterModal creates a parameter, or (with existing) saves a new version of one. */
export function ParameterModal(props: { draft: ParameterDraft | null; existing?: boolean; onDismiss: () => void; onSaved: () => void }) {
  const { region, notify, fail } = useConsole();
  const [d, setD] = useState<ParameterDraft | null>(null);
  const [busy, setBusy] = useState(false);
  if (props.draft && d === null) setD(props.draft);
  if (!props.draft && d !== null) setD(null);
  const draft = d ?? props.draft;

  const save = async () => {
    if (!draft) return;
    setBusy(true);
    try {
      const out = await ssm(region).send(
        new PutParameterCommand({
          Name: draft.name,
          Description: draft.description || undefined,
          Type: draft.type,
          Value: draft.value,
          Overwrite: props.existing || undefined,
        }),
      );
      notify("success", props.existing ? `Saved version ${out.Version} of ${draft.name}.` : `Created ${draft.name}.`);
      props.onSaved();
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      visible={!!props.draft}
      onDismiss={props.onDismiss}
      size="large"
      header={props.existing ? "Edit parameter" : "Create parameter"}
      footer={
        <SpaceBetween direction="horizontal" size="xs" alignItems="end">
          <Button variant="link" onClick={props.onDismiss}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} disabled={!draft?.name || !draft?.value} onClick={save}>
            {props.existing ? "Save changes" : "Create parameter"}
          </Button>
        </SpaceBetween>
      }
    >
      {draft && (
        <SpaceBetween size="m">
          <FormField label="Name" description="A hierarchy such as /myapp/prod/db-url lets apps read a whole path at once.">
            <Input value={draft.name} disabled={props.existing} placeholder="/myapp/prod/db-url" onChange={(e) => setD({ ...draft, name: e.detail.value })} />
          </FormField>
          <FormField label="Description" description="Optional.">
            <Input value={draft.description} onChange={(e) => setD({ ...draft, description: e.detail.value })} />
          </FormField>
          <FormField label="Type">
            <RadioGroup
              value={draft.type}
              onChange={(e) => setD({ ...draft, type: e.detail.value as ParameterType })}
              items={[
                { value: "String", label: "String", description: "Any text." },
                { value: "StringList", label: "StringList", description: "Comma-separated values." },
                { value: "SecureString", label: "SecureString", description: "Encrypted with a KMS key; shown only on request." },
              ]}
            />
          </FormField>
          <FormField label="Value" stretch>
            <Textarea value={draft.value} rows={5} spellcheck={false} onChange={(e) => setD({ ...draft, value: e.detail.value })} />
          </FormField>
        </SpaceBetween>
      )}
    </Modal>
  );
}

export function Parameters() {
  useBreadcrumbs([{ text: "Parameter Store", path: "/ssm/parameters" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<ParameterMetadata[]>([]);
  const [creating, setCreating] = useState<ParameterDraft | null>(null);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listParameters(region), []);
  const items = (data ?? []).filter((p) => matches(filter, p.Name, p.Description));

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Configuration values and secrets, by hierarchical name."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!selected.length} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating({ name: "", description: "", type: "String", value: "" })}>
                  Create parameter
                </Button>
              </SpaceBetween>
            }
          >
            My parameters
          </Header>
        }
        loading={loading}
        loadingText="Loading parameters"
        items={items}
        trackBy="Name"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter filteringText={filter} filteringPlaceholder="Filter by name, path or description" onChange={(e) => setFilter(e.detail.filteringText)} />
        }
        empty={<Empty title="No parameters">Create a parameter to see it here.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (p) => (
              <Link href={href(parameterPath(p.Name!))} onFollow={follow}>
                {p.Name}
              </Link>
            ),
          },
          { id: "tier", header: "Tier", cell: (p) => p.Tier ?? "Standard" },
          { id: "type", header: "Type", cell: (p) => p.Type },
          { id: "version", header: "Version", cell: (p) => p.Version },
          { id: "modified", header: "Last modified", cell: (p) => formatTime(p.LastModifiedDate) },
          { id: "description", header: "Description", cell: (p) => p.Description ?? "-" },
        ]}
      />
      <ParameterModal
        draft={creating}
        onDismiss={() => setCreating(null)}
        onSaved={() => {
          setCreating(null);
          reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete parameters"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            // DeleteParameters takes at most 10 names a call.
            for (let i = 0; i < selected.length; i += 10) {
              await ssm(region).send(new DeleteParametersCommand({ Names: selected.slice(i, i + 10).map((p) => p.Name!) }));
            }
            notify("success", `Deleted ${selected.length} parameter${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.length === 1 ? <b>{selected[0].Name}</b> : `${selected.length} parameters`} and all versions?
      </ConfirmModal>
    </>
  );
}
