import { CreateBucketCommand, DeleteBucketCommand, ListBucketsCommand, type Bucket } from "@aws-sdk/client-s3";
import Button from "@cloudscape-design/components/button";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import { useState } from "react";

import { formatTime, s3 } from "../aws";
import { ConfirmModal, Empty, NameModal, matches } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export function S3Buckets() {
  useBreadcrumbs([{ text: "S3", path: "/s3/buckets" }]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Bucket[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(
    async () => (await s3(region).send(new ListBucketsCommand({}))).Buckets ?? [],
    [],
  );
  const buckets = (data ?? []).filter((b) => matches(filter, b.Name));

  return (
    <>
      <Table
        variant="full-page"
        header={
          <Header
            variant="h1"
            counter={`(${data?.length ?? 0})`}
            description="Buckets are the containers for objects stored in S3."
            actions={
              <SpaceBetween direction="horizontal" size="xs">
                <Button iconName="refresh" ariaLabel="Refresh" onClick={reload} />
                <Button disabled={selected.length !== 1} onClick={() => setDeleting(true)}>
                  Delete
                </Button>
                <Button variant="primary" onClick={() => setCreating(true)}>
                  Create bucket
                </Button>
              </SpaceBetween>
            }
          >
            Buckets
          </Header>
        }
        loading={loading}
        loadingText="Loading buckets"
        items={buckets}
        trackBy="Name"
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={(e) => setSelected(e.detail.selectedItems)}
        filter={
          <TextFilter filteringText={filter} filteringPlaceholder="Find buckets by name" onChange={(e) => setFilter(e.detail.filteringText)} />
        }
        empty={<Empty title="No buckets">Create a bucket to store objects.</Empty>}
        columnDefinitions={[
          {
            id: "name",
            header: "Name",
            cell: (b) => (
              <Link href={href(`/s3/buckets/${encodeURIComponent(b.Name!)}`)} onFollow={follow}>
                {b.Name}
              </Link>
            ),
            sortingField: "Name",
          },
          { id: "region", header: "Region", cell: () => region },
          { id: "created", header: "Creation date", cell: (b) => formatTime(b.CreationDate) },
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
