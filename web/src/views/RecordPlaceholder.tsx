import { ArrowLeft, ExternalLink } from "lucide-react";
import type { AppRoute, ParsedBase } from "../router";

interface RecordPlaceholderProps {
  base: ParsedBase;
  id: string;
  onNavigate: (route: AppRoute) => void;
}

export function RecordPlaceholder({ base, id, onNavigate }: RecordPlaceholderProps) {
  const legacyHref = `${base.legacyPrefix}/record/${encodeURIComponent(id)}`;
  return (
    <div className="flex flex-col gap-4">
      <button
        type="button"
        className="btn btn-sm self-start"
        onClick={() => onNavigate({ view: "work" })}
      >
        <ArrowLeft className="w-3.5 h-3.5" aria-hidden="true" />
        Back to work board
      </button>
      <div className="surface-card p-6 flex flex-col gap-3">
        <h1 className="text-lg font-bold m-0 font-mono">{id}</h1>
        <p className="text-sm text-[var(--muted)] m-0">
          The unified record workspace arrives in the next step of the UI migration. You can inspect this record in the current view meanwhile.
        </p>
        <div>
          <a href={legacyHref} className="btn btn-primary btn-sm no-underline">
            Open record page
            <ExternalLink className="w-3.5 h-3.5" aria-hidden="true" />
          </a>
        </div>
      </div>
    </div>
  );
}
