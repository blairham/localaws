import {
  DeleteItemCommand,
  DescribeTableCommand,
  PutItemCommand,
  QueryCommand,
  ScanCommand,
  type AttributeValue,
  type KeySchemaElement,
  type TableDescription,
} from "@aws-sdk/client-dynamodb";
import { marshall, unmarshall } from "@aws-sdk/util-dynamodb";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Grid from "@cloudscape-design/components/grid";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Modal from "@cloudscape-design/components/modal";
import SegmentedControl from "@cloudscape-design/components/segmented-control";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import Textarea from "@cloudscape-design/components/textarea";
import Toggle from "@cloudscape-design/components/toggle";
import { useEffect, useState } from "react";
import { useParams } from "react-router-dom";

import { dynamodb, formatBytes, formatTime } from "../aws";
import { ConfirmModal, Empty } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { TableStatus, keyOf, keyText, tablePath } from "./DynamoDBTables";

type Item = Record<string, AttributeValue>;

function Detail({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <Box variant="awsui-key-label">{label}</Box>
      <div>{children}</div>
    </div>
  );
}

/** plain is an item as ordinary JSON; sets become arrays, since JSON has none. */
function plain(item: Item): unknown {
  return JSON.parse(
    JSON.stringify(unmarshall(item, { wrapNumbers: false }), (_, v) =>
      v instanceof Set ? [...v] : v instanceof Uint8Array ? btoa(String.fromCharCode(...v)) : typeof v === "bigint" ? v.toString() : v,
    ),
  );
}

/** cellText shows one attribute value compactly, as the console's item table does. */
function cellText(v: AttributeValue | undefined): string {
  if (!v) return "";
  if (v.S !== undefined) return v.S;
  if (v.N !== undefined) return v.N;
  if (v.BOOL !== undefined) return String(v.BOOL);
  if (v.NULL) return "null";
  if (v.B) return `<binary ${v.B.length} B>`;
  if (v.SS) return `{${v.SS.map((s) => JSON.stringify(s)).join(", ")}}`;
  if (v.NS) return `{${v.NS.join(", ")}}`;
  if (v.BS) return `<binary set of ${v.BS.length}>`;
  return JSON.stringify((plain({ v }) as { v: unknown }).v);
}

/** keyValue makes a key attribute from what was typed, by the key's type. */
function keyValue(type: string, text: string): AttributeValue {
  if (type === "N") return { N: text };
  if (type === "B") return { B: Uint8Array.from(atob(text), (c) => c.charCodeAt(0)) };
  return { S: text };
}

interface Index {
  id: string;
  label: string;
  schema: KeySchemaElement[];
}

function indexesOf(t: TableDescription): Index[] {
  return [
    { id: "", label: `Table - ${t.TableName}`, schema: t.KeySchema ?? [] },
    ...(t.GlobalSecondaryIndexes ?? []).map((i) => ({ id: i.IndexName!, label: `GSI - ${i.IndexName}`, schema: i.KeySchema ?? [] })),
    ...(t.LocalSecondaryIndexes ?? []).map((i) => ({ id: i.IndexName!, label: `LSI - ${i.IndexName}`, schema: i.KeySchema ?? [] })),
  ];
}

const sortOps = [
  { value: "=", label: "Equal to" },
  { value: "<", label: "Less than" },
  { value: "<=", label: "Less than or equal to" },
  { value: ">", label: "Greater than" },
  { value: ">=", label: "Greater than or equal to" },
  { value: "between", label: "Between" },
  { value: "begins_with", label: "Begins with" },
];

function ItemEditor(props: {
  table: TableDescription;
  item: Item | null; // null: a new item
  visible: boolean;
  onDismiss: () => void;
  onSaved: () => void;
}) {
  const { region, notify, fail } = useConsole();
  const [ddbJson, setDdbJson] = useState(false);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [opened, setOpened] = useState<Item | null | undefined>(undefined);
  const pk = keyOf(props.table, "HASH");
  const sk = keyOf(props.table, "RANGE");

  const render = (item: Item, asDdb: boolean) => JSON.stringify(asDdb ? item : plain(item), null, 2);
  const template = (): Item => {
    const t: Item = {};
    if (pk) t[pk.name] = keyValue(pk.type, pk.type === "N" ? "0" : "");
    if (sk) t[sk.name] = keyValue(sk.type, sk.type === "N" ? "0" : "");
    return t;
  };
  if (props.visible && opened !== props.item) {
    setOpened(props.item);
    setText(render(props.item ?? template(), ddbJson));
  }
  if (!props.visible && opened !== undefined) setOpened(undefined);

  const parse = (s: string, asDdb: boolean): Item => {
    const v = JSON.parse(s);
    if (typeof v !== "object" || v === null || Array.isArray(v)) throw new Error("An item is a JSON object.");
    return asDdb ? (v as Item) : marshall(v, { removeUndefinedValues: true });
  };

  const save = async () => {
    setBusy(true);
    try {
      const item = parse(text, ddbJson);
      await dynamodb(region).send(new PutItemCommand({ TableName: props.table.TableName, Item: item }));
      // Saving an item whose key was edited writes a new item; the old one goes.
      if (props.item && [pk, sk].some((k) => k && cellText(props.item![k.name]) !== cellText(item[k.name]))) {
        await dynamodb(region).send(new DeleteItemCommand({ TableName: props.table.TableName, Key: keyOfItem(props.table, props.item) }));
      }
      notify("success", props.item ? "Saved the item." : "Created the item.");
      props.onSaved();
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      visible={props.visible}
      onDismiss={props.onDismiss}
      size="large"
      header={props.item ? "Edit item" : "Create item"}
      footer={
        <SpaceBetween direction="horizontal" size="xs" alignItems="end">
          <Button variant="link" onClick={props.onDismiss}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} onClick={save}>
            {props.item ? "Save" : "Create item"}
          </Button>
        </SpaceBetween>
      }
    >
      <SpaceBetween size="s">
        <Toggle
          checked={ddbJson}
          onChange={(e) => {
            try {
              setText(render(parse(text, ddbJson), e.detail.checked));
              setDdbJson(e.detail.checked);
            } catch (err) {
              fail(err);
            }
          }}
        >
          DynamoDB JSON
        </Toggle>
        <FormField
          stretch
          description={
            ddbJson
              ? "Every value is typed: {\"S\": \"text\"}, {\"N\": \"1\"}, {\"SS\": [...]} and so on."
              : "Plain JSON. Arrays are saved as lists; use DynamoDB JSON for string, number or binary sets."
          }
        >
          <Textarea value={text} rows={18} spellcheck={false} onChange={(e) => setText(e.detail.value)} />
        </FormField>
      </SpaceBetween>
    </Modal>
  );
}

function keyOfItem(t: TableDescription, item: Item): Item {
  const key: Item = {};
  for (const k of t.KeySchema ?? []) key[k.AttributeName!] = item[k.AttributeName!];
  return key;
}

function ExploreItems({ table }: { table: TableDescription }) {
  const { region, notify, fail } = useConsole();
  const indexes = indexesOf(table);
  const [mode, setMode] = useState<"scan" | "query">("scan");
  const [index, setIndex] = useState(indexes[0]);
  const [pkText, setPkText] = useState("");
  const [op, setOp] = useState(sortOps[0]);
  const [skText, setSkText] = useState("");
  const [skText2, setSkText2] = useState("");
  const [items, setItems] = useState<Item[]>([]);
  const [next, setNext] = useState<Item | undefined>();
  const [ran, setRan] = useState(false);
  const [busy, setBusy] = useState(false);
  const [selected, setSelected] = useState<Item[]>([]);
  const [editing, setEditing] = useState<Item | null | undefined>(undefined);
  const [deleting, setDeleting] = useState(false);

  const defOf = (name?: string) => table.AttributeDefinitions?.find((d) => d.AttributeName === name)?.AttributeType ?? "S";
  const ipk = index.schema.find((k) => k.KeyType === "HASH")?.AttributeName;
  const isk = index.schema.find((k) => k.KeyType === "RANGE")?.AttributeName;

  const run = async (more: boolean) => {
    setBusy(true);
    try {
      const common = { TableName: table.TableName, IndexName: index.id || undefined, Limit: 50, ExclusiveStartKey: more ? next : undefined };
      let out;
      if (mode === "scan") {
        out = await dynamodb(region).send(new ScanCommand(common));
      } else {
        const names: Record<string, string> = { "#pk": ipk! };
        const values: Item = { ":pk": keyValue(defOf(ipk), pkText) };
        let cond = "#pk = :pk";
        if (isk && skText) {
          names["#sk"] = isk;
          values[":sk"] = keyValue(defOf(isk), skText);
          if (op.value === "between") {
            values[":sk2"] = keyValue(defOf(isk), skText2);
            cond += " AND #sk BETWEEN :sk AND :sk2";
          } else if (op.value === "begins_with") {
            cond += " AND begins_with(#sk, :sk)";
          } else {
            cond += ` AND #sk ${op.value} :sk`;
          }
        }
        out = await dynamodb(region).send(
          new QueryCommand({ ...common, KeyConditionExpression: cond, ExpressionAttributeNames: names, ExpressionAttributeValues: values }),
        );
      }
      setItems((prev) => [...(more ? prev : []), ...(out.Items ?? [])]);
      setNext(out.LastEvaluatedKey);
      setRan(true);
      if (!more) setSelected([]);
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  };

  // Open on a scan of the table, as the console does.
  useEffect(() => {
    run(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [table.TableName]);

  // Columns: the index's keys, then the table's, then every other attribute seen.
  const keys = [...new Set([ipk, isk, ...(table.KeySchema ?? []).map((k) => k.AttributeName)].filter(Boolean) as string[])];
  const others = [...new Set(items.flatMap((i) => Object.keys(i)))].filter((a) => !keys.includes(a)).sort();
  const columns = [...keys, ...others];

  return (
    <SpaceBetween size="l">
      <Container header={<Header variant="h2">Scan or query items</Header>}>
        <SpaceBetween size="m">
          <SegmentedControl
            selectedId={mode}
            options={[
              { id: "scan", text: "Scan" },
              { id: "query", text: "Query" },
            ]}
            onChange={(e) => setMode(e.detail.selectedId as "scan" | "query")}
          />
          <FormField label="Table or index">
            <Select
              selectedOption={{ value: index.id, label: index.label }}
              options={indexes.map((i) => ({ value: i.id, label: i.label }))}
              onChange={(e) => setIndex(indexes.find((i) => i.id === e.detail.selectedOption.value)!)}
            />
          </FormField>
          {mode === "query" && (
            <>
              <FormField label={`${ipk} (partition key)`}>
                <Input value={pkText} placeholder="Enter the partition key value" onChange={(e) => setPkText(e.detail.value)} />
              </FormField>
              {isk && (
                <FormField label={`${isk} (sort key)`} description="Optional.">
                  <Grid gridDefinition={op.value === "between" ? [{ colspan: 4 }, { colspan: 4 }, { colspan: 4 }] : [{ colspan: 4 }, { colspan: 8 }]}>
                    <Select selectedOption={op} options={sortOps} onChange={(e) => setOp(sortOps.find((o) => o.value === e.detail.selectedOption.value)!)} />
                    <Input value={skText} placeholder="Enter the sort key value" onChange={(e) => setSkText(e.detail.value)} />
                    {op.value === "between" && <Input value={skText2} placeholder="and" onChange={(e) => setSkText2(e.detail.value)} />}
                  </Grid>
                </FormField>
              )}
            </>
          )}
          <Button variant="primary" loading={busy} disabled={mode === "query" && !pkText} onClick={() => run(false)}>
            Run
          </Button>
        </SpaceBetween>
      </Container>
      <Table
        header={
          <Header
            counter={ran ? `(${items.length}${next ? "+" : ""})` : undefined}
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button disabled={selected.length !== 1} onClick={() => setEditing(selected[0])}>
                  Edit
                </Button>
                <Button disabled={!selected.length} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button onClick={() => setEditing(null)}>Create item</Button>
              </SpaceBetween>
            }
          >
            {ran ? "Items returned" : "Items"}
          </Header>
        }
        items={items}
        trackBy={(i) => JSON.stringify(keyOfItem(table, i))}
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        resizableColumns
        empty={<Empty title={ran ? "No items" : "Run a scan or query"}>{ran ? "Nothing matched." : "Items appear here."}</Empty>}
        columnDefinitions={columns.map((c) => ({
          id: c,
          header: keys.includes(c) ? <b>{c}</b> : c,
          cell: (i: Item) =>
            keys.includes(c) && c === keys[0] ? (
              <Button variant="inline-link" onClick={() => setEditing(i)}>
                {cellText(i[c])}
              </Button>
            ) : (
              cellText(i[c])
            ),
        }))}
        footer={
          next && (
            <Box textAlign="center">
              <Button loading={busy} onClick={() => run(true)}>
                Load more
              </Button>
            </Box>
          )
        }
      />
      <ItemEditor
        table={table}
        item={editing ?? null}
        visible={editing !== undefined}
        onDismiss={() => setEditing(undefined)}
        onSaved={() => {
          setEditing(undefined);
          if (ran) run(false);
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete items"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            for (const i of selected) {
              await dynamodb(region).send(new DeleteItemCommand({ TableName: table.TableName, Key: keyOfItem(table, i) }));
            }
            notify("success", `Deleted ${selected.length} item${selected.length === 1 ? "" : "s"}.`);
            const gone = new Set(selected);
            setItems((prev) => prev.filter((i) => !gone.has(i)));
            setSelected([]);
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete {selected.length} item{selected.length === 1 ? "" : "s"}?
      </ConfirmModal>
    </SpaceBetween>
  );
}

function Overview({ table: t }: { table: TableDescription }) {
  const indexes = [
    ...(t.GlobalSecondaryIndexes ?? []).map((i) => ({ kind: "Global", ...i })),
    ...(t.LocalSecondaryIndexes ?? []).map((i) => ({ kind: "Local", IndexStatus: "ACTIVE", ...i })),
  ];
  const k = (schema: KeySchemaElement[] | undefined, role: "HASH" | "RANGE") =>
    keyText(keyOf({ KeySchema: schema, AttributeDefinitions: t.AttributeDefinitions }, role));
  return (
    <SpaceBetween size="l">
      <Container header={<Header variant="h2">General information</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="Partition key">{keyText(keyOf(t, "HASH"))}</Detail>
          <Detail label="Sort key">{keyText(keyOf(t, "RANGE"))}</Detail>
          <Detail label="Status">
            <TableStatus status={t.TableStatus} />
          </Detail>
          <Detail label="Capacity mode">{t.BillingModeSummary?.BillingMode === "PROVISIONED" ? "Provisioned" : "On-demand"}</Detail>
          <Detail label="Item count">{t.ItemCount ?? 0}</Detail>
          <Detail label="Table size">{formatBytes(t.TableSizeBytes)}</Detail>
          <Detail label="Created">{formatTime(t.CreationDateTime)}</Detail>
          <Detail label="Stream">{t.StreamSpecification?.StreamEnabled ? t.StreamSpecification.StreamViewType : "Off"}</Detail>
          <Detail label="ARN">
            {t.TableArn ? <CopyToClipboard variant="inline" textToCopy={t.TableArn} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
        </ColumnLayout>
      </Container>
      <Table
        header={<Header counter={`(${indexes.length})`}>Indexes</Header>}
        items={indexes}
        empty={<Empty title="No indexes">This table has no secondary indexes.</Empty>}
        columnDefinitions={[
          { id: "name", header: "Name", cell: (i) => i.IndexName },
          { id: "kind", header: "Type", cell: (i) => i.kind },
          { id: "status", header: "Status", cell: (i) => <TableStatus status={i.IndexStatus} /> },
          { id: "pk", header: "Partition key", cell: (i) => k(i.KeySchema, "HASH") },
          { id: "sk", header: "Sort key", cell: (i) => k(i.KeySchema, "RANGE") },
          { id: "proj", header: "Projected attributes", cell: (i) => i.Projection?.ProjectionType ?? "-" },
        ]}
      />
    </SpaceBetween>
  );
}

export function DynamoDBTable() {
  const name = useParams().table!;
  useBreadcrumbs([
    { text: "Amazon DynamoDB", path: "/dynamodb/tables" },
    { text: name, path: tablePath(name) },
  ]);
  const { region } = useConsole();
  const [tab, setTab] = useState("items");
  const { data: t, reload } = useLoad(
    async () => (await dynamodb(region).send(new DescribeTableCommand({ TableName: name }))).Table,
    [name],
  );

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />}>
        {name}
      </Header>
      {t && (
        <Tabs
          activeTabId={tab}
          onChange={(e) => setTab(e.detail.activeTabId)}
          tabs={[
            { id: "items", label: "Explore items", content: <ExploreItems table={t} /> },
            { id: "overview", label: "Overview", content: <Overview table={t} /> },
          ]}
        />
      )}
    </SpaceBetween>
  );
}
