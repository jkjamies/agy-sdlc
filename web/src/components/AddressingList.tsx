import { useState } from "react";
import type { ApiAddressingItem } from "../api/types";

interface AddressingListProps {
  items: ApiAddressingItem[];
  title?: string;
}

function severityPillClass(sev: string): string {
  const s = sev.toLowerCase();
  if (s === "critical" || s === "fail" || s === "error") return "pill pill-fail";
  if (s === "major" || s === "warn" || s === "warning") return "pill pill-need";
  if (s === "minor" || s === "question") return "pill pill-active";
  return "pill pill-muted";
}

export function AddressingList({ items, title = "Addressing in this round" }: AddressingListProps) {
  const [openKeys, setOpenKeys] = useState<Record<string, boolean>>({});

  if (items.length === 0) return null;

  return (
    <section className="surface-card p-4" data-testid="addressing-list">
      <div className="flex items-center justify-between gap-2 mb-3">
        <h3 className="text-sm font-semibold">{title}</h3>
        <span className="pill pill-muted tabular-nums">{items.length}</span>
      </div>
      <ul className="addr-list">
        {items.map((item, idx) => {
          const key = item.disclosureKey || `${item.kind}:${item.where}:${idx}`;
          const isOpen = !!openKeys[key];
          return (
            <li key={key} className="addr-item">
              <div className="addr-head">
                {item.kind ? <span className="pill pill-brand">{item.kind}</span> : null}
                {item.severity ? (
                  <span className={severityPillClass(item.severity)}>{item.severity}</span>
                ) : null}
                {item.where ? <code className="addr-where">{item.where}</code> : null}
              </div>
              {item.summary ? (
                <p className="text-sm mt-1.5 break-words">{item.summary}</p>
              ) : null}
              {item.detail ? (
                <details
                  className="mt-2"
                  open={isOpen}
                  onToggle={(e) => {
                    const nextOpen = (e.currentTarget as HTMLDetailsElement).open;
                    setOpenKeys((prev) =>
                      prev[key] === nextOpen ? prev : { ...prev, [key]: nextOpen },
                    );
                  }}
                >
                  <summary className="text-xs font-medium text-[var(--muted)] cursor-pointer select-none">
                    {isOpen ? "Hide detail" : "Show detail"}
                  </summary>
                  <pre className="mt-2 p-2.5 rounded-md bg-[var(--surface)] border border-[var(--line)] text-xs font-mono whitespace-pre-wrap break-words overflow-x-auto">
                    {item.detail}
                  </pre>
                </details>
              ) : null}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
