import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Textarea from "@cloudscape-design/components/textarea";
import { useState, type ReactNode } from "react";

/** Empty is a table's empty state. */
export function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <Box textAlign="center" color="inherit">
      <Box variant="strong" color="inherit">
        {title}
      </Box>
      {children && <Box margin={{ top: "xs" }}>{children}</Box>}
    </Box>
  );
}

/** NameModal asks for one name and calls onSubmit with it. */
export function NameModal(props: {
  visible: boolean;
  title: string;
  label: string;
  description?: string;
  placeholder?: string;
  submitText: string;
  extra?: ReactNode;
  onDismiss: () => void;
  onSubmit: (name: string) => Promise<void>;
}) {
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    setBusy(true);
    try {
      await props.onSubmit(name.trim());
      setName("");
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      visible={props.visible}
      onDismiss={props.onDismiss}
      header={props.title}
      footer={
        <Box float="right">
          <SpaceBetween direction="horizontal" size="xs">
            <Button variant="link" onClick={props.onDismiss}>
              Cancel
            </Button>
            <Button variant="primary" loading={busy} disabled={!name.trim()} onClick={submit}>
              {props.submitText}
            </Button>
          </SpaceBetween>
        </Box>
      }
    >
      <SpaceBetween size="m">
        <FormField label={props.label} description={props.description}>
          <Input
            value={name}
            placeholder={props.placeholder}
            autoFocus
            onChange={(e) => setName(e.detail.value)}
            onKeyDown={(e) => e.detail.key === "Enter" && name.trim() && submit()}
          />
        </FormField>
        {props.extra}
      </SpaceBetween>
    </Modal>
  );
}

/** ConfirmModal confirms a destructive action. */
export function ConfirmModal(props: {
  visible: boolean;
  title: string;
  children: ReactNode;
  confirmText: string;
  onDismiss: () => void;
  onConfirm: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal
      visible={props.visible}
      onDismiss={props.onDismiss}
      header={props.title}
      footer={
        <Box float="right">
          <SpaceBetween direction="horizontal" size="xs">
            <Button variant="link" onClick={props.onDismiss}>
              Cancel
            </Button>
            <Button
              variant="primary"
              loading={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  await props.onConfirm();
                } finally {
                  setBusy(false);
                }
              }}
            >
              {props.confirmText}
            </Button>
          </SpaceBetween>
        </Box>
      }
    >
      {props.children}
    </Modal>
  );
}

/** matches is the client-side text filter every table uses. */
export function matches(filter: string, ...fields: (string | undefined)[]): boolean {
  const f = filter.trim().toLowerCase();
  return !f || fields.some((v) => v?.toLowerCase().includes(f));
}

/** Detail is one label and value in a details container's grid. */
export function Detail({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <Box variant="awsui-key-label">{label}</Box>
      <div>{children}</div>
    </div>
  );
}

/** Code shows a block of code or a document, wrapped. */
export function Code({ text }: { text?: string }) {
  return (
    <Box variant="code">
      <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-all" }}>{text}</pre>
    </Box>
  );
}

/** jsonError says what is wrong with a JSON document, or nothing. */
export function jsonError(text: string): string | undefined {
  try {
    JSON.parse(text);
    return undefined;
  } catch (e) {
    return e instanceof Error ? e.message : String(e);
  }
}

/** PolicyEditor edits a JSON policy document, flagging invalid JSON. */
export function PolicyEditor(props: { label: string; description?: string; value: string; onChange: (v: string) => void }) {
  const err = props.value.trim() ? jsonError(props.value) : undefined;
  return (
    <FormField label={props.label} description={props.description} errorText={err} stretch>
      <Textarea value={props.value} rows={16} spellcheck={false} onChange={(e) => props.onChange(e.detail.value)} />
    </FormField>
  );
}

/** FormModal is a modal with a form and a primary action that may fail. */
export function FormModal(props: {
  visible: boolean;
  title: string;
  submitText: string;
  disabled?: boolean;
  size?: "small" | "medium" | "large";
  children: ReactNode;
  onDismiss: () => void;
  onSubmit: () => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  return (
    <Modal
      visible={props.visible}
      onDismiss={props.onDismiss}
      size={props.size ?? "medium"}
      header={props.title}
      footer={
        <Box float="right">
          <SpaceBetween direction="horizontal" size="xs">
            <Button variant="link" onClick={props.onDismiss}>
              Cancel
            </Button>
            <Button
              variant="primary"
              loading={busy}
              disabled={props.disabled}
              onClick={async () => {
                setBusy(true);
                try {
                  await props.onSubmit();
                } finally {
                  setBusy(false);
                }
              }}
            >
              {props.submitText}
            </Button>
          </SpaceBetween>
        </Box>
      }
    >
      <SpaceBetween size="m">{props.children}</SpaceBetween>
    </Modal>
  );
}
