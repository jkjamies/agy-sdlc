export interface ParsedBase {
  key: string;
  spaPrefix: string; // e.g. "/<key>/v2" or "/<key>"
  apiPrefix: string; // always "/<key>/api"
  legacyPrefix: string; // always "/<key>"
}

export type AppRoute =
  | { view: "work" }
  | { view: "archive" }
  | { view: "usage" }
  | { view: "record"; id: string; tab?: string }
  | { view: "setup"; section?: string };

export function parseBaseFromPath(pathname: string): ParsedBase {
  const trimmed = pathname.replace(/^\/+/, "");
  const parts = trimmed.split("/");
  const key = parts[0] || "";
  const isV2 = parts[1] === "v2";
  const legacyPrefix = key ? `/${key}` : "";
  const spaPrefix = key ? (isV2 ? `/${key}/v2` : `/${key}`) : "";
  const apiPrefix = key ? `/${key}/api` : "/api";
  return { key, spaPrefix, apiPrefix, legacyPrefix };
}

export function parseRoute(pathname: string, hash: string, base: ParsedBase): AppRoute {
  let rel = pathname;
  if (base.spaPrefix && rel.startsWith(base.spaPrefix)) {
    rel = rel.slice(base.spaPrefix.length);
  }
  rel = rel.replace(/^\/+/, "").replace(/\/+$/, "");

  if (!rel) {
    return { view: "work" };
  }
  if (rel === "archive") {
    return { view: "archive" };
  }
  if (rel === "usage") {
    return { view: "usage" };
  }
  if (rel === "setup" || rel.startsWith("setup/")) {
    const section = rel.startsWith("setup/") ? rel.slice("setup/".length) : undefined;
    return { view: "setup", section };
  }
  if (rel.startsWith("record/")) {
    const rest = rel.slice("record/".length);
    const [rawId, sub] = rest.split("/");
    const id = decodeURIComponent(rawId || "");
    if (sub === "left") {
      return { view: "record", id, tab: "workflow" };
    }
    if (hash === "#plan") {
      return { view: "record", id, tab: "overview" };
    }
    return { view: "record", id };
  }
  return { view: "work" };
}

export function buildHref(base: ParsedBase, route: AppRoute): string {
  const prefix = base.spaPrefix || "";
  switch (route.view) {
    case "work":
      return `${prefix}/`;
    case "archive":
      return `${prefix}/archive`;
    case "usage":
      return `${prefix}/usage`;
    case "setup":
      return route.section ? `${prefix}/setup/${encodeURIComponent(route.section)}` : `${prefix}/setup`;
    case "record": {
      const id = encodeURIComponent(route.id);
      if (route.tab === "workflow") {
        return `${prefix}/record/${id}/left`;
      }
      if (route.tab === "overview") {
        return `${prefix}/record/${id}#plan`;
      }
      return `${prefix}/record/${id}`;
    }
  }
}
