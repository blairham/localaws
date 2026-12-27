import {
  CreateStreamCommand,
  DeleteStreamCommand,
  ListStreamsCommand,
  type ListStreamsCommandOutput,
  type StreamSummary,
} from "@aws-sdk/client-kinesis";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import RadioGroup from "@cloudscape-design/components/radio-group";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";

import { formatTime, kinesis } from "../aws";
import { ConfirmModal, Empty, FormModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export const streamPath = (name: string) => `/kinesis/streams/${encodeURIComponent(name)}`;

async function listStreams(region: string): Promise<StreamSummary[]> {
  const out: StreamSummary[] = [];
  let token: string | undefined;
  do {
    const page: ListStreamsCommandOutput = await kinesis(region).send(new ListStreamsCommand({ NextToken: token }));
    out.push(...(page.StreamSummaries ?? []));
    token = page.HasMoreStreams ? page.NextToken : undefined;
  } while (token);
  return out;
}

export function StreamStatus({ status }: { status?: string }) {
  return status === "ACTIVE" ? <StatusIndicator type="success">Active</StatusIndicator> : <StatusIndicator type="pending">{status}</StatusIndicator>;
}

export const modeText = (mode?: string) => (mode === "ON_DEMAND" ? "On-demand" : "Provisioned");

function CreateStreamModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [name, setName] = useState("");
  const [mode, setMode] = useState("ON_DEMAND");
  const [shards, setShards] = useState("1");
  const count = Number(shards);
  const validCount = Number.isInteger(count) && count >= 1 && count <= 500;
  return (
    <FormModal
      visible={visible}
      title="Create data stream"
      submitText="Create data stream"
      disabled={!/^[a-zA-Z0-9_.-]{1,128}$/.test(name) || (mode === "PROVISIONED" && !validCount)}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          await kinesis(region).send(
            new CreateStreamCommand({
              StreamName: name,
              StreamModeDetails: { StreamMode: mode as "ON_DEMAND" | "PROVISIONED" },
              ShardCount: mode === "PROVISIONED" ? count : undefined,
            }),
          );
          notify("success", `Created data stream ${name}.`);
          setName("");
          onCreated();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Data stream name" description="Letters, numbers and ._- , up to 128 characters.">
        <Input value={name} placeholder="orders" autoFocus onChange={(e) => setName(e.detail.value)} />
      </FormField>
      <FormField label="Capacity mode">
        <RadioGroup
          value={mode}
          onChange={(e) => setMode(e.detail.value)}
          items={[
            { value: "ON_DEMAND", label: "On-demand", description: "Starts with four shards." },
            { value: "PROVISIONED", label: "Provisioned", description: "A shard count you choose." },
          ]}
        />
      </FormField>
      {mode === "PROVISIONED" && (
        <FormField label="Provisioned shards" errorText={validCount ? undefined : "Between 1 and 500."}>
          <Input type="number" value={shards} onChange={(e) => setShards(e.detail.value)} />
        </FormField>
      )}
    </FormModal>
  );
}

export function KinesisStreams() {
  useBreadcrumbs([{ text: "Kinesis", path: "/kinesis/streams" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<StreamSummary[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listStreams(region), []);
  const items = (data ?? []).filter((s) => matches(filter, s.StreamName));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Data streams hold records in ordered shards for consumers to read."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!one} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create data stream
                </Button>
              </SpaceBetween>
            }
          >
            Data streams
          </Header>
        }
        loading={loading && !data}
        loadingText="Loading data streams"
        items={items}
        trackBy="StreamARN"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Filter data streams" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No data streams">Create a data stream to start putting records.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (s) => (
              <Link href={href(streamPath(s.StreamName!))} onFollow={follow}>
                {s.StreamName}
              </Link>
            ),
          },
          { id: "status", header: "Status", cell: (s) => <StreamStatus status={s.StreamStatus} /> },
          { id: "mode", header: "Capacity mode", cell: (s) => modeText(s.StreamModeDetails?.StreamMode) },
          { id: "created", header: "Created", cell: (s) => formatTime(s.StreamCreationTimestamp) },
        ]}
      />
      <CreateStreamModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete data stream"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await kinesis(region).send(new DeleteStreamCommand({ StreamName: one?.StreamName }));
            notify("success", `Deleted ${one?.StreamName}.`);
            setDeleting(false);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        Delete <b>{one?.StreamName}</b> and every record in it?
      </ConfirmModal>
    </>
  );
}
