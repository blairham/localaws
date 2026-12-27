import Box from "@cloudscape-design/components/box";
import Button from "@cloudscape-design/components/button";
import Container from "@cloudscape-design/components/container";
import Link from "@cloudscape-design/components/link";
import SideNavigation from "@cloudscape-design/components/side-navigation";
import SpaceBetween from "@cloudscape-design/components/space-between";
import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { href, useFollow } from "./context";
import { ServiceIcon } from "./ServiceIcon";
import { categories, overviewPath, recent, services, type Category } from "./services";

type View = "recent" | "all" | Category;

const viewTitle = (v: View) => (v === "recent" ? "Recently visited" : v === "all" ? "All services" : v);

/**
 * ServicesMenu is the grid button beside the search and the panel it opens,
 * as in the AWS console: recently visited services, all services, and each
 * category on the left; the chosen list, with descriptions, on the right.
 */
export function ServicesMenu() {
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<View>("recent");
  const [at, setAt] = useState({ top: 0, left: 0 });
  const anchor = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const location = useLocation();
  const follow = useFollow();

  useEffect(() => setOpen(false), [location.pathname]);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (!panel.current?.contains(t) && !anchor.current?.contains(t)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const toggle = () => {
    const r = anchor.current?.getBoundingClientRect();
    if (r) setAt({ top: r.bottom + 8, left: Math.max(8, r.left - 8) });
    if (!open) setView(recent().length ? "recent" : "all");
    setOpen(!open);
  };

  const recents = recent();
  const list =
    view === "recent"
      ? recents
      : view === "all"
        ? [...services].sort((a, b) => a.title.localeCompare(b.title))
        : services.filter((s) => s.category === view);

  return (
    <div ref={anchor} style={{ display: "inline-flex" }}>
      <Button variant="icon" iconName="grid-view" ariaLabel="Services" ariaExpanded={open} onClick={toggle} />
      {open &&
        createPortal(
          <div
            ref={panel}
            role="dialog"
            aria-label="Services"
            style={{ position: "fixed", top: at.top, left: at.left, width: 760, maxWidth: "calc(100vw - 16px)", zIndex: 2000 }}
          >
            <Container disableContentPaddings>
              <div style={{ display: "flex", maxHeight: "calc(100vh - 96px)" }}>
                <div style={{ width: 230, flex: "none", overflowY: "auto", borderRight: "1px solid rgba(128,128,128,0.25)" }}>
                  <SideNavigation
                    activeHref={`#${view}`}
                    onFollow={(e) => {
                      e.preventDefault();
                      setView(decodeURIComponent(e.detail.href.slice(1)) as View);
                    }}
                    items={[
                      { type: "link", text: "Recently visited", href: "#recent" },
                      { type: "link", text: "All services", href: "#all" },
                      { type: "divider" },
                      ...categories.map((c) => ({ type: "link" as const, text: c, href: `#${encodeURIComponent(c)}` })),
                    ]}
                  />
                </div>
                <div style={{ flex: 1, overflowY: "auto", padding: "20px 24px" }}>
                  <SpaceBetween size="m">
                    <Box variant="h3" padding="n">
                      {viewTitle(view)}
                    </Box>
                    {list.length === 0 && <Box color="text-body-secondary">No services visited yet.</Box>}
                    {list.map((s) => (
                      <SpaceBetween key={s.id} direction="horizontal" size="s" alignItems="start">
                        <ServiceIcon service={s} size="medium" />
                        <div>
                          <div>
                            <Link href={href(overviewPath(s))} onFollow={follow} fontSize="heading-s" variant="primary">
                            {s.title}
                          </Link>
                          </div>
                          <Box variant="small" color="text-body-secondary">
                            {s.description}
                          </Box>
                        </div>
                      </SpaceBetween>
                    ))}
                    {view !== "all" && (
                      <Link href={href("/services")} onFollow={follow}>
                        All services
                      </Link>
                    )}
                  </SpaceBetween>
                </div>
              </div>
            </Container>
          </div>,
          document.body,
        )}
    </div>
  );
}
