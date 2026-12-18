import { useEffect, useMemo, useRef, useState } from "react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiVerifierState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface VerifierSectionProps {
  client: ApiClient;
  verifier: ApiVerifierState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

const KNOWN_TOOL_DESCRIPTIONS: Record<string, string> = {
  list_devices: "Discover connected iOS simulators and Android emulators.",
  inspect_screen: "Inspect the live view hierarchy and element states.",
  take_screenshot: "Capture a live screen image for visual checks.",
  run: "Execute inline Maestro YAML gestures, assertions, and - takeScreenshot captures.",
  cheat_sheet: "Look up Maestro YAML command syntax and selectors.",
};

function parseToolList(raw: string): string[] {
  return raw
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function normalizeBareTool(spec: string, server: string): string {
  const idx = spec.indexOf("/");
  if (idx < 0) return spec;
  const srv = spec.slice(0, idx);
  if (srv === server) return spec.slice(idx + 1);
  return spec;
}

function splitVerifierTools(
  verifier: ApiVerifierState,
): { selected: Set<string>; customText: string } {
  const defaults = verifier.defaultTools;
  const defaultSet = new Set(defaults);
  const server = (verifier.mcpServer || verifier.defaultMcpServer || "maestro").trim();
  if (verifier.usingDefaultTools || !verifier.allowedTools.trim()) {
    return { selected: new Set(defaults), customText: "" };
  }
  const parsed = parseToolList(verifier.allowedTools);
  const selected = new Set<string>();
  const custom: string[] = [];
  for (const raw of parsed) {
    const bare = normalizeBareTool(raw, server);
    if (defaultSet.has(bare)) {
      selected.add(bare);
    } else {
      custom.push(raw);
    }
  }
  return { selected, customText: custom.join("\n") };
}

export function VerifierSection({
  client,
  verifier,
  onToast,
  onRefresh,
}: VerifierSectionProps) {
  const initialTools = useMemo(() => splitVerifierTools(verifier), [verifier]);
  const [mcpServer, setMcpServer] = useState(verifier.mcpServer);
  const [defaultMode, setDefaultMode] = useState(verifier.defaultMode || "gate");
  const [recordVideo, setRecordVideo] = useState(verifier.recordVideo);
  const [selectedTools, setSelectedTools] = useState<Set<string>>(initialTools.selected);
  const [customTools, setCustomTools] = useState(initialTools.customText);
  const [maxVideoMb, setMaxVideoMb] = useState(verifier.maxVideoMb);
  const [maxScreenshotMb, setMaxScreenshotMb] = useState(verifier.maxScreenshotMb);
  const [maxScreenshots, setMaxScreenshots] = useState(verifier.maxScreenshots);
  const [defaultTimeout, setDefaultTimeout] = useState(verifier.defaultTimeout);
  const dirtyRef = useRef(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (dirtyRef.current) return;
    const split = splitVerifierTools(verifier);
    setMcpServer(verifier.mcpServer);
    setDefaultMode(verifier.defaultMode || "gate");
    setRecordVideo(verifier.recordVideo);
    setSelectedTools(split.selected);
    setCustomTools(split.customText);
    setMaxVideoMb(verifier.maxVideoMb);
    setMaxScreenshotMb(verifier.maxScreenshotMb);
    setMaxScreenshots(verifier.maxScreenshots);
    setDefaultTimeout(verifier.defaultTimeout);
  }, [verifier]);

  const effectiveServer = (mcpServer || verifier.defaultMcpServer || "maestro").trim();
  const customParsed = parseToolList(customTools);
  const matchesDefaults =
    customParsed.length === 0 &&
    selectedTools.size === verifier.defaultTools.length &&
    verifier.defaultTools.every((t) => selectedTools.has(t));

  const toggleCapability = (tool: string, checked: boolean) => {
    dirtyRef.current = true;
    setSelectedTools((prev) => {
      const next = new Set(prev);
      if (checked) next.add(tool);
      else next.delete(tool);
      return next;
    });
  };

  const saveVerifier = async (resetTools = false) => {
    if (busy) return;
    const orderedBuiltins = verifier.defaultTools.filter((t) => selectedTools.has(t));
    const combined = [...orderedBuiltins, ...customParsed];
    if (!resetTools && combined.length === 0) {
      onToast("error", "Enable at least one verifier MCP capability or add a custom tool.");
      return;
    }
    setBusy(true);
    try {
      const useDefaults = resetTools || (matchesDefaults && verifier.usingDefaultTools);
      const res = await client.postSetup("verifier", {
        mcpServer,
        allowedTools: useDefaults ? "" : combined.join("\n"),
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
            Global driver settings shared across UI verification and bug reproduction flows,
            inherited by repositories unless overridden per repo.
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

          {/* Capability switches aligned with Hydrator MCP allowlist */}
          <div className="rounded-lg border border-[var(--line)] overflow-hidden">
            <div className="px-3.5 py-2.5 bg-[var(--raised)] flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-mono font-semibold">{effectiveServer}</span>
                <span className="pill pill-muted">local verifier capabilities</span>
              </div>
              <div className="flex items-center gap-2">
                <span className="font-mono text-[var(--muted)] tabular-nums">
                  {selectedTools.size}/{verifier.defaultTools.length}
                </span>
                {!matchesDefaults || !verifier.usingDefaultTools ? (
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
            </div>
            <div className="p-3.5 space-y-3 border-t border-[var(--line)]">
              <ul className="space-y-2 list-none m-0 p-0">
                {verifier.defaultTools.map((tool) => (
                  <li key={tool} className="flex items-start gap-2.5">
                    <SetupSwitch
                      checked={selectedTools.has(tool)}
                      disabled={busy}
                      label={`Enable ${effectiveServer}/${tool}`}
                      onCheckedChange={(on) => toggleCapability(tool, on)}
                    />
                    <div className="min-w-0">
                      <div className="font-mono font-medium break-all">{tool}</div>
                      {KNOWN_TOOL_DESCRIPTIONS[tool] ? (
                        <p className="text-[11px] text-[var(--muted)]">
                          {KNOWN_TOOL_DESCRIPTIONS[tool]}
                        </p>
                      ) : null}
                    </div>
                  </li>
                ))}
              </ul>

              <details className="pt-2 border-t border-[var(--line)]" open={customParsed.length > 0}>
                <summary className="cursor-pointer select-none font-semibold text-[var(--muted)]">
                  Additional custom MCP tools{customParsed.length > 0 ? ` (${customParsed.length})` : ""}
                </summary>
                <div className="mt-2 space-y-1">
                  <label htmlFor="verifier-allowed-tools" className="text-[11px] text-[var(--muted)] block">
                    Optional extra tools (one per line or comma-separated, e.g.{" "}
                    <span className="font-mono">server/tool</span>)
                  </label>
                  <textarea
                    id="verifier-allowed-tools"
                    rows={3}
                    disabled={busy}
                    placeholder="custom_tool"
                    className="field-input w-full font-mono text-xs leading-relaxed"
                    value={customTools}
                    onChange={(e) => {
                      dirtyRef.current = true;
                      setCustomTools(e.target.value);
                    }}
                  />
                </div>
              </details>
            </div>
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
