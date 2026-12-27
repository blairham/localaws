import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import ContentLayout from "@cloudscape-design/components/content-layout";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Grid from "@cloudscape-design/components/grid";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Toggle from "@cloudscape-design/components/toggle";
import { useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";

import { consolePages } from "../App";
import { endpoint, health, setServices } from "../aws";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { ServiceIcon } from "../ServiceIcon";
import { overviewPath, recent, serviceById, serviceNames, services } from "../services";

/** A widget is a Console Home card: a container that fills its grid cell. */
function Widget({ title, actions, children, footer }: { title: string; actions?: ReactNode; children: ReactNode; footer?: ReactNode }) {
  return (
    <Container fitHeight header={<Header variant="h2" actions={actions}>{title}</Header>} footer={footer}>
      {children}
    </Container>
  );
}

const starters = [
  { id: "sqs", text: "Create a queue", detail: "Send, receive and redrive messages.", path: "/sqs/queues" },
  { id: "s3", text: "Create a bucket", detail: "Upload objects and browse them by prefix.", path: "/s3/buckets" },
  { id: "lambda", text: "Create a function", detail: "Run Node.js or Python from a zip and invoke it.", path: "/lambda/functions" },
  { id: "dynamodb", text: "Create a table", detail: "Put, query and scan items.", path: "/dynamodb/tables" },
];

export function Home() {
  useBreadcrumbs([]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
  const navigate = useNavigate();
  const { data, loading, reload } = useLoad(health, []);
  const [busy, setBusy] = useState("");
  const toggle = async (id: string, on: boolean) => {
    const name = serviceNames[id] ?? id;
    if (!on && !window.confirm(`Stop ${name}? Its resources are discarded.`)) return;
    setBusy(id);
    try {
      await setServices(on ? { enable: [id] } : { disable: [id] });
      notify("success", `${name} ${on ? "started" : "stopped"}.`);
      reload();
    } catch (e) {
      fail(e);
    } finally {
      setBusy("");
    }
  };
  const recents = recent();
  const statuses = Object.entries(data?.services ?? {}).map(([id, status]) => ({ id, status }));
  const running = statuses.filter((s) => s.status === "running").length;
  const counts = useLoad(
    () =>
      Promise.all(
        services.map(async (s) => {
          try {
            const n = await Promise.all(s.sections.map(async (x) => (x.list ? (await x.list(region)).length : 0)));
            return { service: s, n: n.reduce((a, b) => a + b, 0) };
          } catch {
            return { service: s, n: undefined };
          }
        }),
      ),
    [region],
  );
  const env = `export AWS_ENDPOINT_URL=${endpoint}\nexport AWS_REGION=${region}\nexport AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test`;
  const half = Math.ceil(recents.length / 2);

  return (
    <ContentLayout
      header={
        <Header variant="h1" description="AWS services, emulated locally on one port.">
          Console Home
        </Header>
      }
    >
      <SpaceBetween size="l">
        <Grid
          gridDefinition={[
            { colspan: { default: 12, m: 6 } },
            { colspan: { default: 12, s: 6, m: 3 } },
            { colspan: { default: 12, s: 6, m: 3 } },
          ]}
        >
          <Widget title="Recently visited" actions={<Button onClick={() => navigate("/services")}>All services</Button>}>
            {recents.length === 0 ? (
              <Box color="text-body-secondary">
                Services you open appear here. <Link href={href("/services")} onFollow={follow}>View all services</Link>
              </Box>
            ) : (
              <ColumnLayout columns={2} data-testid="recent">
                {[recents.slice(0, half), recents.slice(half)].map((col, i) => (
                  <SpaceBetween key={i} size="s">
                    {col.map((s) => (
                      <SpaceBetween key={s.id} direction="horizontal" size="xs" alignItems="center">
                        <ServiceIcon service={s} />
                        <Link href={href(overviewPath(s))} onFollow={follow} variant="primary">
                          {s.title}
                        </Link>
                      </SpaceBetween>
                    ))}
                  </SpaceBetween>
                ))}
              </ColumnLayout>
            )}
          </Widget>
          <Widget title="Get started">
            <SpaceBetween size="m">
              {starters.map((g) => {
                const s = serviceById(g.id)!;
                return (
                  <div key={g.id}>
                    <SpaceBetween direction="horizontal" size="xs" alignItems="center">
                      <ServiceIcon service={s} />
                      <Link href={href(g.path)} onFollow={follow} fontSize="heading-xs" variant="primary">
                        {g.text}
                      </Link>
                    </SpaceBetween>
                    <Box variant="small" color="text-body-secondary">
                      {g.detail}
                    </Box>
                  </div>
                );
              })}
            </SpaceBetween>
          </Widget>
          <Widget title="localaws health">
            <SpaceBetween size="l">
              <div>
                <Box variant="awsui-key-label">Services running</Box>
                <Box variant="awsui-value-large" data-testid="running">
                  {loading && !data ? "-" : running}
                </Box>
              </div>
              <div>
                <Box variant="awsui-key-label">Services stopped</Box>
                <Box variant="awsui-value-large">{loading && !data ? "-" : statuses.length - running}</Box>
              </div>
              <div>
                <Box variant="awsui-key-label">Uptime</Box>
                <div>{data?.uptime ?? "-"}</div>
                <Box variant="small" color="text-body-secondary">
                  Version {data?.version ?? "-"}
                </Box>
              </div>
            </SpaceBetween>
          </Widget>
        </Grid>
        <Grid gridDefinition={[{ colspan: { default: 12, m: 6 } }, { colspan: { default: 12, m: 6 } }]}>
          <Widget title="Connect">
            <SpaceBetween size="m">
              <div>
                <Box variant="awsui-key-label">Endpoint</Box>
                <CopyToClipboard variant="inline" textToCopy={endpoint} copySuccessText="Copied" copyErrorText="Could not copy" />
              </div>
              <div>
                <Box variant="awsui-key-label">Shell</Box>
                <SpaceBetween size="xs" direction="horizontal" alignItems="center">
                  <Box variant="code">
                    <pre style={{ margin: 0 }}>{env}</pre>
                  </Box>
                  <CopyToClipboard variant="icon" textToCopy={env} copySuccessText="Copied" copyErrorText="Could not copy" />
                </SpaceBetween>
              </div>
            </SpaceBetween>
          </Widget>
          <Widget title={`Resources in ${region}`} actions={<Button iconName="refresh" ariaLabel="Refresh resources" onClick={counts.reload} />}>
            <ColumnLayout columns={2} variant="text-grid" data-testid="resources">
              {(counts.data ?? services.map((service) => ({ service, n: undefined }))).map(({ service, n }) => (
                <SpaceBetween key={service.id} direction="horizontal" size="xs" alignItems="center">
                  <ServiceIcon service={service} />
                  <Link href={href(service.sections[0].path)} onFollow={follow}>
                    {service.title}
                  </Link>
                  <Box variant="strong" data-testid={`resources-${service.id}`}>
                    {n ?? "-"}
                  </Box>
                </SpaceBetween>
              ))}
            </ColumnLayout>
          </Widget>
        </Grid>
        <Table
          header={
            <Header variant="h2" counter={`(${statuses.length})`} description="Turn a service off to free what it holds; turn it on again empty.">
              Services
            </Header>
          }
          loading={loading}
          loadingText="Loading services"
          items={statuses}
          sortingDisabled
          columnDefinitions={[
            {
              id: "name",
              header: "Service",
              cell: (s) => {
                const page = consolePages[s.id];
                const name = serviceNames[s.id] ?? s.id;
                return page && s.status === "running" ? (
                  <Link href={href(page.path)} onFollow={follow}>
                    {name}
                  </Link>
                ) : (
                  name
                );
              },
            },
            {
              id: "status",
              header: "Status",
              cell: (s) =>
                s.status === "running" ? (
                  <StatusIndicator type="success">Running</StatusIndicator>
                ) : (
                  <StatusIndicator type="stopped">Disabled</StatusIndicator>
                ),
            },
            {
              id: "enabled",
              header: "Enabled",
              cell: (s) => (
                <Toggle
                  checked={s.status === "running"}
                  disabled={busy === s.id}
                  ariaLabel={`Enable ${serviceNames[s.id] ?? s.id}`}
                  onChange={(e) => toggle(s.id, e.detail.checked)}
                />
              ),
            },
            {
              id: "console",
              header: "Console",
              cell: (s) => (consolePages[s.id] ? "Available" : "API only"),
            },
          ]}
        />
      </SpaceBetween>
    </ContentLayout>
  );
}
