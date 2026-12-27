import { expect, modal, open, test } from "./fixtures";

test("SQS: create a queue, send a message, poll it back", async ({ console: page }) => {
  await open(page, "/sqs/queues");
  await page.getByRole("button", { name: "Create queue" }).click();
  await modal(page).getByLabel("Name").fill("orders");
  await modal(page).getByRole("button", { name: "Create queue" }).click();
  await page.getByRole("link", { name: "orders", exact: true }).click();

  await page.getByLabel("Message body").fill('{"orderId":"o-1"}');
  await page.getByRole("button", { name: "Send message" }).click();
  await page.getByRole("button", { name: "Poll for messages" }).click();
  await expect(page.getByRole("cell", { name: /"orderId": "o-1"/ })).toBeVisible();
});

test("SNS: a topic delivers to a subscribed queue", async ({ console: page }) => {
  await open(page, "/sqs/queues");
  await page.getByRole("button", { name: "Create queue" }).click();
  await modal(page).getByLabel("Name").fill("fanout");
  await modal(page).getByRole("button", { name: "Create queue" }).click();
  await expect(page.getByRole("link", { name: "fanout", exact: true })).toBeVisible();

  await open(page, "/sns/topics");
  await page.getByRole("button", { name: "Create topic" }).click();
  await modal(page).getByLabel("Name").fill("events");
  await modal(page).getByRole("button", { name: "Create topic" }).click();
  await page.getByRole("link", { name: "events", exact: true }).click();

  await page.getByRole("button", { name: "Create subscription" }).click();
  const sub = modal(page);
  await sub.getByRole("button", { name: /Protocol/ }).click();
  await page.getByRole("option", { name: /SQS/ }).click();
  await sub.getByRole("button", { name: /Queue/ }).click();
  await page.getByRole("option", { name: /fanout/ }).click();
  await sub.getByRole("button", { name: "Create subscription" }).click();
  await expect(page.getByText(/arn:aws:sqs:us-east-1:000000000000:fanout/).first()).toBeVisible();

  await page.getByLabel("Message body").fill("hello from sns");
  await page.getByRole("button", { name: "Publish message" }).click();
  await expect(page.getByText(/Published/i).first()).toBeVisible();

  await open(page, "/sqs/queues/fanout");
  await page.getByRole("button", { name: "Poll for messages" }).click();
  await expect(page.getByText(/hello from sns/).first()).toBeVisible();
});

test("EventBridge: a rule routes a sent event to a queue, as only its input path", async ({ console: page }) => {
  await open(page, "/sqs/queues");
  await page.getByRole("button", { name: "Create queue" }).click();
  await modal(page).getByLabel("Name").fill("placed");
  await modal(page).getByRole("button", { name: "Create queue" }).click();
  await expect(page.getByRole("link", { name: "placed", exact: true })).toBeVisible();

  await open(page, "/events/buses");
  await page.getByRole("button", { name: "Create event bus" }).click();
  await modal(page).getByLabel("Name").fill("shop");
  await modal(page).getByRole("button", { name: "Create", exact: true }).click();
  await page.getByRole("link", { name: "shop", exact: true }).click();

  await page.getByRole("button", { name: "Create rule" }).click();
  await modal(page).getByLabel("Name").fill("orders-to-queue");
  await modal(page).getByRole("button", { name: "Create rule" }).click();
  await page.getByRole("link", { name: "orders-to-queue" }).click();
  await expect(page.getByText('"com.example.orders"')).toBeVisible();

  await page.getByRole("button", { name: "Add target" }).click();
  const add = modal(page);
  await add.getByLabel("Target ID").fill("placed-queue");
  await add.getByLabel("Target ARN").fill("arn:aws:sqs:us-east-1:000000000000:placed");
  await add.getByLabel("Input path").fill("$.detail");
  await add.getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.getByRole("cell", { name: "Path: $.detail" })).toBeVisible();

  await page.getByRole("link", { name: "shop" }).click();
  await page.getByRole("button", { name: "Send events" }).click();
  await modal(page).getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByText(/Sent event/)).toBeVisible();

  await open(page, "/sqs/queues/placed");
  await page.getByRole("button", { name: "Poll for messages" }).click();
  await expect(page.getByText(/"orderId":\s*"o-1"/).first()).toBeVisible();
});

test("EventBridge: a bad pattern is refused with EventBridge's reason", async ({ console: page }) => {
  await open(page, "/events/buses/default");
  await page.getByRole("button", { name: "Create rule" }).click();
  await modal(page).getByLabel("Name").fill("bad");
  const editor = modal(page).getByLabel("Event pattern");
  await editor.fill('{"source": "not-an-array"}');
  await modal(page).getByRole("button", { name: "Create rule" }).click();
  await expect(page.getByText(/Event pattern is not valid/)).toBeVisible();
});

test("Kinesis: create a stream, put a record, read it in the data viewer", async ({ console: page }) => {
  await open(page, "/kinesis/streams");
  await page.getByRole("button", { name: "Create data stream" }).click();
  await modal(page).getByLabel("Data stream name").fill("clicks");
  await modal(page).getByText("Provisioned", { exact: true }).click();
  await modal(page).getByLabel("Provisioned shards").fill("1");
  await modal(page).getByRole("button", { name: "Create data stream" }).click();
  await page.getByRole("link", { name: "clicks", exact: true }).click();
  await expect(page.getByRole("cell", { name: "shardId-000000000000" })).toBeVisible();

  await page.getByRole("button", { name: "Put record" }).click();
  await modal(page).getByLabel("Partition key").fill("user-1");
  await modal(page).getByLabel("Data").fill('{"page": "/checkout"}');
  await modal(page).getByRole("button", { name: "Put record" }).click();
  await expect(page.getByText(/Put a record in shardId-000000000000/)).toBeVisible();

  await page.getByRole("button", { name: "Get records" }).click();
  await expect(page.getByRole("cell", { name: "user-1" })).toBeVisible();
  await expect(page.getByRole("cell", { name: '{"page": "/checkout"}' })).toBeVisible();
});
