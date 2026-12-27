import { expect, modal, open, test } from "./fixtures";

test("S3: create a bucket, upload a file, see and delete it", async ({ console: page }) => {
  await open(page, "/s3/buckets");
  await page.getByRole("button", { name: "Create bucket" }).click();
  await modal(page).getByLabel("Bucket name").fill("reports");
  await modal(page).getByRole("button", { name: "Create bucket" }).click();
  await page.getByRole("link", { name: "reports", exact: true }).click();

  await page.locator('input[type="file"]').setInputFiles({ name: "q4.csv", mimeType: "text/csv", buffer: Buffer.from("a,b\n1,2\n") });
  await expect(page.getByText("Uploaded 1 object.")).toBeVisible();
  const row = page.getByRole("row", { name: /q4\.csv/ });
  await expect(row).toBeVisible();

  await row.getByRole("checkbox").check();
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  await modal(page).getByRole("button", { name: "Delete", exact: true }).click();
  await expect(page.getByText("No objects")).toBeVisible();
});

test("DynamoDB: create a table and an item, then see it", async ({ console: page }) => {
  await open(page, "/dynamodb/tables");
  await page.getByRole("button", { name: "Create table" }).click();
  await modal(page).getByLabel("Table name").fill("orders");
  await modal(page).getByRole("textbox", { name: "Partition key" }).fill("id");
  await modal(page).getByRole("button", { name: "Create table" }).click();
  await page.getByRole("link", { name: "orders", exact: true }).click();

  await page.getByRole("button", { name: "Create item" }).click();
  await modal(page).locator("textarea").fill('{"id": "o-1", "total": 42}');
  await modal(page).getByRole("button", { name: "Create item" }).click();
  await expect(page.getByRole("cell", { name: "o-1" })).toBeVisible();
  await expect(page.getByRole("cell", { name: "42", exact: true })).toBeVisible();
});

test("Secrets Manager: store a secret and retrieve its value", async ({ console: page }) => {
  await open(page, "/secretsmanager/secrets");
  await page.getByRole("button", { name: "Store a new secret" }).click();
  await modal(page).getByLabel("Secret name").fill("prod/db/password");
  await modal(page).getByPlaceholder("Key").first().fill("password");
  await modal(page).getByPlaceholder("Value").first().fill("hunter2");
  await modal(page).getByRole("button", { name: "Store", exact: true }).click();
  await page.getByRole("link", { name: "prod/db/password" }).click();

  await page.getByRole("button", { name: "Retrieve secret value" }).click();
  await expect(page.getByText("hunter2")).toBeVisible();
});

test("Parameter Store: create a parameter and read it", async ({ console: page }) => {
  await open(page, "/ssm/parameters");
  await page.getByRole("button", { name: "Create parameter" }).click();
  await modal(page).getByLabel("Name").fill("/app/prod/db-url");
  await modal(page).getByLabel("Value").fill("postgres://db:5432/app");
  await modal(page).getByRole("button", { name: "Create parameter" }).click();
  await page.getByRole("link", { name: "/app/prod/db-url" }).click();
  await expect(page.getByText("postgres://db:5432/app")).toBeVisible();
});
