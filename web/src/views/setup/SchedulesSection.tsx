import { useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { Play, Plus, Trash2, X } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiRepoState, ApiScheduleState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface SchedulesSectionProps {
  client: ApiClient;
  schedules: ApiScheduleState[];
  repos: ApiRepoState[];
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

interface ScheduleDraft {
  isEdit: boolean;
  id: string;
  repo: string;
  title: string;
  prompt: string;
  cadence: string;
  day: string;
  at: string;
  pr: boolean;
}

const EMPTY_SCHEDULE: ScheduleDraft = {
  isEdit: false,
  id: "",
  repo: "",
  title: "",
  prompt: "",
  cadence: "weekly",
  day: "mon",
  at: "09:00",
  pr: true,
};

export function SchedulesSection({
  client,
  schedules,
  repos,
  onToast,
  onRefresh,
}: SchedulesSectionProps) {
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [drawerDraft, setDrawerDraft] = useState<ScheduleDraft | null>(null);
  const drawerSessionRef = useRef(0);

  const openDrawer = (draft: ScheduleDraft) => {
    drawerSessionRef.current += 1;
    setDrawerDraft(draft);
  };

  const closeDrawer = () => {
    drawerSessionRef.current += 1;
    setDrawerDraft(null);
  };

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

  const needsDay = drawerDraft?.cadence === "weekly";
  const needsAt = drawerDraft?.cadence === "daily" || drawerDraft?.cadence === "weekly";

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!drawerDraft) return;
    const session = drawerSessionRef.current;
    const { isEdit: _isEdit, ...rest } = drawerDraft;
    const payload = {
      ...rest,
      day: needsDay ? rest.day : "",
      at: needsAt ? rest.at : "",
    };
    const ok = await runAction("sched-save", "schedule", payload, "Saved schedule.");
    if (ok && drawerSessionRef.current === session) closeDrawer();
  };

  return (
    <section className="surface-card p-4 space-y-4" data-testid="setup-schedules-section">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-base font-bold">Scheduled prompts</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Recurring maintenance prompts triggered automatically on configured repositories.
          </p>
        </div>
        <button
          type="button"
          className="btn btn-sm btn-primary"
          onClick={() =>
            openDrawer({
              ...EMPTY_SCHEDULE,
              repo: repos[0]?.name ?? "",
            })
          }
        >
          <Plus className="w-3.5 h-3.5" aria-hidden="true" />
          New schedule
        </button>
      </div>

      {schedules.length === 0 ? (
        <p className="text-sm text-[var(--muted)]">No scheduled prompts configured yet.</p>
      ) : (
        <ul className="space-y-2.5 list-none m-0 p-0">
          {schedules.map((s) => (
            <li
              key={s.id}
              className="rounded-lg border border-[var(--line)] bg-[var(--raised)] p-3.5 flex flex-wrap items-center justify-between gap-3"
            >
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-sm font-semibold">{s.title || s.id}</span>
                  <span className="pill pill-muted font-mono">{s.repo}</span>
                  <span className="pill pill-brand">{s.when || (s.at ? `${s.cadence} ${s.at}` : s.cadence)}</span>
                  {s.pr ? <span className="pill pill-active">PR</span> : null}
                  {s.branch ? <span className="pill pill-muted font-mono">{s.branch}</span> : null}
                </div>
                {s.prompt ? (
                  <p className="text-xs text-[var(--muted)] line-clamp-2 break-words">{s.prompt}</p>
                ) : null}
              </div>

              <div className="flex flex-wrap items-center gap-2 shrink-0">
                <SetupSwitch
                  checked={!s.off}
                  disabled={busyKey !== null}
                  label={`Toggle schedule ${s.id}`}
                  onCheckedChange={(on) =>
                    runAction(
                      `sched-on:${s.id}`,
                      "schedule-on",
                      { id: s.id, on },
                      `${s.id}: ${on ? "enabled" : "disabled"}.`,
                    )
                  }
                />
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={busyKey !== null}
                  onClick={() =>
                    runAction(
                      `sched-run:${s.id}`,
                      "schedule-run",
                      { id: s.id },
                      `Triggered schedule ${s.id}.`,
                    )
                  }
                >
                  <Play className="w-3 h-3" aria-hidden="true" />
                  Run now
                </button>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() =>
                    openDrawer({
                      isEdit: true,
                      id: s.id,
                      repo: s.repo,
                      title: s.title,
                      prompt: s.prompt,
                      cadence: s.cadence || "weekly",
                      day: s.day || "mon",
                      at: s.at || "09:00",
                      pr: s.pr,
                    })
                  }
                >
                  Edit
                </button>
                <button
                  type="button"
                  className="btn btn-sm btn-danger"
                  disabled={busyKey !== null}
                  onClick={() =>
                    runAction(
                      `sched-rm:${s.id}`,
                      "schedule-remove",
                      { id: s.id },
                      `Removed schedule ${s.id}.`,
                    )
                  }
                >
                  <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
                  Remove
                </button>
              </div>
            </li>
          ))}
        </ul>
      )}

      {/* Slide-over Add / Edit Schedule Drawer */}
      <Dialog.Root
        open={drawerDraft !== null}
        onOpenChange={(open) => {
          if (!open) closeDrawer();
        }}
      >
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="drawer-content">
            {drawerDraft ? (
              <form onSubmit={handleSave} className="flex flex-col h-full">
                <div className="px-5 py-4 border-b border-[var(--line)] flex items-center justify-between">
                  <Dialog.Title className="text-base font-bold">
                    {drawerDraft.isEdit ? `Edit schedule — ${drawerDraft.id}` : "New scheduled prompt"}
                  </Dialog.Title>
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm" aria-label="Close">
                      <X className="w-4 h-4" aria-hidden="true" />
                    </button>
                  </Dialog.Close>
                </div>
                <Dialog.Description className="sr-only">
                  Configure schedule repository, cadence, and prompt body.
                </Dialog.Description>
                <fieldset
                  disabled={busyKey === "sched-save"}
                  className="flex-1 overflow-y-auto p-5 space-y-3 text-xs border-0 m-0"
                >
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">ID</span>
                      <input
                        required
                        type="text"
                        readOnly={drawerDraft.isEdit}
                        placeholder="weekly-deps"
                        className="field-input w-full font-mono text-xs"
                        value={drawerDraft.id}
                        onChange={(e) => {
                          if (drawerDraft.isEdit) return;
                          setDrawerDraft((d) => (d ? { ...d, id: e.target.value } : d));
                        }}
                      />
                    </label>
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">Repository</span>
                      <input
                        required
                        type="text"
                        list="schedule-repos"
                        className="field-input w-full font-mono text-xs"
                        value={drawerDraft.repo}
                        onChange={(e) =>
                          setDrawerDraft((d) => (d ? { ...d, repo: e.target.value } : d))
                        }
                      />
                      <datalist id="schedule-repos">
                        {repos.map((r) => (
                          <option key={r.name} value={r.name} />
                        ))}
                      </datalist>
                    </label>
                  </div>
                  <label className="block space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Title</span>
                    <input
                      type="text"
                      className="field-input w-full text-xs"
                      value={drawerDraft.title}
                      onChange={(e) =>
                        setDrawerDraft((d) => (d ? { ...d, title: e.target.value } : d))
                      }
                    />
                  </label>
                  <div className="grid grid-cols-3 gap-2">
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">Cadence</span>
                      <select
                        className="field-input w-full text-xs"
                        value={drawerDraft.cadence}
                        onChange={(e) =>
                          setDrawerDraft((d) => (d ? { ...d, cadence: e.target.value } : d))
                        }
                      >
                        <option value="once">Once</option>
                        <option value="1h">Every 1 hour</option>
                        <option value="3h">Every 3 hours</option>
                        <option value="6h">Every 6 hours</option>
                        <option value="12h">Every 12 hours</option>
                        <option value="daily">Daily</option>
                        <option value="weekly">Weekly</option>
                      </select>
                    </label>
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">Day</span>
                      <select
                        className="field-input w-full text-xs"
                        disabled={!needsDay}
                        value={drawerDraft.day}
                        onChange={(e) =>
                          setDrawerDraft((d) => (d ? { ...d, day: e.target.value } : d))
                        }
                      >
                        <option value="mon">Mon</option>
                        <option value="tue">Tue</option>
                        <option value="wed">Wed</option>
                        <option value="thu">Thu</option>
                        <option value="fri">Fri</option>
                        <option value="sat">Sat</option>
                        <option value="sun">Sun</option>
                      </select>
                    </label>
                    <label className="space-y-1">
                      <span className="font-semibold text-[var(--muted)]">At (HH:MM)</span>
                      <input
                        type="text"
                        disabled={!needsAt}
                        className="field-input w-full font-mono text-xs"
                        value={drawerDraft.at}
                        onChange={(e) =>
                          setDrawerDraft((d) => (d ? { ...d, at: e.target.value } : d))
                        }
                      />
                    </label>
                  </div>
                  <label className="flex items-center gap-2 cursor-pointer pt-1">
                    <input
                      type="checkbox"
                      checked={drawerDraft.pr}
                      onChange={(e) =>
                        setDrawerDraft((d) => (d ? { ...d, pr: e.target.checked } : d))
                      }
                    />
                    <span>Open a pull request when changes are produced</span>
                  </label>
                  <label className="block space-y-1">
                    <span className="font-semibold text-[var(--muted)]">Prompt</span>
                    <textarea
                      required
                      rows={8}
                      className="field-input w-full font-mono text-xs"
                      value={drawerDraft.prompt}
                      onChange={(e) =>
                        setDrawerDraft((d) => (d ? { ...d, prompt: e.target.value } : d))
                      }
                    />
                  </label>
                </fieldset>
                <div className="px-5 py-3.5 border-t border-[var(--line)] bg-[var(--raised)] flex justify-end gap-2">
                  <Dialog.Close asChild>
                    <button type="button" className="btn btn-sm">
                      Cancel
                    </button>
                  </Dialog.Close>
                  <button type="submit" className="btn btn-sm btn-primary" disabled={busyKey !== null}>
                    Save schedule
                  </button>
                </div>
              </form>
            ) : null}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </section>
  );
}
