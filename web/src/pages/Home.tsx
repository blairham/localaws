import Box from "@cloudscape-design/components/box";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import ContentLayout from "@cloudscape-design/components/content-layout";
import CopyToClipboard from "@cloudscape-design/components/copy-to-clipboard";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import Table from "@cloudscape-design/components/table";
import Toggle from "@cloudscape-design/components/toggle";
import { useState } from "react";

import { consolePages } from "../App";
import { overviewPath, recent, serviceNames } from "../services";
import { endpoint, health, setServices } from "../aws";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";

export function Home() {
  useBreadcrumbs([]);
  const { region, notify, fail } = useConsole();
  const follow = useFollow();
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
  const services = Object.entries(data?.services ?? {}).map(([id, status]) => ({ id, status }));
  const env = `export AWS_ENDPOINT_URL=${endpoint}\nexport AWS_REGION=${region}\nexport AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test`;

  return (
    <ContentLayout header={<Header variant="h1" description="AWS services, emulated locally on one port.">localaws console</Header>}>
      <SpaceBetween size="l">
        {recents.length > 0 && (
          <Container header={<Header variant="h2">Recently visited</Header>}>
            <ColumnLayout columns={3} variant="text-grid" data-testid="recent">
              {recents.map((s) => (
                <div key={s.id}>
                  <div>
                    <Link href={href(overviewPath(s))} onFollow={follow} fontSize="heading-s">
                      {s.title}
                    </Link>
                  </div>
                  <Box variant="small">{s.description}</Box>
                </div>
              ))}
            </ColumnLayout>
          </Container>
        )}
        <Container header={<Header variant="h2">Connect</Header>}>
          <ColumnLayout columns={3} variant="text-grid">
            <div>
              <Box variant="awsui-key-label">Endpoint</Box>
              <CopyToClipboard variant="inline" textToCopy={endpoint} copySuccessText="Copied" copyErrorText="Could not copy" />
            </div>
            <div>
              <Box variant="awsui-key-label">Version</Box>
              <div>{data?.version ?? "-"}</div>
            </div>
            <div>
              <Box variant="awsui-key-label">Uptime</Box>
              <div>{data?.uptime ?? "-"}</div>
            </div>
          </ColumnLayout>
          <Box margin={{ top: "m" }}>
            <Box variant="awsui-key-label">Shell</Box>
            <SpaceBetween size="xs" direction="horizontal" alignItems="center">
              <Box variant="code">
                <pre style={{ margin: 0 }}>{env}</pre>
              </Box>
              <CopyToClipboard variant="icon" textToCopy={env} copySuccessText="Copied" copyErrorText="Could not copy" />
            </SpaceBetween>
          </Box>
        </Container>
        <Table
          header={<Header variant="h2" counter={`(${services.length})`}>Services</Header>}
          loading={loading}
          loadingText="Loading services"
          items={services}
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
