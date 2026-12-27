import { expect, modal, open, test } from "./fixtures";

test("Lambda: create a Node.js function, test it, see the result", async ({ console: page }) => {
  await open(page, "/lambda/functions");
  await page.getByRole("button", { name: "Create function" }).click();
  await modal(page).getByLabel("Function name").fill("hello");
  await modal(page).getByRole("button", { name: "Create function" }).click();
  await page.getByRole("link", { name: "hello", exact: true }).click();
  await expect(page.getByText("Active").first()).toBeVisible({ timeout: 30_000 });

  await page.getByRole("tab", { name: "Test" }).click();
  await page.getByRole("button", { name: "Test", exact: true }).click();
  // Only a real invoke shows these: the handler code on the page holds
  // "statusCode: 200" and the message, but not the escaped JSON body.
  await expect(page.getByText("Succeeded")).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText(/round trip, status 200/)).toBeVisible();
  await expect(page.getByText(/"body": "\\"Hello from localaws\\""/)).toBeVisible();
});

test("CloudWatch Logs: create a group and a stream, see an event put through the API", async ({ console: page, request }) => {
  await open(page, "/logs/groups");
  await page.getByRole("button", { name: "Create log group" }).click();
  await modal(page).getByLabel("Log group name").fill("/app/api");
  await modal(page).getByRole("button", { name: "Create", exact: true }).click();
  await page.getByRole("link", { name: "/app/api" }).click();

  await page.getByRole("button", { name: "Create log stream" }).click();
  await modal(page).getByLabel("Log stream name").fill("web-1");
  await modal(page).getByRole("button", { name: "Create", exact: true }).click();
  await expect(page.getByRole("link", { name: "web-1" })).toBeVisible();

  const put = await request.post("/", {
    headers: { "Content-Type": "application/x-amz-json-1.1", "X-Amz-Target": "Logs_20140328.PutLogEvents" },
    data: { logGroupName: "/app/api", logStreamName: "web-1", logEvents: [{ timestamp: Date.now(), message: "GET /health 200" }] },
  });
  expect(put.ok()).toBeTruthy();

  await page.getByRole("link", { name: "web-1" }).click();
  await expect(page.getByText("GET /health 200")).toBeVisible();
});
