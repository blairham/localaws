import AppLayout from "@cloudscape-design/components/app-layout";
import BreadcrumbGroup from "@cloudscape-design/components/breadcrumb-group";
import Flashbar from "@cloudscape-design/components/flashbar";
import SideNavigation from "@cloudscape-design/components/side-navigation";
import TopNavigation from "@cloudscape-design/components/top-navigation";
import { applyMode, Mode } from "@cloudscape-design/global-styles";
import { useEffect, useState } from "react";
import { Route, Routes, useLocation, useNavigate } from "react-router-dom";

import { accountId, regions, reset } from "./aws";
import { href, useConsole, useFollow } from "./context";
import { DynamoDBTable } from "./pages/DynamoDBTable";
import { DynamoDBTables } from "./pages/DynamoDBTables";
import { EventBuses } from "./pages/EventBuses";
import { EventBusPage } from "./pages/EventBus";
import { EventRule } from "./pages/EventRule";
import { KinesisStream } from "./pages/KinesisStream";
import { KinesisStreams } from "./pages/KinesisStreams";
import { IAMPolicies, IAMPolicy } from "./pages/IAMPolicies";
import { IAMRole, IAMRoles } from "./pages/IAMRoles";
import { IAMUser, IAMUsers } from "./pages/IAMUsers";
import { Home } from "./pages/Home";
import { KMSKey, KMSKeys } from "./pages/KMSKeys";
import { LambdaFunction } from "./pages/LambdaFunction";
import { LambdaFunctions } from "./pages/LambdaFunctions";
import { LogGroup } from "./pages/LogGroup";
import { LogGroups } from "./pages/LogGroups";
import { LogStream } from "./pages/LogStream";
import { NotFound } from "./pages/NotFound";
import { Parameter } from "./pages/Parameter";
import { Parameters } from "./pages/Parameters";
import { S3Bucket } from "./pages/S3Bucket";
import { S3Buckets } from "./pages/S3Buckets";
import { SNSTopic, SNSTopics } from "./pages/SNSTopics";
import { Secret } from "./pages/Secret";
import { Secrets } from "./pages/Secrets";
import { SQSQueue } from "./pages/SQSQueue";
import { SQSQueues } from "./pages/SQSQueues";
import { ServiceOverview } from "./pages/ServiceOverview";
import { ServiceSearch } from "./ServiceSearch";
import { categories, overviewPath, recent, serviceOf, services, visit } from "./services";

/** consolePages is each service's first page, by id; services.ts is the catalog. */
export const consolePages: Record<string, { title: string; path: string }> = Object.fromEntries(
  services.map((s) => [s.id, { title: s.title, path: s.sections[0].path }]),
);

function useDarkMode(): [boolean, (v: boolean) => void] {
  const [dark, setDark] = useState(() => localStorage.getItem("localaws.dark") === "true");
  useEffect(() => {
    applyMode(dark ? Mode.Dark : Mode.Light);
    localStorage.setItem("localaws.dark", String(dark));
  }, [dark]);
  return [dark, setDark];
}

export function App() {
  const { region, setRegion, flash, notify, fail, breadcrumbs } = useConsole();
  const follow = useFollow();
  const location = useLocation();
  const [dark, setDark] = useDarkMode();
  const [navOpen, setNavOpen] = useState(true);
  const navigate = useNavigate();
  const service = serviceOf(location.pathname);
  useEffect(() => {
    if (service) visit(service);
  }, [service]);
  const recents = recent();

  return (
    <>
      <div id="top-nav" style={{ position: "sticky", top: 0, zIndex: 1002 }}>
        <TopNavigation
          identity={{ href: href("/"), title: "localaws", onFollow: follow }}
          search={<ServiceSearch />}
          utilities={[
            {
              type: "menu-dropdown",
              text: "Services",
              iconName: "grid-view",
              title: "Services",
              items: [
                ...(recents.length
                  ? [{ id: "recent", text: "Recently visited", items: recents.map((s) => ({ id: s.id, text: s.title })) }]
                  : []),
                ...categories.map((c) => ({
                  id: c,
                  text: c,
                  items: services.filter((s) => s.category === c).map((s) => ({ id: `${c}/${s.id}`, text: s.title })),
                })),
              ],
              onItemClick: (e) => navigate(`/${e.detail.id.split("/").pop()}`),
            },
            {
              type: "menu-dropdown",
              text: region,
              description: "Region the console signs requests for",
              iconName: "globe",
              items: regions.map((r) => ({ id: r, text: r, checked: r === region })),
              onItemClick: (e) => setRegion(e.detail.id),
            },
            {
              type: "menu-dropdown",
              text: `${accountId} (localaws)`,
              iconName: "user-profile",
              items: [
                { id: "theme", text: dark ? "Light mode" : "Dark mode" },
                { id: "reset", text: "Reset all state" },
                { id: "github", text: "localaws on GitHub", href: "https://github.com/blairham/localaws", external: true },
              ],
              onItemClick: (e) => {
                if (e.detail.id === "theme") setDark(!dark);
                if (e.detail.id === "reset" && window.confirm("Discard every resource in every service and region?")) {
                  reset()
                    .then(() => notify("success", "All state was reset."))
                    .catch(fail);
                }
              },
            },
          ]}
        />
      </div>
      <AppLayout
        headerSelector="#top-nav"
        navigationOpen={navOpen}
        onNavigationChange={(e) => setNavOpen(e.detail.open)}
        // As in the AWS console, the side navigation is the current
        // service's own; the console home has none.
        navigationHide={!service}
        navigation={
          service && (
            <SideNavigation
              header={{ text: service.title, href: href(overviewPath(service)) }}
              activeHref={href(
                service.sections
                  .map((s) => s.path)
                  .filter((p) => location.pathname === p || location.pathname.startsWith(`${p}/`))
                  .sort((a, b) => b.length - a.length)[0] ?? location.pathname,
              )}
              onFollow={follow}
              items={[
                { type: "link", text: "Overview", href: href(overviewPath(service)) },
                ...service.sections.map((s) => ({ type: "link" as const, text: s.text, href: href(s.path) })),
                { type: "divider" },
                { type: "link", text: "Console home", href: href("/") },
              ]}
            />
          )
        }
        breadcrumbs={<BreadcrumbGroup items={breadcrumbs} onFollow={follow} />}
        notifications={<Flashbar items={flash} stackItems />}
        toolsHide
        content={
          <Routes>
            <Route path="/" element={<Home />} />
            <Route path="/s3/buckets" element={<S3Buckets />} />
            <Route path="/s3/buckets/:bucket" element={<S3Bucket />} />
            <Route path="/logs/groups" element={<LogGroups />} />
            <Route path="/logs/groups/:group" element={<LogGroup />} />
            <Route path="/logs/groups/:group/streams/:stream" element={<LogStream />} />
            <Route path="/sqs/queues" element={<SQSQueues />} />
            <Route path="/sqs/queues/:queue" element={<SQSQueue />} />
            <Route path="/dynamodb/tables" element={<DynamoDBTables />} />
            <Route path="/dynamodb/tables/:table" element={<DynamoDBTable />} />
            <Route path="/secretsmanager/secrets" element={<Secrets />} />
            <Route path="/secretsmanager/secrets/:secret" element={<Secret />} />
            <Route path="/ssm/parameters" element={<Parameters />} />
            <Route path="/ssm/parameters/:parameter" element={<Parameter />} />
            <Route path="/iam/users" element={<IAMUsers />} />
            <Route path="/iam/users/:user" element={<IAMUser />} />
            <Route path="/iam/roles" element={<IAMRoles />} />
            <Route path="/iam/roles/:role" element={<IAMRole />} />
            <Route path="/iam/policies" element={<IAMPolicies />} />
            <Route path="/iam/policies/:policy" element={<IAMPolicy />} />
            <Route path="/kms/keys" element={<KMSKeys />} />
            <Route path="/kms/keys/:key" element={<KMSKey />} />
            <Route path="/sns/topics" element={<SNSTopics />} />
            <Route path="/sns/topics/:topic" element={<SNSTopic />} />
            <Route path="/lambda/functions" element={<LambdaFunctions />} />
            <Route path="/lambda/functions/:function" element={<LambdaFunction />} />
            <Route path="/events/buses" element={<EventBuses />} />
            <Route path="/events/buses/:bus" element={<EventBusPage />} />
            <Route path="/events/buses/:bus/rules/:rule" element={<EventRule />} />
            <Route path="/kinesis/streams" element={<KinesisStreams />} />
            <Route path="/kinesis/streams/:stream" element={<KinesisStream />} />
            <Route path="/:service" element={<ServiceOverview />} />
            <Route path="*" element={<NotFound />} />
          </Routes>
        }
      />
    </>
  );
}
