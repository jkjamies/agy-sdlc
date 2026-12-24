import { useEffect, useMemo, useRef, useState } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { Search, X } from "lucide-react";
import { ApiClient, ApiError } from "../../api/client";
import type { ApiAgentModelState, ApiAgyModel } from "../../api/types";

interface ModelsSectionProps {
  client: ApiClient;
  agent: ApiAgentModelState;
  onToast: (tone: "ok" | "error", message: string) => void;
  onRefresh: () => void;
}

export function ModelsSection({ client, agent, onToast, onRefresh }: ModelsSectionProps) {
  const [defaultModel, setDefaultModel] = useState(agent.default);
  const [routeModel, setRouteModel] = useState(agent.route ?? "");
  const [triageModel, setTriageModel] = useState(agent.triage ?? "");
  const [planModel, setPlanModel] = useState(agent.plan);
  const [reviewModel, setReviewModel] = useState(agent.review ?? "");
  const [hydratorModel, setHydratorModel] = useState(agent.hydrator);
  const [verifyModel, setVerifyModel] = useState(agent.verify ?? "");
  const [rules, setRules] = useState(agent.rules);
  const dirtyRef = useRef(false);
  const [busy, setBusy] = useState(false);

  const [browserOpen, setBrowserOpen] = useState(false);
  const [models, setModels] = useState<ApiAgyModel[]>([]);
  const [modelsLoading, setModelsLoading] = useState(false);
  const [modelsFilter, setModelsFilter] = useState("");

  useEffect(() => {
    if (dirtyRef.current) return;
    setDefaultModel(agent.default);
    setRouteModel(agent.route ?? "");
    setTriageModel(agent.triage ?? "");
    setPlanModel(agent.plan);
    setReviewModel(agent.review ?? "");
    setHydratorModel(agent.hydrator);
    setVerifyModel(agent.verify ?? "");
    setRules(agent.rules);
  }, [
    agent.default,
    agent.route,
    agent.triage,
    agent.plan,
    agent.review,
    agent.hydrator,
    agent.verify,
    agent.rules,
  ]);

  const filteredModels = useMemo(() => {
    const q = modelsFilter.trim().toLowerCase();
    if (!q) return models;
    return models.filter(
      (m) => m.id.toLowerCase().includes(q) || m.label.toLowerCase().includes(q),
    );
  }, [models, modelsFilter]);

  const openModelsBrowser = async () => {
    if (busy) return;
    setBrowserOpen(true);
    setModelsLoading(true);
    try {
      const res = await client.getModels();
      setModels(res.models ?? []);
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setModelsLoading(false);
    }
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    try {
      const res = await client.postSetup("agent-model", {
        default: defaultModel,
        route: routeModel,
        triage: triageModel,
        plan: planModel,
        review: reviewModel,
        hydrator: hydratorModel,
        verify: verifyModel,
        rules,
      });
      onToast("ok", res.message || "Saved model routing.");
      dirtyRef.current = false;
      onRefresh();
    } catch (err) {
      onToast("error", err instanceof ApiError ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="surface-card p-4 space-y-4" data-testid="setup-models-section">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-base font-bold">Agent models</h2>
          <p className="text-xs text-[var(--muted)] mt-0.5">
            Default implementation, routing, triage, planning, adversarial review, hydrator, and UI
            verifier models plus per-task routing rules.
          </p>
        </div>
        <button type="button" className="btn btn-sm" disabled={busy} onClick={openModelsBrowser}>
          Browse agy models
        </button>
      </div>

      <form onSubmit={handleSave} className="space-y-4 text-xs">
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3 items-end">
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Default (built-in: {agent.builtin || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={defaultModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setDefaultModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Route (built-in: {agent.builtinRoute || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={routeModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setRouteModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Triage (built-in: {agent.builtinTriage || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={triageModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setTriageModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Plan (built-in: {agent.builtinPlan || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={planModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setPlanModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Review (built-in: {agent.builtinReview || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={reviewModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setReviewModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              Hydrator (built-in: {agent.builtinHydrator || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={hydratorModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setHydratorModel(e.target.value);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="block font-semibold text-[var(--muted)]">
              UI Verifier (built-in: {agent.builtinVerify || "auto"})
            </span>
            <input
              type="text"
              disabled={busy}
              className="field-input w-full font-mono text-xs"
              value={verifyModel}
              onChange={(e) => {
                dirtyRef.current = true;
                setVerifyModel(e.target.value);
              }}
            />
          </label>
        </div>

        <label className="block space-y-1">
          <span className="font-semibold text-[var(--muted)]">Routing rules</span>
          <textarea
            rows={7}
            disabled={busy}
            className="field-input w-full font-mono text-xs leading-relaxed"
            value={rules}
            onChange={(e) => {
              dirtyRef.current = true;
              setRules(e.target.value);
            }}
          />
        </label>

        <div className="flex justify-end">
          <button type="submit" className="btn btn-sm btn-primary" disabled={busy}>
            Save models
          </button>
        </div>
      </form>

      {/* Searchable agy models modal */}
      <Dialog.Root open={browserOpen} onOpenChange={setBrowserOpen}>
        <Dialog.Portal>
          <Dialog.Overlay className="dialog-overlay" />
          <Dialog.Content className="dialog-content dialog-wide space-y-3">
            <div className="flex items-center justify-between">
              <Dialog.Title className="text-base font-bold">Available agy models</Dialog.Title>
              <Dialog.Close asChild>
                <button type="button" className="btn btn-sm" aria-label="Close">
                  <X className="w-4 h-4" aria-hidden="true" />
                </button>
              </Dialog.Close>
            </div>
            <Dialog.Description className="text-xs text-[var(--muted)]">
              Click a model to populate the Default model field.
            </Dialog.Description>
            <div className="relative">
              <Search
                className="w-3.5 h-3.5 text-[var(--faint)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none"
                aria-hidden="true"
              />
              <input
                type="search"
                aria-label="Filter agy models"
                placeholder="Search model ID or label…"
                className="field-input w-full pl-8 text-xs"
                value={modelsFilter}
                onChange={(e) => setModelsFilter(e.target.value)}
              />
            </div>
            {modelsLoading ? (
              <p className="text-xs text-[var(--muted)] py-4 text-center">Loading models…</p>
            ) : filteredModels.length === 0 ? (
              <p className="text-xs text-[var(--muted)] py-4 text-center">No matching models.</p>
            ) : (
              <ul className="max-h-72 overflow-y-auto divide-y divide-[var(--line)] list-none m-0 p-0">
                {filteredModels.map((m) => (
                  <li key={m.id} className="py-2 flex items-center justify-between gap-2 text-xs">
                    <div className="min-w-0">
                      <div className="font-mono font-semibold truncate">{m.id}</div>
                      {m.label ? (
                        <div className="text-[var(--muted)] truncate">{m.label}</div>
                      ) : null}
                    </div>
                    <button
                      type="button"
                      className="btn btn-sm"
                      disabled={busy}
                      onClick={() => {
                        dirtyRef.current = true;
                        setDefaultModel(m.id);
                        setBrowserOpen(false);
                      }}
                    >
                      Use as default
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>
    </section>
  );
}
