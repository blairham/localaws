import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import ContentLayout from "@cloudscape-design/components/content-layout";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";
import StatusIndicator from "@cloudscape-design/components/status-indicator";
import { useParams } from "react-router-dom";

import { errorText } from "../aws";
import { href, useBreadcrumbs, useConsole, useFollow, useLoad } from "../context";
import { overviewPath, serviceById, type Service } from "../services";
import { NotFound } from "./NotFound";

/** ServiceOverview is a service's landing page: what it is and what it holds. */
export function ServiceOverview() {
  const service = serviceById(useParams().service ?? "");
  return service ? <Overview service={service} /> : <NotFound />;
}

function Overview({ service }: { service: Service }) {
  useBreadcrumbs([{ text: service.title, path: overviewPath(service) }]);
  const { region } = useConsole();
  const follow = useFollow();
  const counts = useLoad(
    () =>
      Promise.all(
        service.sections.map(async (s) => {
          try {
            return { n: s.list ? (await s.list(region)).length : undefined };
          } catch (e) {
            return { error: errorText(e) };
          }
        }),
      ),
    [service.id],
  );
  const first = service.sections[0];

  return (
    <ContentLayout
      header={
        <Header
          variant="h1"
          description={service.description}
          actions={
            <Button variant="primary" href={href(first.path)} onFollow={follow}>
              {`Go to ${first.text.toLowerCase()}`}
            </Button>
          }
        >
          {service.title}
        </Header>
      }
    >
      <SpaceBetween size="l">
        <Container header={<Header variant="h2" description={`In ${service.id === "iam" ? "all regions" : region}`}>Resources</Header>}>
          <ColumnLayout columns={Math.min(4, Math.max(2, service.sections.length))} variant="text-grid">
            {service.sections.map((s, i) => {
              const c = counts.data?.[i];
              return (
                <div key={s.path}>
                  <Box variant="awsui-key-label">
                    <Link href={href(s.path)} onFollow={follow}>
                      {s.text}
                    </Link>
                  </Box>
                  {c?.error ? (
                    <StatusIndicator type="error">{c.error}</StatusIndicator>
                  ) : (
                    <Box variant="awsui-value-large" data-testid={`count-${s.path}`}>
                      {counts.loading && !c ? "-" : (c?.n ?? "-")}
                    </Box>
                  )}
                </div>
              );
            })}
          </ColumnLayout>
        </Container>
        <Container header={<Header variant="h2">Using it from your code</Header>}>
          <Box variant="p">
            Point the AWS SDK, the AWS CLI or Terraform at this localaws&apos;s endpoint (the console home has the shell
            variables). Every page here calls the same public {service.title} API your code does.
          </Box>
        </Container>
      </SpaceBetween>
    </ContentLayout>
  );
}
