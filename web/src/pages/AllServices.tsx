import ColumnLayout from "@cloudscape-design/components/column-layout";
import Container from "@cloudscape-design/components/container";
import ContentLayout from "@cloudscape-design/components/content-layout";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";
import SpaceBetween from "@cloudscape-design/components/space-between";

import { href, useBreadcrumbs, useFollow } from "../context";
import { CategoryIcon } from "../ServiceIcon";
import { categories, overviewPath, services } from "../services";

/** AllServices lists every service by category, as the AWS console's All services page does. */
export function AllServices() {
  useBreadcrumbs([{ text: "All services", path: "/services" }]);
  const follow = useFollow();
  return (
    <ContentLayout header={<Header variant="h1">All services</Header>}>
      <Container header={<Header variant="h2">Services by category</Header>}>
        <ColumnLayout columns={3}>
          {categories.map((c) => {
            const inCategory = services.filter((s) => s.category === c);
            return (
              <section key={c} aria-label={c}>
                <SpaceBetween size="xs">
                  <SpaceBetween direction="horizontal" size="xs" alignItems="center">
                    <CategoryIcon category={c} size="medium" />
                    <Header variant="h3">{c}</Header>
                  </SpaceBetween>
                  <div style={{ paddingLeft: 36 }}>
                    <SpaceBetween size="xxs">
                      {inCategory.map((s) => (
                        <Link key={s.id} href={href(overviewPath(s))} onFollow={follow} variant="primary">
                          {s.title}
                        </Link>
                      ))}
                    </SpaceBetween>
                  </div>
                </SpaceBetween>
              </section>
            );
          })}
        </ColumnLayout>
      </Container>
    </ContentLayout>
  );
}
