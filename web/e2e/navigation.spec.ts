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
  // A page is a feature of its service.
  await page.getByRole("option", { name: /^Roles.*IAM feature/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Roles" })).toBeVisible();
});

test("the Services panel lists services by category", async ({ console: page }) => {
  await open(page, "/lambda");
  await open(page, "/");
  await page.getByRole("button", { name: "Services", exact: true }).click();
  const panel = page.getByRole("dialog", { name: "Services" });
  // It opens on the recently visited.
  await expect(panel.getByRole("heading", { name: "Recently visited" })).toBeVisible();
  await expect(panel.getByRole("link", { name: "Lambda", exact: true })).toBeVisible();
  await panel.getByRole("link", { name: "Application integration" }).click();
  await expect(panel.getByRole("link", { name: "Lambda", exact: true })).toHaveCount(0);
  await expect(panel.getByRole("link", { name: "Simple Queue Service" })).toBeVisible();
  await panel.getByRole("link", { name: "EventBridge" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "EventBridge" })).toBeVisible();
  await expect(panel).toHaveCount(0);
});

test("the All services page lists every category", async ({ console: page }) => {
  await open(page, "/");
  await page.getByRole("button", { name: "All services" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "All services" })).toBeVisible();
  const security = page.getByRole("region", { name: "Security, identity and compliance" });
  for (const name of ["IAM", "Key Management Service", "Secrets Manager"]) {
    await expect(security.getByRole("link", { name })).toBeVisible();
  }
  await security.getByRole("link", { name: "Secrets Manager" }).click();
  await expect(page).toHaveURL(/#\/secretsmanager$/);
});

test("the search finds resources in the region by name", async ({ console: page }) => {
  await open(page, "/sqs/queues");
  await page.getByRole("button", { name: "Create queue" }).click();
  await modal(page).getByLabel("Name").fill("invoices-dlq");
  await modal(page).getByRole("button", { name: "Create queue" }).click();
  await expect(page.getByRole("link", { name: "invoices-dlq" })).toBeVisible();
  await open(page, "/");
  await page.getByRole("combobox", { name: "Search services" }).fill("invoices");
  await page.getByRole("option", { name: /invoices-dlq.*Simple Queue Service queues/ }).click();
  await expect(page).toHaveURL(/#\/sqs\/queues\/invoices-dlq$/);
  await expect(page.getByRole("heading", { level: 1, name: "invoices-dlq" })).toBeVisible();
});

test("the console home counts resources by service", async ({ console: page }) => {
  await open(page, "/");
  await expect(page.getByTestId("resources-sqs")).toHaveText("0");
  await open(page, "/sqs/queues");
  await page.getByRole("button", { name: "Create queue" }).click();
  await modal(page).getByLabel("Name").fill("one");
  await modal(page).getByRole("button", { name: "Create queue" }).click();
  await expect(page.getByRole("link", { name: "one", exact: true })).toBeVisible();
  await open(page, "/");
  await expect(page.getByTestId("resources-sqs")).toHaveText("1");
});

test("the top bar is light in light mode and dark in dark mode", async ({ console: page }) => {
  const background = () =>
    page.evaluate(() => {
      // The first element in the bar that paints a background.
      const el = [...document.querySelectorAll("#top-nav *")].find((e) => !/rgba\(0, 0, 0, 0\)|transparent/.test(getComputedStyle(e).backgroundColor))!;
      const rgb = getComputedStyle(el).backgroundColor.match(/\d+/g)!.map(Number);
      return rgb[0] + rgb[1] + rgb[2];
    });
  await open(page, "/");
  expect(await background()).toBeGreaterThan(600);
  await page.evaluate(() => localStorage.setItem("localaws.dark", "true"));
  await page.reload();
  await expect(page.getByRole("heading", { level: 1, name: "Console Home" })).toBeVisible();
  expect(await background()).toBeLessThan(150);
});

test("a service's side navigation holds its own pages, and the home has none", async ({ console: page }) => {
  await open(page, "/");
  await expect(page.getByRole("heading", { level: 1, name: "Console Home" })).toBeVisible();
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
  for (const id of ["lambda", "s3", "dynamodb", "kinesis", "sqs", "sns", "events", "logs", "ssm", "iam", "kms", "secretsmanager", "vpc"]) {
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
