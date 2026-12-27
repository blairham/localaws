import {
  CreateQueueCommand,
  DeleteQueueCommand,
  GetQueueAttributesCommand,
  ListQueuesCommand,
  PurgeQueueCommand,
  type ListQueuesCommandOutput,
} from "@aws-sdk/client-sqs";
import Checkbox from "@cloudscape-design/components/checkbox";
import Link from "@cloudscape-design/components/link";
import { useState } from "react";

import { formatTime, sqs } from "../aws";
import { ConfirmModal, Empty, NameModal } from "../components";
import { ResourceTable } from "../ResourceTable";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export interface Queue {
  name: string;
  url: string;
  attributes: Record<string, string>;
}

export const queueName = (url: string) => url.slice(url.lastIndexOf("/") + 1);
export const queuePath = (name: string) => `/sqs/queues/${encodeURIComponent(name)}`;

export async function describeQueue(region: string, url: string): Promise<Queue> {
  const out = await sqs(region).send(new GetQueueAttributesCommand({ QueueUrl: url, AttributeNames: ["All"] }));
  return { name: queueName(url), url, attributes: out.Attributes ?? {} };
}

async function listQueues(region: string): Promise<Queue[]> {
  const urls: string[] = [];
  let token: string | undefined;
  do {
    const page: ListQueuesCommandOutput = await sqs(region).send(new ListQueuesCommand({ NextToken: token, MaxResults: 1000 }));
    urls.push(...(page.QueueUrls ?? []));
    token = page.NextToken;
  } while (token);
  const queues = await Promise.all(urls.map((u) => describeQueue(region, u)));
  return queues.sort((a, b) => a.name.localeCompare(b.name));
}

export const seconds = (s?: string) => (s ? new Date(Number(s) * 1000) : undefined);

export function SQSQueues() {
  useBreadcrumbs([{ text: "Amazon SQS", path: "/sqs/queues" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<Queue[]>([]);
  const [creating, setCreating] = useState(false);
  const [fifo, setFifo] = useState(false);
  const [confirm, setConfirm] = useState<"delete" | "purge" | null>(null);
  const { data, loading, reload } = useLoad(() => listQueues(region), []);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="sqs-queues"
        title="Queues"
        resourceName="queue"
        description="Message queues for decoupling the parts of an application."
        items={data}
        loading={loading}
        trackBy={(q) => q.name}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[
          { id: "purge", text: "Purge", disabled: !one },
          { id: "delete", text: "Delete", disabled: !one },
        ]}
        onAction={(id) => setConfirm(id as "delete" | "purge")}
        create={{ text: "Create queue", onClick: () => setCreating(true) }}
        empty={<Empty title="No queues">Create a queue to send and receive messages.</Empty>}
        columns={[
          {
            id: "name",
            header: "Name",
            value: (q) => q.name,
            cell: (q) => (
              <Link href={href(queuePath(q.name))} onFollow={follow}>
                {q.name}
              </Link>
            ),
          },
          { id: "type", header: "Type", value: (q) => (q.attributes.FifoQueue === "true" ? "FIFO" : "Standard"), cell: (q) => (q.attributes.FifoQueue === "true" ? "FIFO" : "Standard") },
          { id: "created", header: "Created", value: (q) => Number(q.attributes.CreatedTimestamp ?? 0), cell: (q) => formatTime(seconds(q.attributes.CreatedTimestamp)) },
          { id: "available", header: "Messages available", value: (q) => Number(q.attributes.ApproximateNumberOfMessages ?? 0), cell: (q) => q.attributes.ApproximateNumberOfMessages ?? "0" },
          { id: "flight", header: "Messages in flight", value: (q) => Number(q.attributes.ApproximateNumberOfMessagesNotVisible ?? 0), cell: (q) => q.attributes.ApproximateNumberOfMessagesNotVisible ?? "0" },
          { id: "delayed", header: "Messages delayed", value: (q) => Number(q.attributes.ApproximateNumberOfMessagesDelayed ?? 0), hidden: true, cell: (q) => q.attributes.ApproximateNumberOfMessagesDelayed ?? "0" },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create queue"
        label="Name"
        description={fifo ? "A FIFO queue's name ends in .fifo; it is added if missing." : "Letters, numbers, hyphens and underscores."}
        placeholder={fifo ? "orders.fifo" : "orders"}
        submitText="Create queue"
        extra={
          <Checkbox checked={fifo} onChange={(e) => setFifo(e.detail.checked)} description="Ordered, exactly-once processing.">
            FIFO queue
          </Checkbox>
        }
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          const full = fifo && !name.endsWith(".fifo") ? `${name}.fifo` : name;
          try {
            await sqs(region).send(
              new CreateQueueCommand({ QueueName: full, Attributes: fifo ? { FifoQueue: "true" } : undefined }),
            );
            notify("success", `Created queue ${full}.`);
            setCreating(false);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={confirm !== null}
        title={confirm === "purge" ? "Purge queue" : "Delete queue"}
        confirmText={confirm === "purge" ? "Purge" : "Delete"}
        onDismiss={() => setConfirm(null)}
        onConfirm={async () => {
          if (!one) return;
          try {
            if (confirm === "purge") {
              await sqs(region).send(new PurgeQueueCommand({ QueueUrl: one.url }));
              notify("success", `Purged ${one.name}.`);
            } else {
              await sqs(region).send(new DeleteQueueCommand({ QueueUrl: one.url }));
              notify("success", `Deleted ${one.name}.`);
              setSelected([]);
            }
            reload();
          } catch (e) {
            fail(e);
          }
          setConfirm(null);
        }}
      >
        {confirm === "purge" ? (
          <>
            Delete every message in <b>{one?.name}</b>?
          </>
        ) : (
          <>
            Delete queue <b>{one?.name}</b> and its messages?
          </>
        )}
      </ConfirmModal>
    </>
  );
}
