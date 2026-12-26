import {
  CreateTableCommand,
  DeleteTableCommand,
  DescribeTableCommand,
  ListTablesCommand,
  type AttributeDefinition,
  type KeySchemaElement,
  type ListTablesCommandOutput,
  type ScalarAttributeType,
  type TableDescription,
} from "@aws-sdk/client-dynamodb";
import Button from "@cloudscape-design/components/button";
import Form from "@cloudscape-design/components/form";
import FormField from "@cloudscape-design/components/form-field";
import Grid from "@cloudscape-design/components/grid";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Modal from "@cloudscape-design/components/modal";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";

import { dynamodb, formatBytes } from "../aws";
import { ConfirmModal, Empty, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export const tablePath = (name: string) => `/dynamodb/tables/${encodeURIComponent(name)}`;

/** keyName is the attribute a table's HASH or RANGE key is on, with its type. */
export function keyOf(t: TableDescription | undefined, role: "HASH" | "RANGE") {
  const name = t?.KeySchema?.find((k) => k.KeyType === role)?.AttributeName;
  const type = t?.AttributeDefinitions?.find((d) => d.AttributeName === name)?.AttributeType;
  return name ? { name, type: type ?? "S" } : undefined;
}

const typeLabel: Record<string, string> = { S: "String", N: "Number", B: "Binary" };
export const keyText = (k?: { name: string; type: string }) => (k ? `${k.name} (${typeLabel[k.type] ?? k.type})` : "-");

export function TableStatus({ status }: { status?: string }) {
  if (status === "ACTIVE") return <StatusIndicator type="success">Active</StatusIndicator>;
  if (status === "DELETING") return <StatusIndicator type="pending">Deleting</StatusIndicator>;
  return <StatusIndicator type="in-progress">{status ?? "-"}</StatusIndicator>;
}

async function listTables(region: string): Promise<TableDescription[]> {
  const names: string[] = [];
  let start: string | undefined;
  do {
    const page: ListTablesCommandOutput = await dynamodb(region).send(new ListTablesCommand({ ExclusiveStartTableName: start }));
    names.push(...(page.TableNames ?? []));
    start = page.LastEvaluatedTableName;
  } while (start);
  return Promise.all(
    names.map(async (n) => (await dynamodb(region).send(new DescribeTableCommand({ TableName: n }))).Table ?? { TableName: n }),
  );
}

const types = [
  { value: "S", label: "String" },
  { value: "N", label: "Number" },
  { value: "B", label: "Binary" },
];

function KeyField(props: {
  label: string;
  description: string;
  name: string;
  type: string;
  optional?: boolean;
  onName: (v: string) => void;
  onType: (v: string) => void;
}) {
  return (
    <FormField label={props.label} description={props.description} stretch>
      <Grid gridDefinition={[{ colspan: 8 }, { colspan: 4 }]}>
        <Input value={props.name} placeholder={props.optional ? "optional" : "Enter the attribute name"} onChange={(e) => props.onName(e.detail.value)} />
        <Select
          selectedOption={types.find((t) => t.value === props.type)!}
          options={types}
          onChange={(e) => props.onType(e.detail.selectedOption.value!)}
        />
      </Grid>
    </FormField>
  );
}

function CreateTableModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [name, setName] = useState("");
  const [pk, setPk] = useState("");
  const [pkType, setPkType] = useState("S");
  const [sk, setSk] = useState("");
  const [skType, setSkType] = useState("S");
  const [busy, setBusy] = useState(false);

  const create = async () => {
    setBusy(true);
    try {
      const attrs: AttributeDefinition[] = [{ AttributeName: pk, AttributeType: pkType as ScalarAttributeType }];
      const schema: KeySchemaElement[] = [{ AttributeName: pk, KeyType: "HASH" }];
      if (sk) {
        attrs.push({ AttributeName: sk, AttributeType: skType as ScalarAttributeType });
        schema.push({ AttributeName: sk, KeyType: "RANGE" });
      }
      await dynamodb(region).send(
        new CreateTableCommand({ TableName: name, AttributeDefinitions: attrs, KeySchema: schema, BillingMode: "PAY_PER_REQUEST" }),
      );
      notify("success", `Created table ${name}.`);
      setName("");
      setPk("");
      setSk("");
      onCreated();
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      visible={visible}
      onDismiss={onDismiss}
      header="Create table"
      footer={
        <SpaceBetween direction="horizontal" size="xs" alignItems="end">
          <Button variant="link" onClick={onDismiss}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} disabled={!name || !pk} onClick={create}>
            Create table
          </Button>
        </SpaceBetween>
      }
    >
      <Form>
        <SpaceBetween size="m">
          <FormField label="Table name" description="3 to 255 letters, numbers, underscores, hyphens and dots.">
            <Input value={name} placeholder="orders" onChange={(e) => setName(e.detail.value)} />
          </FormField>
          <KeyField label="Partition key" description="Part of the primary key: items are spread by its value." name={pk} type={pkType} onName={setPk} onType={setPkType} />
          <KeyField label="Sort key" description="Optional second part of the primary key: orders the items in a partition." name={sk} type={skType} optional onName={setSk} onType={setSkType} />
        </SpaceBetween>
      </Form>
    </Modal>
  );
}

export function DynamoDBTables() {
  useBreadcrumbs([{ text: "Amazon DynamoDB", path: "/dynamodb/tables" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<TableDescription[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listTables(region), []);
  const tables = (data ?? []).filter((t) => matches(filter, t.TableName)).sort((a, b) => a.TableName!.localeCompare(b.TableName!));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Key-value and document tables."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!one} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create table
                </Button>
              </SpaceBetween>
            }
          >
            Tables
          </Header>
        }
        loading={loading}
        loadingText="Loading tables"
        items={tables}
        trackBy="TableName"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter filteringText={filter} filteringPlaceholder="Find tables by name" onChange={(e) => setFilter(e.detail.filteringText)} />
        }
        empty={<Empty title="No tables">Create a table to store items.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (t) => (
              <Link href={href(tablePath(t.TableName!))} onFollow={follow}>
                {t.TableName}
              </Link>
            ),
          },
          { id: "status", header: "Status", cell: (t) => <TableStatus status={t.TableStatus} /> },
          { id: "pk", header: "Partition key", cell: (t) => keyText(keyOf(t, "HASH")) },
          { id: "sk", header: "Sort key", cell: (t) => keyText(keyOf(t, "RANGE")) },
          { id: "indexes", header: "Indexes", cell: (t) => (t.GlobalSecondaryIndexes?.length ?? 0) + (t.LocalSecondaryIndexes?.length ?? 0) },
          { id: "items", header: "Item count", cell: (t) => t.ItemCount ?? 0 },
          { id: "size", header: "Size", cell: (t) => formatBytes(t.TableSizeBytes) },
        ]}
      />
      <CreateTableModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete table"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await dynamodb(region).send(new DeleteTableCommand({ TableName: one.TableName }));
            notify("success", `Deleted table ${one.TableName}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete table <b>{one?.TableName}</b> and every item in it?
      </ConfirmModal>
    </>
  );
}
