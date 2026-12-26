import {
  DeleteMessageBatchCommand,
  GetQueueUrlCommand,
  ReceiveMessageCommand,
  SendMessageCommand,
  type Message,
} from "@aws-sdk/client-sqs";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Form from "@cloudscape-design/components/form";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Textarea from "@cloudscape-design/components/textarea";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { formatTime, sqs } from "../aws";
import { Empty } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { Message as Body } from "./LogGroup";
import { describeQueue, queuePath, seconds } from "./SQSQueues";

function Detail({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <Box variant="awsui-key-label">{label}</Box>
      <div>{children}</div>
    </div>
  );
}

/**
 * SQSQueue is a queue's details with "send and receive messages", as the
 * console has it: send a message, poll for messages (which makes them
 * invisible for the visibility timeout, as any consumer would), and delete
 * the ones received.
 */
export function SQSQueue() {
  const name = useParams().queue!;
  useBreadcrumbs([
    { text: "Amazon SQS", path: "/sqs/queues" },
    { text: name, path: queuePath(name) },
  ]);
  const { region, notify, fail } = useConsole();
  const details = useLoad(async () => {
    const { QueueUrl } = await sqs(region).send(new GetQueueUrlCommand({ QueueName: name }));
    return describeQueue(region, QueueUrl!);
  }, [name]);
  const q = details.data;
  const a = q?.attributes ?? {};
  const fifo = a.FifoQueue === "true";

  const [body, setBody] = useState("");
  const [group, setGroup] = useState("");
  const [delay, setDelay] = useState("0");
  const [sending, setSending] = useState(false);
  const [polling, setPolling] = useState(false);
  const [received, setReceived] = useState<Message[]>([]);
  const [selected, setSelected] = useState<Message[]>([]);

  const send = async () => {
    if (!q) return;
    setSending(true);
    try {
      const out = await sqs(region).send(
        new SendMessageCommand({
          QueueUrl: q.url,
          MessageBody: body,
          DelaySeconds: fifo ? undefined : Number(delay) || undefined,
          MessageGroupId: fifo ? group || "default" : undefined,
          MessageDeduplicationId: fifo && a.ContentBasedDeduplication !== "true" ? crypto.randomUUID() : undefined,
        }),
      );
      notify("success", `Sent message ${out.MessageId}.`);
      setBody("");
      details.reload();
    } catch (e) {
      fail(e);
    } finally {
      setSending(false);
    }
  };

  const poll = async () => {
    if (!q) return;
    setPolling(true);
    try {
      const out = await sqs(region).send(
        new ReceiveMessageCommand({
          QueueUrl: q.url,
          MaxNumberOfMessages: 10,
          WaitTimeSeconds: 2,
          MessageSystemAttributeNames: ["All"],
          MessageAttributeNames: ["All"],
        }),
      );
      const got = out.Messages ?? [];
      setReceived((r) => [...got, ...r.filter((m) => !got.some((g) => g.MessageId === m.MessageId))]);
      if (!got.length) notify("info", "No messages available right now.");
      details.reload();
    } catch (e) {
      fail(e);
    } finally {
      setPolling(false);
    }
  };

  const remove = async () => {
    if (!q || !selected.length) return;
    try {
      const out = await sqs(region).send(
        new DeleteMessageBatchCommand({
          QueueUrl: q.url,
          Entries: selected.map((m, i) => ({ Id: String(i), ReceiptHandle: m.ReceiptHandle })),
        }),
      );
      if (out.Failed?.length) fail(new Error(`${out.Failed.length} could not be deleted: ${out.Failed[0].Message}`));
      const gone = new Set(selected.map((m) => m.MessageId));
      setReceived((r) => r.filter((m) => !gone.has(m.MessageId)));
      setSelected([]);
      notify("success", `Deleted ${out.Successful?.length ?? 0} message${out.Successful?.length === 1 ? "" : "s"}.`);
      details.reload();
    } catch (e) {
      fail(e);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button iconName="refresh" ariaLabel="Refresh" onClick={details.reload} />}>
        {name}
      </Header>
      <Container header={<Header variant="h2">Details</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="Type">{fifo ? "FIFO" : "Standard"}</Detail>
          <Detail label="Messages available">{a.ApproximateNumberOfMessages ?? "-"}</Detail>
          <Detail label="Messages in flight">{a.ApproximateNumberOfMessagesNotVisible ?? "-"}</Detail>
          <Detail label="Messages delayed">{a.ApproximateNumberOfMessagesDelayed ?? "-"}</Detail>
          <Detail label="Visibility timeout">{a.VisibilityTimeout ? `${a.VisibilityTimeout} s` : "-"}</Detail>
          <Detail label="Retention period">
            {a.MessageRetentionPeriod ? `${Math.round(Number(a.MessageRetentionPeriod) / 86400)} days` : "-"}
          </Detail>
          <Detail label="Maximum message size">{a.MaximumMessageSize ? `${Number(a.MaximumMessageSize) / 1024} KiB` : "-"}</Detail>
          <Detail label="Created">{formatTime(seconds(a.CreatedTimestamp))}</Detail>
          <Detail label="URL">{q ? <CopyToClipboard variant="inline" textToCopy={q.url} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}</Detail>
          <Detail label="ARN">
            {a.QueueArn ? <CopyToClipboard variant="inline" textToCopy={a.QueueArn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
          {a.RedrivePolicy && <Detail label="Dead-letter queue">{JSON.parse(a.RedrivePolicy).deadLetterTargetArn}</Detail>}
        </ColumnLayout>
      </Container>
      <Container header={<Header variant="h2">Send message</Header>}>
        <Form
          actions={
            <Button variant="primary" loading={sending} disabled={!body} onClick={send}>
              Send message
            </Button>
          }
        >
          <SpaceBetween size="m">
            <FormField label="Message body" stretch>
              <Textarea value={body} rows={4} placeholder='{"orderId": 42}' onChange={(e) => setBody(e.detail.value)} />
            </FormField>
            {fifo ? (
              <FormField label="Message group ID" description="Messages in a group are delivered in order.">
                <Input value={group} placeholder="default" onChange={(e) => setGroup(e.detail.value)} />
              </FormField>
            ) : (
              <FormField label="Delivery delay (seconds)" description="0 to 900.">
                <Input type="number" value={delay} onChange={(e) => setDelay(e.detail.value)} />
              </FormField>
            )}
          </SpaceBetween>
        </Form>
      </Container>
      <Table
        header={
          <Header
            counter={`(${received.length})`}
            description="Polling receives up to 10 messages and hides them from other consumers for the visibility timeout. Delete the ones you have handled."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button disabled={!selected.length} onClick={remove}>
                  Delete
                </Button>
                <Button variant="primary" loading={polling} onClick={poll}>
                  Poll for messages
                </Button>
              </SpaceBetween>
            }
          >
            Received messages
          </Header>
        }
        items={received}
        trackBy="MessageId"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        wrapLines
        empty={<Empty title="No messages received">Poll for messages to receive them.</Empty>}
        columnDefinitions={[
          { id: "id", header: "ID", cell: (m) => m.MessageId, width: 300 },
          {
            id: "sent",
            header: "Sent",
            width: 200,
            cell: (m) => formatTime(m.Attributes?.SentTimestamp ? Number(m.Attributes.SentTimestamp) : undefined),
          },
          { id: "count", header: "Receive count", width: 140, cell: (m) => m.Attributes?.ApproximateReceiveCount ?? "-" },
          { id: "body", header: "Body", cell: (m) => <Body text={m.Body} /> },
        ]}
      />
    </SpaceBetween>
  );
}
