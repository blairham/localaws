import Autosuggest, { type AutosuggestProps } from "@cloudscape-design/components/autosuggest";
import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { matchService, overviewPath, services } from "./services";

/**
 * ServiceSearch is the top bar's service search: type a service's name, an
 * abbreviation or one of its pages, and choose it. Alt+S focuses it, as in
 * the AWS console.
 */
export function ServiceSearch() {
  const navigate = useNavigate();
  const [value, setValue] = useState("");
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

  const options = services
    .filter((s) => matchService(s, value))
    .flatMap((s) => [
      { value: overviewPath(s), label: s.title, description: s.description, tags: s.short ? [s.short] : undefined },
      ...s.sections
        .filter((x) => value.trim() && x.text.toLowerCase().includes(value.trim().toLowerCase()))
        .map((x) => ({ value: x.path, label: `${s.title}: ${x.text}` })),
    ]);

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
      placeholder="Search services [Alt+S]"
      ariaLabel="Search services"
      enteredTextLabel={(v) => v}
      hideEnteredTextOption
      empty="No services match"
      expandToViewport
    />
  );
}
