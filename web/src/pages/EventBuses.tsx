import {
  CreateEventBusCommand,
  DeleteEventBusCommand,
  ListEventBusesCommand,
  type EventBus,
  type ListEventBusesCommandOutput,
} from "@aws-sdk/client-eventbridge";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";

import { events, formatTime } from "../aws";
import { ConfirmModal, Empty, NameModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export const busPath = (bus: string) => `/events/buses/${encodeURIComponent(bus)}`;
export const rulePath = (bus: string, rule: string) => `${busPath(bus)}/rules/${encodeURIComponent(rule)}`;

async function listBuses(region: string): Promise<EventBus[]> {
  const out: EventBus[] = [];
  let token: string | undefined;
  do {
    const page: ListEventBusesCommandOutput = await events(region).send(new ListEventBusesCommand({ NextToken: token }));
    out.push(...(page.EventBuses ?? []));
    token = page.NextToken;
  } while (token);
  // The default bus first, as the AWS console lists it.
  return out.sort((a, b) => (a.Name === "default" ? -1 : b.Name === "default" ? 1 : a.Name!.localeCompare(b.Name!)));
}

export function EventBuses() {
  useBreadcrumbs([{ text: "EventBridge", path: "/events/buses" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<EventBus[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [description, setDescription] = useState("");
  const { data, loading, reload } = useLoad(() => listBuses(region), []);
  const items = (data ?? []).filter((b) => matches(filter, b.Name, b.Description));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Event buses receive events and route them to targets by their rules."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!one || one.Name === "default"} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create event bus
                </Button>
              </SpaceBetween>
            }
          >
            Event buses
          </Header>
        }
        loading={loading && !data}
        loadingText="Loading event buses"
        items={items}
        trackBy="Arn"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Filter event buses" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No event buses" />}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (b) => (
              <Link href={href(busPath(b.Name!))} onFollow={follow}>
                {b.Name}
              </Link>
            ),
          },
          { id: "description", header: "Description", cell: (b) => b.Description || "-" },
          { id: "arn", header: "ARN", cell: (b) => b.Arn },
          { id: "created", header: "Created", cell: (b) => formatTime(b.CreationTime) },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create event bus"
        label="Name"
        description="Letters, numbers and ._- ; it cannot be default."
        placeholder="orders"
        submitText="Create"
        extra={
          <FormField label="Description" description="Optional.">
            <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
          </FormField>
        }
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          try {
            await events(region).send(new CreateEventBusCommand({ Name: name, Description: description || undefined }));
            notify("success", `Created event bus ${name}.`);
            setCreating(false);
            setDescription("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete event bus"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await events(region).send(new DeleteEventBusCommand({ Name: one?.Name }));
            notify("success", `Deleted ${one?.Name}.`);
            setDeleting(false);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        Delete <b>{one?.Name}</b> and its rules? Events sent to it afterwards fail.
      </ConfirmModal>
    </>
  );
}
