import { AlertTriangle, PauseCircle, ShieldAlert } from "lucide-react";

interface GlobalBannersProps {
  paused?: boolean;
  untaken?: string;
  problems?: string[];
  passErrors?: string[];
  onResume?: () => void;
  busy?: boolean;
}

export function GlobalBanners({
  paused,
  untaken,
  problems = [],
  passErrors = [],
  onResume,
  busy,
}: GlobalBannersProps) {
  const hasVisible = Boolean(paused || untaken || problems.length > 0 || passErrors.length > 0);
  return (
    <>
      <div role="status" className="sr-only">
        {passErrors.length > 0
          ? `Last pass reported ${passErrors.length} ${passErrors.length === 1 ? "error" : "errors"}.`
          : ""}
      </div>
      {hasVisible ? (
        <div className="flex flex-col gap-2.5 mb-5">
      {paused ? (
        <div
          role="status"
          className="surface-card px-4 py-3 border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] flex flex-wrap items-center justify-between gap-3 text-sm"
        >
          <div className="flex items-center gap-2.5">
            <PauseCircle className="w-4 h-4 text-[var(--st-need)] shrink-0" aria-hidden="true" />
            <span>
              <strong>Orchestrator is paused.</strong> No new passes or worker tasks will start until resumed.
            </span>
          </div>
          {onResume ? (
            <button type="button" className="btn btn-ok btn-sm" onClick={onResume} disabled={busy}>
              Resume orchestrator
            </button>
          ) : null}
        </div>
      ) : null}

      {untaken ? (
        <div
          role="alert"
          className="surface-card px-4 py-3 border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_8%,var(--surface))] flex items-start gap-2.5 text-sm"
        >
          <AlertTriangle className="w-4 h-4 text-[var(--st-need)] shrink-0 mt-0.5" aria-hidden="true" />
          <p className="m-0">{untaken}</p>
        </div>
      ) : null}

      {problems.length > 0 ? (
        <div
          role="alert"
          className="surface-card px-4 py-3 border-[var(--st-fail)] bg-[color-mix(in_srgb,var(--st-fail)_8%,var(--surface))] text-sm"
        >
          <div className="flex items-center gap-2 font-semibold text-[var(--st-fail)] mb-1">
            <ShieldAlert className="w-4 h-4 shrink-0" aria-hidden="true" />
            <span>Problems reading local state</span>
          </div>
          <ul className="list-disc pl-5 m-0 space-y-0.5">
            {problems.map((p, idx) => (
              <li key={idx}>{p}</li>
            ))}
          </ul>
        </div>
      ) : null}

      {passErrors.length > 0 ? (
        <details className="surface-card px-4 py-2.5 border-[var(--st-fail)] text-sm">
          <summary className="cursor-pointer font-semibold text-[var(--st-fail)]">
            Last pass errors ({passErrors.length})
          </summary>
          <ul className="list-disc pl-5 mt-2 mb-0 space-y-0.5 text-xs font-mono text-[var(--muted)]">
            {passErrors.map((err, idx) => (
              <li key={idx} className="break-words">
                {err}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
        </div>
      ) : null}
    </>
  );
}
