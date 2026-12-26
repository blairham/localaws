import {
  CreateLogStreamCommand,
  DeleteLogStreamCommand,
  DeleteRetentionPolicyCommand,
  DescribeLogGroupsCommand,
  DescribeLogStreamsCommand,
  FilterLogEventsCommand,
  PutRetentionPolicyCommand,
  type DescribeLogStreamsCommandOutput,
  type FilteredLogEvent,
  type LogStream as Stream,
} from "@aws-sdk/client-cloudwatch-logs";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Form from "@cloudscape-design/components/form";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Modal from "@cloudscape-design/components/modal";
import Select, { type SelectProps } from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { errorText, formatBytes, formatTime, logs } from "../aws";
import { ConfirmModal, Empty, NameModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { groupPath, retentionOptions, retentionText } from "./LogGroups";

export const streamPath = (group: string, stream: string) =>
  `${groupPath(group)}/streams/${encodeURIComponent(stream)}`;

async function listStreams(region: string, group: string): Promise<Stream[]> {
  const out: Stream[] = [];
  let token: string | undefined;
  do {
    const page: DescribeLogStreamsCommandOutput = await logs(region).send(
      new DescribeLogStreamsCommand({ logGroupName: group, orderBy: "LastEventTime", descending: true, nextToken: token }),
    );
    out.push(...(page.logStreams ?? []));
    token = page.nextToken;
  } while (token);
  return out;
}

export function LogGroup() {
  const group = useParams().group!;
  useBreadcrumbs([
    { text: "CloudWatch Logs", path: "/logs/groups" },
    { text: group, path: groupPath(group) },
  ]);
  const { region } = useConsole();
  const details = useLoad(async () => {
    const out = await logs(region).send(new DescribeLogGroupsCommand({ logGroupIdentifiers: [group] }));
    return out.logGroups?.[0];
  }, [group]);
  const g = details.data;
  const [editing, setEditing] = useState(false);

  return (
    <SpaceBetween size="l">
      <Header variant="h1">{group}</Header>
      <Container
        header={
          <Header variant="h2" actions={<Button onClick={() => setEditing(true)}>Edit retention</Button>}>
            Log group details
          </Header>
        }
      >
        <ColumnLayout columns={4} variant="text-grid">
          <div>
            <Box variant="awsui-key-label">Retention</Box>
            <div>{g ? retentionText(g.retentionInDays) : "-"}</div>
          </div>
          <div>
            <Box variant="awsui-key-label">Stored bytes</Box>
            <div>{formatBytes(g?.storedBytes)}</div>
          </div>
          <div>
            <Box variant="awsui-key-label">Creation time</Box>
            <div>{formatTime(g?.creationTime)}</div>
          </div>
          <div>
            <Box variant="awsui-key-label">ARN</Box>
            {g?.logGroupArn ? <CopyToClipboard variant="inline" textToCopy={g.logGroupArn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </div>
        </ColumnLayout>
      </Container>
      <Tabs
        tabs={[
          { id: "streams", label: "Log streams", content: <Streams group={group} /> },
          { id: "search", label: "Search log group", content: <Search group={group} /> },
        ]}
      />
      {editing && (
        <RetentionModal
          group={group}
          current={g?.retentionInDays}
          onDone={() => {
            setEditing(false);
            details.reload();
          }}
        />
      )}
    </SpaceBetween>
  );
}

function RetentionModal({ group, current, onDone }: { group: string; current?: number; onDone: () => void }) {
  const { region, notify, fail } = useConsole();
  const [choice, setChoice] = useState<SelectProps.Option>(
    retentionOptions.find((o) => o.value === String(current ?? 0)) ?? retentionOptions[0],
  );
  const save = async () => {
    try {
      const days = Number(choice.value);
      if (days) await logs(region).send(new PutRetentionPolicyCommand({ logGroupName: group, retentionInDays: days }));
      else await logs(region).send(new DeleteRetentionPolicyCommand({ logGroupName: group }));
      notify("success", `Retention for ${group} is now ${retentionText(days)}.`);
      onDone();
    } catch (e) {
      fail(e);
    }
  };
  return (
    <Modal
      visible
      header="Edit retention setting"
      onDismiss={onDone}
      footer={
        <Box float="right">
          <SpaceBetween direction="horizontal" size="xs">
            <Button variant="link" onClick={onDone}>
              Cancel
            </Button>
            <Button variant="primary" onClick={save}>
              Save
            </Button>
          </SpaceBetween>
        </Box>
      }
    >
      <FormField label="Expire events after">
        <Select selectedOption={choice} options={retentionOptions} onChange={(e) => setChoice(e.detail.selectedOption)} />
      </FormField>
    </Modal>
  );
}

function Streams({ group }: { group: string }) {
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Stream[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listStreams(region, group), [group]);
  const streams = (data ?? []).filter((s) => matches(filter, s.logStreamName));

  return (
    <>
      <Table
        header={
          <Header
            counter={`(${data?.length ?? 0})`}
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={selected.length === 0} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button onClick={() => setCreating(true)}>Create log stream</Button>
              </SpaceBetween>
            }
          >
            Log streams
          </Header>
        }
        loading={loading}
        loadingText="Loading log streams"
        items={streams}
        trackBy="logStreamName"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter filteringText={filter} filteringPlaceholder="Filter log streams" onChange={(e) => setFilter(e.detail.filteringText)} />
        }
        empty={<Empty title="No log streams" />}
        columnDefinitions={[
          {
            id: "name",
            header: "Log stream",
            cell: (s) => (
              <Link href={href(streamPath(group, s.logStreamName!))} onFollow={follow}>
                {s.logStreamName}
              </Link>
            ),
          },
          { id: "last", header: "Last event time", cell: (s) => formatTime(s.lastEventTimestamp) },
          { id: "first", header: "First event time", cell: (s) => formatTime(s.firstEventTimestamp) },
          { id: "created", header: "Creation time", cell: (s) => formatTime(s.creationTime) },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create log stream"
        label="Log stream name"
        description="No ':' or '*'."
        submitText="Create"
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          try {
            await logs(region).send(new CreateLogStreamCommand({ logGroupName: group, logStreamName: name }));
            notify("success", `Created log stream ${name}.`);
            setCreating(false);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete log streams"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const s of selected) {
              await logs(region).send(new DeleteLogStreamCommand({ logGroupName: group, logStreamName: s.logStreamName }));
            }
            notify("success", `Deleted ${selected.length} log stream${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.length} log stream{selected.length === 1 ? "" : "s"} and their events?
      </ConfirmModal>
    </>
  );
}

/** Search runs FilterLogEvents across every stream of the group. */
function Search({ group }: { group: string }) {
  const { region } = useConsole();
  const follow = useFollow();
  const [pattern, setPattern] = useState("");
  const [events, setEvents] = useState<FilteredLogEvent[]>();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const search = async () => {
    setBusy(true);
    setError("");
    try {
      const found: FilteredLogEvent[] = [];
      let token: string | undefined;
      do {
        const out = await logs(region).send(
          new FilterLogEventsCommand({ logGroupName: group, filterPattern: pattern, nextToken: token, limit: 1000 }),
        );
        found.push(...(out.events ?? []));
        token = out.nextToken;
      } while (token && found.length < 5000);
      setEvents(found);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <SpaceBetween size="m">
      <Form
        actions={
          <Button variant="primary" loading={busy} onClick={search}>
            Search
          </Button>
        }
      >
        <FormField
          label="Filter pattern"
          errorText={error}
          description='Terms, "phrases", ?alternatives, -exclusions, %regex%, or JSON such as { $.level = "error" }. Empty matches everything.'
          stretch
        >
          <Input
            value={pattern}
            placeholder='ERROR -retrying, or { $.status >= 500 }'
            onChange={(e) => setPattern(e.detail.value)}
            onKeyDown={(e) => e.detail.key === "Enter" && search()}
          />
        </FormField>
      </Form>
      {events && (
        <Table
          header={<Header counter={`(${events.length}${events.length >= 5000 ? "+" : ""})`}>Matching events</Header>}
          items={events}
          trackBy="eventId"
          wrapLines
          empty={<Empty title="No matching events" />}
          columnDefinitions={[
            { id: "time", header: "Timestamp", cell: (e) => formatTime(e.timestamp), width: 200 },
            {
              id: "stream",
              header: "Log stream",
              width: 200,
              cell: (e) => (
                <Link href={href(streamPath(group, e.logStreamName!))} onFollow={follow}>
                  {e.logStreamName}
                </Link>
              ),
            },
            { id: "message", header: "Message", cell: (e) => <Message text={e.message} /> },
          ]}
        />
      )}
    </SpaceBetween>
  );
}

/** Message shows a log message as it was written, pretty-printing JSON. */
export function Message({ text }: { text?: string }) {
  let shown = text ?? "";
  if (shown.trimStart().startsWith("{")) {
    try {
      shown = JSON.stringify(JSON.parse(shown), null, 2);
    } catch {
      // not JSON after all; show it verbatim
    }
  }
  return <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-word", fontFamily: "monospace" }}>{shown}</pre>;
}
