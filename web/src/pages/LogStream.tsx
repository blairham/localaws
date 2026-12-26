import { GetLogEventsCommand, type OutputLogEvent } from "@aws-sdk/client-cloudwatch-logs";
import Button from "@cloudscape-design/components/button";
import Header from "@cloudscape-design/components/header";
import SpaceBetween from "@cloudscape-design/components/space-between";
import Table from "@cloudscape-design/components/table";
import TextFilter from "@cloudscape-design/components/text-filter";
import Toggle from "@cloudscape-design/components/toggle";
import { useCallback, useEffect, useRef, useState } from "react";
import { useParams } from "react-router-dom";

import { formatTime, logs } from "../aws";
import { Empty, matches } from "../components";
import { useBreadcrumbs, useConsole } from "../context";
import { Message, streamPath } from "./LogGroup";
import { groupPath } from "./LogGroups";

const pageSize = 200;
const tailEvery = 2000;

/**
 * LogStream reads a stream the way the console does: the newest events
 * first, older ones on request through the backward token, and, with live
 * tail on, new ones as they arrive through the forward token.
 */
export function LogStream() {
  const { group, stream } = useParams() as { group: string; stream: string };
  useBreadcrumbs([
    { text: "CloudWatch Logs", path: "/logs/groups" },
    { text: group, path: groupPath(group) },
    { text: stream, path: streamPath(group, stream) },
  ]);
  const { region, fail } = useConsole();
  const [events, setEvents] = useState<OutputLogEvent[]>([]);
  const [loading, setLoading] = useState(true);
  const [filter, setFilter] = useState("");
  const [tail, setTail] = useState(false);
  const forward = useRef<string>(undefined);
  const backward = useRef<string>(undefined);
  const [hasOlder, setHasOlder] = useState(false);

  const read = useCallback(
    (token?: string) =>
      logs(region).send(new GetLogEventsCommand({ logGroupName: group, logStreamName: stream, limit: pageSize, nextToken: token })),
    [region, group, stream],
  );

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const out = await read();
      setEvents(out.events ?? []);
      forward.current = out.nextForwardToken;
      backward.current = out.nextBackwardToken;
      setHasOlder((out.events?.length ?? 0) === pageSize);
    } catch (e) {
      fail(e);
    } finally {
      setLoading(false);
    }
  }, [read, fail]);

  useEffect(() => {
    load();
  }, [load]);

  const older = async () => {
    try {
      const out = await read(backward.current);
      backward.current = out.nextBackwardToken;
      setEvents((ev) => [...(out.events ?? []), ...ev]);
      setHasOlder((out.events?.length ?? 0) === pageSize);
    } catch (e) {
      fail(e);
    }
  };

  useEffect(() => {
    if (!tail) return;
    let live = true;
    const poll = async () => {
      try {
        // Drain every page of new events, stopping when the token repeats.
        for (;;) {
          const out = await read(forward.current);
          if (!live) return;
          if (out.events?.length) setEvents((ev) => [...ev, ...out.events!]);
          const same = out.nextForwardToken === forward.current;
          forward.current = out.nextForwardToken;
          if (same || !out.events?.length) break;
        }
      } catch (e) {
        if (live) {
          fail(e);
          setTail(false);
        }
      }
    };
    poll();
    const timer = setInterval(poll, tailEvery);
    return () => {
      live = false;
      clearInterval(timer);
    };
  }, [tail, read, fail]);

  const shown = events.filter((e) => matches(filter, e.message));
  // Newest first, as the console shows them.
  const rows = [...shown].reverse().map((e, i) => ({ ...e, row: `${e.timestamp}-${e.ingestionTime}-${i}` }));

  return (
    <Table
      variant="full-page"
      header={
        <Header
          variant="h1"
          counter={`(${events.length})`}
          description={`${group} / ${stream}`}
          actions={
            <SpaceBetween direction="horizontal" size="m" alignItems="center">
              <Toggle checked={tail} onChange={(e) => setTail(e.detail.checked)}>
                Live tail
              </Toggle>
              <Button iconName="refresh" ariaLabel="Refresh" onClick={load} disabled={tail} />
              <Button disabled={!hasOlder} onClick={older}>
                Load older events
              </Button>
            </SpaceBetween>
          }
        >
          Log events
        </Header>
      }
      loading={loading}
      loadingText="Loading events"
      items={rows}
      trackBy="row"
      wrapLines
      filter={
        <TextFilter
          filteringText={filter}
          filteringPlaceholder="Filter the loaded events"
          countText={filter ? `${shown.length} matches` : undefined}
          onChange={(e) => setFilter(e.detail.filteringText)}
        />
      }
      empty={<Empty title="No events">{tail ? "Waiting for new events…" : "This stream has no events yet."}</Empty>}
      columnDefinitions={[
        { id: "time", header: "Timestamp", cell: (e) => formatTime(e.timestamp), width: 210 },
        { id: "message", header: "Message", cell: (e) => <Message text={e.message} /> },
      ]}
    />
  );
}
