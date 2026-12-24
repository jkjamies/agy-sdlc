import { useEffect, useMemo, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import * as Tabs from "@radix-ui/react-tabs";
import { RefreshCw, Search, Settings2, Star, X } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiGitHubAccount, ApiRepoState, ApiSetupResponse } from "../../api/types";
import { RepoUIVerifyTab } from "./RepoUIVerifyTab";
import { SetupSwitch } from "./SetupSwitch";

const NEEDS_ACCOUNT_FILTER = "_needs-account";

interface ReposSectionProps {
  client: ApiClient;
  setup: ApiSetupResponse;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

type RepoViewFilter = "setup" | "starred" | "all";

interface RepoDraft {
  account: string;
  base: string;
  model: string;
  maxCheckFixes: string;
  minorThreshold: string;
  maxTokens: string;
  maxDuration: string;
  spendTokens: string;
  spendReviews: string;
}

function draftFromRepo(r: ApiRepoState): RepoDraft {
  return {
    account: r.account,
    base: r.base,
    model: r.model,
    maxCheckFixes: r.maxCheckFixes,
    minorThreshold: r.minorThreshold,
    maxTokens: r.maxTokens,
    maxDuration: r.maxDuration,
    spendTokens: r.spendTokens,
    spendReviews: r.spendReviews,
  };
}

type ReviewProvider = "coderabbit" | "agy" | "off";

type RepoDrawerTab = "general" | "review" | "limits" | "uiverify";

type RepoTogglePatch = Partial<
  Pick<
    ApiRepoState,
    | "starred"
    | "tickets"
    | "reviewProvider"
    | "codeRabbitOff"
    | "codeRabbitDeepOff"
    | "codeRabbitPrOff"
    | "codeRabbitMinSeverity"
    | "codeRabbitVerify"
  >
>;

function effectiveReviewProvider(repo: ApiRepoState): ReviewProvider {
  const raw = (repo.reviewProvider ?? "").trim().toLowerCase();
  if (raw === "agy" || raw === "off" || raw === "coderabbit") return raw;
  return repo.codeRabbitOff ? "off" : "coderabbit";
}

function reviewChipMeta(provider: ReviewProvider): { label: string; className: string } {
  switch (provider) {
    case "agy":
      return { label: "Review: AGY", className: "pill pill-brand" };
    case "off":
      return { label: "Review: Off", className: "pill pill-need" };
    default:
      return { label: "Review: CodeRabbit", className: "pill pill-done" };
  }
}

function accountPillText(repo: ApiRepoState, accountById: Map<string, ApiGitHubAccount>): string {
  const acct = repo.account ? accountById.get(repo.account) : undefined;
  const owner = repo.accountOwner || acct?.owner || "";
  const mode = acct?.authMode === "token" ? "PAT" : acct ? "App" : "";
  if (owner && mode) return `@${owner} · ${mode}`;
  if (owner) return `@${owner}`;
  if (repo.account) return repo.account;
  return "";
}

export function ReposSection({ client, setup, onToast, onRefresh }: ReposSectionProps) {
  const [view, setView] = useState<RepoViewFilter>(() =>
    setup.repoCounts.setUp > 0 ? "setup" : "all",
  );
  const [accountFilter, setAccountFilter] = useState<string>("");
  const [query, setQuery] = useState("");
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [bindSelections, setBindSelections] = useState<Record<string, string>>({});

  const [drawerRepoName, setDrawerRepoName] = useState<string | null>(null);
  const [drawerTab, setDrawerTab] = useState<RepoDrawerTab>("general");
  const [draft, setDraft] = useState<RepoDraft | null>(null);
  const drawerSessionRef = useRef(0);
  const [toggleOverrides, setToggleOverrides] = useState<Record<string, RepoTogglePatch>>({});

  useEffect(() => {
    setToggleOverrides({});
  }, [setup.repos]);

  const effectiveRepos = useMemo(
    () =>
      setup.repos.map((r) => {
        const ov = toggleOverrides[r.name];
        return ov ? { ...r, ...ov } : r;
      }),
    [setup.repos, toggleOverrides],
  );

  const accountById = useMemo(() => {
    const m = new Map<string, ApiGitHubAccount>();
    for (const a of setup.accounts) m.set(a.id, a);
    return m;
  }, [setup.accounts]);

  const accountCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const r of setup.repos) {
      if (r.account) counts.set(r.account, (counts.get(r.account) ?? 0) + 1);
    }
    return counts;
  }, [setup.repos]);

  const filteredRepos = useMemo(() => {
    const q = query.trim().toLowerCase();
    return effectiveRepos.filter((r) => {
      if (view === "setup" && !r.setUp) return false;
      if (view === "starred" && !r.starred) return false;
      if (accountFilter === NEEDS_ACCOUNT_FILTER) {
        if (!r.needsAccount && !r.ambiguous && r.account !== "") return false;
      } else if (accountFilter && r.account !== accountFilter) {
        return false;
      }
      if (q) {
        const hay = `${r.name} ${r.fullName} ${r.cloneUrl} ${r.account} ${r.accountOwner}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [effectiveRepos, view, accountFilter, query]);

  const drawerRepo = useMemo(
    () => (drawerRepoName ? effectiveRepos.find((r) => r.name === drawerRepoName) ?? null : null),
    [effectiveRepos, drawerRepoName],
  );

  const runAction = async (
    key: string,
    action: string,
    body: unknown,
    fallbackMsg: string,
    repoOverride?: {
      repo: string;
      patch: RepoTogglePatch;
    },
  ) => {
    if (busyKey) return;
    setBusyKey(key);
    try {
      const res = await client.postSetup(action, body);
      if (repoOverride) {
        setToggleOverrides((prev) => ({
          ...prev,
          [repoOverride.repo]: { ...prev[repoOverride.repo], ...repoOverride.patch },
        }));
      }
      onToast("ok", res.message || fallbackMsg);
      onRefresh();
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusyKey(null);
    }
  };

  const openDrawer = (repo: ApiRepoState, initialTab: RepoDrawerTab = "general") => {
    drawerSessionRef.current += 1;
    setDrawerRepoName(repo.name);
    setDrawerTab(initialTab);
    setDraft(draftFromRepo(repo));
  };

  const handleSaveDrawer = async () => {
    if (!drawerRepo || !draft || busyKey) return;
    const session = drawerSessionRef.current;
    setBusyKey(`save:${drawerRepo.name}`);
    try {
      const res = await client.postSetup("repo", {
        repo: drawerRepo.name,
        account: draft.account,
        base: draft.base,
        model: draft.model,
        maxCheckFixes: draft.maxCheckFixes,
        minorThreshold: draft.minorThreshold,
        maxTokens: draft.maxTokens,
        maxDuration: draft.maxDuration,
        spendTokens: draft.spendTokens,
        spendReviews: draft.spendReviews,
      });
      onToast("ok", res.message || `Saved ${drawerRepo.name}.`);
      onRefresh();
      if (drawerSessionRef.current === session) {
        setDrawerRepoName(null);
      }
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusyKey(null);
    }
  };

  return (
    <div className="space-y-4" data-testid="setup-repos-section">
      {/* Toolbar */}
      <div className="surface-card p-3.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="inline-flex rounded-lg border border-[var(--line-strong)] overflow-hidden">
            {(
              [
                ["setup", `Set up (${setup.repoCounts.setUp})`],
                ["starred", `Starred (${setup.repoCounts.starred})`],
                ["all", `All (${setup.repoCounts.total})`],
              ] as Array<[RepoViewFilter, string]>
            ).map(([k, label]) => (
              <button
                key={k}
                type="button"
                onClick={() => setView(k)}
                className={
                  view === k
                    ? "px-3 py-1.5 text-xs font-semibold bg-[var(--brand)] text-[var(--brand-fg)] cursor-pointer"
                    : "px-3 py-1.5 text-xs font-medium bg-[var(--raised)] text-[var(--muted)] hover:text-[var(--fg)] cursor-pointer"
                }
              >
                {label}
              </button>
            ))}
          </div>

          <select
            aria-label="Filter by GitHub account"
            className="field-input py-1.5 px-2.5 text-xs"
            value={accountFilter}
            onChange={(e) => setAccountFilter(e.target.value)}
          >
            <option value="">All accounts ({setup.repoCounts.total})</option>
            {setup.accounts.map((a) => {
              const mode = a.authMode === "token" ? "PAT" : "App";
              const owner = a.owner ? ` · @${a.owner}` : "";
              const cnt = accountCounts.get(a.id) ?? 0;
              return (
                <option key={a.id} value={a.id}>
                  {`${a.id}${owner} (${mode}) · ${cnt}`}
                </option>
              );
            })}
            <option value={NEEDS_ACCOUNT_FILTER}>
              Needs account ({setup.repoCounts.needsAccount})
            </option>
          </select>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div className="relative">
            <Search
              className="w-3.5 h-3.5 text-[var(--faint)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none"
              aria-hidden="true"
            />
            <input
              type="search"
              aria-label="Search repositories"
              placeholder="Filter repos…"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              className="field-input py-1.5 pl-8 pr-2.5 text-xs w-48"
            />
          </div>
          <button
            type="button"
            className="btn btn-sm"
            disabled={busyKey !== null}
            onClick={() => runAction("sync-all", "accounts/sync-all", {}, "Synced all accounts.")}
          >
            <RefreshCw
              className={`w-3.5 h-3.5 ${busyKey === "sync-all" ? "spin-icon" : ""}`}
              aria-hidden="true"
            />
            Sync all
          </button>
        </div>
      </div>

      {/* Repo List */}
      {filteredRepos.length === 0 ? (
        <div className="surface-card p-6 text-center text-sm text-[var(--muted)]">
          No repositories match the current filter.
        </div>
      ) : (
        <ul className="space-y-2 list-none m-0 p-0">
          {filteredRepos.map((repo) => {
            const needsAcct = repo.needsAccount || repo.ambiguous || !repo.account;
            const acctPill = accountPillText(repo, accountById);
            const selectedBind = bindSelections[repo.name] ?? "";
            return (
              <li
                key={repo.name}
                data-repo-name={repo.name}
                className={
                  needsAcct
                    ? "needs-card p-3.5 flex flex-wrap items-center justify-between gap-3"
                    : "surface-card p-3.5 flex flex-wrap items-center justify-between gap-3"
                }
              >
                <div className="flex items-start gap-2.5 min-w-0 flex-1">
                  <button
                    type="button"
                    aria-label={repo.starred ? `Unstar ${repo.name}` : `Star ${repo.name}`}
                    disabled={busyKey !== null}
                    onClick={() =>
                      runAction(
                        `star:${repo.name}`,
                        "star",
                        { repo: repo.name, on: !repo.starred },
                        repo.starred ? `Unstarred ${repo.name}.` : `Starred ${repo.name}.`,
                        { repo: repo.name, patch: { starred: !repo.starred } },
                      )
                    }
                    className="mt-0.5 p-1 rounded hover:bg-[var(--raised)] cursor-pointer text-[var(--muted)]"
                  >
                    <Star
                      className={`w-4 h-4 ${repo.starred ? "text-[var(--brand)] fill-[var(--brand)]" : ""}`}
                      aria-hidden="true"
                    />
                  </button>
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-sm font-semibold break-all">
                        {repo.fullName || repo.name}
                      </span>
                      {repo.fullName && repo.fullName !== repo.name ? (
                        <span className="pill pill-muted font-mono">{repo.name}</span>
                      ) : null}
                      {acctPill ? <span className="pill pill-muted font-mono">{acctPill}</span> : null}
                      {needsAcct ? (
                        <span className="pill pill-need">
                          {repo.ambiguous ? "Ambiguous account" : "Needs account"}
                        </span>
                      ) : null}
                      {repo.base ? (
                        <span className="text-[11px] font-mono text-[var(--faint)]">
                          base: {repo.base}
                        </span>
                      ) : null}
                    </div>
                    {repo.intakeSummary ? (
                      <p className="text-xs text-[var(--muted)]">{repo.intakeSummary}</p>
                    ) : null}
                    {repo.problem ? (
                      <p className="text-xs text-[var(--st-fail)]">{repo.problem}</p>
                    ) : null}

                    {/* 1-click inline account binding on ambiguous/unbound rows */}
                    {needsAcct && setup.accounts.length > 0 ? (
                      <div className="flex flex-wrap items-center gap-1.5 pt-1">
                        <select
                          aria-label={`Bind ${repo.name} to account`}
                          className="field-input py-1 px-2 text-xs"
                          value={selectedBind}
                          onChange={(e) =>
                            setBindSelections((prev) => ({
                              ...prev,
                              [repo.name]: e.target.value,
                            }))
                          }
                        >
                          <option value="">Bind to account…</option>
                          {setup.accounts.map((a) => (
                            <option key={a.id} value={a.id}>
                              {a.owner ? `${a.id} (@${a.owner})` : a.id}
                            </option>
                          ))}
                        </select>
                        <button
                          type="button"
                          className="btn btn-sm btn-primary"
                          disabled={busyKey !== null || !selectedBind}
                          onClick={() =>
                            runAction(
                              `bind:${repo.name}`,
                              "repo/account",
                              { repo: repo.name, account: selectedBind },
                              `Bound ${repo.name} to ${selectedBind}.`,
                            )
                          }
                        >
                          Bind
                        </button>
                      </div>
                    ) : null}
                  </div>
                </div>

                {/* Inline switches & Settings button */}
                <div className="flex flex-wrap items-center gap-3 shrink-0">
                  <label className="inline-flex items-center gap-1.5 text-xs text-[var(--muted)]">
                    <SetupSwitch
                      checked={repo.tickets}
                      disabled={busyKey !== null}
                      label={`GitHub Issues for ${repo.name}`}
                      onCheckedChange={(on) =>
                        runAction(
                          `tickets:${repo.name}`,
                          "tickets",
                          { repo: repo.name, on },
                          `${repo.name}: Issues ${on ? "enabled" : "disabled"}.`,
                          { repo: repo.name, patch: { tickets: on } },
                        )
                      }
                    />
                    <span>Issues</span>
                  </label>
                  {(() => {
                    const chip = reviewChipMeta(effectiveReviewProvider(repo));
                    return (
                      <button
                        type="button"
                        aria-label={`Code review provider for ${repo.name}`}
                        className={`${chip.className} cursor-pointer hover:opacity-90`}
                        onClick={() => openDrawer(repo, "review")}
                      >
                        {chip.label}
                      </button>
                    );
                  })()}
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => openDrawer(repo)}
                  >
                    <Settings2 className="w-3.5 h-3.5" aria-hidden="true" />
                    Settings →
                  </button>
                </div>
              </li>
            );
          })}
        </ul>
      )}

      {/* Slide-Over Repository Settings Drawer */}
      <Dialog.Root
        open={drawerRepo !== null}
        onOpenChange={(open) => {
          if (!open) {
            drawerSessionRef.current += 1;
            setDrawerRepoName(null);
          }
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="drawer-content" data-testid="repo-settings-drawer">
            {drawerRepo && draft ? (
              <>
                <div className="px-5 py-4 border-b border-[var(--line)] flex items-center justify-between gap-2">
                  <div className="min-w-0">
                    <Dialog.Title className="text-base font-bold truncate font-mono">
                      {drawerRepo.fullName || drawerRepo.name}
                    </Dialog.Title>
                    <Dialog.Description className="text-xs text-[var(--muted)] mt-0.5">
                      Repository sources, code review provider, and run limits.
                    </Dialog.Description>
                  </div>
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm" aria-label="Close drawer">
                      <X className="w-4 h-4" aria-hidden="true" />
                    </button>
                  </Dialog.Close>
                </div>

                <div className="flex-1 overflow-y-auto p-5">
                  <Tabs.Root
                    value={drawerTab}
                    onValueChange={(v) => setDrawerTab(v as RepoDrawerTab)}
                  >
                    <Tabs.List className="flex flex-wrap items-center gap-1.5 border-b border-[var(--line)] pb-2.5 mb-4">
                      <Tabs.Trigger
                        value="general"
                        className={drawerTab === "general" ? "btn btn-sm btn-primary" : "btn btn-sm"}
                      >
                        General &amp; Sources
                      </Tabs.Trigger>
                      <Tabs.Trigger
                        value="review"
                        className={drawerTab === "review" ? "btn btn-sm btn-primary" : "btn btn-sm"}
                      >
                        Code Review
                      </Tabs.Trigger>
                      <Tabs.Trigger
                        value="limits"
                        className={drawerTab === "limits" ? "btn btn-sm btn-primary" : "btn btn-sm"}
                      >
                        Limits &amp; Spend
                      </Tabs.Trigger>
                      <Tabs.Trigger
                        value="uiverify"
                        className={
                          drawerTab === "uiverify" ? "btn btn-sm btn-primary" : "btn btn-sm"
                        }
                      >
                        UI Verify
                        {drawerRepo.uiVerify?.enabled ? (
                          <span className="pill pill-done ml-1">on</span>
                        ) : null}
                      </Tabs.Trigger>
                    </Tabs.List>

                    <Tabs.Content value="general" className="space-y-4">
                      <div className="space-y-1">
                        <label
                          htmlFor="drawer-account"
                          className="block text-xs font-semibold text-[var(--muted)]"
                        >
                          Bound GitHub account
                        </label>
                        <select
                          id="drawer-account"
                          className="field-input w-full text-xs"
                          value={draft.account}
                          onChange={(e) =>
                            setDraft((d) => (d ? { ...d, account: e.target.value } : d))
                          }
                        >
                          {!drawerRepo.account ? <option value="">Unbound</option> : null}
                          {setup.accounts.map((a) => (
                            <option key={a.id} value={a.id}>
                              {a.owner ? `${a.id} (@${a.owner})` : a.id}
                            </option>
                          ))}
                        </select>
                      </div>

                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <div className="space-y-1">
                          <label
                            htmlFor="drawer-base"
                            className="block text-xs font-semibold text-[var(--muted)]"
                          >
                            Base branch
                          </label>
                          <input
                            id="drawer-base"
                            type="text"
                            className="field-input w-full text-xs font-mono"
                            value={draft.base}
                            onChange={(e) =>
                              setDraft((d) => (d ? { ...d, base: e.target.value } : d))
                            }
                          />
                        </div>
                        <div className="space-y-1">
                          <label
                            htmlFor="drawer-model"
                            className="block text-xs font-semibold text-[var(--muted)]"
                          >
                            Repo model override
                          </label>
                          <input
                            id="drawer-model"
                            type="text"
                            placeholder="Inherit default"
                            className="field-input w-full text-xs font-mono"
                            value={draft.model}
                            onChange={(e) =>
                              setDraft((d) => (d ? { ...d, model: e.target.value } : d))
                            }
                          />
                        </div>
                      </div>

                      <div className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3 space-y-2 text-xs">
                        <div className="flex items-center justify-between">
                          <span className="font-semibold">Detected checks</span>
                          <span className="text-[var(--faint)]">
                            {drawerRepo.sandboxed ? "sandboxed" : "unsandboxed"}
                          </span>
                        </div>
                        {drawerRepo.checks.length > 0 ? (
                          <ul className="list-disc pl-4 space-y-0.5 font-mono text-[11px] text-[var(--muted)]">
                            {drawerRepo.checks.map((c, i) => (
                              <li key={i} className="break-all">
                                {c}
                              </li>
                            ))}
                          </ul>
                        ) : (
                          <p className="text-[var(--faint)]">
                            None configured yet. Use Infer toolchain below to detect checks.
                          </p>
                        )}
                      </div>
                    </Tabs.Content>

                    <Tabs.Content value="review" className="space-y-4">
                      {(() => {
                        const provider = effectiveReviewProvider(drawerRepo);
                        const activeReviewModel =
                          setup.agent.review || setup.agent.builtinReview || "gemini-4-neon-high";
                        return (
                          <>
                            <div className="surface-card p-3.5 space-y-2.5">
                              <div>
                                <div className="text-xs font-semibold">Review provider</div>
                                <p className="text-[11px] text-[var(--muted)] mt-0.5">
                                  Choose how automated code review runs on medium and high-risk
                                  changes before pull request handoff.
                                </p>
                              </div>
                              <div
                                role="radiogroup"
                                aria-label="Review provider"
                                className="inline-flex rounded-lg border border-[var(--line-strong)] overflow-hidden"
                              >
                                {(
                                  [
                                    ["coderabbit", "CodeRabbit"],
                                    ["agy", "Adversarial AGY"],
                                    ["off", "Off"],
                                  ] as Array<[ReviewProvider, string]>
                                ).map(([val, label]) => {
                                  const active = provider === val;
                                  return (
                                    <button
                                      key={val}
                                      type="button"
                                      role="radio"
                                      aria-checked={active}
                                      disabled={busyKey !== null}
                                      onClick={() => {
                                        if (active) return;
                                        runAction(
                                          `rp:${drawerRepo.name}`,
                                          "review-provider",
                                          { repo: drawerRepo.name, provider: val },
                                          `${drawerRepo.name}: Review provider set to ${label}.`,
                                          {
                                            repo: drawerRepo.name,
                                            patch: {
                                              reviewProvider: val,
                                              codeRabbitOff: val === "off",
                                            },
                                          },
                                        );
                                      }}
                                      className={
                                        active
                                          ? "px-3 py-1.5 text-xs font-semibold bg-[var(--brand)] text-[var(--brand-fg)] cursor-pointer"
                                          : "px-3 py-1.5 text-xs font-medium bg-[var(--raised)] text-[var(--muted)] hover:text-[var(--fg)] cursor-pointer"
                                      }
                                    >
                                      {label}
                                    </button>
                                  );
                                })}
                              </div>
                            </div>

                            {provider === "coderabbit" ? (
                              <div className="space-y-3" data-testid="review-provider-coderabbit">
                                <div className="surface-card p-3.5 flex items-center justify-between gap-3">
                                  <div>
                                    <div className="text-xs font-semibold">
                                      Deep CLI mode (--deep)
                                    </div>
                                    <p className="text-[11px] text-[var(--muted)] mt-0.5">
                                      Use CodeRabbit&apos;s full pull-request review policy during
                                      local worker review passes.
                                    </p>
                                  </div>
                                  <SetupSwitch
                                    checked={!drawerRepo.codeRabbitDeepOff}
                                    disabled={busyKey !== null}
                                    label="CodeRabbit deep mode"
                                    onCheckedChange={(on) =>
                                      runAction(
                                        `cr-deep:${drawerRepo.name}`,
                                        "coderabbit-deep",
                                        { repo: drawerRepo.name, on },
                                        `CodeRabbit --deep ${on ? "enabled" : "disabled"}.`,
                                        {
                                          repo: drawerRepo.name,
                                          patch: { codeRabbitDeepOff: !on },
                                        },
                                      )
                                    }
                                  />
                                </div>

                                <div className="surface-card p-3.5 flex items-center justify-between gap-3">
                                  <div>
                                    <div className="text-xs font-semibold">
                                      PR @coderabbitai review
                                    </div>
                                    <p className="text-[11px] text-[var(--muted)] mt-0.5">
                                      Request Ready-phase CodeRabbit PR review on GitHub before
                                      assigning human reviewers.
                                    </p>
                                  </div>
                                  <SetupSwitch
                                    checked={!drawerRepo.codeRabbitPrOff}
                                    disabled={busyKey !== null}
                                    label="CodeRabbit PR review"
                                    onCheckedChange={(on) =>
                                      runAction(
                                        `cr-pr:${drawerRepo.name}`,
                                        "coderabbit-pr",
                                        { repo: drawerRepo.name, on },
                                        `CodeRabbit PR review ${on ? "enabled" : "disabled"}.`,
                                        {
                                          repo: drawerRepo.name,
                                          patch: { codeRabbitPrOff: !on },
                                        },
                                      )
                                    }
                                  />
                                </div>

                                <div className="surface-card p-3.5 flex items-center justify-between gap-3">
                                  <div>
                                    <label
                                      htmlFor="drawer-cr-min-severity"
                                      className="block text-xs font-semibold"
                                    >
                                      Minimum PR thread severity
                                    </label>
                                    <p className="text-[11px] text-[var(--muted)] mt-0.5">
                                      Skip CodeRabbit PR threads tagged below this floor unless
                                      endorsed by you.
                                    </p>
                                  </div>
                                  <select
                                    id="drawer-cr-min-severity"
                                    aria-label="Minimum PR thread severity"
                                    disabled={busyKey !== null}
                                    className="field-input py-1 px-2 text-xs"
                                    value={drawerRepo.codeRabbitMinSeverity ?? ""}
                                    onChange={(e) => {
                                      const severity = e.target.value;
                                      runAction(
                                        `cr-sev:${drawerRepo.name}`,
                                        "coderabbit-min-severity",
                                        { repo: drawerRepo.name, severity: severity || "all" },
                                        `Updated CodeRabbit min severity.`,
                                        {
                                          repo: drawerRepo.name,
                                          patch: { codeRabbitMinSeverity: severity },
                                        },
                                      );
                                    }}
                                  >
                                    <option value="">All actionable</option>
                                    <option value="minor">Minor &amp; above</option>
                                    <option value="major">Major &amp; above</option>
                                    <option value="critical">Critical only</option>
                                  </select>
                                </div>

                                <div className="surface-card p-3.5 flex items-center justify-between gap-3">
                                  <div>
                                    <div className="text-xs font-semibold">
                                      PR @coderabbitai verify
                                    </div>
                                    <p className="text-[11px] text-[var(--muted)] mt-0.5">
                                      Request a Ready-phase CodeRabbit verification pass on
                                      medium/high risk PRs.
                                    </p>
                                  </div>
                                  <SetupSwitch
                                    checked={drawerRepo.codeRabbitVerify}
                                    disabled={busyKey !== null}
                                    label="CodeRabbit PR verify"
                                    onCheckedChange={(on) =>
                                      runAction(
                                        `cr-verify:${drawerRepo.name}`,
                                        "coderabbit-verify",
                                        { repo: drawerRepo.name, on },
                                        `CodeRabbit PR verify ${on ? "enabled" : "disabled"}.`,
                                        { repo: drawerRepo.name, patch: { codeRabbitVerify: on } },
                                      )
                                    }
                                  />
                                </div>
                              </div>
                            ) : provider === "agy" ? (
                              <div
                                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-4 space-y-2 text-xs"
                                data-testid="review-provider-agy"
                              >
                                <div className="font-semibold">
                                  Separate read-only Adversarial AGY review
                                </div>
                                <p className="text-[var(--muted)] leading-relaxed">
                                  Medium and high-risk changes are audited by an isolated,
                                  read-only headless <code className="font-mono">agy</code> session
                                  with no shared coding history, followed by at most one bounded
                                  post-fix delta audit after fixes. CodeRabbit CLI and PR{" "}
                                  <code className="font-mono">@coderabbitai</code> calls are never
                                  invoked.
                                </p>
                                <div className="pt-1 flex flex-wrap items-center gap-2 text-[11px] text-[var(--muted)]">
                                  <span>Active review model:</span>
                                  <span className="pill pill-brand font-mono">
                                    {activeReviewModel}
                                  </span>
                                  <span>(configure in Agent models → Review)</span>
                                </div>
                              </div>
                            ) : (
                              <div
                                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-4 space-y-1.5 text-xs"
                                data-testid="review-provider-off"
                              >
                                <div className="font-semibold">Automated code review is off</div>
                                <p className="text-[var(--muted)] leading-relaxed">
                                  Changes that pass local repository checks open as draft pull
                                  requests for manual owner review, with no local review pass and no
                                  CodeRabbit PR requests.
                                </p>
                              </div>
                            )}
                          </>
                        );
                      })()}
                    </Tabs.Content>

                    <Tabs.Content value="limits" className="space-y-3">
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        {(
                          [
                            ["maxCheckFixes", "Max check fixes"],
                            ["minorThreshold", "Minor finding threshold"],
                            ["maxTokens", "Max tokens per run"],
                            ["maxDuration", "Max duration (e.g. 20m)"],
                            ["spendTokens", "Ticket spend token cap"],
                            ["spendReviews", "Ticket spend review cap"],
                          ] as Array<[keyof RepoDraft, string]>
                        ).map(([field, label]) => (
                          <div key={field} className="space-y-1">
                            <label
                              htmlFor={`drawer-${field}`}
                              className="block text-xs font-semibold text-[var(--muted)]"
                            >
                              {label}
                            </label>
                            <input
                              id={`drawer-${field}`}
                              type="text"
                              className="field-input w-full text-xs font-mono"
                              value={draft[field]}
                              onChange={(e) =>
                                setDraft((d) => (d ? { ...d, [field]: e.target.value } : d))
                              }
                            />
                          </div>
                        ))}
                      </div>
                    </Tabs.Content>

                    <Tabs.Content value="uiverify" className="space-y-3">
                      <RepoUIVerifyTab
                        client={client}
                        repo={drawerRepo}
                        onToast={onToast}
                        onRefresh={onRefresh}
                      />
                    </Tabs.Content>
                  </Tabs.Root>
                </div>

                {/* Pinned drawer footer */}
                <div className="px-5 py-3.5 border-t border-[var(--line)] bg-[var(--raised)] flex flex-wrap items-center justify-between gap-2">
                  <button
                    type="button"
                    className="btn btn-sm"
                    disabled={busyKey !== null}
                    onClick={() =>
                      runAction(
                        `infer:${drawerRepo.name}`,
                        "infer",
                        { repo: drawerRepo.name },
                        `Inferred toolchain for ${drawerRepo.name}.`,
                      )
                    }
                  >
                    Infer toolchain
                  </button>
                  <div className="flex items-center gap-2">
                    <Dialog.Close asChild>
                      <button type="button" className="btn btn-sm">
                        Close
                      </button>
                    </Dialog.Close>
                    {drawerTab !== "uiverify" ? (
                      <button
                        type="button"
                        className="btn btn-sm btn-primary"
                        disabled={busyKey !== null}
                        onClick={handleSaveDrawer}
                      >
                        Save changes
                      </button>
                    ) : null}
                  </div>
                </div>
              </>
            ) : null}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </div>
  );
}
