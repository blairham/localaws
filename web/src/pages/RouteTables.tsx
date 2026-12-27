import {
  AssociateRouteTableCommand,
  CreateRouteCommand,
  CreateRouteTableCommand,
  DeleteRouteCommand,
  DeleteRouteTableCommand,
  DisassociateRouteTableCommand,
  type Route,
  type RouteTable as RouteTableT,
  type RouteTableAssociation,
} from "@aws-sdk/client-ec2";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import FormField from "@cloudscape-design/components/form-field";
import Header from "@cloudscape-design/components/header";
import Input from "@cloudscape-design/components/input";
import Link from "@cloudscape-design/components/link";
import Select from "@cloudscape-design/components/select";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Tabs from "@cloudscape-design/components/tabs";
import { useState } from "react";
import { useParams } from "react-router-dom";

import { ec2 } from "../aws";
import { ConfirmModal, Detail, Empty, FormModal } from "../components";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { ResourceTable } from "../ResourceTable";
import {
  byVpc,
  explicitSubnets,
  isMain,
  label,
  listInternetGateways,
  listRouteTables,
  listSubnets,
  nameSpec,
  nameTag,
  routeTablePath,
  vpcCrumb,
  VpcLink,
  VpcSelect,
  yesNo,
} from "./vpcCommon";

const tablesCrumb = { text: "Route tables", path: "/vpc/route-tables" };

export function RouteTables() {
  useBreadcrumbs([vpcCrumb, tablesCrumb]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const [selected, setSelected] = useState<RouteTableT[]>([]);
  const [creating, setCreating] = useState(false);
  const [vpc, setVpc] = useState("");
  const [name, setName] = useState("");
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listRouteTables(region), []);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="vpc-route-tables"
        title="Route tables"
        resourceName="route table"
        description="Where each subnet's traffic goes. A subnet with no explicit association uses its VPC's main route table."
        items={data}
        loading={loading}
        trackBy={(t) => t.RouteTableId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[
          {
            id: "delete",
            text: "Delete route table",
            disabled: !one || isMain(one),
            disabledReason: one && isMain(one) ? "A VPC's main route table goes with the VPC." : "Select a route table.",
          },
        ]}
        onAction={() => setDeleting(true)}
        create={{ text: "Create route table", onClick: () => setCreating(true) }}
        empty={<Empty title="No route tables" />}
        columns={[
          { id: "name", header: "Name", value: (t) => nameTag(t.Tags) ?? "", cell: (t) => nameTag(t.Tags) || "-" },
          {
            id: "id",
            header: "Route table ID",
            value: (t) => t.RouteTableId,
            cell: (t) => (
              <Link href={href(routeTablePath(t.RouteTableId!))} onFollow={follow}>
                {t.RouteTableId}
              </Link>
            ),
          },
          {
            id: "assoc",
            header: "Explicit subnet associations",
            value: (t) => explicitSubnets(t).length,
            cell: (t) => explicitSubnets(t).length,
          },
          { id: "main", header: "Main", value: (t) => yesNo(isMain(t)), cell: (t) => yesNo(isMain(t)) },
          { id: "vpc", header: "VPC", value: (t) => t.VpcId, cell: (t) => <VpcLink id={t.VpcId} /> },
          { id: "owner", header: "Owner ID", hidden: true, value: (t) => t.OwnerId, cell: (t) => t.OwnerId ?? "-" },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create route table"
        submitText="Create route table"
        disabled={!vpc}
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            const out = await ec2(region).send(
              new CreateRouteTableCommand({ VpcId: vpc, TagSpecifications: nameSpec("route-table", name) }),
            );
            notify("success", `Created route table ${out.RouteTable?.RouteTableId}.`);
            setCreating(false);
            setName("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Name" description="Optional. Creates a tag with the key Name.">
          <Input value={name} placeholder="public" onChange={(e) => setName(e.detail.value)} />
        </FormField>
        <VpcSelect region={region} value={vpc} onChange={setVpc} description="The VPC whose subnets it can route." />
      </FormModal>
      <ConfirmModal
        visible={deleting}
        title="Delete route table"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await ec2(region).send(new DeleteRouteTableCommand({ RouteTableId: one.RouteTableId }));
            notify("success", `Deleted route table ${one.RouteTableId}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete route table <b>{one && label(one.RouteTableId, one.Tags)}</b>?
      </ConfirmModal>
    </>
  );
}

/** target is where a route sends its traffic. */
const target = (r: Route) =>
  r.GatewayId ?? r.NatGatewayId ?? r.TransitGatewayId ?? r.VpcPeeringConnectionId ?? r.NetworkInterfaceId ?? r.InstanceId ?? "-";

const routeKey = (r: Route) => r.DestinationCidrBlock ?? r.DestinationIpv6CidrBlock ?? r.DestinationPrefixListId ?? "";

/** RouteTable is a route table's routes and subnet associations. */
export function RouteTable() {
  const id = useParams().id!;
  const { region, notify, fail } = useConsole();
  const table = useLoad(async () => (await listRouteTables(region, [{ Name: "route-table-id", Values: [id] }]))[0], [id]);
  const t = table.data;
  const vpcId = t?.VpcId ?? "";
  useBreadcrumbs([vpcCrumb, tablesCrumb, { text: id, path: routeTablePath(id) }]);
  const subnets = useLoad(async () => (vpcId ? listSubnets(region, byVpc(vpcId)) : []), [vpcId]);
  const gateways = useLoad(
    async () => (vpcId ? listInternetGateways(region, [{ Name: "attachment.vpc-id", Values: [vpcId] }]) : []),
    [vpcId],
  );
  const [tab, setTab] = useState("routes");
  const [route, setRoute] = useState<Route | undefined>();
  const [adding, setAdding] = useState(false);
  const [dest, setDest] = useState("0.0.0.0/0");
  const [gateway, setGateway] = useState("");
  const [assoc, setAssoc] = useState<RouteTableAssociation | undefined>();
  const [associating, setAssociating] = useState(false);
  const [subnet, setSubnet] = useState("");
  const [confirm, setConfirm] = useState<"route" | "assoc" | null>(null);
  const associations = t ? explicitSubnets(t) : [];
  const gatewayOptions = (gateways.data ?? []).map((g) => ({
    value: g.InternetGatewayId!,
    label: g.InternetGatewayId!,
    description: nameTag(g.Tags),
  }));
  const subnetOptions = (subnets.data ?? [])
    .filter((s) => !associations.some((a) => a.SubnetId === s.SubnetId))
    .map((s) => ({ value: s.SubnetId!, label: s.SubnetId!, description: [nameTag(s.Tags), s.CidrBlock, s.AvailabilityZone].filter(Boolean).join(" | ") }));
  const subnetLabel = (id: string | undefined) => {
    const s = subnets.data?.find((x) => x.SubnetId === id);
    return s ? `${s.CidrBlock}${nameTag(s.Tags) ? ` (${nameTag(s.Tags)})` : ""}` : "-";
  };

  return (
    <SpaceBetween size="l">
      <Header variant="h1" actions={<Button iconName="refresh" ariaLabel="Refresh" onClick={table.reload} />}>
        {t ? label(id, t.Tags) : id}
      </Header>
      <Container header={<Header variant="h2">Details</Header>}>
        <ColumnLayout columns={4} variant="text-grid">
          <Detail label="Route table ID">{id}</Detail>
          <Detail label="Main">{t ? yesNo(isMain(t)) : "-"}</Detail>
          <Detail label="Explicit subnet associations">{t ? associations.length : "-"}</Detail>
          <Detail label="VPC">
            <VpcLink id={t?.VpcId} />
          </Detail>
          <Detail label="Owner ID">{t?.OwnerId ?? "-"}</Detail>
        </ColumnLayout>
      </Container>
      <Tabs
        activeTabId={tab}
        onChange={(e) => setTab(e.detail.activeTabId)}
        tabs={[
          {
            id: "routes",
            label: "Routes",
            content: (
              <Table
                header={
                  <Header
                    counter={`(${t?.Routes?.length ?? 0})`}
                    actions={
                      <SpaceBetween direction="horizontal" size="xs">
                        <Button disabled={!route || route.Origin !== "CreateRoute"} onClick={() => setConfirm("route")}>
                          Delete route
                        </Button>
                        <Button variant="primary" onClick={() => setAdding(true)}>
                          Add route
                        </Button>
                      </SpaceBetween>
                    }
                  >
                    Routes
                  </Header>
                }
                loading={table.loading && !t}
                items={t?.Routes ?? []}
                trackBy={routeKey}
                selectionType="single"
                selectedItems={route ? [route] : []}
                onSelectionChange={(e) => setRoute(e.detail.selectedItems[0])}
                ariaLabels={{ itemSelectionLabel: (_, r) => `Select route ${routeKey(r)}`, selectionGroupLabel: "Route selection" }}
                empty={<Empty title="No routes" />}
                columnDefinitions={[
                  { id: "dest", header: "Destination", cell: routeKey },
                  { id: "target", header: "Target", cell: target },
                  {
                    id: "state",
                    header: "Status",
                    cell: (r) =>
                      r.State === "active" ? <StatusIndicator type="success">Active</StatusIndicator> : <StatusIndicator type="error">{r.State ?? "-"}</StatusIndicator>,
                  },
                  { id: "origin", header: "Origin", cell: (r) => r.Origin ?? "-" },
                ]}
              />
            ),
          },
          {
            id: "associations",
            label: "Subnet associations",
            content: (
              <Table
                header={
                  <Header
                    counter={`(${associations.length})`}
                    description={t && isMain(t) ? "Subnets with no explicit association also use this main route table." : undefined}
                    actions={
                      <SpaceBetween direction="horizontal" size="xs">
                        <Button disabled={!assoc} onClick={() => setConfirm("assoc")}>
                          Disassociate
                        </Button>
                        <Button variant="primary" onClick={() => setAssociating(true)}>
                          Associate subnet
                        </Button>
                      </SpaceBetween>
                    }
                  >
                    Explicit subnet associations
                  </Header>
                }
                items={associations}
                trackBy={(a) => a.RouteTableAssociationId!}
                selectionType="single"
                selectedItems={assoc ? [assoc] : []}
                onSelectionChange={(e) => setAssoc(e.detail.selectedItems[0])}
                ariaLabels={{ itemSelectionLabel: (_, a) => `Select ${a.SubnetId}`, selectionGroupLabel: "Association selection" }}
                empty={<Empty title="No explicit subnet associations" />}
                columnDefinitions={[
                  { id: "subnet", header: "Subnet ID", cell: (a) => a.SubnetId },
                  { id: "cidr", header: "IPv4 CIDR", cell: (a) => subnetLabel(a.SubnetId) },
                  { id: "id", header: "Association ID", cell: (a) => a.RouteTableAssociationId },
                ]}
              />
            ),
          },
        ]}
      />
      <FormModal
        visible={adding}
        title="Add route"
        submitText="Add route"
        disabled={!dest.trim() || !gateway}
        onDismiss={() => setAdding(false)}
        onSubmit={async () => {
          try {
            await ec2(region).send(new CreateRouteCommand({ RouteTableId: id, DestinationCidrBlock: dest.trim(), GatewayId: gateway }));
            notify("success", `Added a route to ${dest.trim()}.`);
            setAdding(false);
            table.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Destination" description="An IPv4 CIDR block, such as 0.0.0.0/0 for everything.">
          <Input value={dest} onChange={(e) => setDest(e.detail.value)} />
        </FormField>
        <FormField label="Target" description="An internet gateway attached to this route table's VPC.">
          <Select
            ariaLabel="Internet gateway"
            placeholder="Choose an internet gateway"
            empty="No internet gateway is attached to this VPC"
            selectedOption={gatewayOptions.find((o) => o.value === gateway) ?? null}
            options={gatewayOptions}
            onChange={(e) => setGateway(e.detail.selectedOption.value ?? "")}
          />
        </FormField>
      </FormModal>
      <FormModal
        visible={associating}
        title="Associate subnet"
        submitText="Associate"
        disabled={!subnet}
        onDismiss={() => setAssociating(false)}
        onSubmit={async () => {
          try {
            await ec2(region).send(new AssociateRouteTableCommand({ RouteTableId: id, SubnetId: subnet }));
            notify("success", `Associated ${subnet}.`);
            setAssociating(false);
            setSubnet("");
            table.reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Subnet" description="A subnet in this route table's VPC.">
          <Select
            ariaLabel="Subnet"
            placeholder="Choose a subnet"
            empty="No subnets to associate"
            selectedOption={subnetOptions.find((o) => o.value === subnet) ?? null}
            options={subnetOptions}
            onChange={(e) => setSubnet(e.detail.selectedOption.value ?? "")}
          />
        </FormField>
      </FormModal>
      <ConfirmModal
        visible={confirm !== null}
        title={confirm === "route" ? "Delete route" : "Disassociate subnet"}
        confirmText={confirm === "route" ? "Delete" : "Disassociate"}
        onDismiss={() => setConfirm(null)}
        onConfirm={async () => {
          try {
            if (confirm === "route" && route) {
              await ec2(region).send(new DeleteRouteCommand({ RouteTableId: id, DestinationCidrBlock: route.DestinationCidrBlock }));
              notify("success", `Deleted the route to ${routeKey(route)}.`);
              setRoute(undefined);
            } else if (confirm === "assoc" && assoc) {
              await ec2(region).send(new DisassociateRouteTableCommand({ AssociationId: assoc.RouteTableAssociationId }));
              notify("success", `Disassociated ${assoc.SubnetId}.`);
              setAssoc(undefined);
            }
            table.reload();
          } catch (e) {
            fail(e);
          }
          setConfirm(null);
        }}
      >
        {confirm === "route" ? (
          <>
            Delete the route to <b>{route && routeKey(route)}</b>?
          </>
        ) : (
          <>
            Disassociate <b>{assoc?.SubnetId}</b>? It goes back to the VPC&apos;s main route table.
          </>
        )}
      </ConfirmModal>
    </SpaceBetween>
  );
}
