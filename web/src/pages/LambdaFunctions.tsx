import {
  CreateFunctionCommand,
  DeleteFunctionCommand,
  ListFunctionsCommand,
  type FunctionConfiguration,
  type ListFunctionsCommandOutput,
} from "@aws-sdk/client-lambda";
import Button from "@cloudscape-design/components/button";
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
import { useEffect, useState } from "react";

import { accountId, formatBytes, formatTime, lambda } from "../aws";
import { ConfirmModal, Empty, FormModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { zip } from "../zip";

export const functionPath = (name: string) => `/lambda/functions/${encodeURIComponent(name)}`;

// The runtimes localaws runs that a function can be written for in the
// console; provided runtimes need a compiled bootstrap, so they are created
// with the CLI or an SDK instead.
export const runtimes = ["nodejs22.x", "nodejs20.x", "nodejs18.x", "python3.13", "python3.12", "python3.11", "python3.10", "python3.9"];

/** Template is a runtime's starting code, as the function's one file. */
export interface Template {
  file: string;
  handler: string;
  code: string;
}

export function template(runtime: string): Template {
  if (runtime.startsWith("python")) {
    return {
      file: "lambda_function.py",
      handler: "lambda_function.lambda_handler",
      code: `import json


def lambda_handler(event, context):
    print("event:", json.dumps(event))
    return {"statusCode": 200, "body": json.dumps("Hello from localaws")}
`,
    };
  }
  return {
    file: "index.mjs",
    handler: "index.handler",
    code: `export const handler = async (event) => {
  console.log("event:", JSON.stringify(event));
  return { statusCode: 200, body: JSON.stringify("Hello from localaws") };
};
`,
  };
}

/** packageCode zips one source file as a function package. */
export const packageCode = (file: string, code: string) => zip({ [file]: code });

/** busy is whether a function is still changing, so a page should poll it. */
export const busy = (f?: FunctionConfiguration) => f?.State === "Pending" || f?.LastUpdateStatus === "InProgress";

export function FunctionState({ f }: { f: FunctionConfiguration }) {
  switch (f.State) {
    case "Pending":
      return <StatusIndicator type="pending">Pending</StatusIndicator>;
    case "Failed":
      return <StatusIndicator type="error">Failed</StatusIndicator>;
    case "Inactive":
      return <StatusIndicator type="stopped">Inactive</StatusIndicator>;
    default:
      return f.LastUpdateStatus === "InProgress" ? (
        <StatusIndicator type="in-progress">Updating</StatusIndicator>
      ) : (
        <StatusIndicator type="success">Active</StatusIndicator>
      );
  }
}

async function listFunctions(region: string): Promise<FunctionConfiguration[]> {
  const out: FunctionConfiguration[] = [];
  let marker: string | undefined;
  do {
    const page: ListFunctionsCommandOutput = await lambda(region).send(new ListFunctionsCommand({ Marker: marker }));
    out.push(...(page.Functions ?? []));
    marker = page.NextMarker;
  } while (marker);
  return out.sort((a, b) => a.FunctionName!.localeCompare(b.FunctionName!));
}

/** usePoll reloads every two seconds while on is true. */
export function usePoll(on: boolean, reload: () => void) {
  useEffect(() => {
    if (!on) return;
    const t = setInterval(reload, 2000);
    return () => clearInterval(t);
    // reload is rebuilt each render; on says when to poll.
  }, [on]);
}

function CreateFunctionModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: (name: string) => void }) {
  const { region, notify, fail } = useConsole();
  const [name, setName] = useState("");
  const [runtime, setRuntime] = useState(runtimes[0]);
  const [code, setCode] = useState(template(runtimes[0]).code);
  const [role, setRole] = useState(`arn:aws:iam::${accountId}:role/lambda-role`);
  const t = template(runtime);
  const changeRuntime = (r: string) => {
    // Keep edited code when the language stays the same.
    if (template(r).file !== t.file || code === t.code) setCode(template(r).code);
    setRuntime(r);
  };
  return (
    <FormModal
      visible={visible}
      title="Create function"
      submitText="Create function"
      size="large"
      disabled={!name.trim()}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          await lambda(region).send(
            new CreateFunctionCommand({
              FunctionName: name.trim(),
              Runtime: runtime as never,
              Handler: t.handler,
              Role: role,
              Code: { ZipFile: packageCode(t.file, code) },
            }),
          );
          notify("success", `Created function ${name.trim()}.`);
          onCreated(name.trim());
          setName("");
        } catch (e) {
          fail(e);
        }
      }}
    >
      <FormField label="Function name" description="Letters, numbers, hyphens and underscores.">
        <Input value={name} placeholder="my-function" autoFocus onChange={(e) => setName(e.detail.value)} />
      </FormField>
      <FormField label="Runtime">
        <Select
          selectedOption={{ value: runtime, label: runtime }}
          options={runtimes.map((r) => ({ value: r, label: r }))}
          onChange={(e) => changeRuntime(e.detail.selectedOption.value!)}
        />
      </FormField>
      <FormField label={`Code (${t.file})`} description={`The handler is ${t.handler}.`} stretch>
        <Textarea value={code} rows={12} spellcheck={false} onChange={(e) => setCode(e.detail.value)} />
      </FormField>
      <FormField label="Execution role" description="localaws records it but enforces nothing.">
        <Input value={role} onChange={(e) => setRole(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}

export function DeleteFunctionModal(props: { name?: string; visible: boolean; onDismiss: () => void; onDeleted: () => void }) {
  const { region, notify, fail } = useConsole();
  return (
    <ConfirmModal
      visible={props.visible}
      title="Delete function"
      confirmText="Delete"
      onDismiss={props.onDismiss}
      onConfirm={async () => {
        try {
          await lambda(region).send(new DeleteFunctionCommand({ FunctionName: props.name }));
          notify("success", `Deleted ${props.name}.`);
          props.onDeleted();
        } catch (e) {
          fail(e);
        }
      }}
    >
      Delete <b>{props.name}</b>? Its code and configuration are discarded, and its warm environments are stopped.
    </ConfirmModal>
  );
}

export function LambdaFunctions() {
  useBreadcrumbs([{ text: "Lambda", path: "/lambda/functions" }]);
  const { region } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<FunctionConfiguration[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listFunctions(region), []);
  usePoll((data ?? []).some(busy), reload);
  const items = (data ?? []).filter((f) => matches(filter, f.FunctionName, f.Runtime, f.Description));
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Functions, run on demand in their runtime's environment."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={!one} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create function
                </Button>
              </SpaceBetween>
            }
          >
            Functions
          </Header>
        }
        loading={loading && !data}
        loadingText="Loading functions"
        items={items}
        trackBy="FunctionArn"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={<TextFilter filteringText={filter} filteringPlaceholder="Filter functions" onChange={(e) => setFilter(e.detail.filteringText)} />}
        empty={<Empty title="No functions">Create a function to see it here.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Function name",
            cell: (f) => (
              <Link href={href(functionPath(f.FunctionName!))} onFollow={follow}>
                {f.FunctionName}
              </Link>
            ),
          },
          { id: "state", header: "State", cell: (f) => <FunctionState f={f} /> },
          { id: "runtime", header: "Runtime", cell: (f) => f.Runtime ?? "-" },
          { id: "memory", header: "Memory", cell: (f) => `${f.MemorySize ?? "-"} MB` },
          { id: "size", header: "Package size", cell: (f) => formatBytes(f.CodeSize) },
          { id: "modified", header: "Last modified", cell: (f) => formatTime(f.LastModified ? Date.parse(f.LastModified) : undefined) },
        ]}
      />
      <CreateFunctionModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      <DeleteFunctionModal
        name={one?.FunctionName}
        visible={deleting}
        onDismiss={() => setDeleting(false)}
        onDeleted={() => {
          setDeleting(false);
          setSelected([]);
          reload();
        }}
      />
    </>
  );
}
