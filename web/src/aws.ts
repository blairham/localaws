import { CloudWatchLogsClient } from "@aws-sdk/client-cloudwatch-logs";
import { DynamoDBClient } from "@aws-sdk/client-dynamodb";
import { EC2Client } from "@aws-sdk/client-ec2";
import { EventBridgeClient } from "@aws-sdk/client-eventbridge";
import { KinesisClient } from "@aws-sdk/client-kinesis";
import { IAMClient } from "@aws-sdk/client-iam";
import { KMSClient } from "@aws-sdk/client-kms";
import { LambdaClient } from "@aws-sdk/client-lambda";
import { S3Client } from "@aws-sdk/client-s3";
import { SNSClient } from "@aws-sdk/client-sns";
import { SQSClient } from "@aws-sdk/client-sqs";
import { SecretsManagerClient } from "@aws-sdk/client-secrets-manager";
import { SSMClient } from "@aws-sdk/client-ssm";

// The console calls localaws's AWS APIs exactly as any SDK does, on the
// origin it was served from. Under `npm run dev` it is served by Vite, so it
// talks to a localaws on port 4566 instead (the gateway allows CORS).
export const endpoint: string =
  import.meta.env.VITE_LOCALAWS_ENDPOINT ??
  (import.meta.env.DEV ? "http://localhost:4566" : window.location.origin);

// localaws never checks credentials, but the SDK signs every request.
const credentials = { accessKeyId: "localaws", secretAccessKey: "localaws" };

export const regions = [
  "us-east-1",
  "us-east-2",
  "us-west-1",
  "us-west-2",
  "ca-central-1",
  "eu-west-1",
  "eu-west-2",
  "eu-central-1",
  "eu-north-1",
  "ap-south-1",
  "ap-northeast-1",
  "ap-northeast-2",
  "ap-southeast-1",
  "ap-southeast-2",
  "sa-east-1",
];

export const accountId = "000000000000";

const cache = new Map<string, unknown>();

function client<T>(kind: string, region: string, make: () => T): T {
  const key = `${kind}/${region}`;
  if (!cache.has(key)) cache.set(key, make());
  return cache.get(key) as T;
}

export const s3 = (region: string) =>
  client("s3", region, () => new S3Client({ region, endpoint, credentials, forcePathStyle: true }));

export const logs = (region: string) =>
  client("logs", region, () => new CloudWatchLogsClient({ region, endpoint, credentials }));

export const sqs = (region: string) => client("sqs", region, () => new SQSClient({ region, endpoint, credentials }));

export const dynamodb = (region: string) =>
  client("dynamodb", region, () => new DynamoDBClient({ region, endpoint, credentials }));

export const secrets = (region: string) =>
  client("secretsmanager", region, () => new SecretsManagerClient({ region, endpoint, credentials }));

export const ssm = (region: string) => client("ssm", region, () => new SSMClient({ region, endpoint, credentials }));

export interface Health {
  version: string;
  uptime: string;
  services: Record<string, string>;
}

export async function health(): Promise<Health> {
  const r = await fetch(`${endpoint}/_localaws/health`);
  if (!r.ok) throw new Error(`health check failed: ${r.status}`);
  return r.json();
}

export async function reset(): Promise<void> {
  const r = await fetch(`${endpoint}/_localaws/reset`, { method: "POST" });
  if (!r.ok) throw new Error(`reset failed: ${r.status}`);
}

/** errorText renders an SDK error as the service reported it. */
export function errorText(e: unknown): string {
  if (e instanceof Error) return e.name && e.name !== "Error" ? `${e.name}: ${e.message}` : e.message;
  return String(e);
}

export function formatBytes(n: number | undefined): string {
  if (n === undefined) return "-";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let v = n;
  let u = 0;
  while (v >= 1024 && u < units.length - 1) {
    v /= 1024;
    u++;
  }
  return `${u === 0 ? v : v.toFixed(1)} ${units[u]}`;
}

export function formatTime(t: Date | number | undefined): string {
  if (t === undefined) return "-";
  return new Date(t).toLocaleString();
}

/** setServices starts or stops services in the running localaws; it returns their states afterwards. */
export async function setServices(change: { enable?: string[]; disable?: string[] }): Promise<Record<string, string>> {
  const r = await fetch(`${endpoint}/_localaws/services`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(change),
  });
  const out = await r.json();
  if (!r.ok) throw new Error(out.error ?? `changing services failed: ${r.status}`);
  return out.services;
}

// IAM is global: its client always signs for us-east-1, whatever region the
// console shows.
export const iam = () => client("iam", "us-east-1", () => new IAMClient({ region: "us-east-1", endpoint, credentials }));

export const kms = (region: string) => client("kms", region, () => new KMSClient({ region, endpoint, credentials }));

export const sns = (region: string) => client("sns", region, () => new SNSClient({ region, endpoint, credentials }));

/** policyText pretty-prints a policy document, which IAM returns URL-encoded. */
export function policyText(doc: string | undefined): string {
  if (!doc) return "";
  let s = doc;
  try {
    s = decodeURIComponent(doc);
  } catch {
    // already plain
  }
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}

export const lambda = (region: string) => client("lambda", region, () => new LambdaClient({ region, endpoint, credentials }));

export const events = (region: string) =>
  client("events", region, () => new EventBridgeClient({ region, endpoint, credentials }));

export const kinesis = (region: string) =>
  client("kinesis", region, () => new KinesisClient({ region, endpoint, credentials }));

export const ec2 = (region: string) => client("ec2", region, () => new EC2Client({ region, endpoint, credentials }));
