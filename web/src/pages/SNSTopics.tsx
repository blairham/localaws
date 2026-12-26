import {
  CreateTopicCommand,
  DeleteTopicCommand,
  GetTopicAttributesCommand,
  ListSubscriptionsByTopicCommand,
  ListTopicsCommand,
  PublishCommand,
  SubscribeCommand,
  UnsubscribeCommand,
  type ListSubscriptionsByTopicCommandOutput,
  type ListTopicsCommandOutput,
  type Subscription,
} from "@aws-sdk/client-sns";
import { ListQueuesCommand } from "@aws-sdk/client-sqs";
import Button from "@cloudscape-design/components/button";
import Checkbox from "@cloudscape-design/components/checkbox";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Form from "@cloudscape-design/components/form";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import Textarea from "@cloudscape-design/components/textarea";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { accountId, sns, sqs } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal, NameModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { queueName, queuePath } from "./SQSQueues";

export const topicName = (arn: string) => arn.slice(arn.lastIndexOf(":") + 1);
export const topicPath = (name: string) => `/sns/topics/${encodeURIComponent(name)}`;
const topicArn = (region: string, name: string) => `arn:aws:sns:${region}:${accountId}:${name}`;

async function listTopics(region: string): Promise<string[]> {
  const out: string[] = [];
  let token: string | undefined;
  do {
    const page: ListTopicsCommandOutput = await sns(region).send(new ListTopicsCommand({ NextToken: token }));
    out.push(...(page.Topics ?? []).map((t) => t.TopicArn!));
    token = page.NextToken;
  } while (token);
  return out.sort((a, b) => topicName(a).localeCompare(topicName(b)));
}

async function listSubscriptions(region: string, arn: string): Promise<Subscription[]> {
  const out: Subscription[] = [];
  let token: string | undefined;
  do {
    const page: ListSubscriptionsByTopicCommandOutput = await sns(region).send(new ListSubscriptionsByTopicCommand({ TopicArn: arn, NextToken: token }));
    out.push(...(page.Subscriptions ?? []));
    token = page.NextToken;
  } while (token);
  return out;
}

export function SNSTopics() {
  useBreadcrumbs([{ text: "Simple Notification Service", path: "/sns/topics" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<string[]>([]);
  const [creating, setCreating] = useState(false);
  const [fifo, setFifo] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listTopics(region), []);
  const topics = (data ?? []).filter((t) => matches(filter, t));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Topics fan messages out to queues and HTTP endpoints."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!one} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create topic
                </Button>
              </SpaceBetween>
            }
          >
            Topics
          </Header>
        }
        loading={loading}
        items={topics.map((arn) => ({ arn }))}
        trackBy="arn"
        selectionType="single"
        selectedItems={selected.map((arn) => ({ arn }))}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems.map((i) => i.arn))}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Search topics" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No topics">Create a topic to publish messages to subscribers.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (t) => (
              <Link href={href(topicPath(topicName(t.arn)))} onFollow={follow}>
                {topicName(t.arn)}
              </Link>
            ),
          },
          { id: "type", header: "Type", cell: (t) => (t.arn.endsWith(".fifo") ? "FIFO" : "Standard") },
          { id: "arn", header: "ARN", cell: (t) => t.arn },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create topic"
        label="Name"
        description={fifo ? "A FIFO topic's name ends in .fifo; it is added if missing." : "Letters, numbers, hyphens and underscores."}
        placeholder={fifo ? "orders.fifo" : "orders"}
        submitText="Create topic"
        extra={
          <Checkbox checked={fifo} onChange={(e) => setFifo(e.detail.checked)} description="Ordered delivery to FIFO queues.">
            FIFO topic
          </Checkbox>
        }
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          const full = fifo && !name.endsWith(".fifo") ? `${name}.fifo` : name;
          try {
            await sns(region).send(new CreateTopicCommand({ Name: full, Attributes: fifo ? { FifoTopic: "true" } : undefined }));
            notify("success", `Created topic ${full}.`);
            setCreating(false);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete topic"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await sns(region).send(new DeleteTopicCommand({ TopicArn: one }));
            notify("success", `Deleted topic ${topicName(one)}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete topic <b>{one && topicName(one)}</b> and its subscriptions?
      </ConfirmModal>
    </>
  );
}

const protocols = [
  { value: "sqs", label: "Amazon SQS", hint: "Delivered to the queue in localaws." },
  { value: "http", label: "HTTP", hint: "POSTed to the URL, as SNS does; the endpoint must confirm the subscription." },
  { value: "https", label: "HTTPS", hint: "POSTed to the URL, as SNS does; the endpoint must confirm the subscription." },
  { value: "lambda", label: "AWS Lambda", hint: "Recorded; localaws has no Lambda to deliver to yet." },
  { value: "email", label: "Email", hint: "Recorded; localaws sends no email." },
];

function SubscribeModal(props: { topic: string; fifo: boolean; visible: boolean; onDismiss: () => void; onDone: () => void }) {
  const { region, notify, fail } = useConsole();
  const [protocol, setProtocol] = useState(protocols[0]);
  const [endpoint, setEndpoint] = useState("");
  const [raw, setRaw] = useState(false);
  const [filterPolicy, setFilterPolicy] = useState("");
  const queues = useLoad(async () => (await sqs(region).send(new ListQueuesCommand({}))).QueueUrls ?? [], [props.visible]);
  const queueArn = (url: string) => `arn:aws:sqs:${region}:${accountId}:${queueName(url)}`;
  return (
    <FormModal
      visible={props.visible}
      title="Create subscription"
      submitText="Create subscription"
      size="large"
      disabled={!endpoint}
      onDismiss={props.onDismiss}
      onSubmit={async () => {
        try {
          const attrs: Record<string, string> = {};
          if (raw) attrs.RawMessageDelivery = "true";
          if (filterPolicy.trim()) attrs.FilterPolicy = filterPolicy;
          await sns(region).send(
            new SubscribeCommand({ TopicArn: props.topic, Protocol: protocol.value, Endpoint: endpoint, Attributes: attrs, ReturnSubscriptionArn: true }),
          );
          notify("success", `Subscribed ${endpoint}.`);
          setEndpoint("");
          setFilterPolicy("");
          props.onDone();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Protocol" description={protocol.hint}>
        <Select
          selectedOption={protocol}
          options={protocols}
          onChange={(e) => {
            setProtocol(protocols.find((p) => p.value === e.detail.selectedOption.value)!);
            setEndpoint("");
          }}
        />
      </FormField>
      {protocol.value === "sqs" ? (
        <FormField label="Queue" description={props.fifo ? "A FIFO topic delivers only to FIFO queues." : undefined}>
          <Select
            selectedOption={endpoint ? { value: endpoint, label: endpoint.slice(endpoint.lastIndexOf(":") + 1) } : null}
            placeholder={queues.data?.length ? "Choose a queue" : "No queues: create one in SQS first"}
            options={(queues.data ?? [])
              .filter((u) => !props.fifo || u.endsWith(".fifo"))
              .map((u) => ({ value: queueArn(u), label: queueName(u), description: queueArn(u) }))}
            onChange={(e) => setEndpoint(e.detail.selectedOption.value!)}
          />
        </FormField>
      ) : (
        <FormField label="Endpoint">
          <Input
            value={endpoint}
            placeholder={protocol.value.startsWith("http") ? "https://example.test/hook" : protocol.value === "email" ? "dev@example.test" : "arn:aws:lambda:..."}
            onChange={(e) => setEndpoint(e.detail.value)}
          />
        </FormField>
      )}
      {(protocol.value === "sqs" || protocol.value.startsWith("http")) && (
        <Checkbox checked={raw} onChange={(e) => setRaw(e.detail.checked)} description="Deliver the message body alone, without the SNS JSON envelope.">
          Raw message delivery
        </Checkbox>
      )}
      <FormField label="Filter policy" description='Optional JSON; only matching messages are delivered, such as {"type": ["order"]}.' stretch>
        <Textarea value={filterPolicy} rows={4} spellcheck={false} onChange={(e) => setFilterPolicy(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

function SubStatus({ arn }: { arn?: string }) {
  return arn === "PendingConfirmation" ? (
    <StatusIndicator type="pending">Pending confirmation</StatusIndicator>
  ) : (
    <StatusIndicator type="success">Confirmed</StatusIndicator>
  );
}

export function SNSTopic() {
  const name = useParams().topic!;
  useBreadcrumbs([
    { text: "Simple Notification Service", path: "/sns/topics" },
    { text: name, path: topicPath(name) },
  ]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const navigate = useNavigate();
  const arn = topicArn(region, name);
  const fifo = name.endsWith(".fifo");
  const attrs = useLoad(async () => (await sns(region).send(new GetTopicAttributesCommand({ TopicArn: arn }))).Attributes ?? {}, [arn]);
  const subs = useLoad(() => listSubscriptions(region, arn), [arn]);
  const [selected, setSelected] = useState<Subscription[]>([]);
  const [subscribing, setSubscribing] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [subject, setSubject] = useState("");
  const [message, setMessage] = useState("");
  const [group, setGroup] = useState("");
  const [attrName, setAttrName] = useState("");
  const [attrValue, setAttrValue] = useState("");
  const [publishing, setPublishing] = useState(false);
  const a = attrs.data ?? {};

  const publish = async () => {
    setPublishing(true);
    try {
      const out = await sns(region).send(
        new PublishCommand({
          TopicArn: arn,
          Message: message,
          Subject: subject || undefined,
          MessageGroupId: fifo ? group || "default" : undefined,
          MessageDeduplicationId: fifo && a.ContentBasedDeduplication !== "true" ? crypto.randomUUID() : undefined,
          MessageAttributes: attrName ? { [attrName]: { DataType: "String", StringValue: attrValue } } : undefined,
        }),
      );
      notify("success", `Published message ${out.MessageId}.`);
      setMessage("");
    } catch (e) {
      fail(e);
    } finally {
      setPublishing(false);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button onClick={() => setDeleting(true)}>Delete</Button>}>
        {name}
      </Header>
      <Container header={<Header variant="h2">Details</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Type">{fifo ? "FIFO" : "Standard"}</Detail>
          <Detail label="Display name">{a.DisplayName || "-"}</Detail>
          <Detail label="Subscriptions">
            {a.SubscriptionsConfirmed ?? "0"} confirmed, {a.SubscriptionsPending ?? "0"} pending
          </Detail>
          <Detail label="ARN">
            <CopyToClipboard variant="inline" textToCopy={arn} copySuccessText="Copied" copyErrorText="Could not copy" />
          </Detail>
          {fifo && <Detail label="Content-based deduplication">{a.ContentBasedDeduplication === "true" ? "Enabled" : "Disabled"}</Detail>}
        </ColumnLayout>
      </Container>
      <Table
        header={
          <Header
            counter={`(${subs.data?.length ?? 0})`}
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={subs.reload} />
                <Button
                  disabled={!selected.length || selected.some((s) => s.SubscriptionArn === "PendingConfirmation")}
                  onClick={async () => {
                    try {
                      for (const s of selected) await sns(region).send(new UnsubscribeCommand({ SubscriptionArn: s.SubscriptionArn }));
                      notify("success", `Deleted ${selected.length} subscription${selected.length === 1 ? "" : "s"}.`);
                      setSelected([]);
                      subs.reload();
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setSubscribing(true)}>
                  Create subscription
                </Button>
              </SpaceBetween>
            }
          >
            Subscriptions
          </Header>
        }
        loading={subs.loading}
        items={subs.data ?? []}
        trackBy={(s) => `${s.Protocol}|${s.Endpoint}|${s.SubscriptionArn}`}
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        empty={<Empty title="No subscriptions">Subscribe a queue or an HTTP endpoint to receive what is published here.</Empty>}
        columnDefinitions={[
          { id: "protocol", header: "Protocol", width: 110, cell: (s) => s.Protocol },
          {
            id: "endpoint",
            header: "Endpoint",
            cell: (s) =>
              s.Protocol === "sqs" ? (
                <Link href={href(queuePath(topicName(s.Endpoint!)))} onFollow={follow}>
                  {s.Endpoint}
                </Link>
              ) : (
                s.Endpoint
              ),
          },
          { id: "status", header: "Status", width: 200, cell: (s) => <SubStatus arn={s.SubscriptionArn} /> },
        ]}
      />
      <Container header={<Header variant="h2">Publish message</Header>}>
        <Form
          actions={
            <Button variant="primary" loading={publishing} disabled={!message} onClick={publish}>
              Publish message
            </Button>
          }
        >
          <SpaceBetween size="m">
            <FormField label="Subject" description="Optional; appears in the envelope and in email.">
              <Input value={subject} onChange={(e) => setSubject(e.detail.value)} />
            </FormField>
            {fifo && (
              <FormField label="Message group ID">
                <Input value={group} placeholder="default" onChange={(e) => setGroup(e.detail.value)} />
              </FormField>
            )}
            <FormField label="Message body" stretch>
              <Textarea value={message} rows={5} placeholder='{"type": "order", "id": 42}' onChange={(e) => setMessage(e.detail.value)} />
            </FormField>
            <FormField label="Message attribute" description="Optional; a string attribute that filter policies can match on.">
              <SpaceBetween direction="horizontal" size="xs">
                <Input value={attrName} placeholder="Name" onChange={(e) => setAttrName(e.detail.value)} />
                <Input value={attrValue} placeholder="Value" onChange={(e) => setAttrValue(e.detail.value)} />
              </SpaceBetween>
            </FormField>
          </SpaceBetween>
        </Form>
      </Container>
      <SubscribeModal
        topic={arn}
        fifo={fifo}
        visible={subscribing}
        onDismiss={() => setSubscribing(false)}
        onDone={() => {
          setSubscribing(false);
          subs.reload();
          attrs.reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete topic"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await sns(region).send(new DeleteTopicCommand({ TopicArn: arn }));
            notify("success", `Deleted topic ${name}.`);
            navigate("/sns/topics");
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete topic <b>{name}</b> and its subscriptions?
      </ConfirmModal>
    </SpaceBetween>
  );
}
