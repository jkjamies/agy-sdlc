import { useEffect, useMemo, useRef, useState } from "react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiVerifierProviderState, ApiVerifierState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface VerifierSectionProps {
  client: ApiClient;
  verifier: ApiVerifierState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

const KNOWN_TOOL_DESCRIPTIONS: Record<string, string> = {
  // Maestro (iOS / Android)
  list_devices: "Discover connected iOS simulators and Android emulators.",
  inspect_screen: "Inspect the live view hierarchy and element states.",
  take_screenshot: "Capture a live screen image for visual checks.",
  run: "Execute inline Maestro YAML gestures, assertions, and - takeScreenshot captures.",
  cheat_sheet: "Look up Maestro YAML command syntax and selectors.",
  // Playwright (Web)
  browser_navigate: "Navigate to a target web URL within allowed origins.",
  browser_navigate_back: "Navigate back in browser history.",
  browser_snapshot: "Capture the structured accessibility tree for semantic locators.",
  browser_take_screenshot: "Save a PNG screenshot of the live web page for visual checks.",
  browser_click: "Click an element by accessibility role or ref.",
  browser_type: "Type text into an input element.",
  browser_fill_form: "Fill multiple form inputs in a single action.",
  browser_press_key: "Send keyboard keys (Enter, Escape, Tab, shortcuts).",
  browser_select_option: "Select an option in a dropdown menu.",
  browser_hover: "Hover over an element to inspect tooltips or menus.",
  browser_wait_for: "Wait for text or UI state transitions to settle.",
  browser_console_messages: "Inspect browser console errors and warnings.",
  browser_network_requests: "Inspect network requests and detect 4xx/5xx API errors.",
  browser_resize: "Resize the browser viewport for responsive checks.",
  browser_tabs: "Inspect or switch open browser tabs.",
  browser_handle_dialog: "Accept or dismiss browser alert, confirm, and prompt dialogs.",
  browser_drag: "Drag an element onto another element.",
  browser_start_video: "Start recording a VP9 .webm video of the Playwright browser session (requires --caps=devtools).",
  browser_stop_video: "Stop and finalize the active Playwright browser video recording.",
  browser_close: "Close the browser session cleanly when verification finishes.",
};

interface ProviderDraft {
  name: string;
  label: string;
  mcpServer: string;
  defaultMcpServer: string;
  defaultTools: string[];
  usingDefaultTools: boolean;
  selectedTools: Set<string>;
  customTools: string;
}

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

function splitProviderTools(
  spec: ApiVerifierProviderState,
): { selected: Set<string>; customText: string } {
  const defaults = spec.defaultTools;
  const defaultSet = new Set(defaults);
  const server = (spec.mcpServer || spec.defaultMcpServer || spec.name).trim();
  if (spec.usingDefaultTools || !spec.allowedTools.trim()) {
    return { selected: new Set(defaults), customText: "" };
  }
  const parsed = parseToolList(spec.allowedTools);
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

function buildProviderDrafts(verifier: ApiVerifierState): Record<string, ProviderDraft> {
  const specs: ApiVerifierProviderState[] = [];
  if (verifier.providers && Object.keys(verifier.providers).length > 0) {
    const order = ["maestro", "playwright"];
    for (const key of order) {
      if (verifier.providers[key]) specs.push(verifier.providers[key]);
    }
    for (const [key, val] of Object.entries(verifier.providers)) {
      if (!order.includes(key)) specs.push(val);
    }
  } else {
    specs.push({
      name: "maestro",
      label: "Maestro (iOS / Android)",
      mcpServer: verifier.mcpServer,
      defaultMcpServer: verifier.defaultMcpServer || "maestro",
      allowedTools: verifier.allowedTools,
      defaultTools: verifier.defaultTools,
      usingDefaultTools: verifier.usingDefaultTools,
    });
  }

  const out: Record<string, ProviderDraft> = {};
  for (const spec of specs) {
    const split = splitProviderTools(spec);
    out[spec.name] = {
      name: spec.name,
      label: spec.label || spec.name,
      mcpServer: spec.mcpServer,
      defaultMcpServer: spec.defaultMcpServer || spec.name,
      defaultTools: spec.defaultTools,
      usingDefaultTools: spec.usingDefaultTools,
      selectedTools: split.selected,
      customTools: split.customText,
    };
  }
  return out;
}

export function VerifierSection({
  client,
  verifier,
  onToast,
  onRefresh,
}: VerifierSectionProps) {
  const initialDrafts = useMemo(() => buildProviderDrafts(verifier), [verifier]);
  const [providers, setProviders] = useState<Record<string, ProviderDraft>>(initialDrafts);
  const [defaultMode, setDefaultMode] = useState(verifier.defaultMode || "gate");
  const [recordVideo, setRecordVideo] = useState(verifier.recordVideo);
  const [maxVideoMb, setMaxVideoMb] = useState(verifier.maxVideoMb);
  const [maxScreenshotMb, setMaxScreenshotMb] = useState(verifier.maxScreenshotMb);
  const [maxScreenshots, setMaxScreenshots] = useState(verifier.maxScreenshots);
  const [defaultTimeout, setDefaultTimeout] = useState(verifier.defaultTimeout);
  const dirtyRef = useRef(false);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (dirtyRef.current) return;
    setProviders(buildProviderDrafts(verifier));
    setDefaultMode(verifier.defaultMode || "gate");
    setRecordVideo(verifier.recordVideo);
    setMaxVideoMb(verifier.maxVideoMb);
    setMaxScreenshotMb(verifier.maxScreenshotMb);
    setMaxScreenshots(verifier.maxScreenshots);
    setDefaultTimeout(verifier.defaultTimeout);
  }, [verifier]);

  const providerList = Object.values(providers);

  const patchProvider = (name: string, patch: Partial<ProviderDraft>) => {
    dirtyRef.current = true;
    setProviders((prev) => {
      const cur = prev[name];
      if (!cur) return prev;
      return { ...prev, [name]: { ...cur, ...patch } };
    });
  };

  const toggleCapability = (providerName: string, tool: string, checked: boolean) => {
    dirtyRef.current = true;
    setProviders((prev) => {
      const cur = prev[providerName];
      if (!cur) return prev;
      const next = new Set(cur.selectedTools);
      if (checked) next.add(tool);
      else next.delete(tool);
      return { ...prev, [providerName]: { ...cur, selectedTools: next } };
    });
  };

  const saveVerifier = async (resetProvider?: string) => {
    if (busy) return;
    const payloadProviders: Record<
      string,
      { mcpServer: string; allowedTools: string; defaultTools: boolean }
    > = {};

    for (const draft of providerList) {
      const resetThis = resetProvider === draft.name;
      const customParsed = parseToolList(draft.customTools);
      const orderedBuiltins = draft.defaultTools.filter((t) => draft.selectedTools.has(t));
      const combined = [...orderedBuiltins, ...customParsed];
      if (!resetThis && combined.length === 0) {
        onToast("error", "Enable at least one verifier MCP capability or add a custom tool.");
        return;
      }
      const matchesDefaults =
        customParsed.length === 0 &&
        draft.selectedTools.size === draft.defaultTools.length &&
        draft.defaultTools.every((t) => draft.selectedTools.has(t));
      const useDefaults = resetThis || (matchesDefaults && draft.usingDefaultTools);
      payloadProviders[draft.name] = {
        mcpServer: draft.mcpServer,
        allowedTools: useDefaults ? "" : combined.join("\n"),
        defaultTools: resetThis,
      };
    }

    const maestroPayload = payloadProviders.maestro ?? {
      mcpServer: verifier.mcpServer,
      allowedTools: verifier.allowedTools,
      defaultTools: resetProvider === "maestro",
    };

    setBusy(true);
    try {
      const res = await client.postSetup("verifier", {
        mcpServer: maestroPayload.mcpServer,
        allowedTools: maestroPayload.allowedTools,
        defaultTools: maestroPayload.defaultTools,
        providers: verifier.providers ? payloadProviders : undefined,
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
          <h2 className="text-base font-bold">UI Verifier &amp; MCP Drivers</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Global driver settings for Maestro (iOS / Android) and Playwright (Web), shared across
            post-edit verification and pre-planning bug reproduction unless overridden per repo.
          </p>
        </div>

        <form
          onSubmit={(e) => {
            e.preventDefault();
            void saveVerifier();
          }}
          className="space-y-4 text-xs"
        >
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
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

            <div className="surface-card p-3 flex items-center justify-between gap-3">
              <div>
                <div className="text-xs font-semibold">Record screen video by default</div>
                <p className="text-[11px] text-[var(--muted)] mt-0.5">
                  Mobile simctl / adb MP4 recordings (local dashboard only).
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
          </div>

          {/* Per-provider MCP server & capability allowlists */}
          <div className="space-y-4">
            {providerList.map((draft) => {
              const effectiveServer = (draft.mcpServer || draft.defaultMcpServer || draft.name).trim();
              const customParsed = parseToolList(draft.customTools);
              const matchesDefaults =
                customParsed.length === 0 &&
                draft.selectedTools.size === draft.defaultTools.length &&
                draft.defaultTools.every((t) => draft.selectedTools.has(t));
              const customInputId = `verifier-allowed-tools-${draft.name}`;

              return (
                <div
                  key={draft.name}
                  className="rounded-lg border border-[var(--line)] overflow-hidden"
                  data-testid={`verifier-provider-${draft.name}`}
                >
                  <div className="px-3.5 py-2.5 bg-[var(--raised)] flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold">{draft.label}</span>
                      <span className="font-mono text-[11px] pill pill-muted">{effectiveServer}</span>
                    </div>
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-[var(--muted)] tabular-nums">
                        {draft.selectedTools.size}/{draft.defaultTools.length}
                      </span>
                      {!matchesDefaults || !draft.usingDefaultTools ? (
                        <button
                          type="button"
                          className="btn btn-sm"
                          disabled={busy}
                          onClick={() => void saveVerifier(draft.name)}
                        >
                          Reset {draft.name} defaults
                        </button>
                      ) : null}
                    </div>
                  </div>

                  <div className="p-3.5 space-y-3 border-t border-[var(--line)]">
                    <label className="space-y-1 block">
                      <span className="font-semibold text-[var(--muted)]">
                        MCP server (default: {draft.defaultMcpServer})
                      </span>
                      <input
                        type="text"
                        disabled={busy}
                        placeholder={draft.defaultMcpServer}
                        className="field-input w-full sm:max-w-sm font-mono text-xs"
                        value={draft.mcpServer}
                        onChange={(e) => patchProvider(draft.name, { mcpServer: e.target.value })}
                      />
                    </label>

                    <ul className="space-y-2 list-none m-0 p-0">
                      {draft.defaultTools.map((tool) => (
                        <li key={tool} className="flex items-start gap-2.5">
                          <SetupSwitch
                            checked={draft.selectedTools.has(tool)}
                            disabled={busy}
                            label={`Enable ${effectiveServer}/${tool}`}
                            onCheckedChange={(on) => toggleCapability(draft.name, tool, on)}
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
                        <label htmlFor={customInputId} className="text-[11px] text-[var(--muted)] block">
                          Optional extra tools (one per line or comma-separated, e.g.{" "}
                          <span className="font-mono">server/tool</span>)
                        </label>
                        <textarea
                          id={customInputId}
                          rows={2}
                          disabled={busy}
                          placeholder="custom_tool"
                          className="field-input w-full font-mono text-xs leading-relaxed"
                          value={draft.customTools}
                          onChange={(e) => patchProvider(draft.name, { customTools: e.target.value })}
                        />
                      </div>
                    </details>
                  </div>
                </div>
              );
            })}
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
