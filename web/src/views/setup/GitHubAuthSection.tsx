import { useEffect, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { ExternalLink, KeyRound, Plus, RefreshCw, Trash2, X } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type {
  ApiAccountLoginResponse,
  ApiGitHubAccount,
  ApiLoginState,
  ApiSetupResponse,
} from "../../api/types";

interface GitHubAuthSectionProps {
  client: ApiClient;
  setup: ApiSetupResponse;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

interface AccountDraft {
  id: string;
  authMode: "app" | "token";
  clientId: string;
  owner: string;
  commitAuthor: string;
  api: string;
  web: string;
  reviewBotsMode: "inherit" | "none" | "custom";
  reviewBots: string;
  maxRounds: string;
  capLabel: string;
  token: string;
}

const EMPTY_ACCOUNT: AccountDraft = {
  id: "",
  authMode: "app",
  clientId: "",
  owner: "",
  commitAuthor: "",
  api: "",
  web: "",
  reviewBotsMode: "inherit",
  reviewBots: "",
  maxRounds: "",
  capLabel: "",
  token: "",
};

function draftFromAccount(a: ApiGitHubAccount): AccountDraft {
  return {
    id: a.id,
    authMode: a.authMode === "token" ? "token" : "app",
    clientId: a.clientId,
    owner: a.owner,
    commitAuthor: a.commitAuthor,
    api: a.api,
    web: a.web,
    reviewBotsMode:
      a.reviewBotsMode === "none" || a.reviewBotsMode === "custom" ? a.reviewBotsMode : "inherit",
    reviewBots: a.reviewBots,
    maxRounds: a.maxRounds,
    capLabel: a.capLabel,
    token: "",
  };
}

function statusPillClass(cls: string): string {
  if (cls === "ok" || cls === "done") return "pill pill-done";
  if (cls === "bad" || cls === "fail" || cls === "err") return "pill pill-fail";
  if (cls === "warn" || cls === "need") return "pill pill-need";
  return "pill pill-muted";
}

export function GitHubAuthSection({
  client,
  setup,
  onToast,
  onRefresh,
}: GitHubAuthSectionProps) {
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [showAdd, setShowAdd] = useState(false);
  const [addDraft, setAddDraft] = useState<AccountDraft>(EMPTY_ACCOUNT);

  const [editDraft, setEditDraft] = useState<AccountDraft | null>(null);
  const [tokenAccountId, setTokenAccountId] = useState<string | null>(null);
  const [patInput, setPatInput] = useState("");

  const [removeAccountId, setRemoveAccountId] = useState<string | null>(null);
  const [removeForce, setRemoveForce] = useState(false);
  const [removeSecrets, setRemoveSecrets] = useState(false);

  const [loginModalAccount, setLoginModalAccount] = useState<string | null>(null);
  const [loginState, setLoginState] = useState<ApiLoginState | null>(null);

  const [defaultsDraft, setDefaultsDraft] = useState({
    reviewBots: setup.defaults.reviewBots,
    maxRounds: setup.defaults.maxRounds,
    capLabel: setup.defaults.capLabel,
  });
  const defaultsDirtyRef = useRef(false);
  const loginSessionRef = useRef(0);
  const addSessionRef = useRef(0);

  useEffect(() => {
    if (defaultsDirtyRef.current) return;
    setDefaultsDraft({
      reviewBots: setup.defaults.reviewBots,
      maxRounds: setup.defaults.maxRounds,
      capLabel: setup.defaults.capLabel,
    });
  }, [
    setup.defaults.reviewBots,
    setup.defaults.maxRounds,
    setup.defaults.capLabel,
  ]);

  // Single-flight abortable Device Flow poll while modal is open and login is pending.
  useEffect(() => {
    if (!loginModalAccount) return;
    if (
      loginState &&
      (loginState.status === "ok" ||
        loginState.status === "done" ||
        loginState.status === "error" ||
        loginState.status === "failed" ||
        loginState.status === "none")
    ) {
      return;
    }
    const session = ++loginSessionRef.current;
    let cancelled = false;
    let pollTimer: number | null = null;
    let activeAbort: AbortController | null = null;

    const scheduleNext = () => {
      if (cancelled || loginSessionRef.current !== session) return;
      pollTimer = window.setTimeout(() => {
        if (cancelled || loginSessionRef.current !== session) return;
        const ac = new AbortController();
        activeAbort = ac;
        const timeout = window.setTimeout(() => ac.abort(), 10000);
        client
          .getSetupLogin(loginModalAccount, ac.signal)
          .then((next) => {
            if (cancelled || loginSessionRef.current !== session) return;
            setLoginState(next);
            if (next.status === "ok" || next.status === "done") {
              onToast("ok", `Signed in as @${next.login || next.owner || loginModalAccount}.`);
              onRefresh();
              return;
            }
            if (next.status === "error" || next.status === "failed" || next.status === "none") {
              return;
            }
            scheduleNext();
          })
          .catch(() => {
            if (!cancelled && loginSessionRef.current === session) {
              scheduleNext();
            }
          })
          .finally(() => {
            window.clearTimeout(timeout);
            if (activeAbort === ac) activeAbort = null;
          });
      }, 3000);
    };

    scheduleNext();
    return () => {
      cancelled = true;
      if (pollTimer !== null) window.clearTimeout(pollTimer);
      activeAbort?.abort();
    };
  }, [client, loginModalAccount, loginState, onRefresh, onToast]);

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

  const handleStartDeviceLogin = async (accountId: string) => {
    if (busyKey) return;
    setBusyKey(`login:${accountId}`);
    try {
      const res = await client.postSetup<ApiAccountLoginResponse>("account/login", {
        account: accountId,
      });
      setLoginModalAccount(accountId);
      setLoginState(res.login ?? null);
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusyKey(null);
    }
  };

  const handleAddAccount = async (e: React.FormEvent) => {
    e.preventDefault();
    const session = addSessionRef.current;
    const payload =
      addDraft.authMode === "token"
        ? { ...addDraft }
        : { ...addDraft, token: "" };
    const ok = await runAction("add-acct", "account/add", payload, `Added account ${addDraft.id}.`);
    if (ok && addSessionRef.current === session) {
      setAddDraft(EMPTY_ACCOUNT);
      setShowAdd(false);
    }
  };

  const handleSaveEdit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editDraft) return;
    const ok = await runAction(
      `edit:${editDraft.id}`,
      "account/edit",
      editDraft,
      `Updated account ${editDraft.id}.`,
    );
    if (ok) setEditDraft(null);
  };

  const handleSavePat = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!tokenAccountId) return;
    const ok = await runAction(
      `pat:${tokenAccountId}`,
      "account/token",
      { account: tokenAccountId, token: patInput },
      `Saved token for ${tokenAccountId}.`,
    );
    if (ok) {
      setPatInput("");
      setTokenAccountId(null);
    }
  };

  const handleConfirmRemove = async () => {
    if (!removeAccountId) return;
    const ok = await runAction(
      `rm:${removeAccountId}`,
      "account/remove",
      {
        account: removeAccountId,
        force: removeForce,
        deleteSecrets: removeSecrets,
      },
      `Removed account ${removeAccountId}.`,
    );
    if (ok) {
      setRemoveAccountId(null);
      setRemoveForce(false);
      setRemoveSecrets(false);
    }
  };

  return (
    <div className="space-y-5" data-testid="setup-github-section">
      <section className="surface-card p-4 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-base font-bold">GitHub accounts</h2>
            <p className="text-xs text-[var(--muted)] mt-0.5">
              Accounts from ~/.agy-sdlc/accounts/*.json. Supports simultaneous GitHub App and PAT connections.
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              className="btn btn-sm"
              disabled={busyKey !== null}
              onClick={() =>
                runAction("sync-all", "accounts/sync-all", {}, "Synced all accounts.")
              }
            >
              <RefreshCw
                className={`w-3.5 h-3.5 ${busyKey === "sync-all" ? "spin-icon" : ""}`}
                aria-hidden="true"
              />
              Sync all repos
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              onClick={() => {
                addSessionRef.current += 1;
                if (showAdd) {
                  setAddDraft(EMPTY_ACCOUNT);
                  setShowAdd(false);
                } else {
                  setShowAdd(true);
                }
              }}
            >
              <Plus className="w-3.5 h-3.5" aria-hidden="true" />
              Add account
            </button>
          </div>
        </div>

        {setup.accountsProblem ? (
          <div className="rounded-lg border border-[var(--st-fail)] p-3 text-xs text-[var(--st-fail)]" role="alert">
            {setup.accountsProblem}
          </div>
        ) : null}

        {/* Inline Add Account form */}
        {showAdd ? (
          <form
            onSubmit={handleAddAccount}
            className="rounded-lg border border-[var(--line-strong)] bg-[var(--raised)] p-4 space-y-3"
            data-testid="add-account-form"
          >
            <div className="flex items-center justify-between">
              <h3 className="text-sm font-semibold">New GitHub account</h3>
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => {
                  addSessionRef.current += 1;
                  setAddDraft(EMPTY_ACCOUNT);
                  setShowAdd(false);
                }}
              >
                Cancel
              </button>
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
              <label className="space-y-1">
                <span className="font-semibold text-[var(--muted)]">Account ID</span>
                <input
                  required
                  type="text"
                  placeholder="work or personal"
                  className="field-input w-full font-mono text-xs"
                  value={addDraft.id}
                  onChange={(e) => setAddDraft((d) => ({ ...d, id: e.target.value }))}
                />
              </label>
              <label className="space-y-1">
                <span className="font-semibold text-[var(--muted)]">Auth mode</span>
                <select
                  className="field-input w-full text-xs"
                  value={addDraft.authMode}
                  onChange={(e) => {
                    const nextMode = e.target.value === "token" ? "token" : "app";
                    setAddDraft((d) => ({
                      ...d,
                      authMode: nextMode,
                      token: nextMode === "token" ? d.token : "",
                    }));
                  }}
                >
                  <option value="app">GitHub App (Device Flow)</option>
                  <option value="token">Fine-grained PAT</option>
                </select>
              </label>
              <label className="space-y-1">
                <span className="font-semibold text-[var(--muted)]">Owner handle</span>
                <input
                  type="text"
                  placeholder="octocat"
                  className="field-input w-full font-mono text-xs"
                  value={addDraft.owner}
                  onChange={(e) => setAddDraft((d) => ({ ...d, owner: e.target.value }))}
                />
              </label>
              {addDraft.authMode === "app" ? (
                <label className="space-y-1">
                  <span className="font-semibold text-[var(--muted)]">Client ID</span>
                  <input
                    type="text"
                    placeholder="Iv1...."
                    className="field-input w-full font-mono text-xs"
                    value={addDraft.clientId}
                    onChange={(e) => setAddDraft((d) => ({ ...d, clientId: e.target.value }))}
                  />
                </label>
              ) : (
                <label className="space-y-1">
                  <span className="font-semibold text-[var(--muted)]">PAT (stored securely, never echoed)</span>
                  <input
                    type="password"
                    autoComplete="off"
                    className="field-input w-full font-mono text-xs"
                    value={addDraft.token}
                    onChange={(e) => setAddDraft((d) => ({ ...d, token: e.target.value }))}
                  />
                </label>
              )}
              <label className="space-y-1">
                <span className="font-semibold text-[var(--muted)]">Commit author</span>
                <select
                  className="field-input w-full text-xs"
                  value={addDraft.commitAuthor}
                  onChange={(e) => setAddDraft((d) => ({ ...d, commitAuthor: e.target.value }))}
                >
                  <option value="">Mode default</option>
                  <option value="bot">Bot (GitHub App)</option>
                  <option value="owner">Owner</option>
                </select>
              </label>
              <label className="space-y-1">
                <span className="font-semibold text-[var(--muted)]">API URL (optional)</span>
                <input
                  type="url"
                  placeholder="https://api.github.com"
                  className="field-input w-full font-mono text-xs"
                  value={addDraft.api}
                  onChange={(e) => setAddDraft((d) => ({ ...d, api: e.target.value }))}
                />
              </label>
            </div>
            <div className="flex justify-end">
              <button type="submit" className="btn btn-sm btn-primary" disabled={busyKey !== null}>
                Save account
              </button>
            </div>
          </form>
        ) : null}

        {/* Accounts list */}
        {setup.accounts.length === 0 ? (
          <p className="text-sm text-[var(--muted)]">No GitHub accounts configured yet.</p>
        ) : (
          <ul className="space-y-3 list-none m-0 p-0">
            {setup.accounts.map((acct) => (
              <li
                key={acct.id}
                data-account-id={acct.id}
                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3.5 space-y-2.5"
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="space-y-1 min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-sm font-bold">{acct.id}</span>
                      {acct.owner ? (
                        <span className="pill pill-muted font-mono">@{acct.owner}</span>
                      ) : null}
                      <span className="pill pill-brand">
                        {acct.modeLabel || (acct.authMode === "token" ? "Fine-grained PAT" : "GitHub App")}
                      </span>
                      <span className={statusPillClass(acct.statusClass)}>
                        {acct.statusLabel || acct.health || "status"}
                      </span>
                      <span className="text-xs text-[var(--muted)] tabular-nums">
                        {acct.boundRepos} repo{acct.boundRepos === 1 ? "" : "s"}
                      </span>
                    </div>
                    {acct.commitAuthor ? (
                      <p className="text-xs text-[var(--muted)]">Author: {acct.commitAuthor}</p>
                    ) : null}
                    {acct.problem ? (
                      <p className="text-xs text-[var(--st-fail)]">{acct.problem}</p>
                    ) : null}
                  </div>

                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busyKey !== null}
                      onClick={() =>
                        runAction(
                          `refresh:${acct.id}`,
                          "account/refresh",
                          { account: acct.id },
                          `Refreshed repos for ${acct.id}.`,
                        )
                      }
                    >
                      Refresh repos
                    </button>
                    {acct.authMode === "token" ? (
                      <button
                        type="button"
                        className="btn btn-sm btn-primary"
                        disabled={busyKey !== null}
                        onClick={() => {
                          setTokenAccountId(acct.id);
                          setPatInput("");
                        }}
                      >
                        <KeyRound className="w-3.5 h-3.5" aria-hidden="true" />
                        Update PAT
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="btn btn-sm btn-primary"
                        disabled={busyKey !== null}
                        onClick={() => handleStartDeviceLogin(acct.id)}
                      >
                        {acct.login ? "Re-auth" : "Sign in"}
                      </button>
                    )}
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busyKey !== null}
                      onClick={() => setEditDraft(draftFromAccount(acct))}
                    >
                      Edit
                    </button>
                    {acct.login || acct.hasRepoCache ? (
                      <button
                        type="button"
                        className="btn btn-sm btn-warn"
                        disabled={busyKey !== null}
                        onClick={() =>
                          runAction(
                            `logout:${acct.id}`,
                            "account/logout",
                            { account: acct.id },
                            `Logged out ${acct.id}.`,
                          )
                        }
                      >
                        Log out
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className="btn btn-sm btn-danger"
                      disabled={busyKey !== null}
                      onClick={() => {
                        setRemoveAccountId(acct.id);
                        setRemoveForce(false);
                        setRemoveSecrets(false);
                      }}
                    >
                      <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
                      Remove
                    </button>
                  </div>
                </div>
              </li>
            ))}
          </ul>
        )}
      </section>

      {/* Global PR Defaults (github-app.json) */}
      <section className="surface-card p-4 space-y-3" data-testid="global-defaults-card">
        <div>
          <h2 className="text-sm font-bold">Global PR defaults (github-app.json)</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Inherited by all accounts unless overridden per account.
          </p>
        </div>
        {setup.defaults.problem ? (
          <p className="text-xs text-[var(--st-fail)]">{setup.defaults.problem}</p>
        ) : null}
        <form
          onSubmit={async (e) => {
            e.preventDefault();
            const ok = await runAction("defaults", "defaults", defaultsDraft, "Saved global PR defaults.");
            if (ok) defaultsDirtyRef.current = false;
          }}
          className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-xs"
        >
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">Review bots</span>
            <input
              type="text"
              disabled={busyKey === "defaults"}
              className="field-input w-full font-mono text-xs"
              value={defaultsDraft.reviewBots}
              onChange={(e) => {
                defaultsDirtyRef.current = true;
                setDefaultsDraft((d) => ({ ...d, reviewBots: e.target.value }));
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Max rounds (default {setup.defaults.defaultMaxRounds || 4})
            </span>
            <input
              type="text"
              disabled={busyKey === "defaults"}
              className="field-input w-full font-mono text-xs"
              value={defaultsDraft.maxRounds}
              onChange={(e) => {
                defaultsDirtyRef.current = true;
                setDefaultsDraft((d) => ({ ...d, maxRounds: e.target.value }));
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="font-semibold text-[var(--muted)]">
              Cap label (default {setup.defaults.defaultCapLabel || "needs-human"})
            </span>
            <input
              type="text"
              disabled={busyKey === "defaults"}
              className="field-input w-full font-mono text-xs"
              value={defaultsDraft.capLabel}
              onChange={(e) => {
                defaultsDirtyRef.current = true;
                setDefaultsDraft((d) => ({ ...d, capLabel: e.target.value }));
              }}
            />
          </label>
          <div className="sm:col-span-3 flex justify-end">
            <button type="submit" className="btn btn-sm btn-primary" disabled={busyKey !== null}>
              Save defaults
            </button>
          </div>
        </form>
      </section>

      {/* Device Flow Login Modal */}
      <Dialog.Root
        open={loginModalAccount !== null}
        onOpenChange={(open) => {
          if (!open) {
            setLoginModalAccount(null);
            setLoginState(null);
          }
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content space-y-4">
            <div className="flex items-center justify-between">
              <Dialog.Title className="text-base font-bold">
                Sign in — {loginModalAccount}
              </Dialog.Title>
              <Dialog.Close asChild>
                <button type="button" className="btn btn-sm" aria-label="Close">
                  <X className="w-4 h-4" aria-hidden="true" />
                </button>
              </Dialog.Close>
            </div>
            <Dialog.Description className="text-xs text-[var(--muted)]">
              Complete GitHub App device authorization in your browser. Status polls automatically.
            </Dialog.Description>
            {loginState ? (
              <div className="space-y-3 text-xs">
                {loginState.code ? (
                  <div className="rounded-lg border border-[var(--line-strong)] bg-[var(--raised)] p-4 text-center">
                    <div className="text-[11px] text-[var(--muted)]">One-time code</div>
                    <div className="text-2xl font-mono font-bold tracking-widest mt-1">
                      {loginState.code}
                    </div>
                  </div>
                ) : null}
                {loginState.url && loginState.url.startsWith("https://") ? (
                  <a
                    href={loginState.url}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="btn btn-primary w-full"
                  >
                    Open GitHub verification
                    <ExternalLink className="w-3.5 h-3.5" aria-hidden="true" />
                  </a>
                ) : null}
                <div className="flex items-center justify-between text-[var(--muted)]">
                  <span>Status: {loginState.status || "waiting"}</span>
                  {loginState.login ? <span className="font-mono">@{loginState.login}</span> : null}
                </div>
                {loginState.status === "none" ? (
                  <div className="space-y-2 rounded-lg border border-[var(--st-need)] bg-[color-mix(in_srgb,var(--st-need)_10%,var(--surface))] p-3">
                    <p className="text-[var(--st-need)]" role="alert">
                      This device login was cancelled or cleared on the server.
                    </p>
                    {loginModalAccount ? (
                      <button
                        type="button"
                        className="btn btn-sm btn-primary"
                        disabled={busyKey !== null}
                        onClick={() => handleStartDeviceLogin(loginModalAccount)}
                      >
                        Start login again
                      </button>
                    ) : null}
                  </div>
                ) : null}
                {loginState.problem ? (
                  <p className="text-[var(--st-fail)]" role="alert">
                    {loginState.problem}
                  </p>
                ) : null}
              </div>
            ) : (
              <p className="text-xs text-[var(--muted)]">Starting device flow…</p>
            )}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>

      {/* Update PAT Modal (never echoes secret) */}
      <Dialog.Root
        open={tokenAccountId !== null}
        onOpenChange={(open) => {
          if (!open) {
            setTokenAccountId(null);
            setPatInput("");
          }
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content space-y-4">
            <Dialog.Title className="text-base font-bold">
              Update PAT — {tokenAccountId}
            </Dialog.Title>
            <Dialog.Description className="text-xs text-[var(--muted)]">
              Token is verified with GitHub and stored with 0600 permissions; never echoed back.
            </Dialog.Description>
            <form onSubmit={handleSavePat} className="space-y-3">
              <input
                type="password"
                required
                autoComplete="off"
                placeholder="Paste fine-grained PAT"
                className="field-input w-full font-mono text-xs"
                value={patInput}
                onChange={(e) => setPatInput(e.target.value)}
              />
              <div className="flex justify-end gap-2">
                <Dialog.Close asChild>
                  <button type="button" className="btn btn-sm">
                    Cancel
                  </button>
                </Dialog.Close>
                <button type="submit" className="btn btn-sm btn-primary" disabled={busyKey !== null}>
                  Verify &amp; save
                </button>
              </div>
            </form>
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>

      {/* Edit Account Modal */}
      <Dialog.Root
        open={editDraft !== null}
        onOpenChange={(open) => {
          if (!open) setEditDraft(null);
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content dialog-wide space-y-4">
            {editDraft ? (
              <form onSubmit={handleSaveEdit} className="space-y-3">
                <div className="flex items-center justify-between">
                  <Dialog.Title className="text-base font-bold font-mono">
                    Edit account — {editDraft.id}
                  </Dialog.Title>
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm" aria-label="Close">
                      <X className="w-4 h-4" aria-hidden="true" />
                    </button>
                  </Dialog.Close>
                </div>
                <Dialog.Description className="text-xs text-[var(--muted)]">
                  Update account metadata and per-account review defaults.
                </Dialog.Description>
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Auth mode</span>
                    <select
                      className="field-input w-full text-xs"
                      value={editDraft.authMode}
                      onChange={(e) =>
                        setEditDraft((d) =>
                          d
                            ? {
                                ...d,
                                authMode: e.target.value === "token" ? "token" : "app",
                              }
                            : d,
                        )
                      }
                    >
                      <option value="app">GitHub App (Device Flow)</option>
                      <option value="token">Fine-grained PAT</option>
                    </select>
                  </label>
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Owner</span>
                    <input
                      type="text"
                      className="field-input w-full font-mono text-xs"
                      value={editDraft.owner}
                      onChange={(e) => setEditDraft((d) => (d ? { ...d, owner: e.target.value } : d))}
                    />
                  </label>
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Commit author</span>
                    <select
                      className="field-input w-full text-xs"
                      value={editDraft.commitAuthor}
                      onChange={(e) =>
                        setEditDraft((d) => (d ? { ...d, commitAuthor: e.target.value } : d))
                      }
                    >
                      <option value="">Mode default</option>
                      <option value="bot">Bot (GitHub App)</option>
                      <option value="owner">Owner</option>
                    </select>
                  </label>
                  {editDraft.authMode === "app" ? (
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">Client ID</span>
                      <input
                        type="text"
                        className="field-input w-full font-mono text-xs"
                        value={editDraft.clientId}
                        onChange={(e) =>
                          setEditDraft((d) => (d ? { ...d, clientId: e.target.value } : d))
                        }
                      />
                    </label>
                  ) : null}
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Max PR fix rounds</span>
                    <input
                      type="text"
                      placeholder="Inherit global default"
                      className="field-input w-full font-mono text-xs"
                      value={editDraft.maxRounds}
                      onChange={(e) =>
                        setEditDraft((d) => (d ? { ...d, maxRounds: e.target.value } : d))
                      }
                    />
                  </label>
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Cap label</span>
                    <input
                      type="text"
                      placeholder="Inherit global default"
                      className="field-input w-full font-mono text-xs"
                      value={editDraft.capLabel}
                      onChange={(e) =>
                        setEditDraft((d) => (d ? { ...d, capLabel: e.target.value } : d))
                      }
                    />
                  </label>
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Review bots mode</span>
                    <select
                      className="field-input w-full text-xs"
                      value={editDraft.reviewBotsMode}
                      onChange={(e) =>
                        setEditDraft((d) =>
                          d
                            ? {
                                ...d,
                                reviewBotsMode: e.target.value as "inherit" | "none" | "custom",
                              }
                            : d,
                        )
                      }
                    >
                      <option value="inherit">Inherit global</option>
                      <option value="none">None (disable review bots)</option>
                      <option value="custom">Custom list</option>
                    </select>
                  </label>
                  {editDraft.reviewBotsMode === "custom" ? (
                    <label className="space-y-1 sm:col-span-2">
                      <span className="font-semibold text-[var(--muted)]">Custom review bots</span>
                      <input
                        type="text"
                        className="field-input w-full font-mono text-xs"
                        value={editDraft.reviewBots}
                        onChange={(e) =>
                          setEditDraft((d) => (d ? { ...d, reviewBots: e.target.value } : d))
                        }
                      />
                    </label>
                  ) : null}
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">API URL</span>
                    <input
                      type="text"
                      className="field-input w-full font-mono text-xs"
                      value={editDraft.api}
                      onChange={(e) => setEditDraft((d) => (d ? { ...d, api: e.target.value } : d))}
                    />
                  </label>
                  <label className="space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Web URL</span>
                    <input
                      type="text"
                      className="field-input w-full font-mono text-xs"
                      value={editDraft.web}
                      onChange={(e) => setEditDraft((d) => (d ? { ...d, web: e.target.value } : d))}
                    />
                  </label>
                </div>
                <div className="flex justify-end gap-2 pt-2">
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm">
                      Cancel
                    </button>
                  </Dialog.Close>
                  <button
                    type="submit"
                    className="btn btn-sm btn-primary"
                    disabled={busyKey !== null}
                  >
                    Save account
                  </button>
                </div>
              </form>
            ) : null}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>

      {/* Safe Remove Account Confirmation Modal */}
      <Dialog.Root
        open={removeAccountId !== null}
        onOpenChange={(open) => {
          if (!open) setRemoveAccountId(null);
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content space-y-4">
            <Dialog.Title className="text-base font-bold">
              Remove account {removeAccountId}?
            </Dialog.Title>
            <Dialog.Description className="text-xs text-[var(--muted)]">
              By default, removal refuses if repositories are still bound and keeps local login secrets on disk.
            </Dialog.Description>
            <div className="space-y-2 text-xs">
              <label className="flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  checked={removeForce}
                  onChange={(e) => setRemoveForce(e.target.checked)}
                />
                <span>Force unbind repositories using this account</span>
              </label>
              <label className="flex items-center gap-2 cursor-pointer">
                <input
                  type="checkbox"
                  checked={removeSecrets}
                  onChange={(e) => setRemoveSecrets(e.target.checked)}
                />
                <span>Also delete local login token &amp; repo cache files</span>
              </label>
            </div>
            <div className="flex justify-end gap-2">
              <Dialog.Close asChild>
                <button type="button" className="btn btn-sm">
                  Cancel
                </button>
              </Dialog.Close>
              <button
                type="button"
                className="btn btn-sm btn-danger"
                disabled={busyKey !== null}
                onClick={handleConfirmRemove}
              >
                Remove account
              </button>
            </div>
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </div>
  );
}
