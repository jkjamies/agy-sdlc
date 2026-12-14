import {
  Check,
  ExternalLink,
  FileText,
  GitPullRequest,
  Pause,
  Play,
  Radio,
  RotateCcw,
  Unlink,
  X,
} from "lucide-react";
import type { ActionKind, ApiRow } from "../api/types";
import { buildHref, type AppRoute, type ParsedBase } from "../router";
import { IdentityBadge } from "./IdentityBadge";
import { StateBadge } from "./StateBadge";

interface RecordRowProps {
  row: ApiRow;
  base: ParsedBase;
  compact?: boolean;
  busyKey: string | null;
  onNavigate: (route: AppRoute) => void;
  onAction: (kind: ActionKind, row: ApiRow) => void;
}

function safeHttps(url: string): string {
  return url.startsWith("https://") ? url : "";
}

export function RecordRow({
  row,
  base,
  compact = false,
  busyKey,
  onNavigate,
  onAction,
}: RecordRowProps) {
  const isBusy = (kind: ActionKind) => busyKey === `${row.id}:${kind}`;
  const anyBusy = busyKey !== null;
  const recordHref = buildHref(base, { view: "record", id: row.id });
  const planHref = buildHref(base, { view: "record", id: row.id, tab: "overview" });
  const liveHref = buildHref(base, { view: "record", id: row.id, tab: "workflow" });
  const ticketUrl = safeHttps(row.ticket.url);
  const prUrl = safeHttps(row.prUrl);

  const secondaryNote = (() => {
    if (row.retryIn) return `retrying in ${row.retryIn}`;
    if (row.liveActive && row.liveText) {
      return [row.liveText, row.liveBudget, row.liveDetail].filter(Boolean).join(" · ");
    }
    if (row.waiting > 0) return `waiting, ${row.waiting} in line`;
    if (row.modelWaiting) return "waiting for model";
    if (compact && (row.state === "merged" || row.state === "closed")) return "";
    return row.reason;
  })();

  const handleLinkClick = (e: React.MouseEvent<HTMLAnchorElement>, route: AppRoute) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    onNavigate(route);
  };

  return (
    <li className="py-3 px-4 flex flex-col gap-2 border-t border-[var(--line)] first:border-t-0">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 flex-1 flex flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2 min-w-0">
            <a
              href={recordHref}
              onClick={(e) => handleLinkClick(e, { view: "record", id: row.id })}
              className="font-semibold text-sm text-[var(--fg)] hover:text-[var(--brand-ink)] no-underline truncate max-w-full"
            >
              <span className="font-mono text-[var(--brand-ink)] mr-1.5">{row.ticket.key || row.id}</span>
              <span>{row.ticket.title || row.id}</span>
            </a>
            <StateBadge
              label={row.displayState}
              stateClass={row.displayStateClass}
              spinning={row.spinning}
            />
            <IdentityBadge
              repo={row.repo}
              repoFullName={row.repoFullName}
              accountOwner={row.accountOwner}
            />
          </div>

          {secondaryNote ? (
            <p className="m-0 text-xs text-[var(--muted)] break-words">
              {secondaryNote}
            </p>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-1.5 shrink-0">
          <span className="text-xs text-[var(--faint)] tabular-nums mr-1" title={row.updated}>
            {row.updatedAgo}
          </span>

          {row.hasPlan ? (
            <a
              href={planHref}
              onClick={(e) => handleLinkClick(e, { view: "record", id: row.id, tab: "overview" })}
              className="btn btn-sm no-underline"
            >
              <FileText className="w-3.5 h-3.5" aria-hidden="true" />
              View plan
            </a>
          ) : null}

          {row.actions.approve ? (
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("approve", row)}
            >
              <Check className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("approve") ? "Approving…" : "Approve"}
            </button>
          ) : null}

          {row.liveActive ? (
            <a
              href={liveHref}
              onClick={(e) => handleLinkClick(e, { view: "record", id: row.id, tab: "workflow" })}
              className="btn btn-sm no-underline"
            >
              <Radio className="w-3.5 h-3.5 text-[var(--st-active)]" aria-hidden="true" />
              Live
            </a>
          ) : null}

          {row.actions.continue ? (
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("continue", row)}
            >
              <Play className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("continue") ? "Continuing…" : "Continue"}
            </button>
          ) : null}

          {row.actions.retryRepro ? (
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("retry-repro", row)}
            >
              <RotateCcw className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("retry-repro") ? "Retrying repro…" : "Retry repro"}
            </button>
          ) : null}

          {row.actions.skipRepro ? (
            <button
              type="button"
              className="btn btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("skip-repro", row)}
            >
              <Play className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("skip-repro") ? "Skipping…" : "Plan without repro"}
            </button>
          ) : null}

          {row.actions.retry ? (
            <button
              type="button"
              className="btn btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("retry", row)}
            >
              <RotateCcw className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("retry") ? "Retrying…" : "Retry"}
            </button>
          ) : null}

          {row.actions.reset && !compact ? (
            <button
              type="button"
              className="btn btn-warn btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("reset", row)}
            >
              <RotateCcw className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("reset") ? "Resetting…" : "Start over"}
            </button>
          ) : null}

          {row.actions.pauseRecord ? (
            <button
              type="button"
              className="btn btn-warn btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("pause-record", row)}
            >
              <Pause className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("pause-record") ? "Pausing…" : "Pause"}
            </button>
          ) : null}

          {row.actions.cancel ? (
            <button
              type="button"
              className="btn btn-danger btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("cancel", row)}
            >
              <X className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("cancel") ? "Cancelling…" : "Cancel"}
            </button>
          ) : null}

          {row.actions.drop ? (
            <button
              type="button"
              className="btn btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("drop", row)}
            >
              <Unlink className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("drop") ? "Dropping…" : "Drop"}
            </button>
          ) : null}

          {row.actions.adopt ? (
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={anyBusy}
              onClick={() => onAction("adopt", row)}
            >
              <GitPullRequest className="w-3.5 h-3.5" aria-hidden="true" />
              {isBusy("adopt") ? "Adopting…" : "Re-adopt"}
            </button>
          ) : null}

          {prUrl ? (
            <a
              href={prUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="btn btn-sm no-underline"
              aria-label={`Open PR #${row.pr} on GitHub (opens in new tab)`}
            >
              <GitPullRequest className="w-3.5 h-3.5" aria-hidden="true" />
              PR #{row.pr}
              <ExternalLink className="w-3 h-3 opacity-70" aria-hidden="true" />
            </a>
          ) : null}

          {ticketUrl ? (
            <a
              href={ticketUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="btn btn-sm no-underline"
              aria-label={`Open ticket ${row.ticket.key} (opens in new tab)`}
            >
              Ticket
              <ExternalLink className="w-3 h-3 opacity-70" aria-hidden="true" />
            </a>
          ) : null}
        </div>
      </div>
    </li>
  );
}
