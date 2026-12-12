import { useEffect, useRef, useState, type FormEvent, type RefObject } from "react";
import * as Dialog from "@radix-ui/react-dialog";
import { GitPullRequest, X } from "lucide-react";

interface AdoptModalProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onAdopt: (ref: string) => Promise<boolean>;
  triggerRef?: RefObject<HTMLButtonElement | null>;
}

export function AdoptModal({ open, onOpenChange, onAdopt, triggerRef }: AdoptModalProps) {
  const [refValue, setRefValue] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const sessionRef = useRef(0);
  const inputRevRef = useRef(0);

  useEffect(() => {
    sessionRef.current += 1;
  }, [open]);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmed = refValue.trim();
    if (!trimmed || submitting) return;
    const submitSession = sessionRef.current;
    const submitRev = inputRevRef.current;
    setSubmitting(true);
    try {
      const ok = await onAdopt(trimmed);
      if (ok && sessionRef.current === submitSession && inputRevRef.current === submitRev) {
        setRefValue("");
        onOpenChange(false);
      }
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="dialog-overlay" />
        <Dialog.Content
          className="dialog-content"
          onCloseAutoFocus={(e) => {
            if (triggerRef?.current) {
              e.preventDefault();
              triggerRef.current.focus();
            }
          }}
        >
          <div className="flex items-center justify-between gap-2 mb-3">
            <Dialog.Title className="text-base font-semibold flex items-center gap-2">
              <GitPullRequest className="w-4 h-4 text-[var(--brand-ink)]" aria-hidden="true" />
              Adopt a pull request
            </Dialog.Title>
            <Dialog.Close asChild>
              <button
                type="button"
                aria-label="Close dialog"
                className="text-[var(--muted)] hover:text-[var(--fg)] p-1 rounded"
              >
                <X className="w-4 h-4" aria-hidden="true" />
              </button>
            </Dialog.Close>
          </div>
          <Dialog.Description className="text-sm text-[var(--muted)] mb-4">
            Hand an open pull request on GitHub to the orchestrator, or reconnect a dropped one.
          </Dialog.Description>
          <form onSubmit={handleSubmit} className="flex flex-col gap-3">
            <label htmlFor="adopt-pr-input" className="text-xs font-medium text-[var(--muted)]">
              Pull request URL, OWNER/REPO#N, or record ID
            </label>
            <input
              id="adopt-pr-input"
              type="text"
              value={refValue}
              onChange={(e) => {
                inputRevRef.current += 1;
                setRefValue(e.target.value);
              }}
              placeholder="https://github.com/org/repo/pull/42 or org/repo#42"
              className="field-input w-full"
              required
              autoFocus
            />
            <div className="flex justify-end gap-2 mt-2">
              <Dialog.Close asChild>
                <button type="button" className="btn">
                  Cancel
                </button>
              </Dialog.Close>
              <button type="submit" className="btn btn-primary" disabled={submitting || !refValue.trim()}>
                {submitting ? "Adopting…" : "Adopt pull request"}
              </button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
