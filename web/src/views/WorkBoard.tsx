import { ChevronRight, Layers } from "lucide-react";
import type { ActionKind, ApiBoardResponse, ApiRow } from "../api/types";
import { buildHref, type AppRoute, type ParsedBase } from "../router";
import { GlobalBanners } from "../components/GlobalBanners";
import { RecordRow } from "../components/RecordRow";

interface WorkBoardProps {
  base: ParsedBase;
  board: ApiBoardResponse | null;
  loading: boolean;
  error: string | null;
  busyKey: string | null;
  pauseBusy: boolean;
  onNavigate: (route: AppRoute) => void;
  onAction: (kind: ActionKind, row: ApiRow) => void;
  onResume: () => void;
}

export function WorkBoard({
  base,
  board,
  loading,
  error,
  busyKey,
  pauseBusy,
  onNavigate,
  onAction,
  onResume,
}: WorkBoardProps) {
  if (loading && !board) {
    return (
      <div className="surface-card p-6 text-sm text-[var(--muted)]">
        Loading work board…
      </div>
    );
  }

  if (error && !board) {
    return (
      <div role="alert" className="surface-card p-6 border-[var(--st-fail)] text-sm text-[var(--st-fail)]">
        Failed to load work board: {error}
      </div>
    );
  }

  if (!board) return null;

  const kpis = [
    {
      label: "Needs you",
      value: board.needs.length,
      tone: board.needs.length > 0 ? "text-[var(--st-need)]" : "text-[var(--fg)]",
      sub: board.needs.length > 0 ? "awaiting decision" : "all clear",
    },
    {
      label: "Working",
      value: board.working.length,
      tone: board.working.length > 0 ? "text-[var(--st-active)]" : "text-[var(--fg)]",
      sub: board.passes.tasks ? "shared-user runner" : "external worker",
    },
    {
      label: "Open PRs",
      value: board.open.length,
      tone: "text-[var(--fg)]",
      sub: "sorted by actionability",
    },
    {
      label: "Queue slots",
      value: board.queue.claimed.length,
      tone: "text-[var(--fg)]",
      sub: `${board.queue.pending.length} pending · ${board.queue.done.length} done`,
    },
  ];

  const handleArchiveClick = (e: React.MouseEvent<HTMLAnchorElement>) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    onNavigate({ view: "archive" });
  };

  return (
    <div className="flex flex-col gap-5">
      <header className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-xl font-bold m-0 tracking-tight">Work board</h1>
          <p className="text-xs text-[var(--muted)] m-0 mt-0.5">
            Live orchestrator state, pull requests, and worker queue.
          </p>
        </div>
      </header>

      {error ? (
        <div role="alert" className="surface-card p-3 border-[var(--st-fail)] text-xs text-[var(--st-fail)]">
          Refresh failed (showing last snapshot): {error}
        </div>
      ) : null}

      <GlobalBanners
        paused={board.queue.paused}
        untaken={board.untaken}
        problems={board.problems}
        passErrors={board.passes.errors}
        onResume={onResume}
        busy={pauseBusy}
      />

      {/* 4-Card KPI Strip */}
      <section aria-label="Key metrics" className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        {kpis.map((k) => (
          <div key={k.label} className="surface-card px-4 py-3.5">
            <div className="text-xs font-medium text-[var(--muted)]">{k.label}</div>
            <div className={`text-2xl font-bold tabular-nums mt-1 ${k.tone}`}>{k.value}</div>
            <div className="text-[11px] text-[var(--faint)] mt-0.5">{k.sub}</div>
          </div>
        ))}
      </section>

      {/* Needs you */}
      <section aria-labelledby="heading-needs" className="needs-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[color-mix(in_srgb,var(--st-need)_30%,var(--line))] flex items-center justify-between gap-2">
          <h2 id="heading-needs" className="text-sm font-semibold m-0 flex items-center gap-2">
            <span>Needs you</span>
            <span className="pill pill-need tabular-nums">{board.needs.length}</span>
          </h2>
        </div>
        {board.needs.length === 0 ? (
          <p className="m-0 px-4 py-4 text-sm text-[var(--muted)]">
            Nothing is waiting on you right now.
          </p>
        ) : (
          <ul className="list-none m-0 p-0">
            {board.needs.map((row) => (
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

      {/* Working */}
      <section aria-labelledby="heading-working" className="surface-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--line)] flex items-center justify-between gap-2">
          <h2 id="heading-working" className="text-sm font-semibold m-0 flex items-center gap-2">
            <span>Working</span>
            <span className="pill pill-active tabular-nums">{board.working.length}</span>
          </h2>
        </div>
        {board.working.length === 0 ? (
          <p className="m-0 px-4 py-4 text-sm text-[var(--muted)]">
            No active tickets in flight.
          </p>
        ) : (
          <ul className="list-none m-0 p-0">
            {board.working.map((row) => (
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

      {/* Open Pull Requests */}
      <section aria-labelledby="heading-open" className="surface-card overflow-hidden">
        <div className="px-4 py-3 border-b border-[var(--line)] flex items-center justify-between gap-2">
          <h2 id="heading-open" className="text-sm font-semibold m-0 flex items-center gap-2">
            <span>Open pull requests</span>
            <span className="pill pill-muted tabular-nums">{board.open.length}</span>
          </h2>
        </div>
        {board.open.length === 0 ? (
          <p className="m-0 px-4 py-4 text-sm text-[var(--muted)]">
            No open pull requests tracked.
          </p>
        ) : (
          <ul className="list-none m-0 p-0">
            {board.open.map((row) => (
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

      {/* 2-Column Footer: Worker Queue + Done · last 7 days */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-start">
        <section aria-labelledby="heading-queue" className="surface-card p-4">
          <div className="flex items-center justify-between gap-2 mb-3">
            <h2 id="heading-queue" className="text-sm font-semibold m-0 flex items-center gap-2">
              <Layers className="w-4 h-4 text-[var(--muted)]" aria-hidden="true" />
              Worker queue
            </h2>
            <span className="text-xs text-[var(--muted)] tabular-nums">
              {board.queue.claimed.length} claimed · {board.queue.pending.length} pending · {board.queue.done.length} done
            </span>
          </div>
          <div className="grid grid-cols-3 gap-2 text-xs">
            {(
              [
                { title: "Claimed", items: board.queue.claimed },
                { title: "Pending", items: board.queue.pending },
                { title: "Done", items: board.queue.done },
              ] as const
            ).map((col) => (
              <div key={col.title} className="rounded-lg bg-[var(--raised)] border border-[var(--line)] p-2.5">
                <div className="font-semibold text-[var(--muted)] mb-1.5 flex justify-between">
                  <span>{col.title}</span>
                  <span className="tabular-nums">{col.items.length}</span>
                </div>
                {col.items.length === 0 ? (
                  <div className="text-[var(--faint)]">None</div>
                ) : (
                  <ul className="list-none m-0 p-0 space-y-1">
                    {col.items.map((it) => (
                      <li key={it.taskId} className="font-mono text-[11px] truncate" title={it.taskId}>
                        {it.taskId}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            ))}
          </div>
        </section>

        <section aria-label="Finished records" className="surface-card overflow-hidden">
          <details className="group">
            <summary className="px-4 py-3.5 cursor-pointer flex items-center justify-between gap-2 list-none">
              <span className="text-sm font-semibold flex items-center gap-2">
                <ChevronRight
                  className="w-4 h-4 text-[var(--muted)] transition-transform group-open:rotate-90"
                  aria-hidden="true"
                />
                <span>Done · last 7 days</span>
                <span className="pill pill-muted tabular-nums">{board.doneRecentTotal}</span>
                {board.doneRecentTotal > board.done.length ? (
                  <span className="text-xs text-[var(--muted)]">latest {board.done.length}</span>
                ) : null}
              </span>
              {board.doneTotal > 0 ? (
                <a
                  href={buildHref(base, { view: "archive" })}
                  onClick={handleArchiveClick}
                  className="text-xs font-semibold text-[var(--brand-ink)] hover:underline"
                >
                  View archive ({board.doneTotal})
                </a>
              ) : null}
            </summary>
            {board.done.length === 0 ? (
              <p className="m-0 px-4 py-3 border-t border-[var(--line)] text-sm text-[var(--muted)]">
                No finished records in the last 7 days.
              </p>
            ) : (
              <ul className="list-none m-0 p-0 border-t border-[var(--line)]">
                {board.done.map((row) => (
                  <RecordRow
                    key={row.id}
                    row={row}
                    base={base}
                    compact
                    busyKey={busyKey}
                    onNavigate={onNavigate}
                    onAction={onAction}
                  />
                ))}
              </ul>
            )}
          </details>
        </section>
      </div>
    </div>
  );
}
