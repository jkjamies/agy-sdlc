import { useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { AlertTriangle, Bug, CheckCircle2, ExternalLink, Film, Image, Info, X } from "lucide-react";
import { formatSeconds } from "../../api/client";
import type {
  ActionKind,
  ApiRecordResponse,
  ApiRow,
  ApiVerificationScreenshot,
} from "../../api/types";

interface RecordVerificationTabProps {
  data: ApiRecordResponse;
  busyKey?: string | null;
  onAction?: (kind: ActionKind, row: ApiRow) => void;
}

function statusPillClass(status: string): string {
  switch (status) {
    case "passed":
    case "reproduced":
      return "pill pill-done";
    case "passed_with_deviation":
    case "not_reproduced":
    case "unverifiable":
      return "pill pill-need";
    case "failed":
      return "pill pill-fail";
    default:
      return "pill pill-muted";
  }
}

function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MiB`;
}

export function RecordVerificationTab({ data, busyKey, onAction }: RecordVerificationTabProps) {
  const [selectedShot, setSelectedShot] = useState<ApiVerificationScreenshot | null>(null);
  const v = data.verification;
  const repro = data.repro;

  if ((!v || (!v.plan && !v.result)) && !repro) {
    return (
      <div className="surface-card p-6 text-sm text-[var(--muted)]" data-testid="record-verification-empty">
        No upfront UI verification plan, bug reproduction, or verification results recorded for this ticket yet.
      </div>
    );
  }

  const res = v?.result;
  const plan = v?.plan;
  const deviations = (res?.criteria ?? []).filter(
    (c) => c.status === "passed_with_deviation" && c.deviation.trim() !== "",
  );
  const shortReproSHA = repro?.baseSha ? repro.baseSha.slice(0, 12) : "";

  return (
    <div className="space-y-5" data-testid="record-verification-tab">
      {/* Automated agent check banner */}
      <div
        className="rounded-lg border border-[var(--line-strong)] bg-[var(--raised)] px-4 py-3 text-xs text-[var(--muted)] flex items-start gap-2.5"
        role="note"
      >
        <Info className="w-4 h-4 shrink-0 mt-0.5 text-[var(--brand)]" aria-hidden="true" />
        <span>
          Automated agent UI verification — independent blind check against the upfront Verification Plan.
          This is not a human approval or sign-off; screenshots and recordings stay on this local dashboard only.
        </span>
      </div>

      {/* Pre-planning Bug Reproduction (base branch) */}
      {repro ? (
        <section className="surface-card p-4 space-y-4" data-testid="repro-result-card">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <Bug className="w-4 h-4 text-[var(--muted)]" aria-hidden="true" />
              <h2 className="text-base font-bold">Bug Reproduction (base branch)</h2>
              {repro.status ? (
                <span className={statusPillClass(repro.status)}>{repro.status}</span>
              ) : repro.skipped ? (
                <span className="pill pill-muted">skipped</span>
              ) : (
                <span className="pill pill-active">pending</span>
              )}
              {shortReproSHA ? <span className="pill pill-muted font-mono">{shortReproSHA}</span> : null}
              {repro.attempts > 0 ? (
                <span className="pill pill-muted font-mono">
                  {repro.attempts === 1 ? "1 attempt" : `${repro.attempts} attempts`}
                </span>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs font-mono text-[var(--muted)]">
              {repro.reproSeconds > 0 ? <span>{formatSeconds(repro.reproSeconds)}</span> : null}
              {onAction && data.row.actions.retryRepro ? (
                <button
                  type="button"
                  className="btn btn-sm btn-primary font-sans"
                  disabled={busyKey !== null && busyKey !== undefined}
                  onClick={() => onAction("retry-repro", data.row)}
                >
                  Retry repro
                </button>
              ) : null}
              {onAction && data.row.actions.skipRepro ? (
                <button
                  type="button"
                  className="btn btn-sm font-sans"
                  disabled={busyKey !== null && busyKey !== undefined}
                  onClick={() => onAction("skip-repro", data.row)}
                >
                  Plan without repro
                </button>
              ) : null}
            </div>
          </div>

          {repro.summary ? (
            <p className="text-xs leading-relaxed text-[var(--fg)] whitespace-pre-wrap break-words">
              {repro.summary}
            </p>
          ) : null}

          {repro.observed && repro.observed !== repro.summary ? (
            <div className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 text-xs space-y-1">
              <div className="font-semibold text-[var(--muted)]">Observed on base branch</div>
              <p className="whitespace-pre-wrap break-words">{repro.observed}</p>
            </div>
          ) : null}

          {repro.stepsTried.length > 0 ? (
            <div className="text-xs space-y-1">
              <div className="font-semibold text-[var(--muted)]">Steps tried</div>
              <ol className="list-decimal pl-5 space-y-0.5">
                {repro.stepsTried.map((st, idx) => (
                  <li key={idx} className="break-words">
                    {st}
                  </li>
                ))}
              </ol>
            </div>
          ) : null}

          {repro.videoUrl ? (
            <div className="space-y-2 pt-2 border-t border-[var(--line)]" data-testid="repro-video">
              <div className="flex items-center justify-between gap-2 text-xs">
                <span className="font-semibold inline-flex items-center gap-1.5">
                  <Film className="w-3.5 h-3.5 text-[var(--muted)]" aria-hidden="true" />
                  Reproduction recording
                </span>
                {repro.videoBytes > 0 ? (
                  <span className="font-mono text-[var(--muted)]">{formatBytes(repro.videoBytes)}</span>
                ) : null}
              </div>
              <video
                controls
                preload="metadata"
                src={repro.videoUrl}
                className="w-full max-h-96 rounded-lg border border-[var(--line)] bg-black"
              />
            </div>
          ) : null}

          {repro.screenshots.length > 0 ? (
            <div className="space-y-2 pt-2 border-t border-[var(--line)]" data-testid="repro-screenshots">
              <div className="text-xs font-semibold inline-flex items-center gap-1.5">
                <Image className="w-3.5 h-3.5 text-[var(--muted)]" aria-hidden="true" />
                Reproduction screenshots ({repro.screenshots.length})
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
                {repro.screenshots.map((shot) => (
                  <button
                    key={shot.path}
                    type="button"
                    onClick={() => setSelectedShot(shot)}
                    className="surface-card overflow-hidden text-left hover:border-[var(--brand)] transition-colors cursor-pointer"
                  >
                    <div className="aspect-video bg-[var(--raised)] flex items-center justify-center overflow-hidden">
                      <img
                        src={shot.url}
                        alt={shot.label || shot.path}
                        loading="lazy"
                        className="w-full h-full object-contain"
                      />
                    </div>
                    <div className="p-2.5 space-y-1 text-xs">
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono truncate">{shot.path}</span>
                        {shot.capturedBy ? (
                          <span className="pill pill-muted shrink-0">{shot.capturedBy}</span>
                        ) : null}
                      </div>
                      {shot.label ? (
                        <div className="text-[11px] text-[var(--muted)] truncate">{shot.label}</div>
                      ) : null}
                    </div>
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          {repro.flowUrl ? (
            <div className="space-y-1.5 pt-2 border-t border-[var(--line)]" data-testid="repro-flow">
              <div className="text-xs font-semibold text-[var(--muted)]">
                {repro.status === "reproduced" ? "Confirmed reproduction flow" : "Reproduction flow"}
              </div>
              <a
                href={repro.flowUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="btn btn-sm font-mono text-xs inline-flex"
              >
                {repro.flowPath || "repro.yaml"}
                <ExternalLink className="w-3 h-3" aria-hidden="true" />
              </a>
            </div>
          ) : null}
        </section>
      ) : null}

      {/* Latest Verification Result */}
      {res ? (
        <section className="surface-card p-4 space-y-4" data-testid="verification-result-card">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <CheckCircle2 className="w-4 h-4 text-[var(--muted)]" aria-hidden="true" />
              <h2 className="text-base font-bold">Latest UI verification</h2>
              <span className={statusPillClass(res.status)}>{res.status}</span>
              {res.provider ? <span className="pill pill-muted font-mono">{res.provider}</span> : null}
              {res.platform ? <span className="pill pill-muted font-mono">{res.platform}</span> : null}
            </div>
            <div className="flex flex-wrap items-center gap-3 text-xs font-mono text-[var(--muted)]">
              {res.modelId ? <span>{res.modelId}</span> : null}
              {res.elapsedSeconds > 0 ? <span>{formatSeconds(res.elapsedSeconds)}</span> : null}
            </div>
          </div>

          {res.summary ? (
            <p className="text-xs leading-relaxed text-[var(--fg)] whitespace-pre-wrap break-words">
              {res.summary}
            </p>
          ) : null}

          {res.reproReplayStatus ? (
            <div
              className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 text-xs flex flex-wrap items-center gap-2"
              data-testid="verification-repro-replay"
            >
              <span className="font-semibold text-[var(--muted)]">Repro replay (Red → Green):</span>
              <span className={statusPillClass(res.reproReplayStatus)}>{res.reproReplayStatus}</span>
              {res.reproReplaySummary ? (
                <span className="break-words text-[var(--fg)]">{res.reproReplaySummary}</span>
              ) : null}
            </div>
          ) : null}

          {deviations.length > 0 ? (
            <div
              className="rounded-lg border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] p-3 space-y-1.5 text-xs"
              data-testid="verification-deviations"
            >
              <div className="font-semibold flex items-center gap-1.5">
                <AlertTriangle className="w-3.5 h-3.5 text-[var(--st-need)]" aria-hidden="true" />
                Deviations from upfront plan
              </div>
              <ul className="list-disc pl-5 space-y-1">
                {deviations.map((c) => (
                  <li key={c.id} className="break-words">
                    <span className="font-mono font-semibold">{c.id}:</span> {c.deviation}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {res.warnings.length > 0 ? (
            <div className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 text-xs space-y-1">
              <div className="font-semibold text-[var(--muted)]">Harness warnings</div>
              <ul className="list-disc pl-5 space-y-0.5 text-[var(--muted)]">
                {res.warnings.map((w, idx) => (
                  <li key={idx} className="break-words">
                    {w}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          {/* Criteria Verdicts Table */}
          {res.criteria.length > 0 ? (
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse text-xs" data-testid="verification-criteria-table">
                <thead>
                  <tr className="border-b border-[var(--line)] text-[var(--muted)]">
                    <th className="py-2 pr-3 font-semibold">Scenario</th>
                    <th className="py-2 px-3 font-semibold">Status</th>
                    <th className="py-2 px-3 font-semibold">Observed</th>
                    <th className="py-2 pl-3 font-semibold">Deviation</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--line)]">
                  {res.criteria.map((c) => (
                    <tr key={c.id}>
                      <td className="py-2 pr-3 font-mono font-semibold align-top">{c.id}</td>
                      <td className="py-2 px-3 align-top">
                        <span className={statusPillClass(c.status)}>{c.status}</span>
                      </td>
                      <td className="py-2 px-3 break-words align-top">{c.observed || "—"}</td>
                      <td className="py-2 pl-3 break-words text-[var(--muted)] align-top">
                        {c.deviation || "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}

          {/* Screen Recording */}
          {res.videoUrl ? (
            <div className="space-y-2 pt-2 border-t border-[var(--line)]" data-testid="verification-video">
              <div className="flex items-center justify-between gap-2 text-xs">
                <span className="font-semibold inline-flex items-center gap-1.5">
                  <Film className="w-3.5 h-3.5 text-[var(--muted)]" aria-hidden="true" />
                  Screen recording
                </span>
                {res.videoBytes > 0 ? (
                  <span className="font-mono text-[var(--muted)]">{formatBytes(res.videoBytes)}</span>
                ) : null}
              </div>
              <video
                controls
                preload="metadata"
                src={res.videoUrl}
                className="w-full max-h-96 rounded-lg border border-[var(--line)] bg-black"
              />
            </div>
          ) : null}

          {/* Screenshots Gallery */}
          {res.screenshots.length > 0 ? (
            <div className="space-y-2 pt-2 border-t border-[var(--line)]" data-testid="verification-screenshots">
              <div className="text-xs font-semibold inline-flex items-center gap-1.5">
                <Image className="w-3.5 h-3.5 text-[var(--muted)]" aria-hidden="true" />
                Screenshots ({res.screenshots.length})
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
                {res.screenshots.map((shot) => (
                  <button
                    key={shot.path}
                    type="button"
                    onClick={() => setSelectedShot(shot)}
                    className="surface-card overflow-hidden text-left hover:border-[var(--brand)] transition-colors cursor-pointer"
                  >
                    <div className="aspect-video bg-[var(--raised)] flex items-center justify-center overflow-hidden">
                      <img
                        src={shot.url}
                        alt={shot.label || shot.path}
                        loading="lazy"
                        className="w-full h-full object-contain"
                      />
                    </div>
                    <div className="p-2.5 space-y-1 text-xs">
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono truncate">{shot.path}</span>
                        {shot.capturedBy ? (
                          <span className="pill pill-muted shrink-0">{shot.capturedBy}</span>
                        ) : null}
                      </div>
                      {shot.label ? (
                        <div className="text-[11px] text-[var(--muted)] truncate">{shot.label}</div>
                      ) : null}
                    </div>
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          {/* Maestro Flows */}
          {res.flows.length > 0 ? (
            <div className="space-y-1.5 pt-2 border-t border-[var(--line)]" data-testid="verification-flows">
              <div className="text-xs font-semibold text-[var(--muted)]">Executed flows</div>
              <ul className="flex flex-wrap gap-2">
                {res.flows.map((f) => (
                  <li key={f.path}>
                    <a
                      href={f.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="btn btn-sm font-mono text-xs"
                    >
                      {f.path}
                      <ExternalLink className="w-3 h-3" aria-hidden="true" />
                    </a>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
        </section>
      ) : null}

      {/* Upfront Verification Plan */}
      {plan ? (
        <section className="surface-card p-4 space-y-4" data-testid="verification-plan-card">
          <div>
            <h2 className="text-base font-bold">Upfront Verification Plan</h2>
            {plan.summary ? (
              <p className="text-xs text-[var(--muted)] mt-1 whitespace-pre-wrap break-words">
                {plan.summary}
              </p>
            ) : null}
          </div>

          <div className="space-y-3">
            {plan.scenarios.map((sc) => (
              <div
                key={sc.id}
                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 space-y-2 text-xs"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono font-bold">{sc.id}</span>
                  <span className="font-semibold">{sc.title}</span>
                  {sc.kind ? <span className="pill pill-muted font-mono">{sc.kind}</span> : null}
                </div>
                {sc.preconditions.length > 0 ? (
                  <div>
                    <div className="font-semibold text-[var(--muted)] mb-0.5">Preconditions</div>
                    <ul className="list-disc pl-5 space-y-0.5 text-[var(--muted)]">
                      {sc.preconditions.map((pre, i) => (
                        <li key={i} className="break-words">
                          {pre}
                        </li>
                      ))}
                    </ul>
                  </div>
                ) : null}
                {sc.steps.length > 0 ? (
                  <div>
                    <div className="font-semibold text-[var(--muted)] mb-0.5">Steps</div>
                    <ol className="list-decimal pl-5 space-y-0.5">
                      {sc.steps.map((st, i) => (
                        <li key={i} className="break-words">
                          {st}
                        </li>
                      ))}
                    </ol>
                  </div>
                ) : null}
                {sc.expected.length > 0 ? (
                  <div>
                    <div className="font-semibold text-[var(--muted)] mb-0.5">Expected</div>
                    <ul className="list-disc pl-5 space-y-0.5">
                      {sc.expected.map((exp, i) => (
                        <li key={i} className="break-words">
                          {exp}
                        </li>
                      ))}
                    </ul>
                  </div>
                ) : null}
              </div>
            ))}
          </div>

          {plan.notes.length > 0 ? (
            <div className="text-xs text-[var(--muted)] space-y-1">
              <div className="font-semibold">Notes</div>
              <ul className="list-disc pl-5 space-y-0.5">
                {plan.notes.map((n, i) => (
                  <li key={i} className="break-words">
                    {n}
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
        </section>
      ) : null}

      {/* Screenshot Lightbox */}
      <Dialog.Root open={selectedShot !== null} onOpenChange={(open) => !open && setSelectedShot(null)}>
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content dialog-wide space-y-3">
            {selectedShot ? (
              <>
                <div className="flex items-center justify-between gap-2">
                  <Dialog.Title className="text-sm font-mono font-bold truncate">
                    {selectedShot.path}
                  </Dialog.Title>
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm" aria-label="Close">
                      <X className="w-4 h-4" aria-hidden="true" />
                    </button>
                  </Dialog.Close>
                </div>
                <Dialog.Description className="text-xs text-[var(--muted)]">
                  {selectedShot.label || "Verification screenshot"}
                  {selectedShot.capturedBy ? ` · captured by ${selectedShot.capturedBy}` : ""}
                  {selectedShot.bytes > 0 ? ` · ${formatBytes(selectedShot.bytes)}` : ""}
                </Dialog.Description>
                <div className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-2 flex items-center justify-center max-h-[75vh] overflow-auto">
                  <img
                    src={selectedShot.url}
                    alt={selectedShot.label || selectedShot.path}
                    className="max-w-full max-h-[70vh] object-contain"
                  />
                </div>
              </>
            ) : null}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </div>
  );
}
