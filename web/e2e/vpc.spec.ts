import type { Page } from "@playwright/test";

import { expect, modal, open, test } from "./fixtures";

/** row is the table row that holds text. */
const row = (page: Page, text: string | RegExp) => page.getByRole("row").filter({ hasText: text });

/** choose picks an option in one of the open modal's selects. */
async function choose(page: Page, select: string, option: string | RegExp) {
  await modal(page).getByRole("button", { name: select }).click();
  await page.getByRole("option", { name: option }).click();
}

async function action(page: Page, name: string) {
  await page.getByRole("button", { name: "Actions" }).click();
  await page.getByRole("menuitem", { name }).click();
}

async function createVpc(page: Page, name: string, cidr: string) {
  await open(page, "/vpc/vpcs");
  await page.getByRole("button", { name: "Create VPC" }).click();
  await modal(page).getByLabel("Name tag").fill(name);
  await modal(page).getByLabel("IPv4 CIDR").fill(cidr);
  await modal(page).getByRole("button", { name: "Create VPC" }).click();
  await expect(row(page, cidr)).toContainText(name);
}

async function createSubnet(page: Page, vpcName: string, cidr: string) {
  await open(page, "/vpc/subnets");
  await page.getByRole("button", { name: "Create subnet" }).click();
  await choose(page, "VPC", new RegExp(vpcName));
  await modal(page).getByLabel("IPv4 subnet CIDR block").fill(cidr);
  await modal(page).getByRole("button", { name: "Create subnet" }).click();
  await expect(row(page, cidr)).toBeVisible();
}

/** defaultVpcId reads the default VPC's ID from the VPC list. */
async function defaultVpcId(page: Page): Promise<string> {
  await open(page, "/vpc/vpcs");
  const link = row(page, "172.31.0.0/16").getByRole("link", { name: /^vpc-/ });
  await expect(link).toBeVisible();
  return (await link.textContent())!;
}

test("VPC: the default VPC and its subnet in each zone are listed", async ({ console: page }) => {
  await open(page, "/vpc/vpcs");
  const def = row(page, "172.31.0.0/16");
  await expect(def).toHaveCount(1);
  await expect(def).toContainText("Available");
  await expect(def.getByRole("cell").nth(5)).toHaveText("Yes");

  await open(page, "/vpc/subnets");
  // us-east-1 has six zones, and the default VPC a /20 in each.
  const subnets = row(page, /172\.31\.\d+\.0\/20/);
  await expect(subnets).toHaveCount(6);
  // Cells: selection, name, ID, state, VPC, CIDR, available addresses.
  await expect(row(page, "172.31.16.0/20").getByRole("cell").nth(6)).toHaveText("4091");
  await expect(row(page, "us-east-1f")).toHaveCount(1);
});

test("VPC: create a VPC and a subnet in it", async ({ console: page }) => {
  await createVpc(page, "app", "10.0.0.0/16");
  await expect(row(page, "10.0.0.0/16")).toContainText(/vpc-[0-9a-f]+/);
  await createSubnet(page, "app", "10.0.1.0/24");
  // Five of a /24's 256 addresses are reserved: only the API counts them.
  await expect(row(page, "10.0.1.0/24").getByRole("cell").nth(6)).toHaveText("251");
});

test("VPC: add and delete an inbound security group rule", async ({ console: page }) => {
  await open(page, "/vpc/security-groups");
  await page.getByRole("button", { name: "Create security group" }).click();
  await modal(page).getByLabel("Security group name").fill("web");
  await modal(page).getByLabel("Description").fill("web tier");
  await choose(page, "VPC", /172\.31\.0\.0\/16/);
  await modal(page).getByRole("button", { name: "Create security group" }).click();
  await row(page, "web tier").getByRole("link", { name: /^sg-/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: /sg-.* - web/ })).toBeVisible();

  await page.getByRole("button", { name: "Add rule" }).click();
  await modal(page).getByLabel("Port range").fill("443");
  await modal(page).getByLabel("Description", { exact: true }).fill("https");
  await modal(page).getByRole("button", { name: "Add rule" }).click();
  const rule = row(page, "https");
  // Cells: selection, rule ID, IP version, type, port range, source.
  await expect(rule.getByRole("cell").nth(4)).toHaveText("443");
  await expect(rule).toContainText("0.0.0.0/0");
  await expect(rule).toContainText("TCP");
  await expect(rule.getByRole("cell").nth(1)).toHaveText(/^sgr-[0-9a-f]+$/);

  await rule.getByRole("checkbox").click();
  await action(page, "Delete rules");
  await modal(page).getByRole("button", { name: "Delete" }).click();
  await expect(row(page, "https")).toHaveCount(0);
  await expect(page.getByText("No inbound rules")).toBeVisible();
});

test("VPC: a VPC with a subnet cannot be deleted until the subnet is", async ({ console: page }) => {
  await createVpc(page, "doomed", "10.9.0.0/16");
  await createSubnet(page, "doomed", "10.9.1.0/24");

  await open(page, "/vpc/vpcs");
  await row(page, "10.9.0.0/16").getByRole("radio").click();
  await action(page, "Delete VPC");
  await modal(page).getByRole("button", { name: "Delete" }).click();
  await expect(page.getByText(/DependencyViolation/)).toBeVisible();
  await expect(row(page, "10.9.0.0/16")).toHaveCount(1);

  await open(page, "/vpc/subnets");
  await row(page, "10.9.1.0/24").getByRole("radio").click();
  await action(page, "Delete subnet");
  await modal(page).getByRole("button", { name: "Delete" }).click();
  await expect(row(page, "10.9.1.0/24")).toHaveCount(0);

  await open(page, "/vpc/vpcs");
  await row(page, "10.9.0.0/16").getByRole("radio").click();
  await action(page, "Delete VPC");
  await modal(page).getByRole("button", { name: "Delete" }).click();
  await expect(row(page, "10.9.0.0/16")).toHaveCount(0);
  await expect(row(page, "172.31.0.0/16")).toHaveCount(1);
});

test("VPC: create an internet gateway and attach it to a VPC", async ({ console: page }) => {
  const vpcId = await defaultVpcId(page);
  await createVpc(page, "attach-me", "10.7.0.0/16");
  const target = row(page, "10.7.0.0/16").getByRole("link", { name: /^vpc-/ });
  const targetId = (await target.textContent())!;
  expect(targetId).not.toBe(vpcId);

  await open(page, "/vpc/internet-gateways");
  await page.getByRole("button", { name: "Create internet gateway" }).click();
  await modal(page).getByLabel("Name tag").fill("edge");
  await modal(page).getByRole("button", { name: "Create internet gateway" }).click();
  const igw = row(page, "edge");
  await expect(igw).toContainText("Detached");

  await igw.getByRole("radio").click();
  await action(page, "Attach to VPC");
  await choose(page, "VPC", /attach-me/);
  await modal(page).getByRole("button", { name: "Attach internet gateway" }).click();
  await expect(igw).toContainText("Attached");
  await expect(igw.getByRole("link", { name: targetId })).toBeVisible();
});
