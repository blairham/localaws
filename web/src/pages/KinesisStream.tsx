import {
  DescribeStreamSummaryCommand,
  GetRecordsCommand,
  GetShardIteratorCommand,
  ListShardsCommand,
  PutRecordCommand,
  type ListShardsCommandOutput,
  type _Record,
  type Shard,
} from "@aws-sdk/client-kinesis";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Textarea from "@cloudscape-design/components/textarea";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { formatTime, kinesis } from "../aws";
import { Detail, Empty, FormModal } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { StreamStatus, modeText, streamPath } from "./KinesisStreams";

async function listShards(region: string, stream: string): Promise<Shard[]> {
  const out: Shard[] = [];
  let token: string | undefined;
  do {
    const page: ListShardsCommandOutput = await kinesis(region).send(
      token ? new ListShardsCommand({ NextToken: token }) : new ListShardsCommand({ StreamName: stream }),
    );
    out.push(...(page.Shards ?? []));
    token = page.NextToken;
  } while (token);
  return out;
}

const decoder = new TextDecoder();

function PutRecordModal({ stream, visible, onDismiss, onPut }: { stream: string; visible: boolean; onDismiss: () => void; onPut: () => void }) {
  const { region, notify, fail } = useConsole();
  const [key, setKey] = useState("");
  const [data, setData] = useState('{"orderId": "o-1"}');
  return (
    <FormModal
      visible={visible}
      title="Put record"
      submitText="Put record"
      disabled={!key}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          const out = await kinesis(region).send(new PutRecordCommand({ StreamName: stream, PartitionKey: key, Data: new TextEncoder().encode(data) }));
          notify("success", `Put a record in ${out.ShardId}, sequence number ${out.SequenceNumber}.`);
          onPut();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Partition key" description="Records with the same key go to the same shard, in order.">
        <Input value={key} placeholder="customer-1" autoFocus onChange={(e) => setKey(e.detail.value)} />
      </FormField>
      <FormField label="Data" description="Sent as UTF-8 bytes.">
        <Textarea value={data} rows={6} onChange={(e) => setData(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

const positions = [
  { value: "TRIM_HORIZON", label: "Trim horizon", description: "The oldest record in the shard" },
  { value: "AT_SEQUENCE_NUMBER", label: "At sequence number" },
  { value: "LATEST", label: "Latest", description: "Only records put after this" },
];

/** DataViewer reads a shard's records, as the AWS console's data viewer does. */
function DataViewer({ stream, shards }: { stream: string; shards: Shard[] }) {
  const { region, fail } = useConsole();
  const [shard, setShard] = useState<string>();
  const [position, setPosition] = useState(positions[0]);
  const [seq, setSeq] = useState("");
  const [records, setRecords] = useState<_Record[]>();
  const [next, setNext] = useState<string>();
  const [loading, setLoading] = useState(false);
  const shardId = shard ?? shards[0]?.ShardId;

  const read = async (iterator?: string) => {
    setLoading(true);
    try {
      let it = iterator;
      if (!it) {
        it = (
          await kinesis(region).send(
            new GetShardIteratorCommand({
              StreamName: stream,
              ShardId: shardId,
              ShardIteratorType: position.value as "TRIM_HORIZON",
              StartingSequenceNumber: position.value === "AT_SEQUENCE_NUMBER" ? seq : undefined,
            }),
          )
        ).ShardIterator;
      }
      const out = await kinesis(region).send(new GetRecordsCommand({ ShardIterator: it, Limit: 100 }));
      setRecords(iterator ? [...(records ?? []), ...(out.Records ?? [])] : (out.Records ?? []));
      setNext(out.Records?.length ? out.NextShardIterator : undefined);
    } catch (e) {
      fail(e);
    } finally {
      setLoading(false);
    }
  };

  return (
    <Table
      header={
        <Header variant="h2" description="Read a shard's records from a starting position.">
          Data viewer
        </Header>
      }
      filter={
        <SpaceBetween direction="horizontal" size="s" alignItems="end">
          <FormField label="Shard">
            <Select
              selectedOption={shardId ? { value: shardId, label: shardId } : null}
              options={shards.map((s) => ({ value: s.ShardId!, label: s.ShardId! }))}
              onChange={(e) => setShard(e.detail.selectedOption.value)}
            />
          </FormField>
          <FormField label="Starting position">
            <Select selectedOption={position} options={positions} onChange={(e) => setPosition(e.detail.selectedOption as (typeof positions)[0])} />
          </FormField>
          {position.value === "AT_SEQUENCE_NUMBER" && (
            <FormField label="Sequence number">
              <Input value={seq} onChange={(e) => setSeq(e.detail.value)} />
            </FormField>
          )}
          <Button variant="primary" loading={loading} disabled={!shardId} onClick={() => read()}>
            Get records
          </Button>
          {next && (
            <Button loading={loading} onClick={() => read(next)}>
              Next records
            </Button>
          )}
        </SpaceBetween>
      }
      items={records ?? []}
      trackBy="SequenceNumber"
      wrapLines
      empty={<Empty title={records ? "No records" : "Choose a shard and get records"} />}
      columnDefinitions={[
        { id: "key", header: "Partition key", cell: (r) => r.PartitionKey },
        { id: "data", header: "Data", cell: (r) => <Box variant="code">{decoder.decode(r.Data)}</Box> },
        { id: "arrival", header: "Approximate arrival", cell: (r) => formatTime(r.ApproximateArrivalTimestamp) },
        { id: "seq", header: "Sequence number", cell: (r) => r.SequenceNumber },
      ]}
    />
  );
}

export function KinesisStream() {
  const name = useParams().stream!;
  useBreadcrumbs([
    { text: "Kinesis", path: "/kinesis/streams" },
    { text: name, path: streamPath(name) },
  ]);
  const { region } = useConsole();
  const [putting, setPutting] = useState(false);
  const summary = useLoad(async () => (await kinesis(region).send(new DescribeStreamSummaryCommand({ StreamName: name }))).StreamDescriptionSummary, [name]);
  const shards = useLoad(() => listShards(region, name), [name]);
  const s = summary.data;

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button iconName="refresh" ariaLabel="Refresh" onClick={() => (summary.reload(), shards.reload())} />
            <Button variant="primary" onClick={() => setPutting(true)}>
              Put record
            </Button>
          </SpaceBetween>
        }
      >
        {name}
      </Header>
      <Container header={<Header variant="h2">Data stream summary</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="Status">
            <StreamStatus status={s?.StreamStatus} />
          </Detail>
          <Detail label="Capacity mode">{modeText(s?.StreamModeDetails?.StreamMode)}</Detail>
          <Detail label="Open shards">{s?.OpenShardCount ?? "-"}</Detail>
          <Detail label="Retention">{s ? `${s.RetentionPeriodHours} hours` : "-"}</Detail>
          <Detail label="ARN">{s?.StreamARN ?? "-"}</Detail>
          <Detail label="Encryption">{s?.EncryptionType === "KMS" ? `KMS (${s.KeyId})` : "Disabled"}</Detail>
          <Detail label="Created">{formatTime(s?.StreamCreationTimestamp)}</Detail>
        </ColumnLayout>
      </Container>
      <Table
        header={
          <Header variant="h2" counter={`(${shards.data?.length ?? 0})`} description="Each shard owns an equal range of partition key hashes.">
            Shards
          </Header>
        }
        loading={shards.loading && !shards.data}
        items={shards.data ?? []}
        trackBy="ShardId"
        columnDefinitions={[
          { id: "id", header: "Shard ID", cell: (sh) => sh.ShardId },
          { id: "start", header: "Starting hash key", cell: (sh) => sh.HashKeyRange?.StartingHashKey },
          { id: "end", header: "Ending hash key", cell: (sh) => sh.HashKeyRange?.EndingHashKey },
        ]}
      />
      <DataViewer stream={name} shards={shards.data ?? []} />
      <PutRecordModal
        stream={name}
        visible={putting}
        onDismiss={() => setPutting(false)}
        onPut={() => setPutting(false)}
      />
    </SpaceBetween>
  );
}
