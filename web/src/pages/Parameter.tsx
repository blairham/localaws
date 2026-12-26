import { DeleteParameterCommand, GetParameterCommand, GetParameterHistoryCommand, type ParameterHistory } from "@aws-sdk/client-ssm";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Header from "@cloudscape-design/components/header";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { formatTime, ssm } from "../aws";
import { ConfirmModal, Empty } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { ParameterModal, parameterPath, type ParameterDraft } from "./Parameters";

function Detail({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <Box variant="awsui-key-label">{label}</Box>
      <div>{children}</div>
    </div>
  );
}

function Value({ text }: { text?: string }) {
  return (
    <Box variant="code">
      <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-all" }}>{text}</pre>
    </Box>
  );
}

async function history(region: string, name: string, plain: boolean): Promise<ParameterHistory[]> {
  const out: ParameterHistory[] = [];
  let token: string | undefined;
  do {
    const page = await ssm(region).send(new GetParameterHistoryCommand({ Name: name, NextToken: token, WithDecryption: plain }));
    out.push(...(page.Parameters ?? []));
    token = page.NextToken;
  } while (token);
  return out.sort((a, b) => (b.Version ?? 0) - (a.Version ?? 0));
}

export function Parameter() {
  const name = useParams().parameter!;
  useBreadcrumbs([
    { text: "Parameter Store", path: "/ssm/parameters" },
    { text: name, path: parameterPath(name) },
  ]);
  const { region, notify, fail } = useConsole();
  const navigate = useNavigate();
  // A SecureString's value is shown only once asked for, as the AWS console does.
  const [show, setShow] = useState(false);
  const versions = useLoad(() => history(region, name, show), [name, show]);
  const [tab, setTab] = useState("overview");
  const [editing, setEditing] = useState<ParameterDraft | null>(null);
  const [deleting, setDeleting] = useState(false);
  const list = versions.data ?? [];
  const p = list[0];
  const secure = p?.Type === "SecureString";

  const edit = async () => {
    try {
      const out = await ssm(region).send(new GetParameterCommand({ Name: name, WithDecryption: true }));
      setEditing({ name, description: p?.Description ?? "", type: p?.Type ?? "String", value: out.Parameter?.Value ?? "" });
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
            <Button iconName="refresh" ariaLabel="Refresh" onClick={versions.reload} />
            <Button onClick={() => setDeleting(true)}>Delete</Button>
            <Button variant="primary" disabled={!p} onClick={edit}>
              Edit
            </Button>
          </SpaceBetween>
        }
      >
        {name}
      </Header>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "overview",
            label: "Overview",
            content: (
              <SpaceBetween size="l">
                <Container header={<Header variant="h2">Parameter details</Header>}>
                  <ColumnLayout columns={3} variant="text-grid">
                    <Detail label="Type">{p?.Type ?? "-"}</Detail>
                    <Detail label="Tier">{p?.Tier ?? "Standard"}</Detail>
                    <Detail label="Version">{p?.Version ?? "-"}</Detail>
                    <Detail label="Description">{p?.Description || "-"}</Detail>
                    <Detail label="Data type">{p?.DataType ?? "text"}</Detail>
                    <Detail label="Last modified">{formatTime(p?.LastModifiedDate)}</Detail>
                    {secure && <Detail label="KMS key">{p?.KeyId ?? "alias/aws/ssm"}</Detail>}
                    <Detail label="Name">
                      <CopyToClipboard variant="inline" textToCopy={name} copySuccessText="Copied" copyErrorText="Could not copy" />
                    </Detail>
                  </ColumnLayout>
                </Container>
                <Container
                  header={
                    <Header
                      variant="h2"
                      actions={secure && <Button onClick={() => setShow(!show)}>{show ? "Hide" : "Show"}</Button>}
                    >
                      Value
                    </Header>
                  }
                >
                  {secure && !show ? <Box color="text-status-inactive">A SecureString&apos;s value is hidden until you show it.</Box> : <Value text={p?.Value} />}
                </Container>
              </SpaceBetween>
            ),
          },
          {
            id: "history",
            label: "History",
            content: (
              <Table
                header={<Header counter={`(${list.length})`}>Versions</Header>}
                loading={versions.loading}
                items={list}
                wrapLines
                empty={<Empty title="No history">This parameter has no versions.</Empty>}
                columnDefinitions={[
                  { id: "version", header: "Version", width: 100, cell: (v) => v.Version },
                  { id: "modified", header: "Last modified", width: 220, cell: (v) => formatTime(v.LastModifiedDate) },
                  { id: "type", header: "Type", width: 140, cell: (v) => v.Type },
                  { id: "description", header: "Description", cell: (v) => v.Description || "-" },
                  {
                    id: "value",
                    header: "Value",
                    cell: (v) => (v.Type === "SecureString" && !show ? <Box color="text-status-inactive">hidden</Box> : <Value text={v.Value} />),
                  },
                ]}
              />
            ),
          },
        ]}
      />
      <ParameterModal
        draft={editing}
        existing
        onDismiss={() => setEditing(null)}
        onSaved={() => {
          setEditing(null);
          versions.reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete parameter"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          try {
            await ssm(region).send(new DeleteParameterCommand({ Name: name }));
            notify("success", `Deleted ${name}.`);
            navigate("/ssm/parameters");
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete <b>{name}</b> and all of its versions?
      </ConfirmModal>
    </SpaceBetween>
  );
}
