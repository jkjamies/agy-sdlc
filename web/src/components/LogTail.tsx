import { useEffect, useRef, useState } from "react";
import { ArrowDown } from "lucide-react";

interface LogTailProps {
  title: string;
  content: string;
  path?: string;
  truncated?: boolean;
  emptyText?: string;
  testId?: string;
}

const BOTTOM_THRESHOLD_PX = 24;

export function LogTail({
  title,
  content,
  path,
  truncated,
  emptyText = "No output yet.",
  testId = "log-tail",
}: LogTailProps) {
  const preRef = useRef<HTMLPreElement | null>(null);
  const pinnedRef = useRef(true);
  const [pinned, setPinned] = useState(true);

  const handleScroll = () => {
    const el = preRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    const isNearBottom = distanceFromBottom <= BOTTOM_THRESHOLD_PX;
    if (pinnedRef.current !== isNearBottom) {
      pinnedRef.current = isNearBottom;
      setPinned(isNearBottom);
    }
  };

  useEffect(() => {
    const el = preRef.current;
    if (!el || !pinnedRef.current) return;
    el.scrollTop = el.scrollHeight;
  }, [content]);

  const jumpToBottom = () => {
    const el = preRef.current;
    if (!el) return;
    pinnedRef.current = true;
    setPinned(true);
    el.scrollTop = el.scrollHeight;
  };

  return (
    <section className="surface-card overflow-hidden" data-testid={testId}>
      <div className="px-4 py-2.5 border-b border-[var(--line)] flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <h3 className="text-sm font-semibold">{title}</h3>
            {truncated ? <span className="pill pill-muted">tail</span> : null}
          </div>
          {path ? (
            <p className="text-[11px] font-mono text-[var(--faint)] truncate" title={path}>
              {path}
            </p>
          ) : null}
        </div>
        {!pinned ? (
          <button type="button" className="btn btn-sm" onClick={jumpToBottom}>
            <ArrowDown className="w-3.5 h-3.5" aria-hidden="true" />
            Follow tail
          </button>
        ) : (
          <span className="text-[11px] text-[var(--faint)]">Following tail</span>
        )}
      </div>
      <pre
        ref={preRef}
        onScroll={handleScroll}
        className="m-0 p-3.5 max-h-80 overflow-y-auto overflow-x-auto text-xs font-mono leading-relaxed bg-[var(--raised)] whitespace-pre-wrap break-words"
      >
        {content || emptyText}
      </pre>
    </section>
  );
}
