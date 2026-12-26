import {
  DeleteObjectsCommand,
  GetObjectCommand,
  ListObjectsV2Command,
  PutObjectCommand,
  type ListObjectsV2CommandOutput,
} from "@aws-sdk/client-s3";
import Button from "@cloudscape-design/components/button";
import Header from "@cloudscape-design/components/header";
import Icon from "@cloudscape-design/components/icon";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useRef, useState } from "react";
import { useParams, useSearchParams } from "react-router-dom";

import { formatBytes, formatTime, s3 } from "../aws";
import { ConfirmModal, Empty, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useLoad } from "../context";

interface Row {
  key: string; // the full key, or the prefix of a folder
  name: string; // as shown, relative to the current prefix
  folder: boolean;
  size?: number;
  modified?: Date;
  storageClass?: string;
}

/** listAll reads one folder level, following continuation tokens. */
async function listAll(region: string, bucket: string, prefix: string): Promise<Row[]> {
  const rows: Row[] = [];
  let token: string | undefined;
  do {
    const out: ListObjectsV2CommandOutput = await s3(region).send(
      new ListObjectsV2Command({ Bucket: bucket, Prefix: prefix, Delimiter: "/", ContinuationToken: token }),
    );
    for (const p of out.CommonPrefixes ?? []) {
      rows.push({ key: p.Prefix!, name: p.Prefix!.slice(prefix.length), folder: true });
    }
    for (const o of out.Contents ?? []) {
      if (o.Key === prefix) continue; // a folder's own placeholder object
      rows.push({
        key: o.Key!,
        name: o.Key!.slice(prefix.length),
        folder: false,
        size: o.Size,
        modified: o.LastModified,
        storageClass: o.StorageClass,
      });
    }
    token = out.IsTruncated ? out.NextContinuationToken : undefined;
  } while (token);
  return rows;
}

export function S3Bucket() {
  const bucket = useParams().bucket!;
  const [params, setParams] = useSearchParams();
  const prefix = params.get("prefix") ?? "";
  const { region, notify, fail } = useConsole();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Row[]>([]);
  const [deleting, setDeleting] = useState(false);
  const [uploading, setUploading] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const { data, loading, reload } = useLoad(() => listAll(region, bucket, prefix), [bucket, prefix]);
  const rows = (data ?? []).filter((r) => matches(filter, r.name));

  const bucketPath = `/s3/buckets/${encodeURIComponent(bucket)}`;
  const segments = prefix.split("/").filter(Boolean);
  useBreadcrumbs([
    { text: "S3", path: "/s3/buckets" },
    { text: bucket, path: bucketPath },
    ...segments.map((s, i) => ({
      text: s,
      path: `${bucketPath}?prefix=${encodeURIComponent(segments.slice(0, i + 1).join("/") + "/")}`,
    })),
  ]);
  const open = (p: string) => {
    setSelected([]);
    setParams(p ? { prefix: p } : {});
  };

  const upload = async (files: FileList | null) => {
    if (!files?.length) return;
    setUploading(true);
    try {
      for (const f of Array.from(files)) {
        await s3(region).send(
          new PutObjectCommand({
            Bucket: bucket,
            Key: prefix + f.name,
            Body: new Uint8Array(await f.arrayBuffer()),
            ContentType: f.type || undefined,
          }),
        );
      }
      notify("success", `Uploaded ${files.length} object${files.length === 1 ? "" : "s"}.`);
      reload();
    } catch (e) {
      fail(e);
    } finally {
      setUploading(false);
      if (fileInput.current) fileInput.current.value = "";
    }
  };

  const download = async (row: Row) => {
    try {
      const out = await s3(region).send(new GetObjectCommand({ Bucket: bucket, Key: row.key }));
      const bytes = await out.Body!.transformToByteArray();
      const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: out.ContentType }));
      const a = document.createElement("a");
      a.href = url;
      a.download = row.name;
      a.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      fail(e);
    }
  };

  const remove = async () => {
    try {
      const keys: string[] = [];
      for (const row of selected) {
        if (!row.folder) {
          keys.push(row.key);
          continue;
        }
        // A folder is every key under its prefix.
        let token: string | undefined;
        do {
          const out: ListObjectsV2CommandOutput = await s3(region).send(
            new ListObjectsV2Command({ Bucket: bucket, Prefix: row.key, ContinuationToken: token }),
          );
          keys.push(...(out.Contents ?? []).map((o) => o.Key!));
          token = out.IsTruncated ? out.NextContinuationToken : undefined;
        } while (token);
      }
      for (let i = 0; i < keys.length; i += 1000) {
        await s3(region).send(
          new DeleteObjectsCommand({
            Bucket: bucket,
            Delete: { Objects: keys.slice(i, i + 1000).map((Key) => ({ Key })) },
          }),
        );
      }
      notify("success", `Deleted ${keys.length} object${keys.length === 1 ? "" : "s"}.`);
      setSelected([]);
      reload();
    } catch (e) {
      fail(e);
    }
    setDeleting(false);
  };

  return (
    <>
      <input ref={fileInput} type="file" multiple hidden onChange={(e) => upload(e.target.files)} />
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description={prefix ? `s3://${bucket}/${prefix}` : `s3://${bucket}`}
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button
                  disabled={selected.length !== 1 || selected[0].folder}
                  iconName="download"
                  onClick={() => download(selected[0])}
                >
                  Download
                </Button>
                <Button disabled={selected.length === 0} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" iconName="upload" loading={uploading} onClick={() => fileInput.current?.click()}>
                  Upload
                </Button>
              </SpaceBetween>
            }
          >
            {prefix ? segments[segments.length - 1] : bucket}
          </Header>
        }
        loading={loading}
        loadingText="Loading objects"
        items={rows}
        trackBy="key"
        selectionType="multi"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter
            filteringText={filter}
            filteringPlaceholder="Find objects by name in this folder"
            onChange={(e) => setFilter(e.detail.filteringText)}
          />
        }
        empty={<Empty title="No objects">Upload files to add objects here.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (r) =>
              r.folder ? (
                <Link
                  href={href(`${bucketPath}?prefix=${encodeURIComponent(r.key)}`)}
                  onFollow={(e) => {
                    e.preventDefault();
                    open(r.key);
                  }}
                >
                  <Icon name="folder" /> {r.name}
                </Link>
              ) : (
                <Link onFollow={() => download(r)}>{r.name}</Link>
              ),
          },
          { id: "type", header: "Type", cell: (r) => (r.folder ? "Folder" : r.name.split(".").pop() ?? "-") },
          { id: "modified", header: "Last modified", cell: (r) => formatTime(r.modified) },
          { id: "size", header: "Size", cell: (r) => (r.folder ? "-" : formatBytes(r.size)) },
          { id: "class", header: "Storage class", cell: (r) => (r.folder ? "-" : r.storageClass ?? "STANDARD") },
        ]}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete objects"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={remove}
      >
        Delete {selected.length} selected item{selected.length === 1 ? "" : "s"}? Deleting a folder deletes every object under
        it.
      </ConfirmModal>
    </>
  );
}
