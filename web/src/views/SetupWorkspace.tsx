import { useCallback, useEffect, useRef, useState } from "react";
import {
  Bell,
  Bot,
  CalendarClock,
  Cpu,
  FolderGit2,
  KeyRound,
  Smartphone,
  Stethoscope,
  Ticket,
} from "lucide-react";
import { ApiClient } from "../api/client";
import type { ApiSetupResponse } from "../api/types";
import { buildHref, type AppRoute, type ParsedBase } from "../router";
import { GitHubAuthSection } from "./setup/GitHubAuthSection";
import { HydratorSection } from "./setup/HydratorSection";
import { JiraSection } from "./setup/JiraSection";
import { ModelsSection } from "./setup/ModelsSection";
import { NotificationsSection } from "./setup/NotificationsSection";
import { ReposSection } from "./setup/ReposSection";
import { SchedulesSection } from "./setup/SchedulesSection";
import { SystemSection } from "./setup/SystemSection";
import { VerifierSection } from "./setup/VerifierSection";

export type SetupSectionId =
  | "repos"
  | "github"
  | "jira"
  | "models"
  | "hydrator"
  | "verifier"
  | "schedules"
  | "notifications"
  | "system";

const SECTIONS: Array<{ id: SetupSectionId; label: string; icon: typeof FolderGit2 }> = [
  { id: "repos", label: "Repositories", icon: FolderGit2 },
  { id: "github", label: "GitHub & Auth", icon: KeyRound },
  { id: "jira", label: "Jira", icon: Ticket },
  { id: "models", label: "Agent Models", icon: Bot },
  { id: "hydrator", label: "Hydrator & MCP", icon: Cpu },
  { id: "verifier", label: "UI Verifier", icon: Smartphone },
  { id: "schedules", label: "Scheduled Prompts", icon: CalendarClock },
  { id: "notifications", label: "Notifications & Teams", icon: Bell },
  { id: "system", label: "System & Doctor", icon: Stethoscope },
];

function normalizeSection(raw?: string): SetupSectionId {
  if (raw === "edit") return "system";
  const found = SECTIONS.find((s) => s.id === raw);
  return found ? found.id : "repos";
}

function readLegacyEditTarget(rawSection?: string): { kind: string; name: string } | null {
  if (rawSection !== "edit") return null;
  const params = new URLSearchParams(window.location.search);
  const kind = params.get("kind")?.trim() || "";
  if (!kind) return null;
  return { kind, name: params.get("name")?.trim() || "" };
}

interface SetupWorkspaceProps {
  base: ParsedBase;
  client: ApiClient;
  section?: string;
  rev: number;
  onNavigate: (route: AppRoute) => void;
  onToast: (tone: "ok" | "error", message: string) => void;
  onBumpRev: () => void;
}

export function SetupWorkspace({
  base,
  client,
  section,
  rev,
  onNavigate,
  onToast,
  onBumpRev,
}: SetupWorkspaceProps) {
  const activeSection = normalizeSection(section);
  const initialEdit = readLegacyEditTarget(section);
  const [setup, setSetup] = useState<ApiSetupResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const inFlightRef = useRef(false);
  const pendingRef = useRef(false);
  const mutationGenRef = useRef(0);
  const activeAbortRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeAbortRef.current?.abort();
      activeAbortRef.current = null;
      inFlightRef.current = false;
    };
  }, []);

  const loadSetup = useCallback(() => {
    if (inFlightRef.current) {
      pendingRef.current = true;
      return;
    }
    inFlightRef.current = true;
    pendingRef.current = false;
    const capturedGen = mutationGenRef.current;
    const ac = new AbortController();
    activeAbortRef.current = ac;
    const timer = window.setTimeout(() => ac.abort(), 15000);
    client
      .getSetup(ac.signal)
      .then((res) => {
        if (!mountedRef.current || activeAbortRef.current !== ac || capturedGen !== mutationGenRef.current) {
          return;
        }
        setSetup(res);
        setError(null);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (!mountedRef.current || activeAbortRef.current !== ac || capturedGen !== mutationGenRef.current) {
          return;
        }
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      })
      .finally(() => {
        window.clearTimeout(timer);
        if (activeAbortRef.current !== ac) return;
        activeAbortRef.current = null;
        inFlightRef.current = false;
        if (mountedRef.current && (pendingRef.current || capturedGen !== mutationGenRef.current)) {
          pendingRef.current = false;
          loadSetup();
        }
      });
  }, [client]);

  useEffect(() => {
    loadSetup();
  }, [loadSetup, rev]);

  const handleRefresh = useCallback(() => {
    mutationGenRef.current += 1;
    onBumpRev();
  }, [onBumpRev]);

  return (
    <div className="space-y-4" data-testid="setup-workspace">
      <header>
        <h1 className="text-xl font-bold tracking-tight">Setup</h1>
        <p className="text-sm text-[var(--muted)] mt-0.5">
          Manage GitHub accounts, repository bindings, integrations, models, schedules, and health checks.
        </p>
      </header>

      {error ? (
        <div
          className="rounded-lg border border-[var(--st-fail)] bg-[color-mix(in_srgb,var(--st-fail)_10%,var(--surface))] px-4 py-3 text-xs text-[var(--st-fail)] flex flex-wrap items-center justify-between gap-2"
          role="alert"
        >
          <span>
            {setup ? `Refresh failed (showing last snapshot): ${error}` : `Failed to load setup: ${error}`}
          </span>
          <button type="button" className="btn btn-sm" onClick={() => loadSetup()}>
            Retry
          </button>
        </div>
      ) : null}

      {setup?.problem ? (
        <div
          className="rounded-lg border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] px-4 py-3 text-xs"
          role="alert"
        >
          {setup.problem}
        </div>
      ) : null}

      <div className="grid grid-cols-1 lg:grid-cols-12 gap-5 items-start">
        {/* Left secondary settings rail */}
        <nav
          aria-label="Setup sections"
          className="lg:col-span-3 surface-card p-2 space-y-0.5"
          data-testid="setup-rail"
        >
          {SECTIONS.map(({ id, label, icon: Icon }) => {
            const active = activeSection === id;
            const badge =
              id === "repos" && setup && setup.repoCounts.needsAccount > 0
                ? `${setup.repoCounts.needsAccount} !`
                : id === "github" && setup
                  ? String(setup.accounts.length)
                  : id === "schedules" && setup && setup.schedules.length > 0
                    ? String(setup.schedules.length)
                    : null;
            return (
              <a
                key={id}
                href={buildHref(base, { view: "setup", section: id })}
                onClick={(e) => {
                  if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                  e.preventDefault();
                  onNavigate({ view: "setup", section: id });
                }}
                aria-current={active ? "page" : undefined}
                className={active ? "nav-item nav-item-active" : "nav-item"}
              >
                <span className="inline-flex items-center gap-2 min-w-0">
                  <Icon className="w-4 h-4 shrink-0" aria-hidden="true" />
                  <span className="truncate">{label}</span>
                </span>
                {badge ? (
                  <span
                    className={
                      id === "repos" && setup && setup.repoCounts.needsAccount > 0
                        ? "pill pill-need"
                        : "pill pill-muted tabular-nums"
                    }
                  >
                    {badge}
                  </span>
                ) : null}
              </a>
            );
          })}
        </nav>

        {/* Active Setup section content */}
        <div className="lg:col-span-9 min-w-0">
          {loading && !setup ? (
            <div className="surface-card p-6 text-sm text-[var(--muted)]">Loading setup…</div>
          ) : !setup ? null : activeSection === "repos" ? (
            <ReposSection
              client={client}
              setup={setup}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "github" ? (
            <GitHubAuthSection
              client={client}
              setup={setup}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "jira" ? (
            <JiraSection
              client={client}
              jira={setup.jira}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "models" ? (
            <ModelsSection
              client={client}
              agent={setup.agent}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "hydrator" ? (
            <HydratorSection
              client={client}
              hydrator={setup.hydrator}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "verifier" && setup.verifier ? (
            <VerifierSection
              client={client}
              verifier={setup.verifier}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "schedules" ? (
            <SchedulesSection
              client={client}
              schedules={setup.schedules}
              repos={setup.repos}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : activeSection === "notifications" ? (
            <NotificationsSection
              client={client}
              notify={setup.notify}
              teams={setup.teams}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          ) : (
            <SystemSection
              client={client}
              setup={setup}
              initialEdit={initialEdit}
              onToast={onToast}
              onRefresh={handleRefresh}
            />
          )}
        </div>
      </div>
    </div>
  );
}
