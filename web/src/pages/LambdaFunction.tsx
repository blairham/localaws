import { GetFunctionCommand, InvokeCommand, UpdateFunctionCodeCommand, type FunctionConfiguration } from "@aws-sdk/client-lambda";
import Alert from "@cloudscape-design/components/alert";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import Textarea from "@cloudscape-design/components/textarea";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { formatBytes, formatTime, lambda } from "../aws";
import { Code, Detail, Empty, jsonError } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { DeleteFunctionModal, FunctionState, busy, functionPath, packageCode, template, usePoll } from "./LambdaFunctions";

/** Result is one invocation as the console shows it. */
interface Result {
  status?: number;
  functionError?: string;
  payload: string;
  log: string;
  ms: number;
}

const text = new TextDecoder();

function decodeLog(b64?: string): string {
  if (!b64) return "";
  const bin = atob(b64);
  return text.decode(Uint8Array.from(bin, (c) => c.charCodeAt(0)));
}

function pretty(s: string): string {
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}

function TestTab({ f }: { f: FunctionConfiguration }) {
  const { region, fail } = useConsole();
  const [event, setEvent] = useState('{\n  "key": "value"\n}');
  const [running, setRunning] = useState(false);
  const [result, setResult] = useState<Result>();
  const err = event.trim() ? jsonError(event) : undefined;
  const invoke = async () => {
    setRunning(true);
    const start = performance.now();
    try {
      const out = await lambda(region).send(
        new InvokeCommand({ FunctionName: f.FunctionName, Payload: new TextEncoder().encode(event.trim() || "{}"), LogType: "Tail" }),
      );
      setResult({
        status: out.StatusCode,
        functionError: out.FunctionError,
        payload: out.Payload ? text.decode(out.Payload) : "",
        log: decodeLog(out.LogResult),
        ms: Math.round(performance.now() - start),
      });
    } catch (e) {
      fail(e);
    } finally {
      setRunning(false);
    }
  };
  return (
    <SpaceBetween size="l">
      <Container
        header={
          <Header
            variant="h2"
            description="Invoke the function with an event and see what it returned and logged."
            actions={
              <Button variant="primary" loading={running} disabled={!!err || f.State !== "Active"} onClick={invoke}>
                Test
              </Button>
            }
          >
            Test event
          </Header>
        }
      >
        <FormField errorText={err} stretch>
          <Textarea value={event} rows={8} spellcheck={false} onChange={(e) => setEvent(e.detail.value)} />
        </FormField>
      </Container>
      {result && (
        <Container
          header={
            <Header variant="h2" description={`${result.ms} ms round trip, status ${result.status ?? "-"}`}>
              {result.functionError ? (
                <StatusIndicator type="error">Function error ({result.functionError})</StatusIndicator>
              ) : (
                <StatusIndicator type="success">Succeeded</StatusIndicator>
              )}
            </Header>
          }
        >
          <SpaceBetween size="m">
            <div>
              <Box variant="awsui-key-label">Response</Box>
              <Code text={pretty(result.payload)} />
            </div>
            <div>
              <Box variant="awsui-key-label">Log output (the last 4 KB)</Box>
              <Code text={result.log || "(nothing logged)"} />
            </div>
          </SpaceBetween>
        </Container>
      )}
    </SpaceBetween>
  );
}

function CodeTab({ f, onSaved }: { f: FunctionConfiguration; onSaved: () => void }) {
  const { region, notify, fail } = useConsole();
  const t = template(f.Runtime ?? "");
  const [code, setCode] = useState(t.code);
  const [saving, setSaving] = useState(false);
  const scriptable = !!f.Runtime && !f.Runtime.startsWith("provided");
  if (!scriptable) {
    return <Alert>This function runs a compiled bootstrap; update its package with the CLI or an SDK.</Alert>;
  }
  return (
    <Container
      header={
        <Header
          variant="h2"
          description={`Replaces the whole package with one file, ${t.file}, whose handler is ${t.handler}. Lambda does not hand a package back, so this starts from the runtime's template.`}
          actions={
            <Button
              variant="primary"
              loading={saving}
              onClick={async () => {
                setSaving(true);
                try {
                  await lambda(region).send(
                    new UpdateFunctionCodeCommand({ FunctionName: f.FunctionName, ZipFile: packageCode(t.file, code) }),
                  );
                  notify("success", `Deployed new code to ${f.FunctionName}.`);
                  onSaved();
                } catch (e) {
                  fail(e);
                } finally {
                  setSaving(false);
                }
              }}
            >
              Deploy
            </Button>
          }
        >
          Code source
        </Header>
      }
    >
      <SpaceBetween size="s">
        {f.Handler !== t.handler && (
          <Alert type="warning">
            The function's handler is {f.Handler}, not {t.handler}; deploying this file will not change the handler.
          </Alert>
        )}
        <Textarea value={code} rows={16} spellcheck={false} onChange={(e) => setCode(e.detail.value)} />
      </SpaceBetween>
    </Container>
  );
}

function ConfigurationTab({ f }: { f: FunctionConfiguration }) {
  const env = Object.entries(f.Environment?.Variables ?? {}).map(([key, value]) => ({ key, value }));
  return (
    <SpaceBetween size="l">
      <Container header={<Header variant="h2">General configuration</Header>}>
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Memory">{f.MemorySize} MB</Detail>
          <Detail label="Timeout">{f.Timeout} seconds</Detail>
          <Detail label="Execution role">{f.Role}</Detail>
          <Detail label="Handler">{f.Handler || "-"}</Detail>
          <Detail label="Package size">{formatBytes(f.CodeSize)}</Detail>
          <Detail label="Code SHA-256">{f.CodeSha256}</Detail>
          <Detail label="Last update">{f.LastUpdateStatus ?? "-"}</Detail>
          <Detail label="Description">{f.Description || "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Table
        header={<Header variant="h2" counter={`(${env.length})`}>Environment variables</Header>}
        items={env}
        trackBy="key"
        empty={<Empty title="No environment variables" />}
        columnDefinitions={[
          { id: "key", header: "Key", cell: (v) => v.key },
          { id: "value", header: "Value", cell: (v) => v.value },
        ]}
      />
    </SpaceBetween>
  );
}

export function LambdaFunction() {
  const name = useParams().function!;
  useBreadcrumbs([
    { text: "Lambda", path: "/lambda/functions" },
    { text: name, path: functionPath(name) },
  ]);
  const { region } = useConsole();
  const navigate = useNavigate();
  const [deleting, setDeleting] = useState(false);
  const { data, reload } = useLoad(() => lambda(region).send(new GetFunctionCommand({ FunctionName: name })), [name]);
  const f = data?.Configuration;
  usePoll(busy(f), reload);

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
            <Button onClick={() => setDeleting(true)}>Delete</Button>
          </SpaceBetween>
        }
      >
        {name}
      </Header>
      {f && (
        <>
          {f.State === "Pending" && (
            <Alert type="info" header="The function is being created">
              {f.StateReason ?? "localaws is preparing its runtime."} It can be invoked once it is Active; this page updates
              on its own.
            </Alert>
          )}
          {f.State === "Failed" && (
            <Alert type="error" header="The function could not be created">
              {f.StateReason}
            </Alert>
          )}
          <Container header={<Header variant="h2">Function overview</Header>}>
            <ColumnLayout columns={4} variant="text-grid">
              <Detail label="State">
                <FunctionState f={f} />
              </Detail>
              <Detail label="Runtime">{f.Runtime}</Detail>
              <Detail label="Last modified">{formatTime(f.LastModified ? Date.parse(f.LastModified) : undefined)}</Detail>
              <Detail label="ARN">{f.FunctionArn}</Detail>
            </ColumnLayout>
          </Container>
          <Tabs
            tabs={[
              { id: "test", label: "Test", content: <TestTab f={f} /> },
              { id: "code", label: "Code", content: <CodeTab f={f} onSaved={reload} /> },
              { id: "configuration", label: "Configuration", content: <ConfigurationTab f={f} /> },
            ]}
          />
        </>
      )}
      <DeleteFunctionModal
        name={name}
        visible={deleting}
        onDismiss={() => setDeleting(false)}
        onDeleted={() => navigate("/lambda/functions")}
      />
    </SpaceBetween>
  );
}
