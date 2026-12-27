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
  ["/vpc/vpcs", "Your VPCs"],
  ["/vpc/subnets", "Subnets"],
  ["/vpc/route-tables", "Route tables"],
  ["/vpc/internet-gateways", "Internet gateways"],
  ["/vpc/security-groups", "Security groups"],
];

for (const [route, heading] of pages) {
  test(`${route} renders`, async ({ console: page }) => {
    await open(page, route);
    await expect(page.getByRole("heading", { level: 1, name: heading })).toBeVisible();
  });
}
