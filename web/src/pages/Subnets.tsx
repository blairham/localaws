import { CreateSubnetCommand, DeleteSubnetCommand, type Subnet } from "@aws-sdk/client-ec2";
import FormField from "@cloudscape-design/components/form-field";
import Input from "@cloudscape-design/components/input";
import Select from "@cloudscape-design/components/select";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import { useState } from "react";

import { ec2 } from "../aws";
import { ConfirmModal, Empty, FormModal } from "../components";
import { useBreadcrumbs, useConsole, useLoad } from "../context";
import { ResourceTable } from "../ResourceTable";
import { label, listSubnets, listZones, nameSpec, nameTag, vpcCrumb, VpcLink, VpcSelect, yesNo } from "./vpcCommon";

export function Subnets() {
  useBreadcrumbs([vpcCrumb, { text: "Subnets", path: "/vpc/subnets" }]);
  const { region, notify, fail } = useConsole();
  const [selected, setSelected] = useState<Subnet[]>([]);
  const [creating, setCreating] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const { data, loading, reload } = useLoad(() => listSubnets(region), []);
  const one = selected.length === 1 ? selected[0] : undefined;

  return (
    <>
      <ResourceTable
        id="vpc-subnets"
        title="Subnets"
        resourceName="subnet"
        description="Ranges of a VPC's addresses, each in one Availability Zone."
        items={data}
        loading={loading}
        trackBy={(s) => s.SubnetId!}
        selectionType="single"
        selectedItems={selected}
        onSelectionChange={setSelected}
        onRefresh={reload}
        actions={[{ id: "delete", text: "Delete subnet", disabled: !one, disabledReason: "Select a subnet." }]}
        onAction={() => setDeleting(true)}
        create={{ text: "Create subnet", onClick: () => setCreating(true) }}
        empty={<Empty title="No subnets">Create a subnet in a VPC.</Empty>}
        columns={[
          { id: "name", header: "Name", value: (s) => nameTag(s.Tags) ?? "", cell: (s) => nameTag(s.Tags) || "-" },
          { id: "id", header: "Subnet ID", value: (s) => s.SubnetId, cell: (s) => s.SubnetId },
          {
            id: "state",
            header: "State",
            value: (s) => s.State,
            cell: (s) =>
              s.State === "available" ? <StatusIndicator type="success">Available</StatusIndicator> : (s.State ?? "-"),
          },
          { id: "vpc", header: "VPC", value: (s) => s.VpcId, cell: (s) => <VpcLink id={s.VpcId} /> },
          { id: "cidr", header: "IPv4 CIDR", value: (s) => s.CidrBlock, cell: (s) => s.CidrBlock ?? "-" },
          {
            id: "available",
            header: "Available IPv4 addresses",
            value: (s) => s.AvailableIpAddressCount,
            cell: (s) => s.AvailableIpAddressCount ?? "-",
          },
          { id: "az", header: "Availability Zone", value: (s) => s.AvailabilityZone, cell: (s) => s.AvailabilityZone ?? "-" },
          { id: "azid", header: "Availability Zone ID", hidden: true, value: (s) => s.AvailabilityZoneId, cell: (s) => s.AvailabilityZoneId ?? "-" },
          { id: "default", header: "Default subnet", value: (s) => yesNo(s.DefaultForAz), cell: (s) => yesNo(s.DefaultForAz) },
          {
            id: "public",
            header: "Auto-assign public IP",
            value: (s) => yesNo(s.MapPublicIpOnLaunch),
            cell: (s) => yesNo(s.MapPublicIpOnLaunch),
          },
        ]}
      />
      <CreateSubnetModal
        visible={creating}
        onDismiss={() => setCreating(false)}
        onCreated={() => {
          setCreating(false);
          reload();
        }}
      />
      <ConfirmModal
        visible={deleting}
        title="Delete subnet"
        confirmText="Delete"
        onDismiss={() => setDeleting(false)}
        onConfirm={async () => {
          if (!one) return;
          try {
            await ec2(region).send(new DeleteSubnetCommand({ SubnetId: one.SubnetId }));
            notify("success", `Deleted subnet ${one.SubnetId}.`);
            setSelected([]);
            reload();
          } catch (e) {
            fail(e);
          }
          setDeleting(false);
        }}
      >
        Delete subnet <b>{one && label(one.SubnetId, one.Tags)}</b> ({one?.CidrBlock})?
      </ConfirmModal>
    </>
  );
}

function CreateSubnetModal({ visible, onDismiss, onCreated }: { visible: boolean; onDismiss: () => void; onCreated: () => void }) {
  const { region, notify, fail } = useConsole();
  const [vpc, setVpc] = useState("");
  const [name, setName] = useState("");
  const [cidr, setCidr] = useState("");
  const [zone, setZone] = useState("");
  const zones = useLoad(() => listZones(region), []);
  const zoneOptions = [
    { value: "", label: "No preference" },
    ...(zones.data ?? []).map((z) => ({ value: z.ZoneName!, label: z.ZoneName!, description: z.ZoneId })),
  ];
  return (
    <FormModal
      visible={visible}
      title="Create subnet"
      submitText="Create subnet"
      disabled={!vpc || !cidr.trim()}
      onDismiss={onDismiss}
      onSubmit={async () => {
        try {
          const out = await ec2(region).send(
            new CreateSubnetCommand({
              VpcId: vpc,
              CidrBlock: cidr.trim(),
              AvailabilityZone: zone || undefined,
              TagSpecifications: nameSpec("subnet", name),
            }),
          );
          notify("success", `Created subnet ${out.Subnet?.SubnetId}.`);
          setName("");
          setCidr("");
          onCreated();
        } catch (e) {
          fail(e);
        }
      }}
    >
      <VpcSelect region={region} value={vpc} onChange={setVpc} description="The VPC the subnet's addresses come from." />
      <FormField label="Subnet name" description="Optional. Creates a tag with the key Name.">
        <Input value={name} placeholder="my-subnet" onChange={(e) => setName(e.detail.value)} />
      </FormField>
      <FormField label="Availability Zone">
        <Select
          ariaLabel="Availability Zone"
          statusType={zones.loading ? "loading" : "finished"}
          selectedOption={zoneOptions.find((o) => o.value === zone) ?? zoneOptions[0]}
          options={zoneOptions}
          onChange={(e) => setZone(e.detail.selectedOption.value ?? "")}
        />
      </FormField>
      <FormField label="IPv4 subnet CIDR block" description="Inside the VPC's block and apart from its other subnets.">
        <Input value={cidr} placeholder="10.0.1.0/24" onChange={(e) => setCidr(e.detail.value)} />
      </FormField>
    </FormModal>
  );
}
