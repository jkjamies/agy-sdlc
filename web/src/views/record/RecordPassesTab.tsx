import { useState } from "react";
import type { ApiRecordResponse } from "../../api/types";
import { CheckRoundCard, ReviewRoundCard } from "./RecordChecksReviewTab";

interface RecordPassesTabProps {
  data: ApiRecordResponse;
}

export function RecordPassesTab({ data }: RecordPassesTabProps) {
  const { multiPass, pastPasses } = data;
  const [openPasses, setOpenPasses] = useState<Record<string, boolean>>({});
  const [openRounds, setOpenRounds] = useState<Record<string, boolean>>({});
  const handleToggleRound = (key: string, open: boolean) => {
    setOpenRounds((prev) => (prev[key] === open ? prev : { ...prev, [key]: open }));
  };

  if (!multiPass && pastPasses.length === 0) {
    return (
      <section className="surface-card p-6 text-center text-sm text-[var(--muted)]">
        No multi-pass history recorded yet.
      </section>
    );
  }

  return (
    <div className="space-y-4">
      {multiPass ? (
        <section className="surface-card overflow-hidden" data-testid="multipass-overview">
          <div className="px-4 py-3 border-b border-[var(--line)] flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-semibold">Multi-pass overview</h3>
            <div className="flex flex-wrap items-center gap-2 text-xs font-mono tabular-nums text-[var(--muted)]">
              <span>{multiPass.totalPasses} passes</span>
              <span>· {multiPass.totalRounds} rounds</span>
              {multiPass.totalDuration ? <span>· {multiPass.totalDuration}</span> : null}
              {multiPass.totalTokens ? <span>· {multiPass.totalTokens}</span> : null}
            </div>
          </div>
          {multiPass.items.length > 0 ? (
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse text-xs">
                <thead>
                  <tr className="border-b border-[var(--line)] bg-[var(--raised)] text-[var(--muted)]">
                    <th className="py-2 px-3 font-semibold">Pass</th>
                    <th className="py-2 px-3 font-semibold">Mode</th>
                    <th className="py-2 px-3 font-semibold">Outcome</th>
                    <th className="py-2 px-3 font-semibold text-right">Rounds</th>
                    <th className="py-2 px-3 font-semibold text-right">Took</th>
                    <th className="py-2 px-3 font-semibold text-right">Tokens</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--line)]">
                  {multiPass.items.map((item, idx) => (
                    <tr
                      key={`${item.taskId || item.label}:${idx}`}
                      className={
                        item.active
                          ? "bg-[color-mix(in_srgb,var(--st-active)_8%,transparent)]"
                          : undefined
                      }
                    >
                      <td className="py-2 px-3 font-medium">
                        {item.label}
                        {item.active ? <span className="pill pill-active ml-1.5">live</span> : null}
                      </td>
                      <td className="py-2 px-3 text-[var(--muted)]">{item.mode || "—"}</td>
                      <td className="py-2 px-3 text-[var(--muted)]">{item.outcome || "—"}</td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums">
                        {item.rounds || "—"}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                        {item.took || "—"}
                      </td>
                      <td className="py-2 px-3 text-right font-mono tabular-nums text-[var(--muted)]">
                        {item.tokens || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </section>
      ) : null}

      {pastPasses.length > 0 ? (
        <section className="space-y-2.5" data-testid="past-passes">
          <h3 className="text-sm font-semibold">Past passes ({pastPasses.length})</h3>
          {pastPasses.map((pass) => {
            const key = pass.disclosureKey || `pass:${pass.number}:${pass.taskId}`;
            const isOpen = !!openPasses[key];
            return (
              <details
                key={key}
                className="surface-card overflow-hidden"
                open={isOpen}
                onToggle={(e) => {
                  const next = (e.currentTarget as HTMLDetailsElement).open;
                  setOpenPasses((prev) => (prev[key] === next ? prev : { ...prev, [key]: next }));
                }}
              >
                <summary className="px-4 py-3 cursor-pointer select-none flex flex-wrap items-center justify-between gap-2 bg-[var(--raised)]">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-xs font-semibold">{pass.title}</span>
                    {pass.mode ? <span className="pill pill-muted">{pass.mode}</span> : null}
                    {pass.outcome ? <span className="pill pill-muted">{pass.outcome}</span> : null}
                  </div>
                  <div className="flex items-center gap-2 text-xs font-mono tabular-nums text-[var(--muted)]">
                    {pass.took ? <span>{pass.took}</span> : null}
                    {pass.tokens ? <span>{pass.tokens}</span> : null}
                  </div>
                </summary>
                <div className="p-4 space-y-3 border-t border-[var(--line)] text-xs">
                  {pass.summary ? <p className="text-sm break-words">{pass.summary}</p> : null}
                  {pass.reason ? (
                    <p className="text-[var(--st-need)] break-words">{pass.reason}</p>
                  ) : null}
                  {pass.rounds.length > 0 ? (
                    <div className="overflow-x-auto">
                      <table className="w-full text-left border-collapse text-xs">
                        <thead>
                          <tr className="border-b border-[var(--line)] text-[var(--muted)]">
                            <th className="py-1.5 pr-3 font-semibold">Round</th>
                            <th className="py-1.5 px-3 font-semibold">Checks</th>
                            <th className="py-1.5 px-3 font-semibold">Review</th>
                            <th className="py-1.5 pl-3 font-semibold text-right">Took</th>
                          </tr>
                        </thead>
                        <tbody className="divide-y divide-[var(--line)]">
                          {pass.rounds.map((r) => (
                            <tr key={r.n}>
                              <td className="py-1.5 pr-3 font-mono">#{r.n}</td>
                              <td className="py-1.5 px-3">{r.checks || "—"}</td>
                              <td className="py-1.5 px-3">{r.review || "—"}</td>
                              <td className="py-1.5 pl-3 text-right font-mono text-[var(--muted)]">
                                {r.took || "—"}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  ) : null}
                  {pass.checkHistory ? (
                    <div className="space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="font-semibold">Checks</span>
                        <span className="text-[var(--muted)]">{pass.checkHistory.countLabel}</span>
                      </div>
                      {pass.checkHistory.earlier.map((r) => (
                        <CheckRoundCard
                          key={`${key}-check-r${r.n}`}
                          keyPrefix={`${key}-check`}
                          round={r}
                          defaultOpen={false}
                          openMap={openRounds}
                          onToggle={handleToggleRound}
                        />
                      ))}
                      <CheckRoundCard
                        key={`${key}-check-r${pass.checkHistory.latest.n}`}
                        keyPrefix={`${key}-check`}
                        round={pass.checkHistory.latest}
                        defaultOpen={true}
                        openMap={openRounds}
                        onToggle={handleToggleRound}
                      />
                    </div>
                  ) : null}
                  {pass.reviewHistory ? (
                    <div className="space-y-2">
                      <div className="flex items-center justify-between">
                        <span className="font-semibold">CodeRabbit review</span>
                        <span className="text-[var(--muted)]">{pass.reviewHistory.countLabel}</span>
                      </div>
                      {pass.reviewHistory.earlier.map((r) => (
                        <ReviewRoundCard
                          key={`${key}-review-r${r.n}`}
                          keyPrefix={`${key}-review`}
                          round={r}
                          defaultOpen={false}
                          openMap={openRounds}
                          onToggle={handleToggleRound}
                        />
                      ))}
                      <ReviewRoundCard
                        key={`${key}-review-r${pass.reviewHistory.latest.n}`}
                        keyPrefix={`${key}-review`}
                        round={pass.reviewHistory.latest}
                        defaultOpen={true}
                        openMap={openRounds}
                        onToggle={handleToggleRound}
                      />
                    </div>
                  ) : null}
                  {pass.steps ? (
                    <pre className="m-0 p-2.5 rounded bg-[var(--raised)] border border-[var(--line)] font-mono whitespace-pre-wrap break-words max-h-60 overflow-y-auto">
                      {pass.steps}
                    </pre>
                  ) : null}
                  {pass.missing.length > 0 ? (
                    <p className="text-[var(--faint)]">Missing: {pass.missing.join(", ")}</p>
                  ) : null}
                </div>
              </details>
            );
          })}
        </section>
      ) : null}
    </div>
  );
}
