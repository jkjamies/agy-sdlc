import { ExternalLink, Settings } from "lucide-react";
import type { ParsedBase } from "../router";

interface SetupPlaceholderProps {
  base: ParsedBase;
}

export function SetupPlaceholder({ base }: SetupPlaceholderProps) {
  const legacyHref = `${base.legacyPrefix}/setup`;
  return (
    <div className="surface-card p-6 flex flex-col gap-3 max-w-2xl">
      <h1 className="text-lg font-bold m-0 flex items-center gap-2">
        <Settings className="w-5 h-5 text-[var(--brand-ink)]" aria-hidden="true" />
        Setup
      </h1>
      <p className="text-sm text-[var(--muted)] m-0">
        The tabbed multi-account Setup workspace arrives in the final step of the UI migration. All Setup actions remain available on the current Setup page.
      </p>
      <div>
        <a href={legacyHref} className="btn btn-primary btn-sm no-underline">
          Open Setup page
          <ExternalLink className="w-3.5 h-3.5" aria-hidden="true" />
        </a>
      </div>
    </div>
  );
}
