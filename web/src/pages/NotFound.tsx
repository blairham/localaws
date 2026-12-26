import Box from "@cloudscape-design/components/box";
import Header from "@cloudscape-design/components/header";
import Link from "@cloudscape-design/components/link";

import { href, useBreadcrumbs, useFollow } from "../context";

export function NotFound() {
  useBreadcrumbs([]);
  const follow = useFollow();
  return (
    <Box padding="l">
      <Header variant="h1">Page not found</Header>
      <Box margin={{ top: "s" }}>
        This console page does not exist.{" "}
        <Link href={href("/")} onFollow={follow}>
          Back to the services
        </Link>
      </Box>
    </Box>
  );
}
