import {
  CreateLogGroupCommand,
  DeleteLogGroupCommand,
  DescribeLogGroupsCommand,
  PutRetentionPolicyCommand,
  type DescribeLogGroupsCommandOutput,
  type LogGroup,
} from "@aws-sdk/client-cloudwatch-logs";
import FormField from "@cloudscape-design/components/form-field";
import Link from "@cloudscape-design/components/link";
import Select, { type SelectProps } from "@cloudscape-design/components/select";
import { useState } from "react";

import { formatBytes, formatTime, logs } from "../aws";
import { ConfirmModal, Empty, NameModal } from "../components";
import { ResourceTable } from "../ResourceTable";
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
  const [selected, setSelected] = useState<LogGroup[]>([]);
  const [creating, setCreating] = useState(false);
  const [retention, setRetention] = useState<SelectProps.Option>(neverExpire);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listGroups(region), []);

  return (
    <>
      <ResourceTable
        id="logs-groups"
        title="Log groups"
        resourceName="log group"
        description="Log groups hold the log streams that applications and services write to."
        items={data}
        loading={loading}
        trackBy={(g) => g.logGroupName!}
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[{ id: "delete", text: "Delete", disabled: selected.length === 0 }]}
        onAction={(id) => id === "delete" && setDeleting(true)}
        create={{ text: "Create log group", onClick: () => setCreating(true) }}
        empty={<Empty title="No log groups">Create a log group, or point an application at localaws.</Empty>}
        columns={[
          {
            id: "name",
            header: "Log group",
            value: (g) => g.logGroupName,
            cell: (g) => (
              <Link href={href(groupPath(g.logGroupName!))} onFollow={follow}>
                {g.logGroupName}
              </Link>
            ),
          },
          {
            id: "class",
            header: "Log class",
            value: (g) => (g.logGroupClass === "INFREQUENT_ACCESS" ? "Infrequent Access" : "Standard"),
            cell: (g) => (g.logGroupClass === "INFREQUENT_ACCESS" ? "Infrequent Access" : "Standard"),
          },
          { id: "retention", header: "Retention", value: (g) => g.retentionInDays ?? 0, cell: (g) => retentionText(g.retentionInDays) },
          { id: "filters", header: "Metric filters", value: (g) => g.metricFilterCount ?? 0, hidden: true, cell: (g) => g.metricFilterCount ?? 0 },
          { id: "stored", header: "Stored bytes", value: (g) => g.storedBytes ?? 0, cell: (g) => formatBytes(g.storedBytes) },
          { id: "created", header: "Creation time", value: (g) => g.creationTime, cell: (g) => formatTime(g.creationTime) },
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
