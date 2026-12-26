import type { BreadcrumbGroupProps } from "@cloudscape-design/components/breadcrumb-group";
import type { FlashbarProps } from "@cloudscape-design/components/flashbar";
import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";

import { errorText } from "./aws";

// The console is served at the root and routes with the URL fragment
// (/#/s3/buckets), so the server only ever sees "/" and no console route
// can collide with an S3 bucket path.
const base = "#";

/** href is a console path as a real link, so open-in-new-tab works. */
export const href = (path: string) => `${base}${path}`;

interface Console {
  region: string;
  setRegion: (r: string) => void;
  flash: FlashbarProps.MessageDefinition[];
  notify: (type: FlashbarProps.Type, content: ReactNode) => void;
  fail: (e: unknown) => void;
  breadcrumbs: BreadcrumbGroupProps.Item[];
  setBreadcrumbs: (items: BreadcrumbGroupProps.Item[]) => void;
}

const Ctx = createContext<Console | null>(null);

export function ConsoleProvider({ children }: { children: ReactNode }) {
  const [region, setRegionState] = useState(() => localStorage.getItem("localaws.region") ?? "us-east-1");
  const [flash, setFlash] = useState<FlashbarProps.MessageDefinition[]>([]);
  const [breadcrumbs, setBreadcrumbs] = useState<BreadcrumbGroupProps.Item[]>([]);

  const setRegion = useCallback((r: string) => {
    localStorage.setItem("localaws.region", r);
    setRegionState(r);
  }, []);

  const notify = useCallback((type: FlashbarProps.Type, content: ReactNode) => {
    const id = crypto.randomUUID();
    const dismiss = () => setFlash((f) => f.filter((m) => m.id !== id));
    setFlash((f) => [{ id, type, content, dismissible: true, onDismiss: dismiss }, ...f].slice(0, 5));
    if (type === "success") setTimeout(dismiss, 5000);
  }, []);

  const fail = useCallback((e: unknown) => notify("error", errorText(e)), [notify]);

  const value = useMemo(
    () => ({ region, setRegion, flash, notify, fail, breadcrumbs, setBreadcrumbs }),
    [region, setRegion, flash, notify, fail, breadcrumbs],
  );
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export function useConsole(): Console {
  const c = useContext(Ctx);
  if (!c) throw new Error("useConsole outside ConsoleProvider");
  return c;
}

/** useBreadcrumbs sets the page's breadcrumbs; the first is always the console home. */
export function useBreadcrumbs(items: { text: string; path: string }[]) {
  const { setBreadcrumbs } = useConsole();
  const key = JSON.stringify(items);
  useEffect(() => {
    setBreadcrumbs([{ text: "localaws", href: href("/") }, ...items.map((i) => ({ text: i.text, href: href(i.path) }))]);
    // items is compared by value through key.
  }, [key, setBreadcrumbs]);
}

/** useFollow turns a Cloudscape link event into an in-app navigation. */
export function useFollow() {
  const navigate = useNavigate();
  return useCallback(
    (e: CustomEvent<{ href?: string; external?: boolean }>) => {
      const h = e.detail.href;
      if (!h || e.detail.external || !h.startsWith(base)) return;
      e.preventDefault();
      navigate(h.slice(base.length) || "/");
    },
    [navigate],
  );
}

/** useLoad runs a loader when its dependencies or the region change, with a reload handle. */
export function useLoad<T>(load: () => Promise<T>, deps: unknown[]): {
  data: T | undefined;
  loading: boolean;
  reload: () => void;
} {
  const { fail, region } = useConsole();
  const [data, setData] = useState<T>();
  const [loading, setLoading] = useState(true);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    let live = true;
    setLoading(true);
    load()
      .then((d) => live && setData(d))
      .catch((e) => live && fail(e))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
    // load is rebuilt each render; deps say when to run it.
  }, [...deps, region, tick]);
  return { data, loading, reload: () => setTick((t) => t + 1) };
}
