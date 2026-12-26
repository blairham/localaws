import {
  DescribeRuleCommand,
  DisableRuleCommand,
  EnableRuleCommand,
  ListTargetsByRuleCommand,
  PutRuleCommand,
  PutTargetsCommand,
  RemoveTargetsCommand,
  type Target,
} from "@aws-sdk/client-eventbridge";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { events, policyText } from "../aws";
import { Code, Detail, Empty, FormModal, PolicyEditor, jsonError } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { RuleState } from "./EventBus";
import { busPath, rulePath } from "./EventBuses";

/** inputOf says how a target's input is shaped. */
function inputOf(t: Target): string {
  if (t.Input) return `Constant: ${t.Input}`;
  if (t.InputPath) return `Path: ${t.InputPath}`;
  if (t.InputTransformer) return `Transformer: ${t.InputTransformer.InputTemplate}`;
  return "The whole event";
}

function AddTargetModal({ bus, rule, visible, onDismiss, onAdded }: { bus: string; rule: string; visible: boolean; onDismiss: () => void; onAdded: () => void }) {
  const { region, notify, fail } = useConsole();
  const [id, setId] = useState("");
  const [arn, setArn] = useState("");
  const [inputPath, setInputPath] = useState("");
  return (
    <FormModal
      visible={visible}
      title="Add target"
      submitText="Add"
      disabled={!id.trim() || !arn.trim().startsWith("arn:")}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          const out = await events(region).send(
            new PutTargetsCommand({
              Rule: rule,
              EventBusName: bus,
              Targets: [{ Id: id.trim(), Arn: arn.trim(), InputPath: inputPath.trim() || undefined }],
            }),
          );
          const f = out.FailedEntries?.[0];
          if (f) {
            notify("error", `${f.ErrorCode}: ${f.ErrorMessage}`);
            return;
          }
          notify("success", `Added target ${id.trim()}.`);
          setId("");
          setArn("");
          setInputPath("");
          onAdded();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Target ID" description="Unique within the rule.">
        <Input value={id} placeholder="orders-queue" autoFocus onChange={(e) => setId(e.detail.value)} />
      </FormField>
      <FormField label="Target ARN" description="An SQS queue or SNS topic in localaws.">
        <Input value={arn} placeholder="arn:aws:sqs:us-east-1:000000000000:orders" onChange={(e) => setArn(e.detail.value)} />
      </FormField>
      <FormField label="Input path" description="Optional: send only part of the event, such as $.detail.">
        <Input value={inputPath} placeholder="$.detail" onChange={(e) => setInputPath(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

export function EventRule() {
  const params = useParams();
  const bus = params.bus!;
  const name = params.rule!;
  useBreadcrumbs([
    { text: "EventBridge", path: "/events/buses" },
    { text: bus, path: busPath(bus) },
    { text: name, path: rulePath(bus, name) },
  ]);
  const { region, notify, fail } = useConsole();
  const rule = useLoad(() => events(region).send(new DescribeRuleCommand({ Name: name, EventBusName: bus })), [bus, name]);
  const targets = useLoad(
    async () => (await events(region).send(new ListTargetsByRuleCommand({ Rule: name, EventBusName: bus }))).Targets ?? [],
    [bus, name],
  );
  const [selected, setSelected] = useState<Target[]>([]);
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<string | null>(null);
  const r = rule.data;

  const toggle = async () => {
    try {
      const input = { Name: name, EventBusName: bus };
      await events(region).send(r?.State === "ENABLED" ? new DisableRuleCommand(input) : new EnableRuleCommand(input));
      rule.reload();
    } catch (e) {
      fail(e);
    }
  };

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button iconName="refresh" ariaLabel="Refresh" onClick={() => (rule.reload(), targets.reload())} />
            <Button onClick={toggle}>{r?.State === "ENABLED" ? "Disable" : "Enable"}</Button>
          </SpaceBetween>
        }
      >
        {name}
      </Header>
      <Container header={<Header variant="h2">Rule details</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Status">
            <RuleState state={r?.State} />
          </Detail>
          <Detail label="Event bus">{bus}</Detail>
          <Detail label="ARN">{r?.Arn ?? "-"}</Detail>
          <Detail label="Description">{r?.Description || "-"}</Detail>
          {r?.ScheduleExpression && <Detail label="Schedule (not fired by localaws)">{r.ScheduleExpression}</Detail>}
        </ColumnLayout>
      </Container>
      {r?.EventPattern && (
        <Container
          header={
            <Header variant="h2" actions={<Button onClick={() => setEditing(policyText(r.EventPattern))}>Edit</Button>}>
              Event pattern
            </Header>
          }
        >
          <Code text={policyText(r.EventPattern)} />
        </Container>
      )}
      <Table
        header={
          <Header
            variant="h2"
            counter={`(${targets.data?.length ?? 0})`}
            description="Matching events go to every target, up to five."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button
                  disabled={selected.length === 0}
                  onClick={async () => {
                    try {
                      await events(region).send(new RemoveTargetsCommand({ Rule: name, EventBusName: bus, Ids: selected.map((t) => t.Id!) }));
                      notify("success", `Removed ${selected.length} target(s).`);
                      setSelected([]);
                      targets.reload();
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  Remove
                </Button>
                <Button disabled={(targets.data?.length ?? 0) >= 5} onClick={() => setAdding(true)}>
                  Add target
                </Button>
              </SpaceBetween>
            }
          >
            Targets
          </Header>
        }
        loading={targets.loading && !targets.data}
        items={targets.data ?? []}
        trackBy="Id"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        empty={<Empty title="No targets">Add a queue or topic to receive matching events.</Empty>}
        columnDefinitions={[
          { id: "id", header: "ID", cell: (t) => t.Id },
          { id: "arn", header: "ARN", cell: (t) => t.Arn },
          { id: "input", header: "Input", cell: (t) => inputOf(t) },
        ]}
      />
      <AddTargetModal
        bus={bus}
        rule={name}
        visible={adding}
        onDismiss={() => setAdding(false)}
        onAdded={() => {
          setAdding(false);
          targets.reload();
        }}
      />
      <FormModal
        visible={editing !== null}
        title="Edit event pattern"
        submitText="Save"
        size="large"
        disabled={!editing || !!jsonError(editing)}
        onDismiss={() => setEditing(null)}
        onSubmit={async () => {
          try {
            // PutRule replaces the rule's settings, so the others are sent back as they are.
            await events(region).send(
              new PutRuleCommand({ Name: name, EventBusName: bus, EventPattern: editing!, State: r?.State, Description: r?.Description }),
            );
            notify("success", "Saved the event pattern.");
            setEditing(null);
            rule.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <PolicyEditor label="Event pattern" value={editing ?? ""} onChange={setEditing} />
      </FormModal>
    </SpaceBetween>
  );
}
