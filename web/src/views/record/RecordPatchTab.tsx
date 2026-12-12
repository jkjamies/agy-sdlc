import { useState } from "react";
import { Check, Copy } from "lucide-react";
import type { ApiRecordResponse } from "../../api/types";

interface RecordPatchTabProps {
  data: ApiRecordResponse;
  onToast?: (tone: "ok" | "error", message: string) => void;
}

function diffLineClass(kind: string): string {
  switch (kind) {
    case "add":
      return "diff-line diff-add";
    case "del":
      return "diff-line diff-del";
    case "hunk":
      return "diff-line diff-hunk";
    case "file":
    case "head":
      return "diff-line diff-file";
    default:
      return "diff-line";
  }
}

export function RecordPatchTab({ data, onToast }: RecordPatchTabProps) {
  const { left, patchStats } = data;
  const [copied, setCopied] = useState(false);

  if (!left || (!left.patch && left.patchLines.length === 0)) {
    return (
      <section className="surface-card p-6 text-center text-sm text-[var(--muted)]">
        No patch diff recorded for this run yet.
      </section>
    );
  }

  const handleCopyPath = async () => {
    if (!left.patchAt) return;
    try {
      await navigator.clipboard.writeText(left.patchAt);
      setCopied(true);
      onToast?.("ok", "Copied patch path to clipboard.");
      window.setTimeout(() => setCopied(false), 2000);
    } catch {
      onToast?.("error", "Clipboard access failed.");
    }
  };

  return (
    <section className="surface-card overflow-hidden" data-testid="patch-diff-card">
      <div className="px-4 py-3 border-b border-[var(--line)] bg-[var(--raised)] flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <h3 className="text-sm font-semibold">Patch diff</h3>
          {patchStats?.hasStats ? (
            <div className="flex items-center gap-1.5 text-xs font-mono tabular-nums">
              <span className="pill pill-muted">
                {patchStats.files} file{patchStats.files === 1 ? "" : "s"}
              </span>
              <span className="pill pill-done">+{patchStats.added}</span>
              <span className="pill pill-fail">-{patchStats.deleted}</span>
            </div>
          ) : null}
          {left.patchCut ? <span className="pill pill-need">truncated</span> : null}
        </div>
        {left.patchAt ? (
          <button type="button" className="btn btn-sm" onClick={handleCopyPath}>
            {copied ? (
              <Check className="w-3.5 h-3.5 text-[var(--st-done)]" aria-hidden="true" />
            ) : (
              <Copy className="w-3.5 h-3.5" aria-hidden="true" />
            )}
            {copied ? "Copied" : "Copy patch path"}
          </button>
        ) : null}
      </div>
      {left.patchAt ? (
        <div className="px-4 py-1.5 border-b border-[var(--line)] text-[11px] font-mono text-[var(--faint)] truncate">
          {left.patchAt}
        </div>
      ) : null}
      <div className="max-h-[70vh] overflow-y-auto">
        {left.patchLines.length > 0 ? (
          <pre className="diff-pre py-2">
            {left.patchLines.map((line, idx) => (
              <span key={idx} className={diffLineClass(line.kind)}>
                {line.text || " "}
              </span>
            ))}
          </pre>
        ) : (
          <pre className="diff-pre p-3">{left.patch}</pre>
        )}
      </div>
    </section>
  );
}
