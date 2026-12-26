import {
  DeleteRuleCommand,
  DescribeEventBusCommand,
  DisableRuleCommand,
  EnableRuleCommand,
  ListRulesCommand,
  ListTargetsByRuleCommand,
  PutEventsCommand,
  PutRuleCommand,
  RemoveTargetsCommand,
  type ListRulesCommandOutput,
  type Rule,
} from "@aws-sdk/client-eventbridge";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { events, formatTime } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal, PolicyEditor, jsonError } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { busPath, rulePath } from "./EventBuses";

async function listRules(region: string, bus: string): Promise<Rule[]> {
  const out: Rule[] = [];
  let token: string | undefined;
  do {
    const page: ListRulesCommandOutput = await events(region).send(new ListRulesCommand({ EventBusName: bus, NextToken: token }));
    out.push(...(page.Rules ?? []));
    token = page.NextToken;
  } while (token);
  return out.sort((a, b) => a.Name!.localeCompare(b.Name!));
}

export function RuleState({ state }: { state?: string }) {
  return state === "ENABLED" ? (
    <StatusIndicator type="success">Enabled</StatusIndicator>
  ) : (
    <StatusIndicator type="stopped">Disabled</StatusIndicator>
  );
}

const examplePattern = `{
  "source": ["com.example.orders"],
  "detail-type": ["Order Placed"]
}`;

function CreateRuleModal({ bus, visible, onDismiss, onCreated }: { bus: string; visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [pattern, setPattern] = useState(examplePattern);
  return (
    <FormModal
      visible={visible}
      title="Create rule"
      submitText="Create rule"
      size="large"
      disabled={!name.trim() || !!jsonError(pattern)}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          await events(region).send(
            new PutRuleCommand({ Name: name.trim(), EventBusName: bus, EventPattern: pattern, Description: description || undefined }),
          );
          notify("success", `Created rule ${name.trim()}. Add targets on its page.`);
          setName("");
          onCreated();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Name">
        <Input value={name} placeholder="orders-to-queue" autoFocus onChange={(e) => setName(e.detail.value)} />
      </FormField>
      <FormField label="Description" description="Optional.">
        <Input value={description} onChange={(e) => setDescription(e.detail.value)} />
      </FormField>
      <PolicyEditor
        label="Event pattern"
        description="The events this rule matches. localaws checks the pattern as EventBridge does when the rule is saved."
        value={pattern}
        onChange={setPattern}
      />
    </FormModal>
  );
}

function SendEventsModal({ bus, visible, onDismiss }: { bus: string; visible: boolean; onDismiss: () => void }) {
  const { region, notify, fail } = useConsole();
  const [source, setSource] = useState("com.example.orders");
  const [detailType, setDetailType] = useState("Order Placed");
  const [detail, setDetail] = useState('{\n  "orderId": "o-1",\n  "total": 42\n}');
  return (
    <FormModal
      visible={visible}
      title={`Send an event to ${bus}`}
      submitText="Send"
      size="large"
      disabled={!source || !detailType || !!jsonError(detail)}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          const out = await events(region).send(
            new PutEventsCommand({ Entries: [{ EventBusName: bus, Source: source, DetailType: detailType, Detail: detail }] }),
          );
          const e = out.Entries?.[0];
          if (e?.ErrorCode) {
            notify("error", `${e.ErrorCode}: ${e.ErrorMessage}`);
            return;
          }
          notify("success", `Sent event ${e?.EventId}; it was delivered to the targets of every rule it matched.`);
          onDismiss();
        } catch (err) {
          fail(err);
        }
      }}
    >
      <FormField label="Source">
        <Input value={source} onChange={(e) => setSource(e.detail.value)} />
      </FormField>
      <FormField label="Detail type">
        <Input value={detailType} onChange={(e) => setDetailType(e.detail.value)} />
      </FormField>
      <PolicyEditor label="Detail" description="A JSON object." value={detail} onChange={setDetail} />
    </FormModal>
  );
}

export function EventBusPage() {
  const name = useParams().bus!;
  useBreadcrumbs([
    { text: "EventBridge", path: "/events/buses" },
    { text: name, path: busPath(name) },
  ]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<Rule[]>([]);
  const [creating, setCreating] = useState(false);
  const [sending, setSending] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const bus = useLoad(() => events(region).send(new DescribeEventBusCommand({ Name: name })), [name]);
  const rules = useLoad(() => listRules(region, name), [name]);
  const one = selected.length === 1 ? selected[0] : undefined;

  const setState = async (r: Rule, enable: boolean) => {
    try {
      const input = { Name: r.Name, EventBusName: name };
      await events(region).send(enable ? new EnableRuleCommand(input) : new DisableRuleCommand(input));
      notify("success", `${enable ? "Enabled" : "Disabled"} ${r.Name}.`);
      rules.reload();
    } catch (e) {
      fail(e);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <Button variant="primary" onClick={() => setSending(true)}>
            Send events
          </Button>
        }
      >
        {name}
      </Header>
      <Container header={<Header variant="h2">Event bus details</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="ARN">{bus.data?.Arn ?? "-"}</Detail>
          <Detail label="Description">{bus.data?.Description || "-"}</Detail>
          <Detail label="Created">{formatTime(bus.data?.CreationTime)}</Detail>
        </ColumnLayout>
      </Container>
      <Table
        header={
          <Header
            variant="h2"
            counter={`(${rules.data?.length ?? 0})`}
            description="Each enabled rule sends the events its pattern matches to its targets."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={rules.reload} />
                <Button disabled={!one} onClick={() => one && setState(one, one.State !== "ENABLED")}>
                  {one?.State === "ENABLED" ? "Disable" : "Enable"}
                </Button>
                <Button disabled={!one} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button onClick={() => setCreating(true)}>Create rule</Button>
              </SpaceBetween>
            }
          >
            Rules
          </Header>
        }
        loading={rules.loading && !rules.data}
        loadingText="Loading rules"
        items={rules.data ?? []}
        trackBy="Arn"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        empty={<Empty title="No rules">Create a rule to route this bus's events.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (r) => (
              <Link href={href(rulePath(name, r.Name!))} onFollow={follow}>
                {r.Name}
              </Link>
            ),
          },
          { id: "state", header: "Status", cell: (r) => <RuleState state={r.State} /> },
          { id: "type", header: "Type", cell: (r) => (r.ScheduleExpression ? `Schedule ${r.ScheduleExpression}` : "Event pattern") },
          { id: "description", header: "Description", cell: (r) => r.Description || "-" },
        ]}
      />
      <CreateRuleModal
        bus={name}
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          rules.reload();
        }}
      />
      <SendEventsModal bus={name} visible={sending} onDismiss={() => setSending(false)} />
      <ConfirmModal
        visible={deleting}
        title="Delete rule"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            // EventBridge refuses to delete a rule with targets, so remove them first.
            const targets = (await events(region).send(new ListTargetsByRuleCommand({ Rule: one.Name, EventBusName: name }))).Targets ?? [];
            if (targets.length > 0) {
              await events(region).send(new RemoveTargetsCommand({ Rule: one.Name, EventBusName: name, Ids: targets.map((t) => t.Id!) }));
            }
            await events(region).send(new DeleteRuleCommand({ Name: one.Name, EventBusName: name }));
            notify("success", `Deleted ${one.Name}.`);
            setDeleting(false);
            setSelected([]);
            rules.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        Delete <b>{one?.Name}</b> and its targets?
      </ConfirmModal>
    </SpaceBetween>
  );
}
