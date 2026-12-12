import { useEffect, useRef, useState } from "react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiVerifierState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface VerifierSectionProps {
  client: ApiClient;
  verifier: ApiVerifierState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

export function VerifierSection({
  client,
  verifier,
  onToast,
  onRefresh,
}: VerifierSectionProps) {
  const [mcpServer, setMcpServer] = useState(verifier.mcpServer);
  const [defaultMode, setDefaultMode] = useState(verifier.defaultMode || "gate");
  const [recordVideo, setRecordVideo] = useState(verifier.recordVideo);
  const [allowedTools, setAllowedTools] = useState(verifier.allowedTools);
  const [maxVideoMb, setMaxVideoMb] = useState(verifier.maxVideoMb);
  const [maxScreenshotMb, setMaxScreenshotMb] = useState(verifier.maxScreenshotMb);
  const [maxScreenshots, setMaxScreenshots] = useState(verifier.maxScreenshots);
  const [defaultTimeout, setDefaultTimeout] = useState(verifier.defaultTimeout);
  const dirtyRef = useRef(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (dirtyRef.current) return;
    setMcpServer(verifier.mcpServer);
    setDefaultMode(verifier.defaultMode || "gate");
    setRecordVideo(verifier.recordVideo);
    setAllowedTools(verifier.allowedTools);
    setMaxVideoMb(verifier.maxVideoMb);
    setMaxScreenshotMb(verifier.maxScreenshotMb);
    setMaxScreenshots(verifier.maxScreenshots);
    setDefaultTimeout(verifier.defaultTimeout);
  }, [verifier]);

  const saveVerifier = async (resetTools = false) => {
    if (busy) return;
    setBusy(true);
    try {
      const res = await client.postSetup("verifier", {
        mcpServer,
        allowedTools: resetTools ? "" : allowedTools,
        defaultTools: resetTools,
        recordVideo,
        defaultMode,
        maxVideoMb,
        maxScreenshotMb,
        maxScreenshots,
        defaultTimeout,
      });
      onToast("ok", res.message || "Saved UI verifier settings.");
      dirtyRef.current = false;
      onRefresh();
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="space-y-5" data-testid="setup-verifier-section">
      <section className="surface-card p-4 space-y-4">
        <div>
          <h2 className="text-base font-bold">UI Verifier &amp; Maestro MCP</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Global driver settings shared across UI verification flows and inherited by repositories
            unless overridden per repo.
          </p>
        </div>

        <form
          onSubmit={(e) => {
            e.preventDefault();
            void saveVerifier(false);
          }}
          className="space-y-4 text-xs"
        >
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                MCP server (default: {verifier.defaultMcpServer || "maestro"})
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder={verifier.defaultMcpServer || "maestro"}
                className="field-input w-full font-mono text-xs"
                value={mcpServer}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setMcpServer(e.target.value);
                }}
              />
            </label>

            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">Default enforcement mode</span>
              <select
                disabled={busy}
                className="field-input w-full text-xs"
                value={defaultMode}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setDefaultMode(e.target.value);
                }}
              >
                <option value="gate">gate (1 fix round then hold draft)</option>
                <option value="advisory">advisory (record verdict without blocking)</option>
                <option value="off">off</option>
              </select>
            </label>
          </div>

          <div className="surface-card p-3.5 flex items-center justify-between gap-3">
            <div>
              <div className="text-xs font-semibold">Record screen video by default</div>
              <p className="text-[11px] text-[var(--muted)] mt-0.5">
                Capture harness-owned MP4 recordings locally via simctl / adb screenrecord (kept on
                this dashboard only).
              </p>
            </div>
            <SetupSwitch
              checked={recordVideo}
              disabled={busy}
              label="Record screen video by default"
              onCheckedChange={(on) => {
                dirtyRef.current = true;
                setRecordVideo(on);
              }}
            />
          </div>

          <div className="space-y-1">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label htmlFor="verifier-allowed-tools" className="font-semibold text-[var(--muted)]">
                Allowed MCP tools (one per line or comma-separated; leave blank for safe local defaults)
              </label>
              {!verifier.usingDefaultTools ? (
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busy}
                  onClick={() => void saveVerifier(true)}
                >
                  Reset to default tools
                </button>
              ) : null}
            </div>
            <textarea
              id="verifier-allowed-tools"
              rows={4}
              disabled={busy}
              placeholder={verifier.defaultTools.join("\n")}
              className="field-input w-full font-mono text-xs leading-relaxed"
              value={allowedTools}
              onChange={(e) => {
                dirtyRef.current = true;
                setAllowedTools(e.target.value);
              }}
            />
            <p className="text-[11px] text-[var(--faint)]">
              Built-in local defaults: <span className="font-mono">{verifier.defaultTools.join(", ")}</span>
            </p>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-4 gap-3">
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                Max video MB (def {verifier.defaultMaxVideoMb})
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder={String(verifier.defaultMaxVideoMb)}
                className="field-input w-full font-mono text-xs"
                value={maxVideoMb}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setMaxVideoMb(e.target.value);
                }}
              />
            </label>
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                Max shot MB (def {verifier.defaultMaxShotMb})
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder={String(verifier.defaultMaxShotMb)}
                className="field-input w-full font-mono text-xs"
                value={maxScreenshotMb}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setMaxScreenshotMb(e.target.value);
                }}
              />
            </label>
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                Max shots (def {verifier.defaultMaxShots})
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder={String(verifier.defaultMaxShots)}
                className="field-input w-full font-mono text-xs"
                value={maxScreenshots}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setMaxScreenshots(e.target.value);
                }}
              />
            </label>
            <label className="space-y-1">
              <span className="font-semibold text-[var(--muted)]">
                Timeout (def {verifier.defaultTimeoutLabel})
              </span>
              <input
                type="text"
                disabled={busy}
                placeholder={verifier.defaultTimeoutLabel}
                className="field-input w-full font-mono text-xs"
                value={defaultTimeout}
                onChange={(e) => {
                  dirtyRef.current = true;
                  setDefaultTimeout(e.target.value);
                }}
              />
            </label>
          </div>

          <div className="flex justify-end">
            <button type="submit" className="btn btn-sm btn-primary" disabled={busy}>
              Save verifier settings
            </button>
          </div>
        </form>
      </section>
    </div>
  );
}
