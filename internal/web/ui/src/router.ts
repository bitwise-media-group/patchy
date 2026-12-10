// Hash routing, so the page works from a static file server, over file://,
// and inside the embedded server without rewrites.
//
//   #/                    findings list, optionally filtered: ?{query},
//                         the GET /api/findings filter parameters (phase,
//                         severity, verdict, repo, repoPrefix, repoContains,
//                         q), so a shared or saved link restores the filter
//   #/finding/{name}      finding detail (optional /{tab})
//   #/metrics             metrics, optionally sliced: /{kind}/{key}, where
//                         kind is repository | model | harness | match (an
//                         aggregate of every repository matching key).
//                         #/rollups/… is the old name and still resolves.
//   #/config              configuration, optional /{section}
//   #/repositories        the repositories this browser tracks

import { useEffect, useState } from "preact/hooks";
import type { RollupSlice, SliceKind } from "./rollups";

export type TabId = "overview" | "alerts" | "timeline" | "investigation" | "remediation";

export type ConfigSection = "forges" | "integrations" | "enhancers" | "pipeline";

export type Route =
  | { view: "list"; query: string }
  | { view: "detail"; name: string; tab: TabId }
  | { view: "metrics"; slice: RollupSlice | null }
  | { view: "config"; section: ConfigSection }
  | { view: "repositories" };

const TABS: TabId[] = ["overview", "alerts", "timeline", "investigation", "remediation"];
const SLICE_KINDS: SliceKind[] = ["repository", "model", "harness", "match"];
const SECTIONS: ConfigSection[] = ["forges", "integrations", "enhancers", "pipeline"];

export function parseRoute(hash: string): Route {
  const raw = hash.replace(/^#\/?/, "");
  const q = raw.indexOf("?");
  const path = q < 0 ? raw : raw.slice(0, q);
  const parts = path.split("/").filter(Boolean).map(decodeURIComponent);
  if (parts[0] === "finding" && parts[1]) {
    const tab = TABS.includes(parts[2] as TabId) ? (parts[2] as TabId) : "overview";
    return { view: "detail", name: parts[1], tab };
  }
  if (parts[0] === "metrics" || parts[0] === "rollups") {
    // Repository keys contain "/", so a key arrives as one encoded segment;
    // the pre-filter scope links (#/rollups/repository) land on the
    // unsliced view.
    const kind = parts[1] as SliceKind;
    const key = parts.slice(2).join("/");
    const slice = SLICE_KINDS.includes(kind) && key !== "" ? { kind, key } : null;
    return { view: "metrics", slice };
  }
  if (parts[0] === "config") {
    const section = SECTIONS.includes(parts[1] as ConfigSection)
      ? (parts[1] as ConfigSection)
      : "integrations";
    return { view: "config", section };
  }
  if (parts[0] === "repositories") return { view: "repositories" };
  return { view: "list", query: q < 0 ? "" : raw.slice(q + 1) };
}

// The findings filter outlives a visit to a finding or the metrics, so
// every link back to the list carries it. App records it on each render
// (before its children render their links).
let listQuery = "";

export function setListQuery(query: string): void {
  listQuery = query;
}

export function hrefForList(query: string = listQuery): string {
  return query ? `#/?${query}` : "#/";
}

export function hrefForFinding(name: string, tab?: TabId): string {
  const base = `#/finding/${encodeURIComponent(name)}`;
  return tab && tab !== "overview" ? `${base}/${tab}` : base;
}

export function hrefForMetrics(slice?: RollupSlice | null): string {
  return slice ? `#/metrics/${slice.kind}/${encodeURIComponent(slice.key)}` : "#/metrics";
}

export function hrefForConfig(section?: ConfigSection): string {
  return section && section !== "integrations" ? `#/config/${section}` : "#/config";
}

export function hrefForRepositories(): string {
  return "#/repositories";
}

export function navigate(href: string): void {
  window.location.hash = href.replace(/^#/, "");
}

export function useRoute(): Route {
  const [route, setRoute] = useState<Route>(() => parseRoute(window.location.hash));
  useEffect(() => {
    const onChange = () => setRoute(parseRoute(window.location.hash));
    window.addEventListener("hashchange", onChange);
    return () => window.removeEventListener("hashchange", onChange);
  }, []);
  return route;
}
