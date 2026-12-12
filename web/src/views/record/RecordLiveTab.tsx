import { Loader2 } from "lucide-react";
import type { ApiRecordResponse, ApiRoundRow } from "../../api/types";
import { AddressingList } from "../../components/AddressingList";
import { BarMeter } from "../../components/BarMeter";
import { LogTail } from "../../components/LogTail";
import { WorkflowDiagram, type RecordTabKey } from "../../components/WorkflowDiagram";

interface RecordLiveTabProps {
  data: ApiRecordResponse;
  onSelectTab: (tab: RecordTabKey) => void;
}

function gaugeTone(level: string): "done" | "active" | "need" | "fail" {
  if (level === "high" || level === "fail" || level === "err") return "fail";
  if (level === "warn" || level === "mid") return "need";
  if (level === "ok" || level === "low") return "done";
  return "active";
}

function RoundsTable({ rows, title }: { rows: ApiRoundRow[]; title: string }) {
  if (rows.length === 0) return null;
  return (
    <section className="surface-card overflow-hidden">
      <div className="px-4 py-2.5 border-b border-[var(--line)]">
        <h3 className="text-sm font-semibold">{title}</h3>
      </div>
      <div className="overflow-x-auto">
        <table className="w-full text-left border-collapse text-xs">
          <thead>
            <tr className="border-b border-[var(--line)] bg-[var(--raised)] text-[var(--muted)]">
              <th className="py-2 px-3 font-semibold">Round</th>
              <th className="py-2 px-3 font-semibold">Status</th>
              <th className="py-2 px-3 font-semibold">Checks</th>
              <th className="py-2 px-3 font-semibold">Review</th>
              <th className="py-2 px-3 font-semibold text-right">In / Out / Cache</th>
              <th className="py-2 px-3 font-semibold text-right">Took</th>
              <th className="py-2 px-3 font-semibold">Verdict</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--line)]">
            {rows.map((r) => (
              <tr
                key={r.n}
                className={
                  r.active
                    ? "bg-[color-mix(in_srgb,var(--st-active)_8%,transparent)]"
                    : undefined
                }
              >
                <td className="py-2 px-3 font-mono tabular-nums font-semibold">#{r.n}</td>
                <td className="py-2 px-3">{r.status || "—"}</td>
                <td className="py-2 px-3">{r.checks || "—"}</td>
                <td className="py-2 px-3">{r.review || "—"}</td>
                <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                  {[r.input, r.output, r.cacheReads].filter(Boolean).join(" / ") || "—"}
                </td>
                <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                  {r.took || "—"}
                </td>
                <td className="py-2 px-3 text-[var(--muted)]">{r.verdict || "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

export function RecordLiveTab({ data, onSelectTab }: RecordLiveTabProps) {
  const { workflow, activeBanner, live, livePlan, left, addressing, problem, progressProblem } =
    data;
  const effectiveAddressing =
    live && live.addressingRows.length > 0 ? live.addressingRows : addressing;

  return (
    <div className="space-y-4">
      <WorkflowDiagram workflow={workflow} onSelectTab={onSelectTab} />

      {activeBanner ? (
        <section
          className="surface-card p-4 border-[var(--st-active)] bg-[color-mix(in_srgb,var(--st-active)_7%,var(--surface))]"
          role="status"
          aria-live="polite"
          data-testid="active-banner"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <Loader2
                className="w-4 h-4 text-[var(--st-active)] spin-icon shrink-0"
                aria-hidden="true"
              />
              <span className="font-semibold text-sm">{activeBanner.title}</span>
              {activeBanner.mode ? (
                <span className="pill pill-active">{activeBanner.mode}</span>
              ) : null}
              {activeBanner.stage ? (
                <span className="pill pill-muted">{activeBanner.stage}</span>
              ) : null}
            </div>
            <div className="flex items-center gap-3 text-xs font-mono tabular-nums text-[var(--muted)]">
              {activeBanner.elapsed ? <span>{activeBanner.elapsed}</span> : null}
              {activeBanner.roundTokens ? <span>{activeBanner.roundTokens}</span> : null}
            </div>
          </div>
          {activeBanner.step ? (
            <p className="text-xs font-mono text-[var(--muted)] mt-1.5 break-words">
              {activeBanner.step}
            </p>
          ) : null}
        </section>
      ) : null}

      {progressProblem ? (
        <div
          className="rounded-lg border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] px-4 py-3 text-xs"
          role="alert"
        >
          {progressProblem}
        </div>
      ) : null}

      {/* Live worker telemetry */}
      {live ? (
        <div className="space-y-4">
          {live.gauges.length > 0 ? (
            <section className="surface-card p-4" data-testid="live-gauges">
              <div className="flex flex-wrap items-center justify-between gap-2 mb-3">
                <h3 className="text-sm font-semibold">Run budgets</h3>
                <span className="text-xs font-mono text-[var(--muted)]">
                  Round {live.round}
                  {live.maxRounds > 0 ? ` / ${live.maxRounds}` : ""}
                  {live.elapsed ? ` · ${live.elapsed}` : ""}
                  {live.sourceLabel ? ` · ${live.sourceLabel}` : ""}
                </span>
              </div>
              <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                {live.gauges.map((g) => (
                  <div key={g.label} className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3">
                    <div className="flex items-baseline justify-between gap-2">
                      <span className="text-xs font-semibold">{g.label}</span>
                      <span className="text-xs font-mono tabular-nums font-semibold">
                        {g.text}
                      </span>
                    </div>
                    {g.hasCap && g.cap > 0 ? (
                      <div className="mt-2">
                        <BarMeter
                          value={g.value}
                          max={g.cap}
                          tone={gaugeTone(g.level)}
                          label={g.label}
                        />
                      </div>
                    ) : null}
                    {g.sub ? (
                      <p className="text-[11px] font-mono text-[var(--muted)] mt-1.5 break-words">
                        {g.sub}
                      </p>
                    ) : null}
                  </div>
                ))}
              </div>
            </section>
          ) : null}

          {live.rateLimitWait ||
          live.queueNote ||
          live.currentCheck ||
          live.agentReason ||
          live.lastStep ? (
            <section className="surface-card p-4 space-y-1.5 text-xs">
              {live.currentCheck ? (
                <div className="flex flex-wrap items-center gap-2">
                  <span className="pill pill-active">
                    Check {live.checkIndex}/{live.checkTotal || "?"}
                  </span>
                  <span className="font-mono">{live.currentCheck}</span>
                </div>
              ) : null}
              {live.rateLimitWait ? (
                <p className="text-[var(--st-need)]">Rate-limit wait: {live.rateLimitWait}</p>
              ) : null}
              {live.queueNote ? <p className="text-[var(--muted)]">{live.queueNote}</p> : null}
              {live.agentReason ? (
                <p className="text-[var(--muted)] break-words">Reason: {live.agentReason}</p>
              ) : null}
              {live.lastStep ? (
                <p className="font-mono text-[var(--faint)] break-words">
                  Last step: {live.lastStep}
                </p>
              ) : null}
            </section>
          ) : null}

          <AddressingList items={effectiveAddressing} />

          <LogTail
            title={live.activeLog ? `Live output — ${live.activeLog}` : "Live output"}
            content={live.activeTail}
            path={live.activeLogAt}
            truncated={live.activeTailCut}
            emptyText="Waiting for worker output…"
            testId="live-log-tail"
          />

          <RoundsTable rows={live.roundRows} title="Live rounds" />
        </div>
      ) : null}

      {/* Live planning progress (route / hydrate / triage / plan) */}
      {!live && livePlan ? (
        <div className="space-y-4">
          <section className="surface-card p-4" data-testid="live-plan-panel">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Loader2 className="w-4 h-4 text-[var(--st-active)] spin-icon" aria-hidden="true" />
                <h3 className="text-sm font-semibold">Planning progress</h3>
                {livePlan.stage ? <span className="pill pill-active">{livePlan.stage}</span> : null}
              </div>
              {livePlan.elapsed ? (
                <span className="text-xs font-mono tabular-nums text-[var(--muted)]">
                  {livePlan.elapsed}
                </span>
              ) : null}
            </div>
            {livePlan.stepBreadcrumb ? (
              <p className="text-xs font-mono text-[var(--muted)] mt-2 break-words">
                {livePlan.stepBreadcrumb}
              </p>
            ) : null}
          </section>
          <LogTail
            title="Planner steps"
            content={livePlan.steps}
            path={livePlan.stepsAt}
            emptyText="Planner has not written step output yet."
            testId="plan-log-tail"
          />
        </div>
      ) : null}

      {/* Non-live addressing items (if any) */}
      {!live && effectiveAddressing.length > 0 ? (
        <AddressingList items={effectiveAddressing} />
      ) : null}

      {/* Finished run summary */}
      {!live && left ? (
        <div className="space-y-4">
          <section className="surface-card p-4 space-y-2" data-testid="left-summary">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <h3 className="text-sm font-semibold">Latest run output</h3>
                {left.mode ? <span className="pill pill-muted">{left.mode}</span> : null}
                {left.outcome ? (
                  <span
                    className={
                      left.outcome === "done" || left.outcome === "ok"
                        ? "pill pill-done"
                        : left.outcome === "failed" || left.outcome === "error"
                          ? "pill pill-fail"
                          : "pill pill-need"
                    }
                  >
                    {left.outcome}
                  </span>
                ) : null}
                {left.fromArchive ? <span className="pill pill-muted">archived</span> : null}
              </div>
              <div className="flex items-center gap-3 text-xs font-mono text-[var(--muted)]">
                {left.roundsMeta ? <span>{left.roundsMeta}</span> : null}
                {left.tokens ? <span>{left.tokens}</span> : null}
              </div>
            </div>
            {left.summary ? <p className="text-sm break-words">{left.summary}</p> : null}
            {left.reason ? (
              <p className="text-xs text-[var(--st-need)] break-words">{left.reason}</p>
            ) : null}
            {left.missing.length > 0 ? (
              <p className="text-xs text-[var(--faint)]">
                Missing artifacts: {left.missing.join(", ")}
              </p>
            ) : null}
          </section>

          <RoundsTable rows={left.rounds} title="Run rounds" />

          {left.steps ? (
            <LogTail
              title="Run steps"
              content={left.steps}
              path={left.stepsAt}
              testId="left-steps-tail"
            />
          ) : null}
        </div>
      ) : null}

      {!live && !livePlan && !left && problem ? (
        <section className="surface-card p-4 text-sm text-[var(--muted)]">{problem}</section>
      ) : null}
    </div>
  );
}
