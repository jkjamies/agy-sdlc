import {
  Check,
  CircleAlert,
  GitPullRequest,
  Hand,
  Loader2,
  XCircle,
} from "lucide-react";

interface StateBadgeProps {
  label: string;
  stateClass: string;
  spinning?: boolean;
}

function toneClass(cls: string): string {
  switch (cls) {
    case "ready-to-merge":
    case "merged":
    case "ok":
      return "pill-done";
    case "running":
    case "reproducing":
    case "fixing":
    case "queued":
    case "found":
    case "triaged":
    case "planned":
    case "verified":
    case "waiting-review":
    case "published":
      return "pill-active";
    case "approval":
    case "waiting":
    case "unbacked-threads":
    case "new-comment":
    case "warn":
      return "pill-need";
    case "changes-requested":
    case "declined":
    case "fail":
      return "pill-fail";
    default:
      return "pill-muted";
  }
}

export function StateBadge({ label, stateClass, spinning }: StateBadgeProps) {
  const tone = toneClass(stateClass);
  return (
    <span className={`pill ${tone}`} data-state-class={stateClass}>
      {spinning ? (
        <Loader2 className="w-3.5 h-3.5 spin-icon" aria-hidden="true" />
      ) : tone === "pill-done" ? (
        <Check className="w-3.5 h-3.5" aria-hidden="true" />
      ) : tone === "pill-fail" ? (
        <XCircle className="w-3.5 h-3.5" aria-hidden="true" />
      ) : stateClass === "approval" || stateClass === "waiting" ? (
        <Hand className="w-3.5 h-3.5" aria-hidden="true" />
      ) : tone === "pill-need" ? (
        <CircleAlert className="w-3.5 h-3.5" aria-hidden="true" />
      ) : stateClass === "waiting-review" || stateClass === "published" || stateClass === "draft" ? (
        <GitPullRequest className="w-3.5 h-3.5" aria-hidden="true" />
      ) : null}
      <span>{label}</span>
    </span>
  );
}
