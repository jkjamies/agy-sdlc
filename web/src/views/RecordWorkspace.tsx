import { useCallback, useEffect, useRef, useState } from "react";
import * as Tabs from "@radix-ui/react-tabs";
import { ArrowLeft, ExternalLink, RefreshCw } from "lucide-react";
import { ApiClient, ApiError } from "../api/client";
import type {
  ActionKind,
  ApiAgyModel,
  ApiRecordResponse,
  ApiRow,
} from "../api/types";
import { IdentityBadge } from "../components/IdentityBadge";
import { StateBadge } from "../components/StateBadge";
import type { RecordTabKey } from "../components/WorkflowDiagram";
import { buildHref, type AppRoute, type ParsedBase } from "../router";
import { RecordChecksReviewTab } from "./record/RecordChecksReviewTab";
import { RecordLiveTab } from "./record/RecordLiveTab";
import { RecordOverviewTab } from "./record/RecordOverviewTab";
import { RecordPassesTab } from "./record/RecordPassesTab";
import { RecordPatchTab } from "./record/RecordPatchTab";
import { RecordVerificationTab } from "./record/RecordVerificationTab";

interface RecordWorkspaceProps {
  base: ParsedBase;
  client: ApiClient;
  id: string;
  initialTab?: string;
  rev: number;
  busyKey: string | null;
  onNavigate: (route: AppRoute) => void;
  onAction: (kind: ActionKind, row: ApiRow) => void;
  onToast: (tone: "ok" | "error", message: string) => void;
  onBumpRev: () => void;
}

function normalizeTab(raw?: string): RecordTabKey {
  if (
    raw === "overview" ||
    raw === "checks" ||
    raw === "verification" ||
    raw === "patch" ||
    raw === "passes"
  ) {
    return raw;
  }
  return "workflow";
}

function isSafeHttps(url: string): boolean {
  return url.startsWith("https://");
}

export function RecordWorkspace({
  base,
  client,
  id,
  initialTab,
  rev,
  busyKey,
  onNavigate,
  onAction,
  onToast,
  onBumpRev,
}: RecordWorkspaceProps) {
  const [data, setData] = useState<ApiRecordResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [activeTab, setActiveTab] = useState<RecordTabKey>(() => normalizeTab(initialTab));

  const [models, setModels] = useState<ApiAgyModel[]>([]);
  const [modelsLoaded, setModelsLoaded] = useState(false);
  const [modelsLoading, setModelsLoading] = useState(false);
  const [modelDraft, setModelDraft] = useState<string | null>(null);
  const [modelBusy, setModelBusy] = useState(false);

  const inFlightRef = useRef(false);
  const pendingRef = useRef(false);
  const activeAbortRef = useRef<AbortController | null>(null);
  const activeIdRef = useRef(id);
  const modelDraftVersionRef = useRef(0);
  const pendingModelRef = useRef<{ value: string; version: number } | null>(null);
  const mountedRef = useRef(true);
  const tabRefs = useRef<Partial<Record<RecordTabKey, HTMLButtonElement | null>>>({});

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeAbortRef.current?.abort();
      activeAbortRef.current = null;
      inFlightRef.current = false;
    };
  }, []);

  useEffect(() => {
    setActiveTab(normalizeTab(initialTab));
  }, [initialTab, id]);

  useEffect(() => {
    activeIdRef.current = id;
    activeAbortRef.current?.abort();
    activeAbortRef.current = null;
    inFlightRef.current = false;
    pendingRef.current = false;
    modelDraftVersionRef.current += 1;
    pendingModelRef.current = null;
    setData(null);
    setError(null);
    setLoading(true);
    setModelDraft(null);
    setModelBusy(false);
  }, [id]);

  const loadRecord = useCallback(
    (targetId: string) => {
      if (inFlightRef.current) {
        pendingRef.current = true;
        return;
      }
      inFlightRef.current = true;
      pendingRef.current = false;
      const ac = new AbortController();
      activeAbortRef.current = ac;
      const timer = window.setTimeout(() => ac.abort(), 15000);
      client
        .getRecord(targetId, ac.signal)
        .then((res) => {
          if (!mountedRef.current || activeAbortRef.current !== ac || activeIdRef.current !== targetId) {
            return;
          }
          setData(res);
          setError(null);
          setLoading(false);
          if (pendingModelRef.current !== null) {
            const submitted = pendingModelRef.current;
            pendingModelRef.current = null;
            if (modelDraftVersionRef.current === submitted.version) {
              setModelDraft(null);
            }
          }
        })
        .catch((err: unknown) => {
          if (!mountedRef.current || activeAbortRef.current !== ac || activeIdRef.current !== targetId) {
            return;
          }
          setError(err instanceof Error ? err.message : String(err));
          setLoading(false);
        })
        .finally(() => {
          window.clearTimeout(timer);
          if (activeAbortRef.current !== ac) {
            return;
          }
          activeAbortRef.current = null;
          inFlightRef.current = false;
          if (mountedRef.current && pendingRef.current && activeIdRef.current === targetId) {
            pendingRef.current = false;
            loadRecord(activeIdRef.current);
          }
        });
    },
    [client],
  );

  useEffect(() => {
    loadRecord(id);
  }, [id, rev, loadRecord]);

  const loadModels = useCallback(
    (manual = false) => {
      if (modelsLoading) return;
      setModelsLoading(true);
      const ac = new AbortController();
      const timer = window.setTimeout(() => ac.abort(), 15000);
      client
        .getModels(ac.signal)
        .then((res) => {
          if (!mountedRef.current) return;
          setModels(res.models ?? []);
          setModelsLoaded(true);
        })
        .catch((err: unknown) => {
          if (!mountedRef.current) return;
          setModelsLoaded(true);
          if (manual) {
            const msg = err instanceof ApiError ? err.message : String(err);
            onToast("error", `Failed to refresh models: ${msg}`);
          }
        })
        .finally(() => {
          window.clearTimeout(timer);
          if (mountedRef.current) setModelsLoading(false);
        });
    },
    [client, modelsLoading, onToast],
  );

  useEffect(() => {
    if (data?.hasSetup && data.row.actions.model && !modelsLoaded && !modelsLoading) {
      loadModels(false);
    }
  }, [data?.hasSetup, data?.row.actions.model, modelsLoaded, modelsLoading, loadModels]);

  const selectedModel = modelDraft ?? (data?.row.model ?? "");

  const handleModelSubmit = async (modelValue: string) => {
    if (!data || modelBusy) return;
    const targetId = data.row.id;
    setModelBusy(true);
    try {
      const res = await client.postAction("model", { id: targetId, model: modelValue });
      onToast(
        "ok",
        res.message ||
          (modelValue ? `Model set to ${modelValue} for next run.` : "Cleared model override."),
      );
      if (mountedRef.current && activeIdRef.current === targetId) {
        const version = ++modelDraftVersionRef.current;
        pendingModelRef.current = { value: modelValue, version };
        setModelDraft(modelValue);
      }
      onBumpRev();
    } catch (err) {
      const msg = err instanceof ApiError ? err.message : String(err);
      onToast("error", msg);
    } finally {
      if (mountedRef.current && activeIdRef.current === targetId) {
        setModelBusy(false);
      }
    }
  };

  const handleSelectTab = (next: RecordTabKey, moveFocus = false) => {
    setActiveTab(next);
    if (moveFocus) {
      window.requestAnimationFrame(() => {
        tabRefs.current[next]?.focus();
      });
    }
  };

  if (loading && !data) {
    return (
      <div className="space-y-4">
        <div className="surface-card p-6 text-sm text-[var(--muted)]">Loading record {id}…</div>
      </div>
    );
  }

  if (error && !data) {
    return (
      <div className="space-y-4">
        <div className="flex items-center gap-2">
          <a
            href={buildHref(base, { view: "work" })}
            onClick={(e) => {
              e.preventDefault();
              onNavigate({ view: "work" });
            }}
            className="btn btn-sm"
          >
            <ArrowLeft className="w-3.5 h-3.5" aria-hidden="true" />
            Work
          </a>
        </div>
        <div
          className="surface-card p-6 border-[var(--st-fail)] text-sm text-[var(--st-fail)]"
          role="alert"
        >
          Failed to load record {id}: {error}
        </div>
      </div>
    );
  }

  if (!data) return null;

  const { row } = data;
  const checksCount =
    (data.checkHistory ? data.checkHistory.earlier.length + 1 : 0) +
    (data.reviewHistory ? data.reviewHistory.earlier.length + 1 : 0);

  return (
    <div className="space-y-4" data-testid="record-workspace">
      {error ? (
        <div
          className="rounded-lg border border-[var(--st-fail)] bg-[color-mix(in_srgb,var(--st-fail)_10%,var(--surface))] px-4 py-2.5 text-xs text-[var(--st-fail)]"
          role="alert"
        >
          Refresh failed (showing last snapshot): {error}
        </div>
      ) : null}

      {/* Sticky Unified Record Header */}
      <header className="surface-card p-4 sticky top-2 z-20 space-y-3" data-testid="record-header">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0 space-y-1.5">
            <div className="flex flex-wrap items-center gap-2">
              <a
                href={buildHref(base, { view: "work" })}
                onClick={(e) => {
                  e.preventDefault();
                  onNavigate({ view: "work" });
                }}
                className="btn btn-sm"
              >
                <ArrowLeft className="w-3.5 h-3.5" aria-hidden="true" />
                Work
              </a>
              <span className="font-mono text-sm font-bold">{row.ticket.key || row.id}</span>
              <StateBadge
                label={row.displayState || row.state}
                stateClass={row.displayStateClass}
                spinning={row.spinning}
              />
              <IdentityBadge
                repo={row.repo}
                repoFullName={row.repoFullName}
                accountOwner={row.accountOwner}
              />
              {row.kind ? <span className="pill pill-muted">{row.kind}</span> : null}
              {row.risk ? (
                <span
                  className={
                    row.risk === "high"
                      ? "pill pill-fail"
                      : row.risk === "medium"
                        ? "pill pill-need"
                        : "pill pill-muted"
                  }
                >
                  risk: {row.risk}
                </span>
              ) : null}
            </div>
            {row.ticket.title ? (
              <h1 className="text-base font-bold leading-snug break-words">{row.ticket.title}</h1>
            ) : null}
            {row.reason ? (
              <p className="text-xs text-[var(--muted)] break-words">{row.reason}</p>
            ) : null}
          </div>

          {/* External links + contextual actions */}
          <div className="flex flex-wrap items-center gap-1.5">
            {isSafeHttps(row.ticket.url) ? (
              <a
                href={row.ticket.url}
                target="_blank"
                rel="noopener noreferrer"
                className="btn btn-sm"
              >
                Ticket
                <ExternalLink className="w-3 h-3" aria-hidden="true" />
              </a>
            ) : null}
            {isSafeHttps(row.prUrl) && row.pr > 0 ? (
              <a
                href={row.prUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="btn btn-sm"
              >
                PR #{row.pr}
                <ExternalLink className="w-3 h-3" aria-hidden="true" />
              </a>
            ) : null}

            {row.actions.approve ? (
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busyKey !== null}
                onClick={() => onAction("approve", row)}
              >
                Approve plan
              </button>
            ) : null}
            {row.actions.continue ? (
              <button
                type="button"
                className="btn btn-sm btn-ok"
                disabled={busyKey !== null}
                onClick={() => onAction("continue", row)}
              >
                Continue
              </button>
            ) : null}
            {row.actions.retryRepro ? (
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busyKey !== null}
                onClick={() => onAction("retry-repro", row)}
              >
                Retry repro
              </button>
            ) : null}
            {row.actions.skipRepro ? (
              <button
                type="button"
                className="btn btn-sm"
                disabled={busyKey !== null}
                onClick={() => onAction("skip-repro", row)}
              >
                Plan without repro
              </button>
            ) : null}
            {row.actions.retry ? (
              <button
                type="button"
                className="btn btn-sm"
                disabled={busyKey !== null}
                onClick={() => onAction("retry", row)}
              >
                Retry
              </button>
            ) : null}
            {row.actions.reset ? (
              <button
                type="button"
                className="btn btn-sm btn-warn"
                disabled={busyKey !== null}
                onClick={() => onAction("reset", row)}
              >
                Start over
              </button>
            ) : null}
            {row.actions.pauseRecord ? (
              <button
                type="button"
                className="btn btn-sm btn-warn"
                disabled={busyKey !== null}
                onClick={() => onAction("pause-record", row)}
              >
                Pause
              </button>
            ) : null}
            {row.actions.cancel ? (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={busyKey !== null}
                onClick={() => onAction("cancel", row)}
              >
                Cancel
              </button>
            ) : null}
            {row.actions.drop ? (
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={busyKey !== null}
                onClick={() => onAction("drop", row)}
              >
                Drop
              </button>
            ) : null}
            {row.actions.adopt ? (
              <button
                type="button"
                className="btn btn-sm btn-ok"
                disabled={busyKey !== null}
                onClick={() => onAction("adopt", row)}
              >
                Re-adopt
              </button>
            ) : null}
          </div>
        </div>

        {/* Inline Model override selector */}
        {row.actions.model ? (
          <div
            className="pt-2.5 border-t border-[var(--line)] flex flex-wrap items-center gap-2 text-xs"
            data-testid="model-override"
          >
            <label htmlFor="record-model-input" className="font-semibold text-[var(--muted)]">
              Model override
            </label>
            {models.length > 0 ? (
              <select
                id="record-model-input"
                aria-label="Model override"
                className="field-input py-1 px-2 text-xs font-mono"
                value={selectedModel}
                onChange={(e) => {
                  modelDraftVersionRef.current += 1;
                  setModelDraft(e.target.value);
                }}
                disabled={modelBusy}
              >
                <option value="">Select model…</option>
                {selectedModel && !models.some((m) => m.id === selectedModel) ? (
                  <option value={selectedModel}>{selectedModel}</option>
                ) : null}
                {models.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.label ? `${m.id} — ${m.label}` : m.id}
                  </option>
                ))}
              </select>
            ) : (
              <input
                id="record-model-input"
                type="text"
                aria-label="Model override"
                placeholder="e.g. gemini-2.5-pro"
                className="field-input py-1 px-2 text-xs font-mono w-56"
                value={selectedModel}
                onChange={(e) => {
                  modelDraftVersionRef.current += 1;
                  setModelDraft(e.target.value);
                }}
                disabled={modelBusy}
              />
            )}
            <button
              type="button"
              className="btn btn-sm"
              disabled={modelBusy || !selectedModel.trim()}
              onClick={() => handleModelSubmit(selectedModel.trim())}
            >
              Use from next run
            </button>
            <button
              type="button"
              className="btn btn-sm"
              disabled={modelBusy}
              onClick={() => handleModelSubmit("")}
            >
              Let rules choose
            </button>
            {data.hasSetup ? (
              <button
                type="button"
                className="btn btn-sm"
                disabled={modelsLoading}
                onClick={() => loadModels(true)}
                title="Refresh available agy models"
              >
                <RefreshCw
                  className={`w-3 h-3 ${modelsLoading ? "spin-icon" : ""}`}
                  aria-hidden="true"
                />
                Models
              </button>
            ) : null}
            {row.model ? (
              <span className="text-[var(--faint)] font-mono">
                Active: {row.model}
                {row.modelWhy ? ` (${row.modelWhy})` : ""}
              </span>
            ) : null}
          </div>
        ) : null}
      </header>

      {/* 5 Instant Client-Side Tabs */}
      <Tabs.Root value={activeTab} onValueChange={(v) => handleSelectTab(normalizeTab(v))}>
        <Tabs.List
          aria-label="Record workspace sections"
          className="flex flex-wrap items-center gap-1.5 border-b border-[var(--line)] pb-2"
        >
          <Tabs.Trigger
            ref={(el) => {
              tabRefs.current.workflow = el;
            }}
            value="workflow"
            className={activeTab === "workflow" ? "btn btn-sm btn-primary" : "btn btn-sm"}
          >
            Workflow &amp; Live
          </Tabs.Trigger>
          <Tabs.Trigger
            ref={(el) => {
              tabRefs.current.overview = el;
            }}
            value="overview"
            className={activeTab === "overview" ? "btn btn-sm btn-primary" : "btn btn-sm"}
          >
            Overview &amp; Plan
            {row.questions.length > 0 ? (
              <span className="pill pill-need ml-1">{row.questions.length}</span>
            ) : null}
          </Tabs.Trigger>
          <Tabs.Trigger
            ref={(el) => {
              tabRefs.current.checks = el;
            }}
            value="checks"
            className={activeTab === "checks" ? "btn btn-sm btn-primary" : "btn btn-sm"}
          >
            Checks &amp; Review
            {checksCount > 0 ? <span className="pill pill-muted ml-1">{checksCount}</span> : null}
          </Tabs.Trigger>
          {data.verification || data.repro || activeTab === "verification" ? (
            <Tabs.Trigger
              ref={(el) => {
                tabRefs.current.verification = el;
              }}
              value="verification"
              className={activeTab === "verification" ? "btn btn-sm btn-primary" : "btn btn-sm"}
            >
              Verification
              {data.verification?.result?.status || data.repro?.status ? (
                <span
                  className={
                    (data.verification?.result?.status || data.repro?.status) === "passed" ||
                    (data.verification?.result?.status || data.repro?.status) === "reproduced"
                      ? "pill pill-done ml-1"
                      : (data.verification?.result?.status || data.repro?.status) === "failed"
                        ? "pill pill-fail ml-1"
                        : "pill pill-need ml-1"
                  }
                >
                  {data.verification?.result?.status || data.repro?.status}
                </span>
              ) : null}
            </Tabs.Trigger>
          ) : null}
          <Tabs.Trigger
            ref={(el) => {
              tabRefs.current.patch = el;
            }}
            value="patch"
            className={activeTab === "patch" ? "btn btn-sm btn-primary" : "btn btn-sm"}
          >
            Patch Diff
            {data.patchStats?.hasStats ? (
              <span className="text-[11px] font-mono tabular-nums opacity-85 ml-1">
                +{data.patchStats.added}/-{data.patchStats.deleted}
              </span>
            ) : null}
          </Tabs.Trigger>
          <Tabs.Trigger
            ref={(el) => {
              tabRefs.current.passes = el;
            }}
            value="passes"
            className={activeTab === "passes" ? "btn btn-sm btn-primary" : "btn btn-sm"}
          >
            Passes
            {data.multiPass && data.multiPass.totalPasses > 0 ? (
              <span className="pill pill-muted ml-1">{data.multiPass.totalPasses}</span>
            ) : null}
          </Tabs.Trigger>
        </Tabs.List>

        <Tabs.Content value="workflow" className="pt-4">
          <RecordLiveTab data={data} onSelectTab={(next) => handleSelectTab(next, true)} />
        </Tabs.Content>
        <Tabs.Content value="overview" className="pt-4">
          <RecordOverviewTab data={data} />
        </Tabs.Content>
        <Tabs.Content value="checks" className="pt-4">
          <RecordChecksReviewTab data={data} />
        </Tabs.Content>
        <Tabs.Content value="verification" className="pt-4">
          <RecordVerificationTab data={data} busyKey={busyKey} onAction={onAction} />
        </Tabs.Content>
        <Tabs.Content value="patch" className="pt-4">
          <RecordPatchTab data={data} onToast={onToast} />
        </Tabs.Content>
        <Tabs.Content value="passes" className="pt-4">
          <RecordPassesTab data={data} />
        </Tabs.Content>
      </Tabs.Root>
    </div>
  );
}
