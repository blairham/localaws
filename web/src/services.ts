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

import {
  label,
  listInternetGateways,
  listRouteTables,
  listSecurityGroups,
  listSubnets,
  listVpcs,
  routeTablePath,
  securityGroupPath,
  vpcPath,
} from "./pages/vpcCommon";
import { dynamodb, events, iam, kinesis, kms, lambda, logs, s3, secrets, sns, sqs, ssm } from "./aws";

/** A page in a service's side navigation. */
import type { IconProps } from "@cloudscape-design/components/icon";

/** A resource a section lists: what the search finds by name. */
export interface Resource {
  name: string;
  path: string;
}

/** A page in a service's side navigation. */
export interface Section {
  text: string;
  path: string;
  /** list is every resource the section lists, for counts and the search. */
  list?: (region: string) => Promise<Resource[]>;
}

/** A service in the console: where it is found and what its navigation holds. */
export interface Service {
  id: string;
  /**
   * api is the localaws service name (what -services takes) the pages run on,
   * when it differs from id: the VPC pages run on "ec2".
   */
  api?: string;
  title: string;
  /** short is what the search also matches, such as an abbreviation. */
  short?: string;
  description: string;
  category: Category;
  /** icon is the generic icon drawn on the category's color. */
  icon: IconProps.Name;
  sections: Section[];
}

export const categories = [
  "Compute",
  "Storage",
  "Database",
  "Analytics",
  "Application integration",
  "Networking and content delivery",
  "Management and governance",
  "Security, identity and compliance",
] as const;
export type Category = (typeof categories)[number];

/** categoryColor is each category's color, for service icons. */
export const categoryColor: Record<Category, string> = {
  Compute: "#d45b07",
  Storage: "#4f7a0f",
  Database: "#3b48cc",
  Analytics: "#7b3fe4",
  "Application integration": "#c7135f",
  "Networking and content delivery": "#8c4fff",
  "Management and governance": "#b0186b",
  "Security, identity and compliance": "#c42b3f",
};

/** categoryIcon is each category's generic icon. */
export const categoryIcon: Record<Category, IconProps.Name> = {
  Compute: "settings",
  Storage: "folder-open",
  Database: "view-horizontal",
  Analytics: "pie-chart",
  "Application integration": "share",
  "Networking and content delivery": "share",
  "Management and governance": "sliders",
  "Security, identity and compliance": "security",
};

/** collect gathers every item a paginated list returns, following its token. */
async function collect<T>(first: (token?: string) => Promise<{ items?: T[]; next?: string }>): Promise<T[]> {
  const all: T[] = [];
  let token: string | undefined;
  for (let i = 0; i < 1000; i++) {
    const page = await first(token);
    all.push(...(page.items ?? []));
    token = page.next;
    if (!token) break;
  }
  return all;
}

/** named turns names into resources under a detail route. */
const named = (base: string, names: (string | undefined)[]): Resource[] =>
  names.filter((n): n is string => !!n).map((name) => ({ name, path: `${base}/${encodeURIComponent(name)}` }));

const lastSegment = (s: string, sep: string) => s.slice(s.lastIndexOf(sep) + 1);

/** The services with console pages, by id (the name -services takes). */
export const services: Service[] = [
  {
    id: "lambda",
    title: "Lambda",
    description: "Run code from a zip package without managing servers.",
    category: "Compute",
    icon: "script",
    sections: [
      {
        text: "Functions",
        path: "/lambda/functions",
        list: async (r) => {
          const fns = await collect(async (t) => {
            const o = await lambda(r).send(new ListFunctionsCommand({ Marker: t }));
            return { items: o.Functions, next: o.NextMarker };
          });
          return named("/lambda/functions", fns.map((f) => f.FunctionName));
        },
      },
    ],
  },
  {
    id: "s3",
    title: "S3",
    short: "Simple Storage Service",
    description: "Object storage in buckets, with the S3 API.",
    category: "Storage",
    icon: "folder",
    sections: [
      {
        text: "Buckets",
        path: "/s3/buckets",
        list: async (r) =>
          named("/s3/buckets", ((await s3(r).send(new ListBucketsCommand({}))).Buckets ?? []).map((b) => b.Name)),
      },
    ],
  },
  {
    id: "dynamodb",
    title: "DynamoDB",
    description: "Key-value and document tables with indexes, queries and transactions.",
    category: "Database",
    icon: "list-view",
    sections: [
      {
        text: "Tables",
        path: "/dynamodb/tables",
        list: async (r) =>
          named(
            "/dynamodb/tables",
            await collect(async (t) => {
              const o = await dynamodb(r).send(new ListTablesCommand({ ExclusiveStartTableName: t }));
              return { items: o.TableNames, next: o.LastEvaluatedTableName };
            }),
          ),
      },
    ],
  },
  {
    id: "kinesis",
    title: "Kinesis",
    short: "Kinesis Data Streams",
    description: "Ordered streams of records, partitioned into shards.",
    category: "Analytics",
    icon: "bar-chart",
    sections: [
      {
        text: "Data streams",
        path: "/kinesis/streams",
        list: async (r) =>
          named(
            "/kinesis/streams",
            await collect(async (t) => {
              const o = await kinesis(r).send(new ListStreamsCommand({ NextToken: t }));
              return { items: o.StreamNames, next: o.HasMoreStreams ? o.NextToken : undefined };
            }),
          ),
      },
    ],
  },
  {
    id: "sqs",
    title: "Simple Queue Service",
    short: "SQS",
    description: "Standard and FIFO message queues.",
    category: "Application integration",
    icon: "envelope",
    sections: [
      {
        text: "Queues",
        path: "/sqs/queues",
        list: async (r) => {
          const urls = await collect(async (t) => {
            const o = await sqs(r).send(new ListQueuesCommand({ NextToken: t, MaxResults: 1000 }));
            return { items: o.QueueUrls, next: o.NextToken };
          });
          return named("/sqs/queues", urls.map((u) => lastSegment(u, "/")));
        },
      },
    ],
  },
  {
    id: "sns",
    title: "Simple Notification Service",
    short: "SNS",
    description: "Topics that fan messages out to queues and HTTP endpoints.",
    category: "Application integration",
    icon: "notification",
    sections: [
      {
        text: "Topics",
        path: "/sns/topics",
        list: async (r) => {
          const topics = await collect(async (t) => {
            const o = await sns(r).send(new ListTopicsCommand({ NextToken: t }));
            return { items: o.Topics, next: o.NextToken };
          });
          return named("/sns/topics", topics.map((x) => x.TopicArn && lastSegment(x.TopicArn, ":")));
        },
      },
    ],
  },
  {
    id: "events",
    title: "EventBridge",
    short: "CloudWatch Events",
    description: "Event buses and rules that route events to targets.",
    category: "Application integration",
    icon: "share",
    sections: [
      {
        text: "Event buses",
        path: "/events/buses",
        list: async (r) => {
          const buses = await collect(async (t) => {
            const o = await events(r).send(new ListEventBusesCommand({ NextToken: t }));
            return { items: o.EventBuses, next: o.NextToken };
          });
          return named("/events/buses", buses.map((b) => b.Name));
        },
      },
    ],
  },
  {
    id: "vpc",
    api: "ec2",
    title: "VPC",
    short: "Virtual Private Cloud",
    description: "Networks with subnets, route tables, internet gateways and security groups.",
    category: "Networking and content delivery",
    icon: "globe",
    sections: [
      {
        text: "Your VPCs",
        path: "/vpc/vpcs",
        list: async (r) => (await listVpcs(r)).map((v) => ({ name: label(v.VpcId, v.Tags), path: vpcPath(v.VpcId!) })),
      },
      {
        text: "Subnets",
        path: "/vpc/subnets",
        list: async (r) => (await listSubnets(r)).map((s) => ({ name: label(s.SubnetId, s.Tags), path: "/vpc/subnets" })),
      },
      {
        text: "Route tables",
        path: "/vpc/route-tables",
        list: async (r) =>
          (await listRouteTables(r)).map((t) => ({ name: label(t.RouteTableId, t.Tags), path: routeTablePath(t.RouteTableId!) })),
      },
      {
        text: "Internet gateways",
        path: "/vpc/internet-gateways",
        list: async (r) =>
          (await listInternetGateways(r)).map((g) => ({ name: label(g.InternetGatewayId, g.Tags), path: "/vpc/internet-gateways" })),
      },
      {
        text: "Security groups",
        path: "/vpc/security-groups",
        list: async (r) =>
          (await listSecurityGroups(r)).map((g) => ({ name: label(g.GroupId, g.Tags), path: securityGroupPath(g.GroupId!) })),
      },
    ],
  },
  {
    id: "logs",
    title: "CloudWatch",
    short: "CloudWatch Logs",
    description: "Log groups, streams and events, searched with filter patterns.",
    category: "Management and governance",
    icon: "file",
    sections: [
      {
        text: "Log groups",
        path: "/logs/groups",
        list: async (r) => {
          const groups = await collect(async (t) => {
            const o = await logs(r).send(new DescribeLogGroupsCommand({ nextToken: t }));
            return { items: o.logGroups, next: o.nextToken };
          });
          return named("/logs/groups", groups.map((g) => g.logGroupName));
        },
      },
    ],
  },
  {
    id: "ssm",
    title: "Systems Manager",
    short: "Parameter Store SSM",
    description: "Configuration and secrets as a hierarchy of parameters.",
    category: "Management and governance",
    icon: "sliders",
    sections: [
      {
        text: "Parameter Store",
        path: "/ssm/parameters",
        list: async (r) => {
          const params = await collect(async (t) => {
            const o = await ssm(r).send(new DescribeParametersCommand({ NextToken: t }));
            return { items: o.Parameters, next: o.NextToken };
          });
          return named("/ssm/parameters", params.map((p) => p.Name));
        },
      },
    ],
  },
  {
    id: "iam",
    title: "IAM",
    short: "Identity and Access Management",
    description: "Users, roles and policies. Policies are stored, never enforced.",
    category: "Security, identity and compliance",
    icon: "group",
    sections: [
      {
        text: "Users",
        path: "/iam/users",
        list: async () => {
          const users = await collect(async (t) => {
            const o = await iam().send(new ListUsersCommand({ Marker: t }));
            return { items: o.Users, next: o.IsTruncated ? o.Marker : undefined };
          });
          return named("/iam/users", users.map((u) => u.UserName));
        },
      },
      {
        text: "Roles",
        path: "/iam/roles",
        list: async () => {
          const roles = await collect(async (t) => {
            const o = await iam().send(new ListRolesCommand({ Marker: t }));
            return { items: o.Roles, next: o.IsTruncated ? o.Marker : undefined };
          });
          return named("/iam/roles", roles.map((x) => x.RoleName));
        },
      },
      {
        text: "Policies",
        path: "/iam/policies",
        list: async () => {
          const policies = await collect(async (t) => {
            const o = await iam().send(new ListPoliciesCommand({ Marker: t, Scope: "Local" }));
            return { items: o.Policies, next: o.IsTruncated ? o.Marker : undefined };
          });
          return policies
            .filter((p) => p.PolicyName && p.Arn)
            .map((p) => ({ name: p.PolicyName!, path: `/iam/policies/${encodeURIComponent(p.Arn!)}` }));
        },
      },
    ],
  },
  {
    id: "kms",
    title: "Key Management Service",
    short: "KMS",
    description: "Encryption, signing and MAC keys with real cryptography.",
    category: "Security, identity and compliance",
    icon: "key",
    sections: [
      {
        text: "Customer managed keys",
        path: "/kms/keys",
        list: async (r) => {
          const keys = await collect(async (t) => {
            const o = await kms(r).send(new ListKeysCommand({ Marker: t }));
            return { items: o.Keys, next: o.Truncated ? o.NextMarker : undefined };
          });
          return named("/kms/keys", keys.map((k) => k.KeyId));
        },
      },
    ],
  },
  {
    id: "secretsmanager",
    title: "Secrets Manager",
    description: "Secrets with versions, staging labels and scheduled deletion.",
    category: "Security, identity and compliance",
    icon: "lock-private",
    sections: [
      {
        text: "Secrets",
        path: "/secretsmanager/secrets",
        list: async (r) => {
          const list = await collect(async (t) => {
            const o = await secrets(r).send(new ListSecretsCommand({ NextToken: t }));
            return { items: o.SecretList, next: o.NextToken };
          });
          return named("/secretsmanager/secrets", list.map((s) => s.Name));
        },
      },
    ],
  },
];

/** findResources is every resource in the region whose name contains the query, by service. */
export async function findResources(
  region: string,
  query: string,
): Promise<{ service: Service; section: Section; resource: Resource }[]> {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  const found = await Promise.all(
    services.flatMap((service) =>
      service.sections.map(async (section) => {
        try {
          const all = section.list ? await section.list(region) : [];
          return all.filter((r) => r.name.toLowerCase().includes(q)).map((resource) => ({ service, section, resource }));
        } catch {
          // A disabled service answers with an error; it simply finds nothing.
          return [];
        }
      }),
    ),
  );
  return found.flat();
}


/** Every service localaws emulates, by id, including those with no console pages. */
export const serviceNames: Record<string, string> = {
  ...Object.fromEntries(services.map((s) => [s.api ?? s.id, s.short && s.short.length <= 5 ? `${s.title} (${s.short})` : s.title])),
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
