import Autosuggest, { type AutosuggestProps } from "@cloudscape-design/components/autosuggest";
import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { useConsole } from "./context";
import { findResources, matchService, overviewPath, services } from "./services";

type Found = Awaited<ReturnType<typeof findResources>>;

/**
 * ServiceSearch is the top bar's search, grouped as the AWS console groups
 * it: services (by name or abbreviation), features (a service's pages), and
 * the resources in the current region whose names match. Alt+S focuses it.
 */
export function ServiceSearch() {
  const navigate = useNavigate();
  const { region } = useConsole();
  const [value, setValue] = useState("");
  const [found, setFound] = useState<{ query: string; items: Found } | null>(null);
  const ref = useRef<AutosuggestProps.Ref>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.altKey && (e.key === "s" || e.key === "S" || e.code === "KeyS")) {
        e.preventDefault();
        ref.current?.focus();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // Resources are listed live, a moment after typing stops.
  const query = value.trim();
  useEffect(() => {
    if (!query) return;
    let stale = false;
    const t = setTimeout(() => {
      findResources(region, query).then((items) => !stale && setFound({ query, items }));
    }, 200);
    return () => {
      stale = true;
      clearTimeout(t);
    };
  }, [query, region]);

  const q = query.toLowerCase();
  const matched = services.filter((s) => matchService(s, value));
  const features = q
    ? services.flatMap((s) =>
        s.sections.filter((x) => x.text.toLowerCase().includes(q)).map((x) => ({ value: x.path, label: x.text, description: `${s.title} feature` })),
      )
    : [];
  const resources = found && found.query === query ? found.items : [];
  const options: AutosuggestProps.Options = [
    {
      label: "Services",
      options: matched.map((s) => ({
        value: overviewPath(s),
        label: s.title,
        description: s.description,
        tags: s.short ? [s.short] : undefined,
      })),
    },
    ...(features.length ? [{ label: "Features", options: features }] : []),
    ...(resources.length
      ? [
          {
            label: `Resources in ${region}`,
            options: resources.slice(0, 20).map(({ service, section, resource }) => ({
              value: resource.path,
              label: resource.name,
              description: `${service.title} ${section.text.toLowerCase()}`,
            })),
          },
        ]
      : []),
  ].filter((g) => g.options.length > 0);

  return (
    <Autosuggest
      ref={ref}
      value={value}
      onChange={(e) => setValue(e.detail.value)}
      onSelect={(e) => {
        setValue("");
        navigate(e.detail.value);
      }}
      options={options}
      filteringType="manual"
      statusType={query && (!found || found.query !== query) ? "loading" : "finished"}
      loadingText="Searching resources"
      placeholder="Search [Alt+S]"
      ariaLabel="Search services"
      enteredTextLabel={(v) => v}
      hideEnteredTextOption
      empty="Nothing matches"
      expandToViewport
    />
  );
}
