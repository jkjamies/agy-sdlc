import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import * as Tabs from "@radix-ui/react-tabs";
import { ArrowDown, ArrowUp } from "lucide-react";
import { formatNumber, formatSeconds, type ApiClient } from "../api/client";
import type { ApiUsageLine, ApiUsageResponse } from "../api/types";
import { BarMeter } from "../components/BarMeter";

interface UsageViewProps {
  client: ApiClient;
  rev: number;
}

type Timeframe = "7d" | "30d" | "all";
type SortField = "key" | "runs" | "rounds" | "tokens" | "cacheRead" | "reviews";

function SortButton({
  field,
  label,
  activeField,
  desc,
  onToggle,
}: {
  field: SortField;
  label: string;
  activeField: SortField;
  desc: boolean;
  onToggle: (field: SortField) => void;
}) {
  return (
    <button
      type="button"
      onClick={() => onToggle(field)}
      className="inline-flex items-center gap-1 bg-transparent border-0 p-0 text-xs font-semibold text-[var(--muted)] hover:text-[var(--fg)] cursor-pointer"
    >
      <span>{label}</span>
      {activeField === field ? (
        desc ? (
          <ArrowDown className="w-3 h-3" aria-hidden="true" />
        ) : (
          <ArrowUp className="w-3 h-3" aria-hidden="true" />
        )
      ) : null}
    </button>
  );
}

function LineTable({
  lines,
  keyLabel,
  caption,
}: {
  lines: ApiUsageLine[];
  keyLabel: string;
  caption: string;
}) {
  const [sortBy, setSortBy] = useState<SortField>("tokens");
  const [desc, setDesc] = useState(true);

  const maxTokens = useMemo(
    () => Math.max(1, ...lines.map((l) => l.usage.tokens)),
    [lines],
  );

  const sorted = useMemo(() => {
    const copy = [...lines];
    copy.sort((a, b) => {
      let cmp = 0;
      switch (sortBy) {
        case "key":
          cmp = a.key.localeCompare(b.key);
          break;
        case "runs":
          cmp = a.runs - b.runs;
          break;
        case "rounds":
          cmp = a.rounds - b.rounds;
          break;
        case "tokens":
          cmp = a.usage.tokens - b.usage.tokens;
          break;
        case "cacheRead":
          cmp = a.usage.cacheRead - b.usage.cacheRead;
          break;
        case "reviews":
          cmp = a.reviewStats.cliReviews - b.reviewStats.cliReviews;
          break;
      }
      return desc ? -cmp : cmp;
    });
    return copy;
  }, [lines, sortBy, desc]);

  function toggleSort(field: SortField) {
    if (sortBy === field) {
      setDesc((d) => !d);
    } else {
      setSortBy(field);
      setDesc(field !== "key");
    }
  }

  if (lines.length === 0) {
    return <p className="m-0 p-4 text-sm text-[var(--muted)]">No runs recorded in this window.</p>;
  }

  const ariaSort = (field: SortField): "ascending" | "descending" | undefined =>
    sortBy === field ? (desc ? "descending" : "ascending") : undefined;

  return (
    <div className="overflow-x-auto">
      <table className="w-full border-collapse text-xs tabular-nums">
        <caption className="sr-only">{caption}</caption>
        <thead>
          <tr className="border-b border-[var(--line)] text-left text-[var(--muted)]">
            <th scope="col" aria-sort={ariaSort("key")} className="py-2.5 px-3"><SortButton field="key" label={keyLabel} activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" className="py-2.5 px-3 w-36">Share</th>
            <th scope="col" aria-sort={ariaSort("runs")} className="py-2.5 px-3 text-right"><SortButton field="runs" label="Runs" activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" aria-sort={ariaSort("rounds")} className="py-2.5 px-3 text-right"><SortButton field="rounds" label="Rounds" activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" aria-sort={ariaSort("tokens")} className="py-2.5 px-3 text-right"><SortButton field="tokens" label="In + Out" activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" aria-sort={ariaSort("cacheRead")} className="py-2.5 px-3 text-right"><SortButton field="cacheRead" label="Cache reads" activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" aria-sort={ariaSort("reviews")} className="py-2.5 px-3 text-right"><SortButton field="reviews" label="CLI reviews" activeField={sortBy} desc={desc} onToggle={toggleSort} /></th>
            <th scope="col" className="py-2.5 px-3 text-right">Time</th>
          </tr>
        </thead>
        <tbody>
          {sorted.map((line) => (
            <tr key={line.key} className="border-b border-[var(--line)] last:border-b-0">
              <th scope="row" className="py-2.5 px-3 text-left font-mono font-medium text-[var(--fg)]">
                {line.key || "Every run"}
              </th>
              <td className="py-2.5 px-3">
                <BarMeter value={line.usage.tokens} max={maxTokens} tone="active" />
              </td>
              <td className="py-2.5 px-3 text-right">{formatNumber(line.runs)}</td>
              <td className="py-2.5 px-3 text-right">{formatNumber(line.rounds)}</td>
              <td className="py-2.5 px-3 text-right">
                <div>{formatNumber(line.usage.tokens)}</div>
                <div className="text-[11px] text-[var(--faint)]">
                  {formatNumber(line.usage.input)} in · {formatNumber(line.usage.output)} out
                </div>
              </td>
              <td className="py-2.5 px-3 text-right">
                {formatNumber(line.usage.cacheRead)}
                {line.usage.hasCacheHit ? (
                  <span className="text-[var(--muted)] ml-1">({line.usage.cacheHitPct.toFixed(1)}%)</span>
                ) : null}
              </td>
              <td className="py-2.5 px-3 text-right">{formatNumber(line.reviewStats.cliReviews)}</td>
              <td className="py-2.5 px-3 text-right text-[var(--muted)]">
                {formatSeconds(line.agentSeconds + line.checkSeconds + line.reviewSeconds)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function UsageView({ client, rev }: UsageViewProps) {
  const [timeframe, setTimeframe] = useState<Timeframe>("7d");
  const [data, setData] = useState<ApiUsageResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const inFlightRef = useRef(false);
  const pendingRef = useRef(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadUsage = useCallback(() => {
    if (inFlightRef.current) {
      pendingRef.current = true;
      return;
    }
    inFlightRef.current = true;
    pendingRef.current = false;
    const ac = new AbortController();
    const timer = window.setTimeout(() => ac.abort(), 15000);
    client
      .getUsage(ac.signal)
      .then((res) => {
        if (!mountedRef.current) return;
        setData(res);
        setError(null);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (!mountedRef.current) return;
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      })
      .finally(() => {
        window.clearTimeout(timer);
        inFlightRef.current = false;
        if (mountedRef.current && pendingRef.current) {
          pendingRef.current = false;
          loadUsage();
        }
      });
  }, [client]);

  useEffect(() => {
    loadUsage();
  }, [loadUsage, rev]);

  if (loading && !data) {
    return <div className="surface-card p-6 text-sm text-[var(--muted)]">Loading usage telemetry…</div>;
  }

  if (error && !data) {
    return (
      <div role="alert" className="surface-card p-6 border-[var(--st-fail)] text-sm text-[var(--st-fail)]">
        Failed to load usage telemetry: {error}
      </div>
    );
  }

  if (!data) return null;

  const win7 = data.windows.find((w) => w.days === 7) ?? data.windows[0];
  const win30 = data.windows.find((w) => w.days === 30) ?? data.windows[1];
  const activeWin = timeframe === "7d" ? win7 : timeframe === "30d" ? win30 : null;

  const headline = activeWin ? activeWin.all : data.allTime;
  const byModel = activeWin ? activeWin.byModel : data.allTimeByModel;
  const byRepo = activeWin ? activeWin.byRepo : data.allTimeByRepo;
  const byStage = activeWin ? activeWin.byStage : data.allTimeByStage;

  const prMerged = activeWin ? activeWin.pr.merged : data.pr.merged;
  const prDenominator = activeWin ? activeWin.pr.opened : data.pr.total;
  const mergeRate = prDenominator > 0 ? Math.round((prMerged / prDenominator) * 100) : 0;

  const crRows = [
    { label: "Overall", stats: headline.reviewStats },
    ...byRepo.map((r) => ({ label: `Repo · ${r.key}`, stats: r.reviewStats })),
  ];

  return (
    <div className="flex flex-col gap-5">
      <header className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-xl font-bold m-0 tracking-tight">Usage & telemetry</h1>
          <p className="text-xs text-[var(--muted)] m-0 mt-0.5">
            Runs, token consumption, cache efficiency, CodeRabbit reviews, and pull request outcomes.
          </p>
        </div>

        <div
          role="group"
          aria-label="Timeframe"
          className="inline-flex rounded-lg bg-[var(--surface)] border border-[var(--line)] p-0.5"
        >
          {(
            [
              { id: "7d", label: "Last 7 days" },
              { id: "30d", label: "Last 30 days" },
              { id: "all", label: "All time" },
            ] as const
          ).map((tf) => {
            const active = timeframe === tf.id;
            return (
              <button
                key={tf.id}
                type="button"
                aria-pressed={active}
                onClick={() => setTimeframe(tf.id)}
                className={`px-3 py-1.5 rounded-md text-xs font-semibold cursor-pointer border-0 ${
                  active
                    ? "bg-[var(--brand)] text-[var(--brand-fg)]"
                    : "bg-transparent text-[var(--muted)] hover:text-[var(--fg)]"
                }`}
              >
                {tf.label}
              </button>
            );
          })}
        </div>
      </header>

      {error ? (
        <div role="alert" className="surface-card p-3 border-[var(--st-fail)] text-xs text-[var(--st-fail)]">
          Refresh failed (showing last telemetry): {error}
        </div>
      ) : null}

      {data.problem ? (
        <div role="alert" className="surface-card p-3 border-[var(--st-fail)] text-xs text-[var(--st-fail)]">
          {data.problem}
        </div>
      ) : null}

      {/* 4 KPI Summary Cards */}
      <section aria-label="Usage summary" className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <div className="surface-card p-4">
          <div className="text-xs text-[var(--muted)]">Total runs</div>
          <div className="text-2xl font-bold tabular-nums mt-1">{formatNumber(headline.runs)}</div>
          <div className="text-[11px] text-[var(--faint)] tabular-nums mt-0.5">
            {formatNumber(headline.rounds)} rounds · {formatSeconds(headline.agentSeconds + headline.checkSeconds + headline.reviewSeconds)}
          </div>
        </div>
        <div className="surface-card p-4">
          <div className="text-xs text-[var(--muted)]">Tokens (in + out)</div>
          <div className="text-2xl font-bold tabular-nums mt-1">{formatNumber(headline.usage.tokens)}</div>
          <div className="text-[11px] text-[var(--faint)] tabular-nums mt-0.5">
            {headline.usage.hasCacheHit
              ? `Cache hit ${headline.usage.cacheHitPct.toFixed(1)}% (${formatNumber(headline.usage.cacheRead)})`
              : `Cache reads ${formatNumber(headline.usage.cacheRead)}`}
          </div>
        </div>
        <div className="surface-card p-4">
          <div className="text-xs text-[var(--muted)]">PRs merged</div>
          <div className="text-2xl font-bold tabular-nums mt-1 text-[var(--st-done)]">
            {formatNumber(prMerged)}
          </div>
          <div className="text-[11px] text-[var(--faint)] tabular-nums mt-0.5">
            {activeWin
              ? `${formatNumber(activeWin.pr.opened)} opened (${mergeRate}%)`
              : `${formatNumber(data.pr.total)} total · ${mergeRate}% merge rate`}
          </div>
        </div>
        <div className="surface-card p-4">
          <div className="text-xs text-[var(--muted)]">CodeRabbit reviews</div>
          <div className="text-2xl font-bold tabular-nums mt-1">
            {formatNumber(headline.reviewStats.total)}
          </div>
          <div className="text-[11px] text-[var(--faint)] tabular-nums mt-0.5">
            {headline.reviewStats.cliReviews} CLI · {headline.reviewStats.prReviews} PR · {headline.reviewStats.accepted} accepted
          </div>
        </div>
      </section>

      {/* Tabbed Breakdowns */}
      <Tabs.Root defaultValue="model" className="surface-card overflow-hidden">
        <Tabs.List
          aria-label="Usage breakdowns"
          className="flex flex-wrap gap-1 px-3 pt-2.5 border-b border-[var(--line)] bg-[var(--raised)]"
        >
          {(
            [
              { id: "model", label: "By model" },
              { id: "repo", label: "By repo" },
              { id: "stage", label: "By stage" },
              { id: "coderabbit", label: "CodeRabbit reviews" },
              { id: "outcomes", label: "Tickets & PRs" },
            ] as const
          ).map((tab) => (
            <Tabs.Trigger
              key={tab.id}
              value={tab.id}
              className="px-3 py-2 text-xs font-semibold text-[var(--muted)] bg-transparent border-0 border-b-2 border-transparent cursor-pointer data-[state=active]:text-[var(--fg)] data-[state=active]:border-[var(--brand-ink)]"
            >
              {tab.label}
            </Tabs.Trigger>
          ))}
        </Tabs.List>

        <Tabs.Content value="model">
          <LineTable lines={byModel} keyLabel="Model" caption="Token usage by model" />
        </Tabs.Content>

        <Tabs.Content value="repo">
          <LineTable lines={byRepo} keyLabel="Repository" caption="Token usage by repository" />
        </Tabs.Content>

        <Tabs.Content value="stage">
          <LineTable lines={byStage} keyLabel="Stage" caption="Token usage by stage" />
        </Tabs.Content>

        <Tabs.Content value="coderabbit">
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-xs tabular-nums">
              <caption className="sr-only">CodeRabbit reviews</caption>
              <thead>
                <tr className="border-b border-[var(--line)] text-left text-[var(--muted)]">
                  <th scope="col" className="py-2.5 px-3">Scope</th>
                  <th scope="col" className="py-2.5 px-3 text-right">CLI runs</th>
                  <th scope="col" className="py-2.5 px-3 text-right">PR runs</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Total</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Critical</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Major</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Minor</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Nitpick</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Accepted</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Rejected</th>
                  <th scope="col" className="py-2.5 px-3 text-right">Escalated</th>
                </tr>
              </thead>
              <tbody>
                {crRows.map((row) => (
                  <tr key={row.label} className="border-b border-[var(--line)] last:border-b-0">
                    <th scope="row" className="py-2.5 px-3 text-left font-medium">{row.label}</th>
                    <td className="py-2.5 px-3 text-right">{row.stats.cliReviews}</td>
                    <td className="py-2.5 px-3 text-right">{row.stats.prReviews}</td>
                    <td className="py-2.5 px-3 text-right font-semibold">{row.stats.total}</td>
                    <td className="py-2.5 px-3 text-right text-[var(--st-fail)]">{row.stats.critical}</td>
                    <td className="py-2.5 px-3 text-right text-[var(--st-need)]">{row.stats.major}</td>
                    <td className="py-2.5 px-3 text-right">{row.stats.minor}</td>
                    <td className="py-2.5 px-3 text-right text-[var(--muted)]">{row.stats.nitpick}</td>
                    <td className="py-2.5 px-3 text-right text-[var(--st-done)]">{row.stats.accepted}</td>
                    <td className="py-2.5 px-3 text-right">{row.stats.rejected}</td>
                    <td className="py-2.5 px-3 text-right">{row.stats.escalated}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Tabs.Content>

        <Tabs.Content value="outcomes" className="p-4 flex flex-col gap-5">
          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider text-[var(--muted)] m-0 mb-2">
              Tickets & records (all time)
            </h2>
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-xs tabular-nums">
                <thead>
                  <tr className="border-b border-[var(--line)] text-left text-[var(--muted)]">
                    <th scope="col" className="py-2 px-3">Repository</th>
                    <th scope="col" className="py-2 px-3 text-right">Total</th>
                    <th scope="col" className="py-2 px-3 text-right">Done</th>
                    <th scope="col" className="py-2 px-3 text-right">Merged</th>
                    <th scope="col" className="py-2 px-3 text-right">Closed</th>
                    <th scope="col" className="py-2 px-3 text-right">Declined</th>
                    <th scope="col" className="py-2 px-3 text-right">Open PR</th>
                    <th scope="col" className="py-2 px-3 text-right">Active</th>
                  </tr>
                </thead>
                <tbody>
                  <tr className="border-b border-[var(--line)] font-semibold">
                    <th scope="row" className="py-2 px-3 text-left">Overall</th>
                    <td className="py-2 px-3 text-right">{data.records.total}</td>
                    <td className="py-2 px-3 text-right">{data.records.done}</td>
                    <td className="py-2 px-3 text-right text-[var(--st-done)]">{data.records.merged}</td>
                    <td className="py-2 px-3 text-right">{data.records.closed}</td>
                    <td className="py-2 px-3 text-right text-[var(--st-fail)]">{data.records.declined}</td>
                    <td className="py-2 px-3 text-right">{data.records.openPr}</td>
                    <td className="py-2 px-3 text-right text-[var(--st-active)]">{data.records.active}</td>
                  </tr>
                  {data.records.byRepo.map((r) => (
                    <tr key={r.repo} className="border-b border-[var(--line)] last:border-b-0">
                      <th scope="row" className="py-2 px-3 text-left font-mono font-normal">{r.repo}</th>
                      <td className="py-2 px-3 text-right">{r.total}</td>
                      <td className="py-2 px-3 text-right">{r.done}</td>
                      <td className="py-2 px-3 text-right">{r.merged}</td>
                      <td className="py-2 px-3 text-right">{r.closed}</td>
                      <td className="py-2 px-3 text-right">{r.declined}</td>
                      <td className="py-2 px-3 text-right">{r.openPr}</td>
                      <td className="py-2 px-3 text-right">{r.active}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>

          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider text-[var(--muted)] m-0 mb-2">
              Pull requests (deduplicated, all time)
            </h2>
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-xs tabular-nums">
                <thead>
                  <tr className="border-b border-[var(--line)] text-left text-[var(--muted)]">
                    <th scope="col" className="py-2 px-3">Repository</th>
                    <th scope="col" className="py-2 px-3 text-right">Total</th>
                    <th scope="col" className="py-2 px-3 text-right">Merged</th>
                    <th scope="col" className="py-2 px-3 text-right">Open</th>
                    <th scope="col" className="py-2 px-3 text-right">Closed</th>
                  </tr>
                </thead>
                <tbody>
                  <tr className="border-b border-[var(--line)] font-semibold">
                    <th scope="row" className="py-2 px-3 text-left">Overall</th>
                    <td className="py-2 px-3 text-right">{data.pr.total}</td>
                    <td className="py-2 px-3 text-right text-[var(--st-done)]">{data.pr.merged}</td>
                    <td className="py-2 px-3 text-right text-[var(--st-active)]">{data.pr.open}</td>
                    <td className="py-2 px-3 text-right">{data.pr.closed}</td>
                  </tr>
                  {data.pr.byRepo.map((r) => (
                    <tr key={r.repo} className="border-b border-[var(--line)] last:border-b-0">
                      <th scope="row" className="py-2 px-3 text-left font-mono font-normal">{r.repo}</th>
                      <td className="py-2 px-3 text-right">{r.total}</td>
                      <td className="py-2 px-3 text-right">{r.merged}</td>
                      <td className="py-2 px-3 text-right">{r.open}</td>
                      <td className="py-2 px-3 text-right">{r.closed}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </Tabs.Content>
      </Tabs.Root>
    </div>
  );
}
