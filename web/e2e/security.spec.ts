import { expect, modal, open, test } from "./fixtures";

test("IAM: create a user and an access key", async ({ console: page }) => {
  await open(page, "/iam/users");
  await page.getByRole("button", { name: "Create user" }).click();
  await modal(page).getByLabel("User name").fill("ci-deployer");
  await modal(page).getByRole("button", { name: "Create user" }).click();
  await page.getByRole("link", { name: "ci-deployer" }).click();

  await page.getByRole("tab", { name: "Security credentials" }).click();
  await page.getByRole("button", { name: "Create access key" }).click();
  await expect(page.getByText(/^AKIA[A-Z0-9]{16}$/).first()).toBeVisible();
});

test("IAM: create a role with a trust policy", async ({ console: page }) => {
  await open(page, "/iam/roles");
  await page.getByRole("button", { name: "Create role" }).click();
  await modal(page).getByLabel("Role name").fill("my-function-role");
  await modal(page).getByRole("button", { name: "Create role" }).click();
  await page.getByRole("link", { name: "my-function-role" }).click();
  await expect(page.getByText("arn:aws:iam::000000000000:role/my-function-role")).toBeVisible();
});

test("KMS: create a key with an alias", async ({ console: page }) => {
  await open(page, "/kms/keys");
  await page.getByRole("button", { name: "Create key" }).click();
  await modal(page).getByLabel("Alias").fill("alias/orders");
  await modal(page).getByRole("button", { name: "Create key" }).click();
  await expect(page.getByText("alias/orders").first()).toBeVisible();
  await page.getByRole("link", { name: /^[0-9a-f-]{36}$/ }).first().click();
  await expect(page.getByText("Enabled").first()).toBeVisible();
});
