import { useState } from "react";
import type {
  ApiCheckRound,
  ApiFindingRow,
  ApiRecordResponse,
  ApiReviewRound,
} from "../../api/types";

interface RecordChecksReviewTabProps {
  data: ApiRecordResponse;
}

function statusPillClass(cls: string): string {
  const c = cls.toLowerCase();
  if (c.includes("fail") || c.includes("err") || c.includes("bad")) return "pill pill-fail";
  if (c.includes("warn") || c.includes("need")) return "pill pill-need";
  if (c.includes("ok") || c.includes("pass") || c.includes("done")) return "pill pill-done";
  if (c.includes("active") || c.includes("run")) return "pill pill-active";
  return "pill pill-muted";
}

function findingPillClass(sevClass: string, label: string): string {
  const s = `${sevClass} ${label}`.toLowerCase();
  if (s.includes("crit") || s.includes("fail") || s.includes("err")) return "pill pill-fail";
  if (s.includes("maj") || s.includes("warn")) return "pill pill-need";
  if (s.includes("question")) return "pill pill-brand";
  if (s.includes("min")) return "pill pill-active";
  return "pill pill-muted";
}

export function CheckRoundCard({
  round,
  keyPrefix = "check",
  defaultOpen,
  openMap,
  onToggle,
}: {
  round: ApiCheckRound;
  keyPrefix?: string;
  defaultOpen: boolean;
  openMap: Record<string, boolean>;
  onToggle: (key: string, open: boolean) => void;
}) {
  const key = `${keyPrefix}-r${round.n}`;
  const isOpen = key in openMap ? openMap[key] : defaultOpen;

  return (
    <details
      className="surface-card overflow-hidden"
      open={isOpen}
      onToggle={(e) => onToggle(key, (e.currentTarget as HTMLDetailsElement).open)}
    >
      <summary className="px-4 py-3 cursor-pointer select-none flex flex-wrap items-center justify-between gap-2 bg-[var(--raised)]">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-xs font-semibold">Round {round.n}</span>
          {round.statusLabel ? (
            <span className={statusPillClass(round.statusClass)}>{round.statusLabel}</span>
          ) : null}
          {round.summary ? <span className="text-xs text-[var(--muted)]">{round.summary}</span> : null}
        </div>
        {round.failed ? (
          <span className="text-xs font-mono text-[var(--st-fail)]">Failed: {round.failed}</span>
        ) : null}
      </summary>
      <div className="p-4 space-y-3 border-t border-[var(--line)]">
        {round.checks.length > 0 ? (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse text-xs">
              <thead>
                <tr className="border-b border-[var(--line)] text-[var(--muted)]">
                  <th className="py-1.5 pr-3 font-semibold">Check</th>
                  <th className="py-1.5 px-3 font-semibold">Result</th>
                  <th className="py-1.5 pl-3 font-semibold text-right">Took</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--line)]">
                {round.checks.map((c, idx) => (
                  <tr key={`${c.name}:${idx}`}>
                    <td className="py-1.5 pr-3 font-mono break-words">{c.name}</td>
                    <td className="py-1.5 px-3">
                      <span className={c.ok ? "pill pill-done" : "pill pill-fail"}>
                        {c.ok ? "pass" : "fail"}
                      </span>
                    </td>
                    <td className="py-1.5 pl-3 text-right font-mono tabular-nums text-[var(--muted)]">
                      {c.took}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : null}
        {round.tail ? (
          <div>
            <div className="flex flex-wrap items-center justify-between gap-2 mb-1.5">
              <span className="text-xs font-semibold text-[var(--st-fail)]">
                Failed check output{round.failed ? ` — ${round.failed}` : ""}
              </span>
              {round.tailAt ? (
                <span className="text-[11px] font-mono text-[var(--faint)] truncate max-w-full">
                  {round.tailAt}
                </span>
              ) : null}
            </div>
            <pre className="m-0 p-3 rounded-md bg-[var(--raised)] border border-[var(--line)] text-xs font-mono whitespace-pre-wrap break-words max-h-72 overflow-y-auto">
              {round.tail}
            </pre>
          </div>
        ) : null}
      </div>
    </details>
  );
}

function FindingsList({ findings }: { findings: ApiFindingRow[] }) {
  if (findings.length === 0) {
    return <p className="text-xs text-[var(--muted)]">No findings in this round.</p>;
  }
  return (
    <ul className="addr-list">
      {findings.map((f, idx) => (
        <li key={`${f.where}:${idx}`} className="addr-item">
          <div className="addr-head">
            <span className={findingPillClass(f.severityClass, f.severityLabel)}>
              {f.severityLabel || "finding"}
            </span>
            {f.where ? <code className="addr-where">{f.where}</code> : null}
          </div>
          <p className="text-xs mt-1.5 break-words">{f.title}</p>
        </li>
      ))}
    </ul>
  );
}

export function ReviewRoundCard({
  round,
  keyPrefix = "review",
  defaultOpen,
  openMap,
  onToggle,
}: {
  round: ApiReviewRound;
  keyPrefix?: string;
  defaultOpen: boolean;
  openMap: Record<string, boolean>;
  onToggle: (key: string, open: boolean) => void;
}) {
  const key = `${keyPrefix}-r${round.n}`;
  const isOpen = key in openMap ? openMap[key] : defaultOpen;

  return (
    <details
      className="surface-card overflow-hidden"
      open={isOpen}
      onToggle={(e) => onToggle(key, (e.currentTarget as HTMLDetailsElement).open)}
    >
      <summary className="px-4 py-3 cursor-pointer select-none flex flex-wrap items-center justify-between gap-2 bg-[var(--raised)]">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-mono text-xs font-semibold">Round {round.n}</span>
          {round.statusLabel ? (
            <span className={statusPillClass(round.statusClass)}>{round.statusLabel}</span>
          ) : null}
          {round.summary ? <span className="text-xs text-[var(--muted)]">{round.summary}</span> : null}
        </div>
        <span className="pill pill-muted tabular-nums">
          {round.findings.length} finding{round.findings.length === 1 ? "" : "s"}
        </span>
      </summary>
      <div className="p-4 space-y-3 border-t border-[var(--line)]">
        {round.incomplete ? (
          <div className="rounded-md border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] px-3 py-2 text-xs">
            {round.incomplete}
          </div>
        ) : null}
        <FindingsList findings={round.findings} />
      </div>
    </details>
  );
}

export function RecordChecksReviewTab({ data }: RecordChecksReviewTabProps) {
  const [openMap, setOpenMap] = useState<Record<string, boolean>>({});
  const handleToggle = (key: string, open: boolean) => {
    setOpenMap((prev) => (prev[key] === open ? prev : { ...prev, [key]: open }));
  };

  const { live, checkHistory, reviewHistory, left } = data;
  const runScope = [
    data.row.id,
    left?.taskId ?? "",
    left?.startedAt || left?.finishedAt || "",
  ].join(":");
  const checkKeyPrefix = `check:${runScope}`;
  const reviewKeyPrefix = `review:${runScope}`;
  const hasAnything =
    (live && (live.roundChecks.length > 0 || live.reviewFindings.length > 0)) ||
    !!checkHistory ||
    !!reviewHistory ||
    !!left?.reviewSkippedReason;

  if (!hasAnything) {
    return (
      <section className="surface-card p-6 text-center text-sm text-[var(--muted)]">
        No checks or CodeRabbit review rounds recorded yet.
      </section>
    );
  }

  return (
    <div className="space-y-6">
      {/* Live checks & review findings if currently running */}
      {live && live.roundChecks.length > 0 ? (
        <section className="surface-card p-4 space-y-2" data-testid="live-round-checks">
          <h3 className="text-sm font-semibold">Live round {live.round} checks</h3>
          <div className="flex flex-wrap gap-2">
            {live.roundChecks.map((c, idx) => (
              <span key={`${c.name}:${idx}`} className={c.ok ? "pill pill-done" : "pill pill-fail"}>
                {c.name} · {c.ok ? "pass" : "fail"} ({c.took})
              </span>
            ))}
          </div>
        </section>
      ) : null}

      {live && live.reviewFindings.length > 0 ? (
        <section className="surface-card p-4 space-y-3" data-testid="live-review-findings">
          <h3 className="text-sm font-semibold">Live round {live.round} review findings</h3>
          <FindingsList findings={live.reviewFindings} />
        </section>
      ) : null}

      {/* Ascending per-round checks */}
      {checkHistory ? (
        <section className="space-y-2.5" data-testid="check-history">
          <div className="flex items-center justify-between">
            <h3 className="text-sm font-semibold">Checks</h3>
            <span className="text-xs text-[var(--muted)]">{checkHistory.countLabel}</span>
          </div>
          {checkHistory.earlier.map((r) => (
            <CheckRoundCard
              key={`${checkKeyPrefix}-r${r.n}`}
              keyPrefix={checkKeyPrefix}
              round={r}
              defaultOpen={false}
              openMap={openMap}
              onToggle={handleToggle}
            />
          ))}
          <CheckRoundCard
            key={`${checkKeyPrefix}-r${checkHistory.latest.n}`}
            keyPrefix={checkKeyPrefix}
            round={checkHistory.latest}
            defaultOpen={true}
            openMap={openMap}
            onToggle={handleToggle}
          />
        </section>
      ) : null}

      {/* Ascending per-round CodeRabbit reviews */}
      {left?.reviewSkippedReason ? (
        <section className="surface-card p-4 text-xs text-[var(--muted)]">
          CodeRabbit review skipped: {left.reviewSkippedReason}
        </section>
      ) : null}

      {reviewHistory ? (
        <section className="space-y-2.5" data-testid="review-history">
          <div className="flex items-center justify-between">
            <h3 className="text-sm font-semibold">CodeRabbit review</h3>
            <span className="text-xs text-[var(--muted)]">{reviewHistory.countLabel}</span>
          </div>
          {reviewHistory.earlier.map((r) => (
            <ReviewRoundCard
              key={`${reviewKeyPrefix}-r${r.n}`}
              keyPrefix={reviewKeyPrefix}
              round={r}
              defaultOpen={false}
              openMap={openMap}
              onToggle={handleToggle}
            />
          ))}
          <ReviewRoundCard
            key={`${reviewKeyPrefix}-r${reviewHistory.latest.n}`}
            keyPrefix={reviewKeyPrefix}
            round={reviewHistory.latest}
            defaultOpen={true}
            openMap={openMap}
            onToggle={handleToggle}
          />
        </section>
      ) : null}
    </div>
  );
}
