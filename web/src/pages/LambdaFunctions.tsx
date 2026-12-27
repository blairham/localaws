import {
  CreateFunctionCommand,
  DeleteFunctionCommand,
  ListFunctionsCommand,
  type FunctionConfiguration,
  type ListFunctionsCommandOutput,
} from "@aws-sdk/client-lambda";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Textarea from "@cloudscape-design/components/textarea";
import { useEffect, useState } from "react";

import { accountId, formatBytes, formatTime, lambda } from "../aws";
import { ConfirmModal, Empty, FormModal } from "../components";
import { ResourceTable } from "../ResourceTable";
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
  const [selected, setSelected] = useState<FunctionConfiguration[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listFunctions(region), []);
  usePoll((data ?? []).some(busy), reload);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="lambda-functions"
        title="Functions"
        resourceName="function"
        description="Functions, run on demand in their runtime's environment."
        items={data}
        loading={loading}
        trackBy={(f) => f.FunctionArn!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[{ id: "delete", text: "Delete", disabled: !one }]}
        onAction={(id) => id === "delete" && setDeleting(true)}
        create={{ text: "Create function", onClick: () => setCreating(true) }}
        empty={<Empty title="No functions">Create a function to see it here.</Empty>}
        columns={[
          {
            id: "name",
            header: "Function name",
            value: (f) => f.FunctionName,
            cell: (f) => (
              <Link href={href(functionPath(f.FunctionName!))} onFollow={follow}>
                {f.FunctionName}
              </Link>
            ),
          },
          { id: "state", header: "State", value: (f) => f.State, cell: (f) => <FunctionState f={f} /> },
          { id: "runtime", header: "Runtime", value: (f) => f.Runtime, cell: (f) => f.Runtime ?? "-" },
          { id: "memory", header: "Memory", value: (f) => f.MemorySize, hidden: true, cell: (f) => `${f.MemorySize ?? "-"} MB` },
          { id: "size", header: "Package size", value: (f) => f.CodeSize, cell: (f) => formatBytes(f.CodeSize) },
          {
            id: "modified",
            header: "Last modified",
            value: (f) => (f.LastModified ? Date.parse(f.LastModified) : undefined),
            cell: (f) => formatTime(f.LastModified ? Date.parse(f.LastModified) : undefined),
          },
          { id: "description", header: "Description", value: (f) => f.Description, hidden: true, cell: (f) => f.Description || "-" },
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
