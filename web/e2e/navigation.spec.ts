import { expect, modal, open, test } from "./fixtures";

test("the service search finds a service by abbreviation and opens its overview", async ({ console: page }) => {
  await open(page, "/");
  const search = page.getByRole("combobox", { name: "Search services" });
  await search.fill("sqs");
  await page.getByRole("option", { name: /Simple Queue Service/ }).first().click();
  await expect(page.getByRole("heading", { level: 1, name: "Simple Queue Service" })).toBeVisible();
  await expect(page).toHaveURL(/#\/sqs$/);
});

test("Alt+S focuses the service search, and a page name finds its page", async ({ console: page }) => {
  await open(page, "/");
  await page.keyboard.press("Alt+s");
  const search = page.getByRole("combobox", { name: "Search services" });
  await expect(search).toBeFocused();
  await search.fill("roles");
  await page.getByRole("option", { name: "IAM: Roles" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Roles" })).toBeVisible();
});

test("the Services menu lists services by category", async ({ console: page }) => {
  await open(page, "/");
  await page.getByRole("button", { name: "Services" }).click();
  const menu = page.getByRole("menu");
  for (const group of ["Compute", "Storage", "Database", "Analytics", "Application integration", "Security, identity and compliance"]) {
    await expect(menu.getByText(group, { exact: true })).toBeVisible();
  }
  await page.getByRole("menuitem", { name: "EventBridge" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "EventBridge" })).toBeVisible();
});

test("a service's side navigation holds its own pages, and the home has none", async ({ console: page }) => {
  await open(page, "/");
  await expect(page.getByRole("heading", { level: 1, name: "localaws console" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Console home" })).toHaveCount(0);

  await open(page, "/iam/users");
  const nav = page.locator("nav").filter({ has: page.getByRole("link", { name: "Overview" }) });
  for (const name of ["IAM", "Overview", "Users", "Roles", "Policies", "Console home"]) {
    await expect(nav.getByRole("link", { name, exact: true })).toBeVisible();
  }
  await expect(nav.getByRole("link", { name: "Buckets" })).toHaveCount(0);
  await nav.getByRole("link", { name: "Roles", exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Roles" })).toBeVisible();
});

test("a service's overview counts what it holds", async ({ console: page }) => {
  await open(page, "/sqs");
  await expect(page.getByTestId("count-/sqs/queues")).toHaveText("0");
  for (const name of ["a", "b"]) {
    await open(page, "/sqs/queues");
    await page.getByRole("button", { name: "Create queue" }).click();
    await modal(page).getByLabel("Name").fill(name);
    await modal(page).getByRole("button", { name: "Create queue" }).click();
    await expect(page.getByRole("link", { name, exact: true })).toBeVisible();
  }
  await open(page, "/sqs");
  await expect(page.getByTestId("count-/sqs/queues")).toHaveText("2");
});

test("the console home shows recently visited services", async ({ console: page }) => {
  await open(page, "/kinesis/streams");
  await open(page, "/lambda");
  await open(page, "/");
  const recent = page.getByTestId("recent");
  await expect(recent.getByRole("link", { name: "Lambda" })).toBeVisible();
  await expect(recent.getByRole("link", { name: "Kinesis" })).toBeVisible();
});

test("every service's overview renders its resource counts", async ({ console: page }) => {
  for (const id of ["lambda", "s3", "dynamodb", "kinesis", "sqs", "sns", "events", "logs", "ssm", "iam", "kms", "secretsmanager"]) {
    await open(page, `/${id}`);
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await expect(page.getByText("Resources")).toBeVisible();
    // A count, not an error, under each section.
    await expect(page.locator('[data-testid^="count-"]').first()).toHaveText(/^\d+$/);
  }
});

test("the search matches names, not descriptions, and offers no free-text entry", async ({ console: page }) => {
  await open(page, "/");
  await page.getByRole("combobox", { name: "Search services" }).fill("key");
  await expect(page.getByRole("option", { name: /Key Management Service/ }).first()).toBeVisible();
  // DynamoDB's description says "Key-value"; its name does not.
  await expect(page.getByRole("option", { name: /DynamoDB/ })).toHaveCount(0);
  await expect(page.getByRole("option", { name: /Search for/ })).toHaveCount(0);
});
