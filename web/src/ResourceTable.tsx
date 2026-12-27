import { useCollection } from "@cloudscape-design/collection-hooks";
import Button from "@cloudscape-design/components/button";
import ButtonDropdown, { type ButtonDropdownProps } from "@cloudscape-design/components/button-dropdown";
import CollectionPreferences, { type CollectionPreferencesProps } from "@cloudscape-design/components/collection-preferences";
import Header from "@cloudscape-design/components/header";
import Pagination from "@cloudscape-design/components/pagination";
import PropertyFilter from "@cloudscape-design/components/property-filter";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table, { type TableProps } from "@cloudscape-design/components/table";
import { useEffect, useMemo, useState, type ReactNode } from "react";

import { Empty } from "./components";

/** A column of a ResourceTable. */
export interface ResourceColumn<T> {
  id: string;
  header: string;
  cell: (item: T) => ReactNode;
  /**
   * value is the column's plain value: what the property filter matches and
   * the column sorts by. A column without one is neither filterable nor
   * sortable.
   */
  value?: (item: T) => string | number | undefined;
  /** hidden starts the column hidden; the preferences can show it. */
  hidden?: boolean;
}

/** An entry in the Actions menu, which acts on the selected items. */
export interface ResourceAction {
  id: string;
  text: string;
  disabled?: boolean;
  /** disabledReason says why it is disabled, in a tooltip. */
  disabledReason?: string;
}

interface Preferences {
  pageSize: number;
  wrapLines: boolean;
  stripedRows: boolean;
  contentDisplay: { id: string; visible: boolean }[];
}

type Row<T> = { readonly item: T; readonly values: Record<string, string> };

/**
 * ResourceTable is a console list as the AWS console draws one: a header
 * with a count (selected/total), refresh, an Actions menu and the primary
 * create button; a property filter over the columns' values; sortable
 * columns; pagination; and preferences (page size, visible and ordered
 * columns, wrapped lines, striped rows) that are kept per table.
 */
export function ResourceTable<T>(props: {
  /** id names the table in the saved preferences. */
  id: string;
  title: string;
  description?: ReactNode;
  /** resourceName is the singular, lower-case noun: "queue". */
  resourceName: string;
  /** pluralName is the plural noun, when it is not resourceName + "s". */
  pluralName?: string;
  items: T[] | undefined;
  loading: boolean;
  trackBy: (item: T) => string;
  columns: ResourceColumn<T>[];
  selectionType?: "single" | "multi";
  selectedItems?: T[];
  onSelectionChange?: (items: T[]) => void;
  actions?: ResourceAction[];
  onAction?: (id: string) => void;
  /** create is the primary button: "Create queue". */
  create?: { text: string; onClick: () => void };
  /** extraButtons sit between the Actions menu and the primary button. */
  extraButtons?: ReactNode;
  onRefresh?: () => void;
  empty?: ReactNode;
  variant?: TableProps.Variant;
  headerVariant?: "h1" | "h2";
}) {
  const { id, columns, resourceName } = props;
  const [prefs, setPrefs] = usePreferences(id, columns);
  // A column the page adds after the preferences were made (one shown only
  // in some mode) still appears, in its default visibility.
  const contentDisplay = useMemo(() => {
    const known = prefs.contentDisplay.filter((c) => columns.some((x) => x.id === c.id));
    const added = columns.filter((c) => !known.some((k) => k.id === c.id)).map((c) => ({ id: c.id, visible: !c.hidden }));
    return [...known, ...added];
  }, [prefs.contentDisplay, columns]);
  const rows = useMemo<Row<T>[]>(
    () =>
      (props.items ?? []).map((item) => ({
        item,
        values: Object.fromEntries(
          columns.filter((c) => c.value).map((c) => [c.id, String(c.value!(item) ?? "")]),
        ),
      })),
    [props.items, columns],
  );
  const filterable = columns.filter((c) => c.value);
  const plural = props.pluralName ?? `${resourceName}s`;

  const { items, actions, collectionProps, propertyFilterProps, paginationProps, filteredItemsCount } = useCollection(rows, {
    propertyFiltering: {
      filteringProperties: filterable.map((c) => ({
        key: c.id,
        propertyLabel: c.header,
        groupValuesLabel: `${c.header} values`,
        operators: [":", "!:", "=", "!="],
      })),
      filteringFunction: (row, query) => matchQuery(row.values, query),
      empty: props.empty ?? <Empty title={`No ${plural}`} />,
      noMatch: (
        <Empty title="No matches">
          <Button onClick={() => actions.setPropertyFiltering({ tokens: [], operation: "and" })}>Clear filter</Button>
        </Empty>
      ),
    },
    sorting: {},
    pagination: { pageSize: prefs.pageSize },
    selection: { trackBy: (r) => props.trackBy(r.item) },
  });

  const selected = props.selectedItems ?? [];
  const selectedKeys = new Set(selected.map(props.trackBy));
  const selectedRows = rows.filter((r) => selectedKeys.has(props.trackBy(r.item)));
  const total = props.items?.length ?? 0;
  const counter = props.selectionType && selected.length ? `(${selected.length}/${total})` : `(${total})`;

  return (
    <Table
      {...collectionProps}
      variant={props.variant ?? "full-page"}
      stickyHeader={props.variant !== "container"}
      items={items}
      loading={props.loading && !props.items}
      loadingText={`Loading ${plural}`}
      trackBy={(r) => props.trackBy(r.item)}
      selectionType={props.selectionType}
      selectedItems={selectedRows}
      onSelectionChange={(e) => props.onSelectionChange?.(e.detail.selectedItems.map((r) => r.item))}
      wrapLines={prefs.wrapLines}
      stripedRows={prefs.stripedRows}
      columnDisplay={contentDisplay}
      resizableColumns
      ariaLabels={{
        selectionGroupLabel: `${resourceName} selection`,
        allItemsSelectionLabel: () => `Select all ${plural}`,
        itemSelectionLabel: (_, r) => `Select ${props.trackBy(r.item)}`,
      }}
      columnDefinitions={columns.map((c) => ({
        id: c.id,
        header: c.header,
        cell: (r: Row<T>) => c.cell(r.item),
        sortingField: c.value ? c.id : undefined,
        sortingComparator: c.value ? (a: Row<T>, b: Row<T>) => compare(c.value!(a.item), c.value!(b.item)) : undefined,
      }))}
      header={
        <Header
          variant={props.headerVariant ?? (props.variant === "container" ? "h2" : "h1")}
          counter={counter}
          description={props.description}
          actions={
            <SpaceBetween direction="horizontal" size="xs">
              {props.onRefresh && <Button iconName="refresh" ariaLabel="Refresh" onClick={props.onRefresh} />}
              {props.actions && props.actions.length > 0 && (
                <ButtonDropdown
                  items={props.actions.map(
                    (a): ButtonDropdownProps.Item => ({
                      id: a.id,
                      text: a.text,
                      disabled: a.disabled,
                      disabledReason: a.disabledReason,
                    }),
                  )}
                  onItemClick={(e) => props.onAction?.(e.detail.id)}
                >
                  Actions
                </ButtonDropdown>
              )}
              {props.extraButtons}
              {props.create && (
                <Button variant="primary" onClick={props.create.onClick}>
                  {props.create.text}
                </Button>
              )}
            </SpaceBetween>
          }
        >
          {props.title}
        </Header>
      }
      filter={
        <PropertyFilter
          {...propertyFilterProps}
          filteringPlaceholder={`Find ${plural}`}
          filteringAriaLabel={`Find ${plural}`}
          countText={`${filteredItemsCount ?? 0} ${filteredItemsCount === 1 ? "match" : "matches"}`}
          expandToViewport
        />
      }
      pagination={<Pagination {...paginationProps} />}
      preferences={
        <CollectionPreferences
          title="Preferences"
          confirmLabel="Confirm"
          cancelLabel="Cancel"
          preferences={{ ...prefs, contentDisplay }}
          onConfirm={(e) => setPrefs(e.detail as Preferences)}
          pageSizePreference={{
            title: "Page size",
            options: [10, 25, 50, 100].map((n) => ({ value: n, label: `${n} ${plural}` })),
          }}
          wrapLinesPreference={{ label: "Wrap lines", description: "Show long values on several lines" }}
          stripedRowsPreference={{ label: "Striped rows", description: "Shade every other row" }}
          contentDisplayPreference={{
            title: "Column preferences",
            options: columns.map((c) => ({ id: c.id, label: c.header, alwaysVisible: c.id === columns[0].id })),
          }}
        />
      }
    />
  );
}

function compare(a: string | number | undefined, b: string | number | undefined): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return String(a ?? "").localeCompare(String(b ?? ""), undefined, { numeric: true });
}

/** matchQuery applies a property filter query to a row's column values. */
export function matchQuery(
  values: Record<string, string>,
  query: { tokens: readonly { propertyKey?: string; operator: string; value: unknown }[]; operation: "and" | "or" },
): boolean {
  if (query.tokens.length === 0) return true;
  const test = (t: (typeof query.tokens)[number]) => {
    const want = String(t.value ?? "").toLowerCase();
    const fields = t.propertyKey ? [values[t.propertyKey] ?? ""] : Object.values(values);
    const any = (f: (v: string) => boolean) => fields.some((v) => f(v.toLowerCase()));
    switch (t.operator) {
      case "=":
        return any((v) => v === want);
      case "!=":
        return !any((v) => v === want);
      case "!:":
        return !any((v) => v.includes(want));
      default:
        return any((v) => v.includes(want));
    }
  };
  return query.operation === "or" ? query.tokens.some(test) : query.tokens.every(test);
}

function usePreferences<T>(id: string, columns: ResourceColumn<T>[]): [Preferences, (p: Preferences) => void] {
  const key = `localaws.table.${id}`;
  const defaults = (): Preferences => ({
    pageSize: 25,
    wrapLines: false,
    stripedRows: false,
    contentDisplay: columns.map((c) => ({ id: c.id, visible: !c.hidden })),
  });
  const [prefs, setPrefs] = useState<Preferences>(() => {
    try {
      const saved = JSON.parse(localStorage.getItem(key) ?? "null") as Partial<Preferences> | null;
      if (!saved) return defaults();
      const d = defaults();
      // Columns added since the preferences were saved appear; removed ones go.
      const known = (saved.contentDisplay ?? []).filter((c) => columns.some((x) => x.id === c.id));
      const added = d.contentDisplay.filter((c) => !known.some((k) => k.id === c.id));
      return { ...d, ...saved, contentDisplay: [...known, ...added] };
    } catch {
      return defaults();
    }
  });
  useEffect(() => {
    localStorage.setItem(key, JSON.stringify(prefs));
  }, [key, prefs]);
  return [prefs, setPrefs as (p: Preferences) => void];
}

export type { CollectionPreferencesProps };
