import {
  AttachInternetGatewayCommand,
  CreateInternetGatewayCommand,
  DeleteInternetGatewayCommand,
  DetachInternetGatewayCommand,
  type InternetGateway,
} from "@aws-sdk/client-ec2";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import { useState } from "react";

import { ec2 } from "../aws";
import { ConfirmModal, Empty, FormModal } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { ResourceTable } from "../ResourceTable";
import { label, listInternetGateways, nameSpec, nameTag, vpcCrumb, VpcLink, VpcSelect } from "./vpcCommon";

/**
 * attachedVpc is the VPC a gateway is attached to, or nothing. EC2 reports an
 * attached internet gateway's attachment as "available", a state the SDK's
 * AttachmentStatus does not list.
 */
const attachedVpc = (g: InternetGateway) =>
  g.Attachments?.find((a) => (a.State as string) === "available" || a.State === "attached")?.VpcId;

export function InternetGateways() {
  useBreadcrumbs([vpcCrumb, { text: "Internet gateways", path: "/vpc/internet-gateways" }]);
  const { region, notify, fail } = useConsole();
  const [selected, setSelected] = useState<InternetGateway[]>([]);
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [attaching, setAttaching] = useState(false);
  const [vpc, setVpc] = useState("");
  const [confirm, setConfirm] = useState<"detach" | "delete" | null>(null);
  const { data, loading, reload } = useLoad(() => listInternetGateways(region), []);
  // The selection as the latest listing has it, so an attach or detach shows at once.
  const one = selected.length === 1 ? (data?.find((g) => g.InternetGatewayId === selected[0].InternetGatewayId) ?? selected[0]) : undefined;
  const attached = one && attachedVpc(one);
  const run = async (what: () => Promise<unknown>, msg: string) => {
    try {
      await what();
      notify("success", msg);
      reload();
      return true;
    } catch (e) {
      fail(e);
      return false;
    }
  };

  return (
    <>
      <ResourceTable
        id="vpc-internet-gateways"
        title="Internet gateways"
        resourceName="internet gateway"
        description="A VPC's route to the internet. A VPC has at most one attached."
        items={data}
        loading={loading}
        trackBy={(g) => g.InternetGatewayId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[
          { id: "attach", text: "Attach to VPC", disabled: !one || !!attached, disabledReason: attached ? "It is already attached." : "Select a gateway." },
          { id: "detach", text: "Detach from VPC", disabled: !attached, disabledReason: one ? "It is not attached." : "Select a gateway." },
          { id: "delete", text: "Delete internet gateway", disabled: !one, disabledReason: "Select a gateway." },
        ]}
        onAction={(id) => (id === "attach" ? setAttaching(true) : setConfirm(id as "detach" | "delete"))}
        create={{ text: "Create internet gateway", onClick: () => setCreating(true) }}
        empty={<Empty title="No internet gateways" />}
        columns={[
          { id: "name", header: "Name", value: (g) => nameTag(g.Tags) ?? "", cell: (g) => nameTag(g.Tags) || "-" },
          { id: "id", header: "Internet gateway ID", value: (g) => g.InternetGatewayId, cell: (g) => g.InternetGatewayId },
          {
            id: "state",
            header: "State",
            value: (g) => (attachedVpc(g) ? "Attached" : "Detached"),
            cell: (g) =>
              attachedVpc(g) ? <StatusIndicator type="success">Attached</StatusIndicator> : <StatusIndicator type="stopped">Detached</StatusIndicator>,
          },
          { id: "vpc", header: "VPC ID", value: (g) => attachedVpc(g) ?? "", cell: (g) => <VpcLink id={attachedVpc(g)} /> },
          { id: "owner", header: "Owner", hidden: true, value: (g) => g.OwnerId, cell: (g) => g.OwnerId ?? "-" },
        ]}
      />
      <FormModal
        visible={creating}
        title="Create internet gateway"
        submitText="Create internet gateway"
        onDismiss={() => setCreating(false)}
        onSubmit={async () => {
          try {
            const out = await ec2(region).send(new CreateInternetGatewayCommand({ TagSpecifications: nameSpec("internet-gateway", name) }));
            notify("success", `Created internet gateway ${out.InternetGateway?.InternetGatewayId}.`);
            setCreating(false);
            setName("");
            reload();
          } catch (e) {
            fail(e);
          }
        }}
      >
        <FormField label="Name tag" description="Optional. Creates a tag with the key Name.">
          <Input value={name} placeholder="my-igw" onChange={(e) => setName(e.detail.value)} />
        </FormField>
      </FormModal>
      <FormModal
        visible={attaching}
        title="Attach to VPC"
        submitText="Attach internet gateway"
        disabled={!vpc}
        onDismiss={() => setAttaching(false)}
        onSubmit={async () => {
          if (!one) return;
          if (await run(() => ec2(region).send(new AttachInternetGatewayCommand({ InternetGatewayId: one.InternetGatewayId, VpcId: vpc })), `Attached ${one.InternetGatewayId} to ${vpc}.`)) {
            setAttaching(false);
            setSelected([]);
          }
        }}
      >
        <VpcSelect region={region} value={vpc} onChange={setVpc} description="A VPC with no internet gateway attached." />
      </FormModal>
      <ConfirmModal
        visible={confirm !== null}
        title={confirm === "detach" ? "Detach from VPC" : "Delete internet gateway"}
        confirmText={confirm === "detach" ? "Detach" : "Delete"}
        onDismiss={() => setConfirm(null)}
        onConfirm={async () => {
          if (!one) return;
          if (confirm === "detach") {
            await run(() => ec2(region).send(new DetachInternetGatewayCommand({ InternetGatewayId: one.InternetGatewayId, VpcId: attached })), `Detached ${one.InternetGatewayId}.`);
          } else if (await run(() => ec2(region).send(new DeleteInternetGatewayCommand({ InternetGatewayId: one.InternetGatewayId })), `Deleted ${one.InternetGatewayId}.`)) {
            setSelected([]);
          }
          setConfirm(null);
        }}
      >
        {confirm === "detach" ? (
          <>
            Detach <b>{one && label(one.InternetGatewayId, one.Tags)}</b> from <b>{attached}</b>?
          </>
        ) : (
          <>
            Delete internet gateway <b>{one && label(one.InternetGatewayId, one.Tags)}</b>?
          </>
        )}
      </ConfirmModal>
    </>
  );
}
