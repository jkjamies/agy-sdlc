import { useCallback, useEffect, useRef, useState } from "react";
import { ChevronLeft, ChevronRight, Search } from "lucide-react";
import type { ApiClient } from "../api/client";
import type { ActionKind, ApiArchiveResponse, ApiRow } from "../api/types";
import type { AppRoute, ParsedBase } from "../router";
import { RecordRow } from "../components/RecordRow";

interface ArchiveViewProps {
  base: ParsedBase;
  client: ApiClient;
  rev: number;
  busyKey: string | null;
  onNavigate: (route: AppRoute) => void;
  onAction: (kind: ActionKind, row: ApiRow) => void;
}

function readArchiveSearch(): {
  win: string;
  stateFilter: string;
  query: string;
  pageNum: number;
} {
  const sp = new URLSearchParams(window.location.search);
  const rawWin = (sp.get("window") ?? "").trim();
  const rawState = (sp.get("state") ?? "").trim() || "all";
  const rawQuery = sp.get("q") ?? "";
  const parsedPage = Number.parseInt(sp.get("page") ?? "1", 10);
  return {
    win: rawWin,
    stateFilter: rawState,
    query: rawQuery,
    pageNum: Number.isFinite(parsedPage) && parsedPage > 0 ? parsedPage : 1,
  };
}

export function ArchiveView({
  base,
  client,
  rev,
  busyKey,
  onNavigate,
  onAction,
}: ArchiveViewProps) {
  const initialRef = useRef<ReturnType<typeof readArchiveSearch> | null>(null);
  if (initialRef.current === null) {
    initialRef.current = readArchiveSearch();
  }
  const [win, setWin] = useState<string>(initialRef.current.win);
  const [stateFilter, setStateFilter] = useState<string>(initialRef.current.stateFilter);
  const [queryInput, setQueryInput] = useState<string>(initialRef.current.query);
  const [debouncedQuery, setDebouncedQuery] = useState<string>(initialRef.current.query.trim());
  const [pageNum, setPageNum] = useState<number>(initialRef.current.pageNum);
  const [data, setData] = useState<ApiArchiveResponse | null>(null);
  const [loading, setLoading] = useState<boolean>(true);
  const [fetching, setFetching] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const inFlightRef = useRef(false);
  const pendingRef = useRef(false);
  const mountedRef = useRef(true);
  const reqIdRef = useRef(0);
  const activeAbortRef = useRef<AbortController | null>(null);
  const latestParamsRef = useRef({ win, stateFilter, debouncedQuery, pageNum });
  latestParamsRef.current = { win, stateFilter, debouncedQuery, pageNum };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeAbortRef.current?.abort();
    };
  }, []);

  useEffect(() => {
    const trimmed = queryInput.trim();
    if (trimmed === debouncedQuery) return;
    const id = window.setTimeout(() => {
      setDebouncedQuery(trimmed);
      setPageNum(1);
    }, 180);
    return () => window.clearTimeout(id);
  }, [queryInput, debouncedQuery]);

  useEffect(() => {
    const sp = new URLSearchParams();
    if (win) sp.set("window", win);
    if (stateFilter && stateFilter !== "all") sp.set("state", stateFilter);
    if (debouncedQuery) sp.set("q", debouncedQuery);
    if (pageNum > 1) sp.set("page", String(pageNum));
    const nextSearch = sp.toString() ? `?${sp.toString()}` : "";
    if (window.location.search !== nextSearch) {
      window.history.replaceState(null, "", `${window.location.pathname}${nextSearch}${window.location.hash}`);
    }
  }, [win, stateFilter, debouncedQuery, pageNum]);

  useEffect(() => {
    const onPop = () => {
      const next = readArchiveSearch();
      setWin(next.win);
      setStateFilter(next.stateFilter);
      setQueryInput(next.query);
      setDebouncedQuery(next.query.trim());
      setPageNum(next.pageNum);
    };
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const filterKey = `${win}|${stateFilter}|${debouncedQuery}|${pageNum}`;

  const load = useCallback(
    (force: boolean) => {
      if (inFlightRef.current && !force) {
        pendingRef.current = true;
        return;
      }
      if (force) {
        activeAbortRef.current?.abort();
      }
      const reqId = ++reqIdRef.current;
      inFlightRef.current = true;
      pendingRef.current = false;
      setFetching(true);
      const ac = new AbortController();
      activeAbortRef.current = ac;
      const timer = window.setTimeout(() => ac.abort(), 15000);
      const params = latestParamsRef.current;
      client
        .getArchive(
          { window: params.win || undefined, state: params.stateFilter, q: params.debouncedQuery, page: params.pageNum },
          ac.signal,
        )
        .then((res) => {
          if (!mountedRef.current || reqIdRef.current !== reqId) return;
          setData(res);
          setError(null);
          setLoading(false);
        })
        .catch((err: unknown) => {
          if (!mountedRef.current || reqIdRef.current !== reqId) return;
          setError(err instanceof Error ? err.message : String(err));
          setLoading(false);
        })
        .finally(() => {
          window.clearTimeout(timer);
          if (reqIdRef.current !== reqId) return;
          inFlightRef.current = false;
          if (mountedRef.current) {
            setFetching(false);
          }
          if (mountedRef.current && pendingRef.current) {
            pendingRef.current = false;
            load(false);
          }
        });
    },
    [client],
  );

  useEffect(() => {
    load(true);
  }, [load, filterKey]);

  useEffect(() => {
    if (rev > 0) {
      load(false);
    }
  }, [rev, load]);

  const activeWindow = data?.window ?? (win || "30d");

  return (
    <div className="flex flex-col gap-5">
      <header className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-xl font-bold m-0 tracking-tight">Archive</h1>
          <p className="text-xs text-[var(--muted)] m-0 mt-0.5">
            Finished records across merged, closed, and declined outcomes.
          </p>
        </div>
        {data ? (
          <span className="text-xs text-[var(--muted)] tabular-nums">
            {data.doneTotal} total finished
          </span>
        ) : null}
      </header>

      {/* Filter Toolbar */}
      <div className="surface-card p-3 flex flex-wrap items-center gap-3">
        <div
          role="group"
          aria-label="Time window"
          className="inline-flex rounded-lg bg-[var(--raised)] border border-[var(--line)] p-0.5"
        >
          {(
            [
              { id: "7d", label: "7d", count: data?.count7d },
              { id: "30d", label: "30d", count: data?.count30d },
              { id: "all", label: "All time", count: data?.doneTotal },
            ] as const
          ).map((item) => {
            const active = activeWindow === item.id;
            return (
              <button
                key={item.id}
                type="button"
                aria-pressed={active}
                onClick={() => {
                  setWin(item.id);
                  setPageNum(1);
                }}
                className={`px-2.5 py-1 rounded-md text-xs font-semibold cursor-pointer border-0 flex items-center gap-1.5 ${
                  active
                    ? "bg-[var(--brand)] text-[var(--brand-fg)]"
                    : "bg-transparent text-[var(--muted)] hover:text-[var(--fg)]"
                }`}
              >
                <span>{item.label}</span>
                {item.count !== undefined ? (
                  <span className="tabular-nums opacity-80">{item.count}</span>
                ) : null}
              </button>
            );
          })}
        </div>

        <label className="flex items-center gap-2 text-xs text-[var(--muted)]">
          <span>State</span>
          <select
            aria-label="Filter by state"
            value={stateFilter}
            onChange={(e) => {
              setStateFilter(e.target.value);
              setPageNum(1);
            }}
            className="field-input py-1 text-xs"
          >
            <option value="all">All states</option>
            <option value="merged">Merged</option>
            <option value="closed">Closed</option>
            <option value="declined">Declined</option>
          </select>
        </label>

        <div className="relative flex-1 min-w-[200px]">
          <Search
            className="w-3.5 h-3.5 text-[var(--faint)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none"
            aria-hidden="true"
          />
          <input
            type="search"
            aria-label="Search archive"
            value={queryInput}
            onChange={(e) => setQueryInput(e.target.value)}
            placeholder="Search ID, key, title, repo, reason, or #PR…"
            className="field-input w-full pl-8 py-1 text-xs"
          />
        </div>
      </div>

      {error ? (
        <div role="alert" className="surface-card p-4 border-[var(--st-fail)] text-sm text-[var(--st-fail)]">
          Failed to load archive: {error}
        </div>
      ) : null}

      {loading && !data ? (
        <div className="surface-card p-6 text-sm text-[var(--muted)]">Loading archive…</div>
      ) : data ? (
        <section className="surface-card overflow-hidden">
          <div className="px-4 py-2.5 border-b border-[var(--line)] flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--muted)] tabular-nums">
            <span role="status">
              Page {data.page} of {data.totalPages} · {data.matchingTotal} matching{" "}
              {data.matchingTotal === 1 ? "record" : "records"}
            </span>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                className="btn btn-sm"
                disabled={fetching || data.page <= 1}
                onClick={() => setPageNum(Math.max(1, data.page - 1))}
              >
                <ChevronLeft className="w-3.5 h-3.5" aria-hidden="true" />
                Previous
              </button>
              <button
                type="button"
                className="btn btn-sm"
                disabled={fetching || data.page >= data.totalPages}
                onClick={() => setPageNum(Math.min(data.totalPages, data.page + 1))}
              >
                Next
                <ChevronRight className="w-3.5 h-3.5" aria-hidden="true" />
              </button>
            </div>
          </div>

          {data.problems.length > 0 ? (
            <div role="alert" className="px-4 py-3 border-b border-[var(--line)] text-xs text-[var(--st-fail)]">
              {data.problems.map((prob, idx) => (
                <div key={idx}>{prob}</div>
              ))}
            </div>
          ) : null}

          {data.rows.length === 0 ? (
            data.problems.length === 0 ? (
              <p className="m-0 px-4 py-6 text-sm text-[var(--muted)]">
                No finished records match the active filters.
              </p>
            ) : null
          ) : (
            <ul className="list-none m-0 p-0">
              {data.rows.map((row) => (
                <RecordRow
                  key={row.id}
                  row={row}
                  base={base}
                  busyKey={busyKey}
                  onNavigate={onNavigate}
                  onAction={onAction}
                />
              ))}
            </ul>
          )}
        </section>
      ) : null}
    </div>
  );
}
