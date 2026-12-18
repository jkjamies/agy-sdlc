import { useEffect, useRef, useState } from "react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiRepoState, ApiRepoUIVerify } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface RepoUIVerifyTabProps {
  client: ApiClient;
  repo: ApiRepoState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

function emptyVerify(uv?: ApiRepoUIVerify): ApiRepoUIVerify {
  return {
    enabled: uv?.enabled ?? false,
    provider: uv?.provider ?? "",
    platform: uv?.platform ?? "",
    mode: uv?.mode ?? "",
    appId: uv?.appId ?? "",
    url: uv?.url ?? "",
    allowedOrigins: uv?.allowedOrigins ?? "",
    viewport: uv?.viewport ?? "",
    device: uv?.device ?? "",
    mcpServer: uv?.mcpServer ?? "",
    build: uv?.build ?? "",
    install: uv?.install ?? "",
    start: uv?.start ?? "",
    readyCheck: uv?.readyCheck ?? "",
    teardown: uv?.teardown ?? "",
    recordVideo: uv?.recordVideo || "inherit",
    strictDeviations: uv?.strictDeviations ?? false,
    reproduceBugs: uv?.reproduceBugs ?? false,
    maxVerifyFixes: uv?.maxVerifyFixes ?? "",
    timeout: uv?.timeout ?? "",
    model: uv?.model ?? "",
  };
}

export function RepoUIVerifyTab({ client, repo, onToast, onRefresh }: RepoUIVerifyTabProps) {
  const [form, setForm] = useState<ApiRepoUIVerify>(() => emptyVerify(repo.uiVerify));
  const [busy, setBusy] = useState(false);
  const dirtyRef = useRef(false);
  const lastRepoRef = useRef(repo.name);

  useEffect(() => {
    if (lastRepoRef.current !== repo.name) {
      lastRepoRef.current = repo.name;
      dirtyRef.current = false;
      setForm(emptyVerify(repo.uiVerify));
      return;
    }
    if (!dirtyRef.current) {
      setForm(emptyVerify(repo.uiVerify));
    }
  }, [repo.name, repo.uiVerify]);

  const patchForm = (patch: Partial<ApiRepoUIVerify>) => {
    dirtyRef.current = true;
    setForm((f) => ({ ...f, ...patch }));
  };

  const isWeb = form.provider === "playwright" || form.platform === "web";

  const handleProviderChange = (nextProvider: string) => {
    const patch: Partial<ApiRepoUIVerify> = { provider: nextProvider };
    if (nextProvider === "playwright" && form.platform !== "web") {
      patch.platform = "web";
    } else if (nextProvider === "maestro" && form.platform === "web") {
      patch.platform = "";
    }
    patchForm(patch);
  };

  const submit = async (off: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      const res = await client.postSetup("repo/verify", {
        repo: repo.name,
        off,
        provider: form.provider,
        platform: form.platform,
        mode: form.mode,
        appId: form.appId,
        url: form.url,
        allowedOrigins: form.allowedOrigins ?? "",
        viewport: form.viewport ?? "",
        device: form.device,
        mcpServer: form.mcpServer,
        build: form.build,
        install: form.install,
        start: form.start,
        readyCheck: form.readyCheck,
        teardown: form.teardown,
        recordVideo: form.recordVideo,
        strictDeviations: form.strictDeviations,
        reproduceBugs: form.reproduceBugs,
        maxVerifyFixes: form.maxVerifyFixes,
        timeout: form.timeout,
        model: form.model,
      });
      dirtyRef.current = false;
      onToast("ok", res.message || `Updated UI verification for ${repo.name}.`);
      onRefresh();
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-3 text-xs" data-testid="drawer-uiverify-tab">
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Provider</span>
          <select
            disabled={busy}
            className="field-input w-full text-xs"
            value={form.provider}
            onChange={(e) => handleProviderChange(e.target.value)}
          >
            <option value="">Off</option>
            <option value="maestro">maestro</option>
            <option value="playwright">playwright</option>
          </select>
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Platform</span>
          <select
            disabled={busy}
            className="field-input w-full text-xs"
            value={form.platform}
            onChange={(e) => patchForm({ platform: e.target.value })}
          >
            <option value="">Select…</option>
            <option value="ios">ios</option>
            <option value="android">android</option>
            <option value="web">web</option>
          </select>
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Mode</span>
          <select
            disabled={busy}
            className="field-input w-full text-xs"
            value={form.mode}
            onChange={(e) => patchForm({ mode: e.target.value })}
          >
            <option value="">Inherit global</option>
            <option value="gate">gate</option>
            <option value="advisory">advisory</option>
            <option value="off">off</option>
          </select>
        </label>
      </div>

      {isWeb ? (
        <div className="space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <label className="space-y-1 sm:col-span-2">
              <span className="font-semibold text-[var(--muted)]">
                Target URL (supports $AGY_TARGET_PORT or :0)
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder="http://127.0.0.1:3000"
                className="field-input w-full font-mono text-xs"
                value={form.url}
                onChange={(e) => patchForm({ url: e.target.value })}
              />
            </label>
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">Viewport (WxH)</span>
              <input
                type="text"
                disabled={busy}
                placeholder="1280x720"
                className="field-input w-full font-mono text-xs"
                value={form.viewport ?? ""}
                onChange={(e) => patchForm({ viewport: e.target.value })}
              />
            </label>
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                Allowed origins (one per line, target URL always allowed)
              </span>
              <textarea
                rows={2}
                disabled={busy}
                placeholder="http://127.0.0.1:4000"
                className="field-input w-full font-mono text-xs"
                value={form.allowedOrigins ?? ""}
                onChange={(e) => patchForm({ allowedOrigins: e.target.value })}
              />
            </label>
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">MCP server override</span>
              <input
                type="text"
                disabled={busy}
                placeholder="Inherit global (playwright)"
                className="field-input w-full font-mono text-xs"
                value={form.mcpServer}
                onChange={(e) => patchForm({ mcpServer: e.target.value })}
              />
            </label>
          </div>
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">App ID (iOS / Android)</span>
            <input
              type="text"
              disabled={busy}
              placeholder="com.example.app"
              className="field-input w-full font-mono text-xs"
              value={form.appId}
              onChange={(e) => patchForm({ appId: e.target.value })}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">Target URL (web)</span>
            <input
              type="text"
              disabled={busy}
              placeholder="http://127.0.0.1:3000"
              className="field-input w-full font-mono text-xs"
              value={form.url}
              onChange={(e) => patchForm({ url: e.target.value })}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">Device name / UDID</span>
            <input
              type="text"
              disabled={busy}
              placeholder="Auto-detect booted device"
              className="field-input w-full font-mono text-xs"
              value={form.device}
              onChange={(e) => patchForm({ device: e.target.value })}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">MCP server override</span>
            <input
              type="text"
              disabled={busy}
              placeholder="Inherit global"
              className="field-input w-full font-mono text-xs"
              value={form.mcpServer}
              onChange={(e) => patchForm({ mcpServer: e.target.value })}
            />
          </label>
        </div>
      )}

      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Max verify fixes (def 1)</span>
          <input
            type="text"
            disabled={busy}
            placeholder="1"
            className="field-input w-full font-mono text-xs"
            value={form.maxVerifyFixes}
            onChange={(e) => patchForm({ maxVerifyFixes: e.target.value })}
          />
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Timeout (e.g. 15m)</span>
          <input
            type="text"
            disabled={busy}
            placeholder="Inherit global"
            className="field-input w-full font-mono text-xs"
            value={form.timeout}
            onChange={(e) => patchForm({ timeout: e.target.value })}
          />
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Record video</span>
          <select
            disabled={busy}
            className="field-input w-full text-xs"
            value={form.recordVideo}
            onChange={(e) => patchForm({ recordVideo: e.target.value })}
          >
            <option value="inherit">Inherit global</option>
            <option value="true">Always record</option>
            <option value="false">Disable recording</option>
          </select>
        </label>
      </div>

      <div className="surface-card p-3 flex items-center justify-between gap-3">
        <div>
          <div className="text-xs font-semibold">Strict deviations</div>
          <p className="text-[11px] text-[var(--muted)] mt-0.5">
            Hold PR as draft whenever any scenario passes with a deviation from the upfront plan.
          </p>
        </div>
        <SetupSwitch
          checked={form.strictDeviations}
          disabled={busy}
          label="Strict deviations"
          onCheckedChange={(on) => patchForm({ strictDeviations: on })}
        />
      </div>

      <div className="surface-card p-3 flex items-center justify-between gap-3">
        <div>
          <div className="text-xs font-semibold">Reproduce bugs before planning</div>
          <p className="text-[11px] text-[var(--muted)] mt-0.5">
            Run a clean base-branch Maestro or Playwright reproduction pass on triaged UI bugs
            before writing a plan, and replay it Red → Green after review.
          </p>
        </div>
        <SetupSwitch
          checked={form.reproduceBugs ?? false}
          disabled={busy}
          label="Reproduce bugs before planning"
          onCheckedChange={(on) => patchForm({ reproduceBugs: on })}
        />
      </div>

      <div className="grid grid-cols-1 gap-2.5">
        {(
          [
            ["build", "Build commands (one argv command per line)"],
            ["install", "Install commands"],
            ["start", isWeb ? "Start commands (run in background, e.g. npx next start -p $AGY_TARGET_PORT)" : "Start commands"],
            ["readyCheck", isWeb ? "Ready-check commands (optional; built-in HTTP probe runs by default)" : "Ready-check commands"],
            ["teardown", "Teardown commands"],
          ] as Array<[keyof ApiRepoUIVerify, string]>
        ).map(([field, label]) => (
          <label key={field} className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">{label}</span>
            <textarea
              rows={2}
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={String(form[field] ?? "")}
              onChange={(e) => patchForm({ [field]: e.target.value } as Partial<ApiRepoUIVerify>)}
            />
          </label>
        ))}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 pt-2 border-t border-[var(--line)]">
        <button
          type="button"
          className="btn btn-sm btn-danger"
          disabled={busy}
          onClick={() => void submit(true)}
        >
          Disable UI Verify
        </button>
        <button
          type="button"
          className="btn btn-sm btn-primary"
          disabled={busy}
          onClick={() => void submit(false)}
        >
          Save UI Verify
        </button>
      </div>
    </div>
  );
}
