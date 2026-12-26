import {
  CreateLogGroupCommand,
  DeleteLogGroupCommand,
  DescribeLogGroupsCommand,
  PutRetentionPolicyCommand,
  type DescribeLogGroupsCommandOutput,
  type LogGroup,
} from "@aws-sdk/client-cloudwatch-logs";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import Select, { type SelectProps } from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";

import { formatBytes, formatTime, logs } from "../aws";
import { ConfirmModal, Empty, NameModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

const retentionDays = [1, 3, 5, 7, 14, 30, 60, 90, 120, 150, 180, 365, 400, 545, 731, 1096, 1827, 2192, 2557, 2922, 3288, 3653];
const neverExpire: SelectProps.Option = { label: "Never expire", value: "0" };
export const retentionOptions: SelectProps.Option[] = [
  neverExpire,
  ...retentionDays.map((d) => ({ label: d === 1 ? "1 day" : `${d} days`, value: String(d) })),
];

export const retentionText = (days?: number) => (days ? `${days} day${days === 1 ? "" : "s"}` : "Never expire");

export const groupPath = (name: string) => `/logs/groups/${encodeURIComponent(name)}`;

async function listGroups(region: string): Promise<LogGroup[]> {
  const out: LogGroup[] = [];
  let token: string | undefined;
  do {
    const page: DescribeLogGroupsCommandOutput = await logs(region).send(new DescribeLogGroupsCommand({ nextToken: token }));
    out.push(...(page.logGroups ?? []));
    token = page.nextToken;
  } while (token);
  return out;
}

export function LogGroups() {
  useBreadcrumbs([{ text: "CloudWatch Logs", path: "/logs/groups" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<LogGroup[]>([]);
  const [creating, setCreating] = useState(false);
  const [retention, setRetention] = useState<SelectProps.Option>(neverExpire);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listGroups(region), []);
  const groups = (data ?? []).filter((g) => matches(filter, g.logGroupName));

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Log groups hold the log streams that applications and services write to."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={selected.length === 0} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create log group
                </Button>
              </SpaceBetween>
            }
          >
            Log groups
          </Header>
        }
        loading={loading}
        loadingText="Loading log groups"
        items={groups}
        trackBy="logGroupName"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter filteringText={filter} filteringPlaceholder="Find log groups" onChange={(e) => setFilter(e.detail.filteringText)} />
        }
        empty={<Empty title="No log groups">Create a log group, or point an application at localaws.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Log group",
            cell: (g) => (
              <Link href={href(groupPath(g.logGroupName!))} onFollow={follow}>
                {g.logGroupName}
              </Link>
            ),
          },
          { id: "class", header: "Log class", cell: (g) => (g.logGroupClass === "INFREQUENT_ACCESS" ? "Infrequent Access" : "Standard") },
          { id: "retention", header: "Retention", cell: (g) => retentionText(g.retentionInDays) },
          { id: "filters", header: "Metric filters", cell: (g) => g.metricFilterCount ?? 0 },
          { id: "stored", header: "Stored bytes", cell: (g) => formatBytes(g.storedBytes) },
          { id: "created", header: "Creation time", cell: (g) => formatTime(g.creationTime) },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create log group"
        label="Log group name"
        description="Letters, numbers, and _ - / . #"
        placeholder="/app/api"
        submitText="Create"
        extra={
          <FormField label="Retention setting">
            <Select selectedOption={retention} options={retentionOptions} onChange={(e) => setRetention(e.detail.selectedOption)} />
          </FormField>
        }
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          try {
            await logs(region).send(new CreateLogGroupCommand({ logGroupName: name }));
            const days = Number(retention.value);
            if (days) await logs(region).send(new PutRetentionPolicyCommand({ logGroupName: name, retentionInDays: days }));
            notify("success", `Created log group ${name}.`);
            setCreating(false);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete log groups"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const g of selected) await logs(region).send(new DeleteLogGroupCommand({ logGroupName: g.logGroupName }));
            notify("success", `Deleted ${selected.length} log group${selected.length === 1 ? "" : "s"}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.length} log group{selected.length === 1 ? "" : "s"} and every log stream and event in them?
      </ConfirmModal>
    </>
  );
}
