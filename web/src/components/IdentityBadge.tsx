interface IdentityBadgeProps {
  repo: string;
  repoFullName?: string;
  accountOwner?: string;
}

export function IdentityBadge({ repo, repoFullName, accountOwner }: IdentityBadgeProps) {
  const repoText = repoFullName || repo;
  if (!repoText && !accountOwner) return null;
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)]">
      {repoText ? (
        <span className="font-mono px-1.5 py-0.5 rounded bg-[var(--raised)] border border-[var(--line)]">
          {repoText}
        </span>
      ) : null}
      {accountOwner ? (
        <span className="font-mono px-1.5 py-0.5 rounded bg-[var(--raised)] border border-[var(--line)] text-[var(--muted)]">
          @{accountOwner}
        </span>
      ) : null}
    </span>
  );
}
