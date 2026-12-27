import { CreateBucketCommand, DeleteBucketCommand, ListBucketsCommand, type Bucket } from "@aws-sdk/client-s3";
import Link from "@cloudscape-design/components/link";
import { useState } from "react";

import { formatTime, s3 } from "../aws";
import { ConfirmModal, Empty, NameModal } from "../components";
import { ResourceTable } from "../ResourceTable";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export function S3Buckets() {
  useBreadcrumbs([{ text: "S3", path: "/s3/buckets" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<Bucket[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(
    async () => (await s3(region).send(new ListBucketsCommand({}))).Buckets ?? [],
    [],
  );

  return (
    <>
      <ResourceTable
        id="s3-buckets"
        title="Buckets"
        resourceName="bucket"
        description="Buckets are the containers for objects stored in S3."
        items={data}
        loading={loading}
        trackBy={(b) => b.Name!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[{ id: "delete", text: "Delete", disabled: selected.length !== 1 }]}
        onAction={(id) => id === "delete" && setDeleting(true)}
        create={{ text: "Create bucket", onClick: () => setCreating(true) }}
        empty={<Empty title="No buckets">Create a bucket to store objects.</Empty>}
        columns={[
          {
            id: "name",
            header: "Name",
            value: (b) => b.Name,
            cell: (b) => (
              <Link href={href(`/s3/buckets/${encodeURIComponent(b.Name!)}`)} onFollow={follow}>
                {b.Name}
              </Link>
            ),
          },
          { id: "region", header: "Region", value: () => region, cell: () => region },
          { id: "created", header: "Creation date", value: (b) => b.CreationDate?.getTime(), cell: (b) => formatTime(b.CreationDate) },
        ]}
      />
      <NameModal
        visible={creating}
        title="Create bucket"
        label="Bucket name"
        description="3 to 63 lowercase letters, numbers, dots and hyphens."
        placeholder="my-bucket"
        submitText="Create bucket"
        onDismiss={() => setCreating(false)}
        onSubmit={async (name) => {
          try {
            await s3(region).send(
              new CreateBucketCommand({
                Bucket: name,
                CreateBucketConfiguration:
                  region === "us-east-1" ? undefined : { LocationConstraint: region as never },
              }),
            );
            notify("success", `Created bucket ${name}.`);
            setCreating(false);
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete bucket"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          const name = selected[0]?.Name;
          try {
            await s3(region).send(new DeleteBucketCommand({ Bucket: name }));
            notify("success", `Deleted bucket ${name}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete bucket <b>{selected[0]?.Name}</b>? A bucket must be empty to be deleted.
      </ConfirmModal>
    </>
  );
}
