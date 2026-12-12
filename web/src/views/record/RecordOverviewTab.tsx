import { useState } from "react";
import { formatNumber, formatSeconds } from "../../api/client";
import type { ApiRecordResponse } from "../../api/types";

interface RecordOverviewTabProps {
  data: ApiRecordResponse;
}

export function RecordOverviewTab({ data }: RecordOverviewTabProps) {
  const { row, history } = data;
  const [qaOpen, setQaOpen] = useState(false);

  const reviewRuns = row.runs.filter(
    (r) =>
      r.reviewStats.cliReviews > 0 ||
      r.reviewStats.prReviews > 0 ||
      r.reviewStats.total > 0,
  );

  return (
    <div className="grid grid-cols-1 lg:grid-cols-3 gap-4 items-start">
      {/* Main left column (2/3) */}
      <div className="lg:col-span-2 min-w-0 space-y-4">
        {row.questions.length > 0 ? (
          <section className="needs-card p-4" data-testid="open-questions">
            <div className="flex items-center justify-between gap-2 mb-2">
              <h3 className="text-sm font-semibold text-[var(--st-need)]">Open questions</h3>
              <span className="pill pill-need tabular-nums">{row.questions.length}</span>
            </div>
            <ul className="list-disc pl-5 space-y-1.5 text-sm">
              {row.questions.map((q, idx) => (
                <li key={idx} className="break-words whitespace-pre-wrap">
                  {q}
                </li>
              ))}
            </ul>
          </section>
        ) : null}

        <section id="plan" className="surface-card p-4" data-testid="plan-section">
          <div className="flex items-center justify-between gap-2 mb-2">
            <h3 className="text-sm font-semibold">Implementation plan</h3>
            {row.model ? (
              <span className="text-xs font-mono text-[var(--muted)]">
                Model: {row.model}
                {row.modelWhy ? ` (${row.modelWhy})` : ""}
              </span>
            ) : null}
          </div>
          {row.plan ? (
            <pre className="m-0 p-3 rounded-lg bg-[var(--raised)] border border-[var(--line)] text-xs font-sans whitespace-pre-wrap break-words leading-relaxed">
              {row.plan}
            </pre>
          ) : (
            <p className="text-sm text-[var(--muted)]">No implementation plan recorded yet.</p>
          )}

          {row.discussion.length > 0 ? (
            <details
              className="mt-3 pt-3 border-t border-[var(--line)]"
              open={qaOpen}
              onToggle={(e) => setQaOpen((e.currentTarget as HTMLDetailsElement).open)}
            >
              <summary className="text-xs font-semibold text-[var(--muted)] cursor-pointer select-none">
                Prior Q&amp;A history ({row.discussion.length})
              </summary>
              <ol className="mt-2.5 space-y-2 list-decimal pl-5 text-xs">
                {row.discussion.map((entry, idx) => (
                  <li key={idx} className="whitespace-pre-wrap break-words text-[var(--fg)]">
                    {entry}
                  </li>
                ))}
              </ol>
            </details>
          ) : null}
        </section>

        {/* Runs & token telemetry */}
        <section className="surface-card overflow-hidden" data-testid="runs-table">
          <div className="px-4 py-2.5 border-b border-[var(--line)] flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold">Runs &amp; token telemetry</h3>
            <span className="text-xs font-mono tabular-nums text-[var(--muted)]">
              {row.total.runs} run{row.total.runs === 1 ? "" : "s"} ·{" "}
              {formatNumber(row.total.usage.tokens)} tok
              {row.total.usage.hasCacheHit
                ? ` · ${Math.round(row.total.usage.cacheHitPct)}% cache`
                : ""}
            </span>
          </div>
          {row.runs.length === 0 ? (
            <p className="p-4 text-sm text-[var(--muted)]">No runs recorded yet.</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse text-xs">
                <thead>
                  <tr className="border-b border-[var(--line)] bg-[var(--raised)] text-[var(--muted)]">
                    <th className="py-2 px-3 font-semibold">Stage / Mode</th>
                    <th className="py-2 px-3 font-semibold">Outcome</th>
                    <th className="py-2 px-3 font-semibold">Model</th>
                    <th className="py-2 px-3 font-semibold text-right">Rounds</th>
                    <th className="py-2 px-3 font-semibold text-right">Tokens</th>
                    <th className="py-2 px-3 font-semibold text-right">Cache</th>
                    <th className="py-2 px-3 font-semibold text-right">Agent / Check / Rev</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--line)]">
                  {row.runs.map((run, idx) => (
                    <tr
                      key={`${run.taskId || run.stage}:${idx}`}
                      className={
                        run.inProgress
                          ? "bg-[color-mix(in_srgb,var(--st-active)_8%,transparent)]"
                          : undefined
                      }
                    >
                      <td className="py-2 px-3 font-medium">
                        {run.stage || run.mode || "worker"}
                        {run.mode && run.stage && run.mode !== run.stage ? (
                          <span className="text-[var(--muted)]"> · {run.mode}</span>
                        ) : null}
                        {run.inProgress ? (
                          <span className="pill pill-active ml-1.5">live</span>
                        ) : null}
                      </td>
                      <td className="py-2 px-3 text-[var(--muted)]">{run.outcome || "—"}</td>
                      <td className="py-2 px-3 font-mono text-[var(--muted)]">
                        {run.modelLabel || run.modelId || "—"}
                        {run.modelEffort ? ` (${run.modelEffort})` : ""}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums">
                        {run.rounds || "—"}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums">
                        {formatNumber(run.usage.tokens)}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                        {run.usage.hasCacheHit ? `${Math.round(run.usage.cacheHitPct)}%` : "—"}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                        {formatSeconds(run.agentSeconds)} / {formatSeconds(run.checkSeconds)} /{" "}
                        {formatSeconds(run.reviewSeconds)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>

        {/* Ticket-level CodeRabbit reviews */}
        {reviewRuns.length > 0 || row.displayReviewStats.total > 0 ? (
          <section className="surface-card overflow-hidden" data-testid="ticket-reviews-table">
            <div className="px-4 py-2.5 border-b border-[var(--line)] flex flex-wrap items-center justify-between gap-2">
              <h3 className="text-sm font-semibold">CodeRabbit reviews</h3>
              <span className="text-xs font-mono tabular-nums text-[var(--muted)]">
                CLI: {row.displayReviewStats.cliReviews} · PR: {row.displayReviewStats.prReviews} ·
                Total reviews: {row.displayReviewStats.total}
              </span>
            </div>
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse text-xs">
                <thead>
                  <tr className="border-b border-[var(--line)] bg-[var(--raised)] text-[var(--muted)]">
                    <th className="py-2 px-3 font-semibold">Run</th>
                    <th className="py-2 px-3 font-semibold text-right">CLI / PR</th>
                    <th className="py-2 px-3 font-semibold text-right">Crit / Maj / Min / Nit</th>
                    <th className="py-2 px-3 font-semibold text-right">Accepted / Rej / Esc</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--line)]">
                  {reviewRuns.map((r, idx) => (
                    <tr key={`${r.taskId}:${idx}`}>
                      <td className="py-2 px-3 font-mono">{r.mode || r.stage || r.taskId}</td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums">
                        {r.reviewStats.cliReviews} / {r.reviewStats.prReviews}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums">
                        {r.reviewStats.critical} / {r.reviewStats.major} / {r.reviewStats.minor} /{" "}
                        {r.reviewStats.nitpick}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                        {r.reviewStats.accepted} / {r.reviewStats.rejected} /{" "}
                        {r.reviewStats.escalated}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        ) : null}
      </div>

      {/* Right sidebar (1/3): Reverse-chronological History timeline */}
      <aside className="lg:col-span-1 min-w-0 surface-card p-4" data-testid="history-timeline">
        <div className="flex items-center justify-between gap-2 mb-3">
          <h3 className="text-sm font-semibold">History</h3>
          <span className="pill pill-muted tabular-nums">{history.length}</span>
        </div>
        {history.length === 0 ? (
          <p className="text-xs text-[var(--muted)]">No state transitions yet.</p>
        ) : (
          <ol className="space-y-3 border-l-2 border-[var(--line)] pl-3 ml-1">
            {history.map((ev, idx) => (
              <li key={`${ev.at}:${idx}`} className="min-w-0">
                <div className="flex items-baseline justify-between gap-2">
                  <span className="text-xs font-semibold break-words">
                    {ev.from ? `${ev.from} → ${ev.to}` : ev.to}
                  </span>
                  <span
                    className="text-[11px] text-[var(--faint)] shrink-0 tabular-nums"
                    title={ev.at}
                  >
                    {ev.ago || ev.at}
                  </span>
                </div>
                {ev.why ? (
                  <p className="text-xs text-[var(--muted)] mt-0.5 break-words">{ev.why}</p>
                ) : null}
              </li>
            ))}
          </ol>
        )}
      </aside>
    </div>
  );
}
