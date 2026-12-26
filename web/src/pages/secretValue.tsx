import Button from "@cloudscape-design/components/button";
import FormField from "@cloudscape-design/components/form-field";
import Grid from "@cloudscape-design/components/grid";
import Input from "@cloudscape-design/components/input";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Tabs from "@cloudscape-design/components/tabs";
import Textarea from "@cloudscape-design/components/textarea";

/**
 * A secret's value as the console edits it: key/value pairs (stored as a
 * flat JSON object of strings, which is what the AWS console writes) or
 * plaintext.
 */
export interface SecretValue {
  mode: "pairs" | "plaintext";
  pairs: { key: string; value: string }[];
  text: string;
}

export const emptyValue = (): SecretValue => ({ mode: "pairs", pairs: [{ key: "", value: "" }], text: "" });

/** parseValue reads a stored string; it is pairs only if it is a flat object of strings. */
export function parseValue(s: string | undefined): SecretValue {
  try {
    const v = JSON.parse(s ?? "");
    if (v && typeof v === "object" && !Array.isArray(v) && Object.values(v).every((x) => typeof x === "string")) {
      const pairs = Object.entries(v as Record<string, string>).map(([key, value]) => ({ key, value }));
      return { mode: "pairs", pairs: pairs.length ? pairs : [{ key: "", value: "" }], text: s ?? "" };
    }
  } catch {
    // not JSON: plaintext
  }
  return { mode: "plaintext", pairs: [{ key: "", value: "" }], text: s ?? "" };
}

export function valueString(v: SecretValue): string {
  if (v.mode === "plaintext") return v.text;
  return JSON.stringify(Object.fromEntries(v.pairs.filter((p) => p.key).map((p) => [p.key, p.value])));
}

export function SecretValueEditor({ value, onChange }: { value: SecretValue; onChange: (v: SecretValue) => void }) {
  const setPair = (i: number, p: { key: string; value: string }) =>
    onChange({ ...value, pairs: value.pairs.map((q, j) => (j === i ? p : q)) });
  // Switching tabs carries the value across, as the AWS console does.
  const switchTo = (mode: SecretValue["mode"]) => {
    if (mode === value.mode) return;
    onChange(mode === "plaintext" ? { ...value, mode, text: valueString(value) } : { ...parseValue(value.text), mode });
  };
  return (
    <FormField label="Secret value" stretch>
      <Tabs
        activeTabId={value.mode}
        onChange={(e) => switchTo(e.detail.activeTabId as SecretValue["mode"])}
        tabs={[
          {
            id: "pairs",
            label: "Key/value",
            content: (
              <SpaceBetween size="xs">
                {value.pairs.map((p, i) => (
                  <Grid key={i} gridDefinition={[{ colspan: 5 }, { colspan: 5 }, { colspan: 2 }]}>
                    <Input value={p.key} placeholder="Key" ariaLabel="Key" onChange={(e) => setPair(i, { ...p, key: e.detail.value })} />
                    <Input value={p.value} placeholder="Value" ariaLabel="Value" onChange={(e) => setPair(i, { ...p, value: e.detail.value })} />
                    <Button
                      disabled={value.pairs.length === 1}
                      onClick={() => onChange({ ...value, pairs: value.pairs.filter((_, j) => j !== i) })}
                    >
                      Remove
                    </Button>
                  </Grid>
                ))}
                <Button iconName="add-plus" onClick={() => onChange({ ...value, pairs: [...value.pairs, { key: "", value: "" }] })}>
                  Add row
                </Button>
              </SpaceBetween>
            ),
          },
          {
            id: "plaintext",
            label: "Plaintext",
            content: <Textarea value={value.text} rows={8} spellcheck={false} onChange={(e) => onChange({ ...value, text: e.detail.value })} />,
          },
        ]}
      />
    </FormField>
  );
}
