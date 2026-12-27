import { ListBucketsCommand } from "@aws-sdk/client-s3";
import { DescribeLogGroupsCommand } from "@aws-sdk/client-cloudwatch-logs";
import { ListTablesCommand } from "@aws-sdk/client-dynamodb";
import { ListEventBusesCommand } from "@aws-sdk/client-eventbridge";
import { ListPoliciesCommand, ListRolesCommand, ListUsersCommand } from "@aws-sdk/client-iam";
import { ListStreamsCommand } from "@aws-sdk/client-kinesis";
import { ListKeysCommand } from "@aws-sdk/client-kms";
import { ListFunctionsCommand } from "@aws-sdk/client-lambda";
import { ListSecretsCommand } from "@aws-sdk/client-secrets-manager";
import { ListTopicsCommand } from "@aws-sdk/client-sns";
import { ListQueuesCommand } from "@aws-sdk/client-sqs";
import { DescribeParametersCommand } from "@aws-sdk/client-ssm";

import { dynamodb, events, iam, kinesis, kms, lambda, logs, s3, secrets, sns, sqs, ssm } from "./aws";

/** A page in a service's side navigation. */
export interface Section {
  text: string;
  path: string;
  /** count is how many resources the section lists, for the overview page. */
  count?: (region: string) => Promise<number>;
}

/** A service in the console: where it is found and what its navigation holds. */
export interface Service {
  id: string;
  title: string;
  /** short is what the search also matches, such as an abbreviation. */
  short?: string;
  description: string;
  category: Category;
  sections: Section[];
}

export const categories = [
  "Compute",
  "Storage",
  "Database",
  "Analytics",
  "Application integration",
  "Management and governance",
  "Security, identity and compliance",
] as const;
export type Category = (typeof categories)[number];

/** pages counts every item a paginated list returns, following its token. */
async function pages<T>(first: (token?: string) => Promise<{ items?: T[]; next?: string }>): Promise<number> {
  let n = 0;
  let token: string | undefined;
  for (let i = 0; i < 1000; i++) {
    const page = await first(token);
    n += page.items?.length ?? 0;
    token = page.next;
    if (!token) break;
  }
  return n;
}

/** The services with console pages, by id (the name -services takes). */
export const services: Service[] = [
  {
    id: "lambda",
    title: "Lambda",
    description: "Run code from a zip package without managing servers.",
    category: "Compute",
    sections: [
      {
        text: "Functions",
        path: "/lambda/functions",
        count: (r) => pages(async (t) => {
          const o = await lambda(r).send(new ListFunctionsCommand({ Marker: t }));
          return { items: o.Functions, next: o.NextMarker };
        }),
      },
    ],
  },
  {
    id: "s3",
    title: "S3",
    short: "Simple Storage Service",
    description: "Object storage in buckets, with the S3 API.",
    category: "Storage",
    sections: [
      {
        text: "Buckets",
        path: "/s3/buckets",
        count: async (r) => (await s3(r).send(new ListBucketsCommand({}))).Buckets?.length ?? 0,
      },
    ],
  },
  {
    id: "dynamodb",
    title: "DynamoDB",
    description: "Key-value and document tables with indexes, queries and transactions.",
    category: "Database",
    sections: [
      {
        text: "Tables",
        path: "/dynamodb/tables",
        count: (r) => pages(async (t) => {
          const o = await dynamodb(r).send(new ListTablesCommand({ ExclusiveStartTableName: t }));
          return { items: o.TableNames, next: o.LastEvaluatedTableName };
        }),
      },
    ],
  },
  {
    id: "kinesis",
    title: "Kinesis",
    short: "Kinesis Data Streams",
    description: "Ordered streams of records, partitioned into shards.",
    category: "Analytics",
    sections: [
      {
        text: "Data streams",
        path: "/kinesis/streams",
        count: (r) => pages(async (t) => {
          const o = await kinesis(r).send(new ListStreamsCommand({ NextToken: t }));
          return { items: o.StreamNames, next: o.HasMoreStreams ? o.NextToken : undefined };
        }),
      },
    ],
  },
  {
    id: "sqs",
    title: "Simple Queue Service",
    short: "SQS",
    description: "Standard and FIFO message queues.",
    category: "Application integration",
    sections: [
      {
        text: "Queues",
        path: "/sqs/queues",
        count: (r) => pages(async (t) => {
          const o = await sqs(r).send(new ListQueuesCommand({ NextToken: t, MaxResults: 1000 }));
          return { items: o.QueueUrls, next: o.NextToken };
        }),
      },
    ],
  },
  {
    id: "sns",
    title: "Simple Notification Service",
    short: "SNS",
    description: "Topics that fan messages out to queues and HTTP endpoints.",
    category: "Application integration",
    sections: [
      {
        text: "Topics",
        path: "/sns/topics",
        count: (r) => pages(async (t) => {
          const o = await sns(r).send(new ListTopicsCommand({ NextToken: t }));
          return { items: o.Topics, next: o.NextToken };
        }),
      },
    ],
  },
  {
    id: "events",
    title: "EventBridge",
    short: "CloudWatch Events",
    description: "Event buses and rules that route events to targets.",
    category: "Application integration",
    sections: [
      {
        text: "Event buses",
        path: "/events/buses",
        count: (r) => pages(async (t) => {
          const o = await events(r).send(new ListEventBusesCommand({ NextToken: t }));
          return { items: o.EventBuses, next: o.NextToken };
        }),
      },
    ],
  },
  {
    id: "logs",
    title: "CloudWatch",
    short: "CloudWatch Logs",
    description: "Log groups, streams and events, searched with filter patterns.",
    category: "Management and governance",
    sections: [
      {
        text: "Log groups",
        path: "/logs/groups",
        count: (r) => pages(async (t) => {
          const o = await logs(r).send(new DescribeLogGroupsCommand({ nextToken: t }));
          return { items: o.logGroups, next: o.nextToken };
        }),
      },
    ],
  },
  {
    id: "ssm",
    title: "Systems Manager",
    short: "Parameter Store SSM",
    description: "Configuration and secrets as a hierarchy of parameters.",
    category: "Management and governance",
    sections: [
      {
        text: "Parameter Store",
        path: "/ssm/parameters",
        count: (r) => pages(async (t) => {
          const o = await ssm(r).send(new DescribeParametersCommand({ NextToken: t }));
          return { items: o.Parameters, next: o.NextToken };
        }),
      },
    ],
  },
  {
    id: "iam",
    title: "IAM",
    short: "Identity and Access Management",
    description: "Users, roles and policies. Policies are stored, never enforced.",
    category: "Security, identity and compliance",
    sections: [
      {
        text: "Users",
        path: "/iam/users",
        count: () => pages(async (t) => {
          const o = await iam().send(new ListUsersCommand({ Marker: t }));
          return { items: o.Users, next: o.IsTruncated ? o.Marker : undefined };
        }),
      },
      {
        text: "Roles",
        path: "/iam/roles",
        count: () => pages(async (t) => {
          const o = await iam().send(new ListRolesCommand({ Marker: t }));
          return { items: o.Roles, next: o.IsTruncated ? o.Marker : undefined };
        }),
      },
      {
        text: "Policies",
        path: "/iam/policies",
        count: () => pages(async (t) => {
          const o = await iam().send(new ListPoliciesCommand({ Marker: t, Scope: "Local" }));
          return { items: o.Policies, next: o.IsTruncated ? o.Marker : undefined };
        }),
      },
    ],
  },
  {
    id: "kms",
    title: "Key Management Service",
    short: "KMS",
    description: "Encryption, signing and MAC keys with real cryptography.",
    category: "Security, identity and compliance",
    sections: [
      {
        text: "Customer managed keys",
        path: "/kms/keys",
        count: (r) => pages(async (t) => {
          const o = await kms(r).send(new ListKeysCommand({ Marker: t }));
          return { items: o.Keys, next: o.Truncated ? o.NextMarker : undefined };
        }),
      },
    ],
  },
  {
    id: "secretsmanager",
    title: "Secrets Manager",
    description: "Secrets with versions, staging labels and scheduled deletion.",
    category: "Security, identity and compliance",
    sections: [
      {
        text: "Secrets",
        path: "/secretsmanager/secrets",
        count: (r) => pages(async (t) => {
          const o = await secrets(r).send(new ListSecretsCommand({ NextToken: t }));
          return { items: o.SecretList, next: o.NextToken };
        }),
      },
    ],
  },
];

/** Every service localaws emulates, by id, including those with no console pages. */
export const serviceNames: Record<string, string> = {
  ...Object.fromEntries(services.map((s) => [s.id, s.short && s.short.length <= 5 ? `${s.title} (${s.short})` : s.title])),
  sts: "Security Token Service (STS)",
};

export const serviceById = (id: string) => services.find((s) => s.id === id);

/** overviewPath is a service's landing page. */
export const overviewPath = (s: Service) => `/${s.id}`;

/** serviceOf is the service a console route belongs to. */
export function serviceOf(pathname: string): Service | undefined {
  const first = pathname.split("/")[1];
  return services.find((s) => s.id === first);
}

/** matchService says whether a search finds a service. */
export function matchService(s: Service, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return [s.title, s.short ?? "", s.id, ...s.sections.map((x) => x.text)].some((f) => f.toLowerCase().includes(q));
}

const recentKey = "localaws.recent";

/** recent is the services most recently visited, newest first. */
export function recent(): Service[] {
  try {
    const ids: unknown = JSON.parse(localStorage.getItem(recentKey) ?? "[]");
    return Array.isArray(ids) ? ids.map((id) => serviceById(String(id))).filter((s): s is Service => !!s) : [];
  } catch {
    return [];
  }
}

export function visit(s: Service) {
  const ids = [s.id, ...recent().map((r) => r.id).filter((id) => id !== s.id)].slice(0, 6);
  localStorage.setItem(recentKey, JSON.stringify(ids));
}
