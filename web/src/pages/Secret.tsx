import {
  DescribeSecretCommand,
  GetSecretValueCommand,
  ListSecretVersionIdsCommand,
  PutSecretValueCommand,
  RestoreSecretCommand,
  UpdateSecretCommand,
} from "@aws-sdk/client-secrets-manager";
import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import { useState } from "react";
import { useNavigate, useParams } from "react-router-dom";

import { formatTime, secrets } from "../aws";
import { Empty } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { DeleteSecretModal, SecretStatus, secretPath } from "./Secrets";
import { SecretValueEditor, parseValue, valueString, type SecretValue } from "./secretValue";

function Detail({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <Box variant="awsui-key-label">{label}</Box>
      <div>{children}</div>
    </div>
  );
}

export function Secret() {
  const name = useParams().secret!;
  useBreadcrumbs([
    { text: "Secrets Manager", path: "/secretsmanager/secrets" },
    { text: name, path: secretPath(name) },
  ]);
  const { region, notify, fail } = useConsole();
  const navigate = useNavigate();
  const details = useLoad(() => secrets(region).send(new DescribeSecretCommand({ SecretId: name })), [name]);
  const versions = useLoad(
    async () => (await secrets(region).send(new ListSecretVersionIdsCommand({ SecretId: name, IncludeDeprecated: true }))).Versions ?? [],
    [name],
  );
  const d = details.data;
  const [value, setValue] = useState<string | undefined>();
  const [retrieving, setRetrieving] = useState(false);
  const [editing, setEditing] = useState<SecretValue | null>(null);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [describing, setDescribing] = useState<string | null>(null);
  const shown = value === undefined ? undefined : parseValue(value);

  const retrieve = async () => {
    setRetrieving(true);
    try {
      const out = await secrets(region).send(new GetSecretValueCommand({ SecretId: name }));
      setValue(out.SecretString ?? (out.SecretBinary ? `<binary, ${out.SecretBinary.length} bytes>` : ""));
    } catch (e) {
      fail(e);
    } finally {
      setRetrieving(false);
    }
  };

  const save = async () => {
    if (!editing) return;
    setSaving(true);
    try {
      const s = valueString(editing);
      await secrets(region).send(new PutSecretValueCommand({ SecretId: name, SecretString: s }));
      notify("success", "Saved a new version of the secret.");
      setValue(s);
      setEditing(null);
      details.reload();
      versions.reload();
    } catch (e) {
      fail(e);
    } finally {
      setSaving(false);
    }
  };

  const reloadAll = () => {
    details.reload();
    versions.reload();
  };

  return (
    <SpaceBetween size="l">
      <Header
        variant="h1"
        actions={
          <SpaceBetween direction="horizontal" size="xs">
            <Button iconName="refresh" ariaLabel="Refresh" onClick={reloadAll} />
            {d?.DeletedDate ? (
              <Button
                onClick={async () => {
                  try {
                    await secrets(region).send(new RestoreSecretCommand({ SecretId: name }));
                    notify("success", `Restored ${name}.`);
                    reloadAll();
                  } catch (e) {
                    fail(e);
                  }
                }}
              >
                Cancel deletion
              </Button>
            ) : (
              <Button onClick={() => setDeleting(true)}>Delete</Button>
            )}
          </SpaceBetween>
        }
      >
        {name}
      </Header>
      <Container
        header={
          <Header variant="h2" actions={<Button onClick={() => setDescribing(d?.Description ?? "")}>Edit description</Button>}>
            Secret details
          </Header>
        }
      >
        <ColumnLayout columns={3} variant="text-grid">
          <Detail label="Description">{d?.Description || "-"}</Detail>
          <Detail label="Status">
            <SecretStatus deleted={d?.DeletedDate} />
          </Detail>
          <Detail label="Encryption key">{d?.KmsKeyId ?? "aws/secretsmanager"}</Detail>
          <Detail label="Created">{formatTime(d?.CreatedDate)}</Detail>
          <Detail label="Last changed">{formatTime(d?.LastChangedDate)}</Detail>
          <Detail label="Last retrieved">{formatTime(d?.LastAccessedDate)}</Detail>
          <Detail label="ARN">
            {d?.ARN ? <CopyToClipboard variant="inline" textToCopy={d.ARN} copySuccessText="Copied" copyErrorText="Could not copy" /> : "-"}
          </Detail>
        </ColumnLayout>
      </Container>
      <Container
        header={
          <Header
            variant="h2"
            description="The value of the version labelled AWSCURRENT."
            actions={
              shown ? (
                <SpaceBetween direction="horizontal" size="xs">
                  <Button onClick={() => setValue(undefined)}>Hide</Button>
                  <Button onClick={() => setEditing(shown)}>Edit</Button>
                </SpaceBetween>
              ) : (
                <Button loading={retrieving} disabled={!!d?.DeletedDate} onClick={retrieve}>
                  Retrieve secret value
                </Button>
              )
            }
          >
            Secret value
          </Header>
        }
      >
        {!shown ? (
          <Box color="text-status-inactive">
            {d?.DeletedDate ? "A secret scheduled for deletion cannot be read." : "Retrieve the value to see it."}
          </Box>
        ) : shown.mode === "pairs" ? (
          <Table
            variant="embedded"
            items={shown.pairs}
            columnDefinitions={[
              { id: "key", header: "Secret key", cell: (p) => p.key },
              { id: "value", header: "Secret value", cell: (p) => <Box variant="code">{p.value}</Box> },
            ]}
          />
        ) : (
          <Box variant="code">
            <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-all" }}>{shown.text}</pre>
          </Box>
        )}
      </Container>
      <Table
        header={<Header counter={`(${versions.data?.length ?? 0})`}>Versions</Header>}
        loading={versions.loading}
        items={versions.data ?? []}
        empty={<Empty title="No versions">This secret has no value yet.</Empty>}
        columnDefinitions={[
          { id: "id", header: "Version ID", cell: (v) => <Box variant="code">{v.VersionId}</Box> },
          { id: "stages", header: "Staging labels", cell: (v) => v.VersionStages?.join(", ") || "-" },
          { id: "created", header: "Created", cell: (v) => formatTime(v.CreatedDate) },
        ]}
      />
      <Modal
        visible={editing !== null}
        onDismiss={() => setEditing(null)}
        size="large"
        header="Edit secret value"
        footer={
          <SpaceBetween direction="horizontal" size="xs" alignItems="end">
            <Button variant="link" onClick={() => setEditing(null)}>
              Cancel
            </Button>
            <Button variant="primary" loading={saving} onClick={save}>
              Save
            </Button>
          </SpaceBetween>
        }
      >
        <SpaceBetween size="s">
          <Box>Saving makes a new version and labels it AWSCURRENT; the old one becomes AWSPREVIOUS.</Box>
          {editing && <SecretValueEditor value={editing} onChange={setEditing} />}
        </SpaceBetween>
      </Modal>
      <Modal
        visible={describing !== null}
        onDismiss={() => setDescribing(null)}
        header="Edit description"
        footer={
          <SpaceBetween direction="horizontal" size="xs" alignItems="end">
            <Button variant="link" onClick={() => setDescribing(null)}>
              Cancel
            </Button>
            <Button
              variant="primary"
              onClick={async () => {
                try {
                  await secrets(region).send(new UpdateSecretCommand({ SecretId: name, Description: describing ?? "" }));
                  notify("success", "Saved the description.");
                  setDescribing(null);
                  details.reload();
                } catch (e) {
                  fail(e);
                }
              }}
            >
              Save
            </Button>
          </SpaceBetween>
        }
      >
        <FormField label="Description">
          <Input value={describing ?? ""} onChange={(e) => setDescribing(e.detail.value)} />
        </FormField>
      </Modal>
      <DeleteSecretModal
        name={name}
        visible={deleting}
        onDismiss={() => setDeleting(false)}
        onDeleted={() => {
          setDeleting(false);
          navigate("/secretsmanager/secrets");
        }}
      />
    </SpaceBetween>
  );
}
