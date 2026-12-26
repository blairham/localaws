import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import Modal from "@cloudscape-design/components/modal";
import SpaceBetween from "@cloudscape-design/components/space-between";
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
