interface BarMeterProps {
  value: number;
  max: number;
  tone?: "active" | "done" | "need" | "fail" | "brand";
  label?: string;
}

const TONE_CLASS: Record<NonNullable<BarMeterProps["tone"]>, string> = {
  active: "fill-[var(--st-active)]",
  done: "fill-[var(--st-done)]",
  need: "fill-[var(--st-need)]",
  fail: "fill-[var(--st-fail)]",
  brand: "fill-[var(--brand)]",
};

export function BarMeter({ value, max, tone = "active", label }: BarMeterProps) {
  const safeMax = max > 0 ? max : 1;
  const pct = Math.max(0, Math.min(100, Math.round((value / safeMax) * 100)));
  return (
    <svg
      viewBox="0 0 100 8"
      preserveAspectRatio="none"
      className="w-full h-2 rounded-full overflow-hidden block"
      role={label ? "img" : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
    >
      <rect x="0" y="0" width="100" height="8" rx="4" className="fill-[var(--line)]" />
      {pct > 0 ? <rect x="0" y="0" width={pct} height="8" rx="4" className={TONE_CLASS[tone]} /> : null}
    </svg>
  );
}
