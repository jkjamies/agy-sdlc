import { useEffect, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiHydratorState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface HydratorSectionProps {
  client: ApiClient;
  hydrator: ApiHydratorState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

function collectEnabledTools(hydrator: ApiHydratorState): Set<string> {
  const s = new Set<string>();
  for (const srv of hydrator.mcp.servers) {
    for (const t of srv.readTools) if (t.enabled) s.add(t.spec);
    for (const t of srv.writeTools) if (t.enabled) s.add(t.spec);
  }
  for (const t of hydrator.mcp.unlistedEnabled) {
    if (t.enabled) s.add(t.spec);
  }
  return s;
}

export function HydratorSection({
  client,
  hydrator,
  onToast,
  onRefresh,
}: HydratorSectionProps) {
  const [maxFileMb, setMaxFileMb] = useState(hydrator.maxFileMb);
  const [maxTotalMb, setMaxTotalMb] = useState(hydrator.maxTotalMb);
  const [maxFiles, setMaxFiles] = useState(hydrator.maxFiles);
  const [maxTokens, setMaxTokens] = useState(hydrator.maxTokens);
  const limitsDirtyRef = useRef(false);
  const [selectedTools, setSelectedTools] = useState<Set<string>>(() =>
    collectEnabledTools(hydrator),
  );
  const toolsDirtyRef = useRef(false);
  const [busyKey, setBusyKey] = useState<string | null>(null);

  useEffect(() => {
    if (!limitsDirtyRef.current) {
      setMaxFileMb(hydrator.maxFileMb);
      setMaxTotalMb(hydrator.maxTotalMb);
      setMaxFiles(hydrator.maxFiles);
      setMaxTokens(hydrator.maxTokens);
    }
  }, [hydrator.maxFileMb, hydrator.maxTotalMb, hydrator.maxFiles, hydrator.maxTokens]);

  useEffect(() => {
    if (!toolsDirtyRef.current) {
      setSelectedTools(collectEnabledTools(hydrator));
    }
  }, [hydrator]);

  const toggleTool = (spec: string, checked: boolean) => {
    toolsDirtyRef.current = true;
    setSelectedTools((prev) => {
      const next = new Set(prev);
      if (checked) next.add(spec);
      else next.delete(spec);
      return next;
    });
  };

  const runAction = async (key: string, action: string, body: unknown, fallback: string) => {
    if (busyKey) return false;
    setBusyKey(key);
    try {
      const res = await client.postSetup(action, body);
      onToast("ok", res.message || fallback);
      onRefresh();
      return true;
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
      return false;
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <div className="space-y-5" data-testid="setup-hydrator-section">
      {/* Hydrator Limits */}
      <section className="surface-card p-4 space-y-4">
        <div>
          <h2 className="text-base font-bold">Hydrator limits</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Bounds on file attachment sizes, count, and prompt token budget during context hydration.
          </p>
        </div>
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            const ok = await runAction(
              "limits",
              "hydrator",
              { maxFileMb, maxTotalMb, maxFiles, maxTokens },
              "Saved hydrator limits.",
            );
            if (ok) limitsDirtyRef.current = false;
          }}
          className="grid grid-cols-1 sm:grid-cols-4 gap-3 text-xs"
        >
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Max file MB (def {hydrator.defaultFileMb})
            </span>
            <input
              type="text"
              disabled={busyKey === "limits"}
              className="field-input w-full font-mono text-xs"
              value={maxFileMb}
              onChange={(e) => {
                limitsDirtyRef.current = true;
                setMaxFileMb(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Max total MB (def {hydrator.defaultTotalMb})
            </span>
            <input
              type="text"
              disabled={busyKey === "limits"}
              className="field-input w-full font-mono text-xs"
              value={maxTotalMb}
              onChange={(e) => {
                limitsDirtyRef.current = true;
                setMaxTotalMb(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Max files (def {hydrator.defaultFiles})
            </span>
            <input
              type="text"
              disabled={busyKey === "limits"}
              className="field-input w-full font-mono text-xs"
              value={maxFiles}
              onChange={(e) => {
                limitsDirtyRef.current = true;
                setMaxFiles(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Max tokens (def {hydrator.defaultTokens})
            </span>
            <input
              type="text"
              disabled={busyKey === "limits"}
              className="field-input w-full font-mono text-xs"
              value={maxTokens}
              onChange={(e) => {
                limitsDirtyRef.current = true;
                setMaxTokens(e.target.value);
              }}
            />
          </label>
          <div className="sm:col-span-4 flex justify-end">
            <button type="submit" className="btn btn-sm btn-primary" disabled={busyKey !== null}>
              Save limits
            </button>
          </div>
        </form>
      </section>

      {/* MCP Tool Allowlist */}
      <section className="surface-card p-4 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-base font-bold">MCP tool allowlist</h2>
            <p className="text-xs text-[var(--muted)] mt-0.5">
              {hydrator.mcp.enabledCount} enabled · {hydrator.mcp.totalTools} discovered (
              {hydrator.mcp.standaloneCount} standalone, {hydrator.mcp.pluginCount} plugin)
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              className="btn btn-sm"
              disabled={busyKey !== null}
              onClick={() =>
                runAction("mcp-sync", "hydrator/mcp/sync", {}, "Synced MCP tool catalog.")
              }
            >
              <RefreshCw
                className={`w-3.5 h-3.5 ${busyKey === "mcp-sync" ? "spin-icon" : ""}`}
                aria-hidden="true"
              />
              Sync MCP tools
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={busyKey !== null}
              onClick={async () => {
                const ok = await runAction(
                  "mcp-save",
                  "hydrator/mcp",
                  { tools: Array.from(selectedTools) },
                  "Saved MCP tool allowlist.",
                );
                if (ok) toolsDirtyRef.current = false;
              }}
            >
              Save allowlist
            </button>
          </div>
        </div>

        {hydrator.mcp.problem ? (
          <p className="text-xs text-[var(--st-fail)]" role="alert">
            {hydrator.mcp.problem}
          </p>
        ) : null}
        {hydrator.mcp.warnings.length > 0 ? (
          <ul className="rounded-lg border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_8%,var(--surface))] p-3 text-xs space-y-1 list-disc pl-6">
            {hydrator.mcp.warnings.map((w, i) => (
              <li key={i}>{w}</li>
            ))}
          </ul>
        ) : null}

        {hydrator.mcp.servers.length === 0 ? (
          <p className="text-xs text-[var(--muted)]">
            No MCP servers discovered yet. Click Sync MCP tools to inspect configured servers.
          </p>
        ) : (
          <div className="space-y-2.5">
            {hydrator.mcp.servers.map((srv) => (
              <details key={srv.name} className="rounded-lg border border-[var(--line)] overflow-hidden">
                <summary className="px-3.5 py-2.5 bg-[var(--raised)] cursor-pointer select-none flex flex-wrap items-center justify-between gap-2 text-xs">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono font-semibold">{srv.name}</span>
                    {srv.badge ? <span className="pill pill-muted">{srv.badge}</span> : null}
                    {srv.plugin ? <span className="pill pill-brand">{srv.plugin}</span> : null}
                    {srv.needsAttention ? (
                      <span className="pill pill-need">{srv.attentionLabel || "Attention"}</span>
                    ) : null}
                  </div>
                  <span className="font-mono text-[var(--muted)] tabular-nums">
                    {srv.enabledCount}/{srv.totalCount}
                  </span>
                </summary>
                <div className="p-3.5 space-y-3 border-t border-[var(--line)] text-xs">
                  {srv.readTools.length > 0 ? (
                    <div className="space-y-1.5">
                      <div className="font-semibold text-[var(--st-done)]">Read-only tools</div>
                      <ul className="space-y-1.5 list-none m-0 p-0">
                        {srv.readTools.map((t) => (
                          <li key={t.spec} className="flex items-start gap-2.5">
                            <SetupSwitch
                              checked={selectedTools.has(t.spec)}
                              disabled={busyKey !== null}
                              label={`Enable ${t.spec}`}
                              onCheckedChange={(c) => toggleTool(t.spec, c)}
                            />
                            <div className="min-w-0">
                              <div className="font-mono font-medium break-all">{t.name}</div>
                              {t.description ? (
                                <p className="text-[11px] text-[var(--muted)]">{t.description}</p>
                              ) : null}
                            </div>
                          </li>
                        ))}
                      </ul>
                    </div>
                  ) : null}

                  {srv.writeTools.length > 0 ? (
                    <div className="space-y-1.5 pt-2 border-t border-[var(--line)]">
                      <div className="font-semibold text-[var(--st-need)]">
                        Write / unverified tools
                      </div>
                      <ul className="space-y-1.5 list-none m-0 p-0">
                        {srv.writeTools.map((t) => (
                          <li key={t.spec} className="flex items-start gap-2.5">
                            <SetupSwitch
                              checked={selectedTools.has(t.spec)}
                              disabled={busyKey !== null}
                              label={`Enable ${t.spec}`}
                              onCheckedChange={(c) => toggleTool(t.spec, c)}
                            />
                            <div className="min-w-0">
                              <div className="font-mono font-medium break-all">{t.name}</div>
                              {t.description ? (
                                <p className="text-[11px] text-[var(--muted)]">{t.description}</p>
                              ) : null}
                            </div>
                          </li>
                        ))}
                      </ul>
                    </div>
                  ) : null}
                </div>
              </details>
            ))}
          </div>
        )}

        {hydrator.mcp.unlistedEnabled.length > 0 ? (
          <div className="pt-2 border-t border-[var(--line)] space-y-2 text-xs">
            <h3 className="font-semibold text-[var(--muted)]">Unlisted enabled tools</h3>
            <ul className="space-y-1.5 list-none m-0 p-0">
              {hydrator.mcp.unlistedEnabled.map((t) => (
                <li key={t.spec} className="flex items-center gap-2">
                  <SetupSwitch
                    checked={selectedTools.has(t.spec)}
                    disabled={busyKey !== null}
                    label={`Enable ${t.spec}`}
                    onCheckedChange={(c) => toggleTool(t.spec, c)}
                  />
                  <span className="font-mono">{t.spec}</span>
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </section>
    </div>
  );
}
