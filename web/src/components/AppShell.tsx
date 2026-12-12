import type { ReactNode, RefObject } from "react";
import {
  Activity,
  Archive,
  BarChart3,
  GitPullRequest,
  LayoutDashboard,
  Monitor,
  Moon,
  Pause,
  Play,
  Radio,
  Settings,
  Sun,
} from "lucide-react";
import type { ApiBoardResponse } from "../api/types";
import type { SSEStatus } from "../api/useEvents";
import { buildHref, type AppRoute, type ParsedBase } from "../router";
import type { ThemeMode } from "../theme";

interface AppShellProps {
  base: ParsedBase;
  route: AppRoute;
  board: ApiBoardResponse | null;
  sseStatus: SSEStatus;
  theme: ThemeMode;
  pauseBusy: boolean;
  onNavigate: (route: AppRoute) => void;
  onThemeChange: (mode: ThemeMode) => void;
  onTogglePause: () => void;
  onOpenAdopt: () => void;
  adoptTriggerRef?: RefObject<HTMLButtonElement | null>;
  children: ReactNode;
}

export function AppShell({
  base,
  route,
  board,
  sseStatus,
  theme,
  pauseBusy,
  onNavigate,
  onThemeChange,
  onTogglePause,
  onOpenAdopt,
  adoptTriggerRef,
  children,
}: AppShellProps) {
  const paused = board?.queue.paused ?? false;
  const needsCount = board?.needs.length ?? 0;
  const doneTotal = board?.doneTotal ?? 0;
  const claimedCount = board?.queue.claimed.length ?? 0;
  const pendingCount = board?.queue.pending.length ?? 0;
  const hasSetup = board?.hasSetup ?? true;
  const liveRow = board?.working.find((r) => r.liveActive) ?? board?.working[0];

  const handleNav = (e: React.MouseEvent<HTMLAnchorElement>, target: AppRoute) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    onNavigate(target);
  };

  return (
    <div className="app-shell">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 btn btn-primary"
      >
        Skip to content
      </a>

      <aside className="app-sidebar" aria-label="Primary navigation">
        {/* Brand Header */}
        <div className="px-4 py-3.5 border-b border-[var(--line)] flex items-center justify-between gap-2">
          <div className="flex items-center gap-2.5 min-w-0">
            <svg
              viewBox="0 0 32 32"
              className="w-6 h-6 shrink-0"
              aria-hidden="true"
              focusable="false"
            >
              <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--brand)" />
              <path
                d="M9.5 18 16 10.5 22.5 18M12 22h8"
                fill="none"
                stroke="var(--brand-fg)"
                strokeWidth="2.5"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
            <div className="min-w-0">
              <div className="font-bold text-sm tracking-tight leading-tight">agy-sdlc</div>
              <div className="text-[11px] text-[var(--muted)] leading-tight">loopback only</div>
            </div>
          </div>
          <span className="pill pill-muted text-[10px] py-0.5 px-1.5">127.0.0.1</span>
        </div>

        {/* Heartbeat Card */}
        <div className="p-3 border-b border-[var(--line)]">
          <div className="surface-card p-3 flex flex-col gap-2.5">
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2 text-xs font-semibold">
                <span
                  className={`pulse-dot ${paused ? "pulse-paused" : "pulse-live"}`}
                  aria-hidden="true"
                />
                <span role="status">{paused ? "Paused" : board?.passes.running ? "Pass running" : "Running"}</span>
              </div>
              <span className="text-[11px] text-[var(--muted)] tabular-nums">
                {claimedCount} active{pendingCount > 0 ? ` · ${pendingCount} queued` : ""}
              </span>
            </div>

            <div className="text-[11px] text-[var(--muted)] flex flex-col gap-0.5 tabular-nums">
              <div className="flex justify-between gap-2">
                <span>Last pass</span>
                <span className="text-[var(--fg)] font-medium">
                  {board ? board.passes.lastAgo : "—"}
                </span>
              </div>
              <div className="flex justify-between gap-2">
                <span>Cadence</span>
                <span className="text-[var(--fg)] font-medium">
                  {board ? `every ${board.passes.every}` : "—"}
                </span>
              </div>
            </div>

            <button
              type="button"
              className={`btn btn-sm w-full ${paused ? "btn-ok" : "btn-warn"}`}
              disabled={pauseBusy || !board}
              onClick={onTogglePause}
            >
              {paused ? (
                <>
                  <Play className="w-3.5 h-3.5" aria-hidden="true" />
                  {pauseBusy ? "Resuming…" : "Resume orchestrator"}
                </>
              ) : (
                <>
                  <Pause className="w-3.5 h-3.5" aria-hidden="true" />
                  {pauseBusy ? "Pausing…" : "Pause orchestrator"}
                </>
              )}
            </button>
          </div>
        </div>

        {/* Primary Nav */}
        <nav className="p-3 flex flex-col gap-1 flex-1" aria-label="Views">
          <a
            href={buildHref(base, { view: "work" })}
            onClick={(e) => handleNav(e, { view: "work" })}
            aria-current={route.view === "work" ? "page" : undefined}
            className={`nav-item ${route.view === "work" ? "nav-item-active" : ""}`}
          >
            <span className="flex items-center gap-2.5">
              <LayoutDashboard className="w-4 h-4" aria-hidden="true" />
              Work
            </span>
            {needsCount > 0 ? (
              <span className="pill pill-need tabular-nums" aria-label={`${needsCount} items need you`}>
                {needsCount}
              </span>
            ) : null}
          </a>

          <a
            href={buildHref(base, { view: "archive" })}
            onClick={(e) => handleNav(e, { view: "archive" })}
            aria-current={route.view === "archive" ? "page" : undefined}
            className={`nav-item ${route.view === "archive" ? "nav-item-active" : ""}`}
          >
            <span className="flex items-center gap-2.5">
              <Archive className="w-4 h-4" aria-hidden="true" />
              Archive
            </span>
            {doneTotal > 0 ? (
              <span className="text-xs text-[var(--muted)] tabular-nums">{doneTotal}</span>
            ) : null}
          </a>

          <a
            href={buildHref(base, { view: "usage" })}
            onClick={(e) => handleNav(e, { view: "usage" })}
            aria-current={route.view === "usage" ? "page" : undefined}
            className={`nav-item ${route.view === "usage" ? "nav-item-active" : ""}`}
          >
            <span className="flex items-center gap-2.5">
              <BarChart3 className="w-4 h-4" aria-hidden="true" />
              Usage
            </span>
          </a>

          {hasSetup ? (
            <a
              href={buildHref(base, { view: "setup" })}
              onClick={(e) => handleNav(e, { view: "setup" })}
              aria-current={route.view === "setup" ? "page" : undefined}
              className={`nav-item ${route.view === "setup" ? "nav-item-active" : ""}`}
            >
              <span className="flex items-center gap-2.5">
                <Settings className="w-4 h-4" aria-hidden="true" />
                Setup
              </span>
            </a>
          ) : null}

          {/* Quick Actions */}
          <div className="mt-4 pt-3 border-t border-[var(--line)] flex flex-col gap-1.5">
            <div className="px-2 text-[11px] font-semibold uppercase tracking-wider text-[var(--faint)]">
              Quick actions
            </div>
            <button
              ref={adoptTriggerRef}
              type="button"
              className="btn btn-sm justify-start w-full"
              onClick={onOpenAdopt}
            >
              <GitPullRequest className="w-3.5 h-3.5 text-[var(--brand-ink)]" aria-hidden="true" />
              Adopt a PR…
            </button>
            {liveRow ? (
              <a
                href={buildHref(base, { view: "record", id: liveRow.id, tab: "workflow" })}
                onClick={(e) => handleNav(e, { view: "record", id: liveRow.id, tab: "workflow" })}
                className="btn btn-sm justify-start w-full no-underline"
              >
                <Radio className="w-3.5 h-3.5 text-[var(--st-active)]" aria-hidden="true" />
                <span className="truncate">Live: {liveRow.ticket.key || liveRow.id}</span>
              </a>
            ) : null}
          </div>
        </nav>

        {/* Bottom Utility Strip */}
        <div className="p-3 border-t border-[var(--line)] flex flex-col gap-2.5">
          <div
            role="group"
            aria-label="Theme"
            className="grid grid-cols-3 gap-1 p-1 rounded-lg bg-[var(--surface)] border border-[var(--line)]"
          >
            {(
              [
                { id: "auto", label: "Auto", Icon: Monitor },
                { id: "light", label: "Light", Icon: Sun },
                { id: "dark", label: "Dark", Icon: Moon },
              ] as const
            ).map(({ id, label, Icon }) => {
              const active = theme === id;
              return (
                <button
                  key={id}
                  type="button"
                  aria-pressed={active}
                  onClick={() => onThemeChange(id)}
                  className={`flex items-center justify-center gap-1 py-1 px-1.5 rounded text-xs font-medium cursor-pointer border-0 ${
                    active
                      ? "bg-[var(--brand)] text-[var(--brand-fg)] font-semibold"
                      : "bg-transparent text-[var(--muted)] hover:text-[var(--fg)]"
                  }`}
                >
                  <Icon className="w-3.5 h-3.5" aria-hidden="true" />
                  <span>{label}</span>
                </button>
              );
            })}
          </div>

          <div className="flex items-center justify-between text-[11px] text-[var(--muted)] px-1">
            <span className="flex items-center gap-1.5">
              <Activity className="w-3.5 h-3.5" aria-hidden="true" />
              SSE stream
            </span>
            <span
              role="status"
              className={`font-medium ${
                sseStatus === "live"
                  ? "text-[var(--st-done)]"
                  : sseStatus === "reconnecting"
                    ? "text-[var(--st-need)]"
                    : "text-[var(--muted)]"
              }`}
            >
              {sseStatus === "live" ? "Connected" : sseStatus === "reconnecting" ? "Reconnecting…" : "Connecting…"}
            </span>
          </div>
        </div>
      </aside>

      <main id="main-content" className="app-main">
        {children}
      </main>
    </div>
  );
}
