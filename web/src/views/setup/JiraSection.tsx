import { useEffect, useRef, useState } from "react";
import { Trash2 } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiJiraActionResponse, ApiJiraState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface JiraSectionProps {
  client: ApiClient;
  jira: ApiJiraState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

export function JiraSection({ client, jira, onToast, onRefresh }: JiraSectionProps) {
  const [site, setSite] = useState(jira.site);
  const [email, setEmail] = useState(jira.email);
  const [token, setToken] = useState("");
  const [cloudId, setCloudId] = useState(jira.cloudId);
  const [addProjects, setAddProjects] = useState(jira.addProjects);
  const [options, setOptions] = useState(jira.projectOptions);
  const [isPreview, setIsPreview] = useState(jira.preview);
  const [previewId, setPreviewId] = useState(jira.previewId);
  const [busy, setBusy] = useState(false);
  const dirtyRef = useRef(false);

  useEffect(() => {
    if (dirtyRef.current) return;
    setSite(jira.site);
    setEmail(jira.email);
    setCloudId(jira.cloudId);
    setAddProjects(jira.addProjects);
    setOptions(jira.projectOptions);
    setIsPreview(jira.preview);
    setPreviewId(jira.previewId);
  }, [jira]);

  const selectedKeys = options.filter((o) => o.selected).map((o) => o.key);

  const toggleJiraOn = async (on: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      const res = await client.postSetup("jira-on", { on });
      onToast("ok", res.message || `Jira ${on ? "enabled" : "disabled"}.`);
      onRefresh();
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const submitJira = async (save: boolean, removeProject = "") => {
    if (busy) return;
    setBusy(true);
    try {
      const res = await client.postSetup<ApiJiraActionResponse>("jira", {
        site,
        email,
        token,
        cloudId,
        projects: selectedKeys,
        addProjects,
        removeProject,
        preview: !save,
        previewId,
        save,
      });
      if (res.jira) {
        setOptions(res.jira.projectOptions);
        setIsPreview(res.jira.preview);
        setPreviewId(res.jira.previewId);
        setAddProjects(res.jira.addProjects);
        if (res.jira.cloudId) setCloudId(res.jira.cloudId);
        if (!save) dirtyRef.current = true;
      }
      if (save) {
        dirtyRef.current = false;
        setToken("");
        setAddProjects("");
        setIsPreview(false);
        onRefresh();
      }
      onToast("ok", res.message || (save ? "Saved Jira settings." : "Jira connection verified."));
    } catch (err) {
      if (err instanceof ApiError && err.payload && typeof err.payload === "object" && "jira" in err.payload) {
        const errJira = (err.payload as ApiJiraActionResponse).jira;
        if (errJira) {
          setOptions(errJira.projectOptions);
          setIsPreview(errJira.preview);
          setPreviewId(errJira.previewId);
          setAddProjects(errJira.addProjects);
          if (errJira.cloudId) setCloudId(errJira.cloudId);
          dirtyRef.current = true;
        }
      }
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="surface-card p-4 space-y-4" data-testid="setup-jira-section">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-base font-bold">Jira</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Poll Jira projects for tickets. API tokens are stored locally and never echoed back.
          </p>
        </div>
        <label className="inline-flex items-center gap-2 text-xs font-semibold">
          <SetupSwitch
            checked={!jira.off}
            disabled={busy}
            label="Enable Jira polling"
            onCheckedChange={toggleJiraOn}
          />
          <span>{jira.off ? "Off" : "On"}</span>
        </label>
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 text-xs">
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Site URL (https://)</span>
          <input
            type="url"
            placeholder="https://company.atlassian.net"
            className="field-input w-full font-mono text-xs"
            disabled={busy}
            value={site}
            onChange={(e) => {
              setSite(e.target.value);
              dirtyRef.current = true;
            }}
          />
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Email</span>
          <input
            type="email"
            placeholder="you@company.com"
            className="field-input w-full text-xs"
            disabled={busy}
            value={email}
            onChange={(e) => {
              setEmail(e.target.value);
              dirtyRef.current = true;
            }}
          />
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)] flex items-center gap-2">
            <span>API token</span>
            {jira.hasToken ? <span className="pill pill-done">Saved</span> : null}
          </span>
          <input
            type="password"
            autoComplete="off"
            placeholder={jira.hasToken ? "Leave blank to keep saved token" : "Paste Atlassian API token"}
            className="field-input w-full font-mono text-xs"
            disabled={busy}
            value={token}
            onChange={(e) => {
              setToken(e.target.value);
              dirtyRef.current = true;
            }}
          />
        </label>
        <label className="space-y-1">
          <span className="font-semibold text-[var(--muted)]">Cloud ID (optional)</span>
          <input
            type="text"
            placeholder="UUID (auto-detected on Test)"
            className="field-input w-full font-mono text-xs"
            disabled={busy}
            value={cloudId}
            onChange={(e) => {
              setCloudId(e.target.value);
              dirtyRef.current = true;
            }}
          />
        </label>
      </div>

      {/* Project switches */}
      <div className="space-y-2 pt-2 border-t border-[var(--line)]">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="text-xs font-semibold">Projects</h3>
          <span className="text-[11px] text-[var(--muted)]">
            {selectedKeys.length} selected
          </span>
        </div>
        {options.length > 0 ? (
          <ul className="grid grid-cols-1 sm:grid-cols-2 gap-2 list-none m-0 p-0">
            {options.map((opt) => (
              <li
                key={opt.key}
                className="rounded-lg border border-[var(--line)] bg-[var(--raised)] px-3 py-2 flex items-center justify-between gap-2 text-xs"
              >
                <div className="flex items-center gap-2 min-w-0">
                  <SetupSwitch
                    checked={opt.selected}
                    disabled={busy}
                    label={`Project ${opt.key}`}
                    onCheckedChange={(checked) => {
                      setOptions((prev) =>
                        prev.map((p) => (p.key === opt.key ? { ...p, selected: checked } : p)),
                      );
                      dirtyRef.current = true;
                    }}
                  />
                  <span className="font-mono font-semibold">{opt.key}</span>
                  {opt.name ? (
                    <span className="text-[var(--muted)] truncate">{opt.name}</span>
                  ) : null}
                </div>
                {opt.manual ? (
                  <button
                    type="button"
                    aria-label={`Remove manual project ${opt.key}`}
                    className="btn btn-sm btn-danger"
                    disabled={busy}
                    onClick={() => submitJira(!isPreview, opt.key)}
                  >
                    <Trash2 className="w-3 h-3" aria-hidden="true" />
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        ) : (
          <p className="text-xs text-[var(--muted)]">
            Run Test to discover projects or add keys manually below.
          </p>
        )}

        <label className="block space-y-1 text-xs pt-1">
          <span className="font-semibold text-[var(--muted)]">Add project key(s)</span>
          <input
            type="text"
            placeholder="e.g. PLAT, ENG"
            className="field-input w-full sm:w-72 font-mono text-xs"
            disabled={busy}
            value={addProjects}
            onChange={(e) => {
              setAddProjects(e.target.value);
              dirtyRef.current = true;
            }}
          />
        </label>
      </div>

      <div className="flex flex-wrap justify-end gap-2 pt-2 border-t border-[var(--line)]">
        <button
          type="button"
          className="btn btn-sm"
          disabled={busy}
          onClick={() => submitJira(false)}
        >
          Test
        </button>
        <button
          type="button"
          className="btn btn-sm btn-primary"
          disabled={busy}
          onClick={() => submitJira(true)}
        >
          Test and save
        </button>
      </div>
    </section>
  );
}
