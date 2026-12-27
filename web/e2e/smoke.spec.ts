import { expect, open, test } from "./fixtures";

// Every service's first page renders its heading from a live API call.
const pages: [string, string][] = [
  ["/s3/buckets", "Buckets"],
  ["/sqs/queues", "Queues"],
  ["/sns/topics", "Topics"],
  ["/dynamodb/tables", "Tables"],
  ["/events/buses", "Event buses"],
  ["/kinesis/streams", "Data streams"],
  ["/lambda/functions", "Functions"],
  ["/logs/groups", "Log groups"],
  ["/iam/users", "Users"],
  ["/iam/roles", "Roles"],
  ["/iam/policies", "Policies"],
  ["/kms/keys", "Customer managed keys"],
  ["/secretsmanager/secrets", "Secrets"],
  ["/ssm/parameters", "My parameters"],
];

for (const [route, heading] of pages) {
  test(`${route} renders`, async ({ console: page }) => {
    await open(page, route);
    await expect(page.getByRole("heading", { level: 1, name: heading })).toBeVisible();
  });
}

test("home lists the running services", async ({ console: page }) => {
  await open(page, "/");
  for (const name of ["S3", "SQS", "Kinesis", "EventBridge", "Lambda"]) {
    await expect(page.getByRole("navigation").getByRole("link", { name, exact: true })).toBeVisible();
  }
});
