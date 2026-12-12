import { useCallback, useEffect, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { FileCode2, Power, RotateCw, ShieldCheck, Stethoscope, X } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type {
  ApiDoctorCheck,
  ApiDoctorResponse,
  ApiFileView,
  ApiSetupResponse,
} from "../../api/types";

interface SystemSectionProps {
  client: ApiClient;
  setup: ApiSetupResponse;
  initialEdit?: { kind: string; name: string } | null;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

function checkPillClass(status: string): string {
  const s = status.toLowerCase();
  if (s === "ok" || s === "pass") return "pill pill-done";
  if (s === "warn" || s === "warning") return "pill pill-need";
  if (s === "fail" || s === "error") return "pill pill-fail";
  return "pill pill-muted";
}

export function SystemSection({ client, setup, initialEdit, onToast, onRefresh }: SystemSectionProps) {
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [doctorChecks, setDoctorChecks] = useState<ApiDoctorCheck[] | null>(null);

  const [editFile, setEditFile] = useState<ApiFileView | null>(null);
  const [editContent, setEditContent] = useState("");
  const openedInitialEditRef = useRef<string | null>(null);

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

  const handleRunDoctor = async () => {
    if (busyKey) return;
    setBusyKey("doctor");
    try {
      const res = await client.postSetup<ApiDoctorResponse>("doctor", {});
      setDoctorChecks(res.checks ?? []);
      onToast("ok", "Doctor checks completed.");
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusyKey(null);
    }
  };

  const openConfigEditor = useCallback(
    async (kind: string, name = "") => {
      if (busyKey) return;
      setBusyKey(`open:${kind}:${name}`);
      try {
        const res = await client.getSetupFile(kind, name);
        setEditFile(res.file);
        setEditContent(res.file.content);
      } catch (err) {
        onToast("error", err instanceof ApiError ? err.message : String(err));
      } finally {
        setBusyKey(null);
      }
    },
    [busyKey, client, onToast],
  );

  useEffect(() => {
    if (!initialEdit?.kind) return;
    const key = `${initialEdit.kind}:${initialEdit.name}`;
    if (openedInitialEditRef.current === key) return;
    openedInitialEditRef.current = key;
    void openConfigEditor(initialEdit.kind, initialEdit.name);
  }, [initialEdit, openConfigEditor]);

  const handleSaveFile = async () => {
    if (!editFile || busyKey) return;
    const ok = await runAction(
      "save-file",
      "edit",
      { kind: editFile.kind, name: editFile.name, content: editContent },
      `Saved ${editFile.title || editFile.kind}.`,
    );
    if (ok) setEditFile(null);
  };

  return (
    <div className="space-y-5" data-testid="setup-system-section">
      {/* agy permission rules */}
      <section className="surface-card p-4 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <ShieldCheck className="w-4 h-4 text-[var(--st-done)]" aria-hidden="true" />
            <h2 className="text-base font-bold">agy permission rules</h2>
          </div>
          {setup.agy.missing.length > 0 ? (
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={busyKey !== null}
              onClick={() => runAction("agy-rules", "agy", {}, "Added agy permission rules.")}
            >
              Add them
            </button>
          ) : (
            <span className="pill pill-done">All rules present</span>
          )}
        </div>
        {setup.agy.settings ? (
          <p className="text-xs font-mono text-[var(--faint)]">{setup.agy.settings}</p>
        ) : null}
        {setup.agy.problem ? (
          <p className="text-xs text-[var(--st-fail)]">{setup.agy.problem}</p>
        ) : null}
        {setup.agy.missing.length > 0 ? (
          <ul className="list-disc pl-5 text-xs font-mono text-[var(--st-need)] space-y-0.5">
            {setup.agy.missing.map((m, i) => (
              <li key={i}>{m}</li>
            ))}
          </ul>
        ) : null}
      </section>

      {/* Inline Doctor runner */}
      <section className="surface-card p-4 space-y-3" data-testid="doctor-panel">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Stethoscope className="w-4 h-4 text-[var(--st-active)]" aria-hidden="true" />
            <h2 className="text-base font-bold">Doctor</h2>
          </div>
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={busyKey !== null}
            onClick={handleRunDoctor}
          >
            {busyKey === "doctor" ? "Running…" : "Run doctor"}
          </button>
        </div>
        {doctorChecks ? (
          <ul className="space-y-2 list-none m-0 p-0">
            {doctorChecks.map((c, idx) => (
              <li
                key={`${c.name}:${idx}`}
                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 text-xs space-y-1"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <span className={checkPillClass(c.status)}>{c.status}</span>
                  <span className="font-semibold">{c.name}</span>
                </div>
                {c.detail ? <p className="text-[var(--muted)] break-words">{c.detail}</p> : null}
                {c.fix ? (
                  <p className="font-mono text-[11px] text-[var(--brand-ink)] break-words">
                    Fix: {c.fix}
                  </p>
                ) : null}
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-xs text-[var(--muted)]">
            Run local environment, GitHub account, repository, and worker health checks inline.
          </p>
        )}
      </section>

      {/* Raw JSON Config Editor */}
      <section className="surface-card p-4 space-y-3">
        <div className="flex items-center gap-2">
          <FileCode2 className="w-4 h-4 text-[var(--muted)]" aria-hidden="true" />
          <h2 className="text-base font-bold">Raw JSON configuration</h2>
        </div>
        <p className="text-xs text-[var(--muted)]">
          Files are schema-validated and secret-scanned before writing to disk.
        </p>
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            className="btn btn-sm"
            disabled={busyKey !== null}
            onClick={() => openConfigEditor("orchestrator")}
          >
            Edit orchestrator.json
          </button>
          <button
            type="button"
            className="btn btn-sm"
            disabled={busyKey !== null}
            onClick={() => openConfigEditor("app")}
          >
            Edit github-app.json
          </button>
          {setup.accounts.map((a) => (
            <button
              key={a.id}
              type="button"
              className="btn btn-sm"
              disabled={busyKey !== null}
              onClick={() => openConfigEditor("account", a.id)}
            >
              Edit account/{a.id}.json
            </button>
          ))}
        </div>
      </section>

      {/* Restart / Stop */}
      <section className="surface-card p-4 space-y-3">
        <h2 className="text-base font-bold">Orchestrator lifecycle</h2>
        <p className="text-xs text-[var(--muted)]">
          {setup.restart
            ? "Restart or stop the local orchestrator process cleanly."
            : "Stop the local orchestrator process cleanly."}
        </p>
        <div className="flex flex-wrap gap-2">
          {setup.restart ? (
            <button
              type="button"
              className="btn btn-sm btn-warn"
              disabled={busyKey !== null}
              onClick={() => runAction("restart", "restart", {}, "Restarting orchestrator…")}
            >
              <RotateCw className="w-3.5 h-3.5" aria-hidden="true" />
              Restart
            </button>
          ) : null}
          <button
            type="button"
            className="btn btn-sm btn-danger"
            disabled={busyKey !== null}
            onClick={() => runAction("stop", "stop", {}, "Stopping orchestrator…")}
          >
            <Power className="w-3.5 h-3.5" aria-hidden="true" />
            Stop
          </button>
        </div>
      </section>

      {/* Config File Editor Modal */}
      <Dialog.Root
        open={editFile !== null}
        onOpenChange={(open) => {
          if (!open) setEditFile(null);
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content dialog-wide space-y-3">
            {editFile ? (
              <>
                <div className="flex items-center justify-between gap-2">
                  <Dialog.Title className="text-base font-bold font-mono">
                    {editFile.title || `${editFile.kind}${editFile.name ? `/${editFile.name}` : ""}`}
                  </Dialog.Title>
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm" aria-label="Close">
                      <X className="w-4 h-4" aria-hidden="true" />
                    </button>
                  </Dialog.Close>
                </div>
                <Dialog.Description className="text-xs font-mono text-[var(--faint)] truncate">
                  {editFile.path}
                </Dialog.Description>
                <textarea
                  aria-label="JSON configuration content"
                  rows={16}
                  disabled={busyKey === "save-file"}
                  className="field-input w-full font-mono text-xs leading-relaxed"
                  value={editContent}
                  onChange={(e) => setEditContent(e.target.value)}
                />
                <div className="flex justify-end gap-2">
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm">
                      Cancel
                    </button>
                  </Dialog.Close>
                  <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    disabled={busyKey !== null}
                    onClick={handleSaveFile}
                  >
                    Validate &amp; save
                  </button>
                </div>
              </>
            ) : null}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </div>
  );
}
