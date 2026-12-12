import { useState } from "react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiTeamsState } from "../../api/types";
import { SetupSwitch } from "./SetupSwitch";

interface NotificationsSectionProps {
  client: ApiClient;
  notify: boolean;
  teams: ApiTeamsState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

export function NotificationsSection({
  client,
  notify,
  teams,
  onToast,
  onRefresh,
}: NotificationsSectionProps) {
  const [webhookUrl, setWebhookUrl] = useState("");
  const [busyKey, setBusyKey] = useState<string | null>(null);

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

  return (
    <div className="space-y-5" data-testid="setup-notifications-section">
      {/* macOS Notifications */}
      <section className="surface-card p-4 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-base font-bold">macOS notifications</h2>
            <p className="text-xs text-[var(--muted)] mt-0.5">
              Native desktop alerts when a plan awaits approval, a PR is ready, or work needs a person.
            </p>
          </div>
          <label className="inline-flex items-center gap-2 text-xs font-semibold">
            <SetupSwitch
              checked={notify}
              disabled={busyKey !== null}
              label="Enable macOS notifications"
              onCheckedChange={(on) =>
                runAction("notify-on", "notify-on", { on }, `Notifications ${on ? "enabled" : "disabled"}.`)
              }
            />
            <span>{notify ? "On" : "Off"}</span>
          </label>
        </div>
        <div>
          <button
            type="button"
            className="btn btn-sm"
            disabled={busyKey !== null}
            onClick={() => runAction("notify-test", "notify", {}, "Sent test notification.")}
          >
            Send test notification
          </button>
        </div>
      </section>

      {/* Microsoft Teams */}
      <section className="surface-card p-4 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-base font-bold">Microsoft Teams</h2>
            <p className="text-xs text-[var(--muted)] mt-0.5">
              Post status cards to a Teams webhook. Saved webhook URLs are never echoed back.
            </p>
          </div>
          <label className="inline-flex items-center gap-2 text-xs font-semibold">
            <SetupSwitch
              checked={!teams.off}
              disabled={busyKey !== null}
              label="Enable Microsoft Teams"
              onCheckedChange={(on) =>
                runAction("teams-on", "teams-on", { on }, `Teams ${on ? "enabled" : "disabled"}.`)
              }
            />
            <span>{teams.off ? "Off" : "On"}</span>
          </label>
        </div>

        <div className="space-y-1 text-xs">
          <label htmlFor="teams-webhook" className="font-semibold text-[var(--muted)] flex items-center gap-2">
            <span>Webhook URL</span>
            {teams.hasWebhook ? <span className="pill pill-done">Saved</span> : null}
          </label>
          <input
            id="teams-webhook"
            type="password"
            autoComplete="off"
            disabled={busyKey !== null}
            placeholder={
              teams.hasWebhook ? "Leave blank to test saved webhook or paste new URL" : "https://..."
            }
            className="field-input w-full font-mono text-xs"
            value={webhookUrl}
            onChange={(e) => setWebhookUrl(e.target.value)}
          />
        </div>

        <div className="flex flex-wrap justify-end gap-2">
          <button
            type="button"
            className="btn btn-sm"
            disabled={busyKey !== null}
            onClick={() =>
              runAction(
                "teams-test",
                "teams",
                { webhookUrl, save: false },
                "Teams test message sent.",
              )
            }
          >
            Test
          </button>
          <button
            type="button"
            className="btn btn-sm btn-primary"
            disabled={busyKey !== null}
            onClick={async () => {
              const ok = await runAction(
                "teams-save",
                "teams",
                { webhookUrl, save: true },
                "Saved Teams webhook.",
              );
              if (ok) setWebhookUrl("");
            }}
          >
            Test and save
          </button>
        </div>
      </section>
    </div>
  );
}
