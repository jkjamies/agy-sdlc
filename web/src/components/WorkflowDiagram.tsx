import { useMemo } from "react";
import { Loader2 } from "lucide-react";
import type { ApiWorkflow, ApiWorkflowStage, WorkflowStageKind } from "../api/types";
import { computeWorkflowLayout, type CycleArcLayout, type RolledStatus } from "./workflowLayout";

export type RecordTabKey = "workflow" | "overview" | "checks" | "verification" | "patch" | "passes";

interface WorkflowDiagramProps {
  workflow: ApiWorkflow;
  onSelectTab?: (tab: RecordTabKey) => void;
}

const EXEC_META: Record<WorkflowStageKind, { symbol: string; label: string; cls: string }> = {
  llm: { symbol: "✦", label: "LLM", cls: "wf-exec-llm" },
  cli: { symbol: "▸", label: "CLI", cls: "wf-exec-cli" },
  human: { symbol: "●", label: "Human", cls: "wf-exec-human" },
  go: { symbol: "⚙", label: "Go", cls: "wf-exec-go" },
};

function stageCardClass(st: ApiWorkflowStage): string {
  if (st.state === "need" && st.tone === "fail") return "wf-card wf-card-fail";
  if (st.state === "need") return "wf-card wf-card-need";
  if (st.state === "active") return "wf-card wf-card-active";
  if (st.state === "done") return "wf-card wf-card-done";
  if (st.state === "skipped") return "wf-card wf-card-skipped";
  return "wf-card wf-card-todo";
}

function StatusGlyph({ state, tone }: { state: string; tone?: string }) {
  if (state === "done") {
    return (
      <span className="text-[var(--st-done)] font-bold text-xs leading-none" aria-hidden="true">
        ✓
      </span>
    );
  }
  if (state === "active") {
    return (
      <Loader2
        className="w-3.5 h-3.5 text-[var(--st-active)] spin-icon shrink-0"
        aria-hidden="true"
      />
    );
  }
  if (state === "need" && tone === "fail") {
    return (
      <span className="text-[var(--st-fail)] font-bold text-xs leading-none" aria-hidden="true">
        ✕
      </span>
    );
  }
  if (state === "need") {
    return (
      <span className="text-[var(--st-need)] font-bold text-xs leading-none" aria-hidden="true">
        !
      </span>
    );
  }
  if (state === "skipped") {
    return (
      <span className="text-[var(--faint)] font-semibold text-xs leading-none" aria-hidden="true">
        –
      </span>
    );
  }
  return (
    <span className="text-[var(--faint)] text-[10px] leading-none" aria-hidden="true">
      ○
    </span>
  );
}

function ExecMicroTag({ kind, label }: { kind: WorkflowStageKind; label?: string }) {
  const meta = EXEC_META[kind] ?? EXEC_META.go;
  return (
    <span className={`wf-exec-tag ${meta.cls}`}>
      <span aria-hidden="true">{meta.symbol}</span>
      <span className="truncate">{label || meta.label}</span>
    </span>
  );
}

function moduleStrokeClass(state: RolledStatus): string {
  switch (state) {
    case "fail":
      return "wf-mod-fail";
    case "need":
      return "wf-mod-need";
    case "active":
      return "wf-mod-active";
    case "done":
      return "wf-mod-done";
    default:
      return "wf-mod-todo";
  }
}

function moduleTextColor(state: RolledStatus): string {
  switch (state) {
    case "fail":
      return "var(--st-fail)";
    case "need":
      return "var(--st-need)";
    case "active":
      return "var(--st-active)";
    case "done":
      return "var(--st-done)";
    default:
      return "var(--muted)";
  }
}

function arcVisual(state: string): {
  strokeClass: string;
  arrowClass: string;
  pillFill: string;
  pillStroke: string;
  pillText: string;
  animated: boolean;
} {
  switch (state) {
    case "active":
      return {
        strokeClass: "wf-arc-active wf-arc-animated",
        arrowClass: "wf-arrow-active",
        pillFill: "var(--surface)",
        pillStroke: "var(--st-active)",
        pillText: "var(--st-active)",
        animated: true,
      };
    case "warn":
      return {
        strokeClass: "wf-arc-warn",
        arrowClass: "wf-arrow-warn",
        pillFill: "var(--surface)",
        pillStroke: "var(--st-fail)",
        pillText: "var(--st-fail)",
        animated: false,
      };
    case "used":
      return {
        strokeClass: "wf-arc-used",
        arrowClass: "wf-arrow-used",
        pillFill: "var(--surface)",
        pillStroke: "var(--st-done)",
        pillText: "var(--st-done)",
        animated: false,
      };
    default:
      return {
        strokeClass: "wf-arc-unused",
        arrowClass: "wf-arrow-unused",
        pillFill: "var(--raised)",
        pillStroke: "var(--line-strong)",
        pillText: "var(--faint)",
        animated: false,
      };
  }
}

function connectorStroke(state: string): { stroke: string; fill: string; animated: boolean } {
  switch (state) {
    case "active":
      return { stroke: "var(--st-active)", fill: "var(--st-active)", animated: true };
    case "done":
      return { stroke: "var(--st-done)", fill: "var(--st-done)", animated: false };
    case "warn":
      return { stroke: "var(--st-need)", fill: "var(--st-need)", animated: false };
    default:
      return { stroke: "var(--line-strong)", fill: "var(--line-strong)", animated: false };
  }
}

function targetTabForStage(st: ApiWorkflowStage): RecordTabKey | null {
  switch (st.id) {
    case "plan":
    case "intake":
    case "route":
    case "triage":
    case "approval":
      return "overview";
    case "agent":
      return "workflow";
    case "checks":
    case "review":
      return "checks";
    case "open_pr":
    case "merged":
      return st.external ? null : "overview";
    default:
      return null;
  }
}

function cyclePillLabel(arc: CycleArcLayout): string {
  const badge = arc.cycle.badge.trim();
  if (badge) return badge;
  return arc.cycle.state === "warn" ? `! ${arc.cycle.label}` : arc.cycle.label;
}

function ArcLayer({ arcs }: { arcs: CycleArcLayout[] }) {
  return (
    <>
      {arcs.map((arc) => {
        const vis = arcVisual(arc.cycle.state);
        const text = cyclePillLabel(arc);
        const pillWidth = Math.max(66, text.length * 6.4 + 16);
        const pillX = Math.max(4, Math.min(1000 - pillWidth - 4, arc.midX - pillWidth / 2));
        const pillY = arc.midY - 10;
        return (
          <g key={arc.cycle.id} data-cycle-id={arc.cycle.id} data-cycle-state={arc.cycle.state}>
            <title>{arc.cycle.ariaLabel || text}</title>
            <path d={arc.path} className={vis.strokeClass} strokeWidth={1.75} />
            <path d={arc.arrowPath} className={vis.arrowClass} />
            <rect
              x={pillX}
              y={pillY}
              width={pillWidth}
              height={20}
              rx={10}
              fill={vis.pillFill}
              stroke={vis.pillStroke}
              strokeWidth={1.25}
            />
            <text
              x={pillX + pillWidth / 2}
              y={arc.midY + 3.5}
              textAnchor="middle"
              fontSize={10.5}
              fontWeight={600}
              fill={vis.pillText}
            >
              {text}
            </text>
          </g>
        );
      })}
    </>
  );
}

export function WorkflowDiagram({ workflow, onSelectTab }: WorkflowDiagramProps) {
  const layout = useMemo(() => computeWorkflowLayout(workflow), [workflow]);

  const callConn = workflow.hydrator.connectors.find((c) => c.id === "call");
  const retConn = workflow.hydrator.connectors.find((c) => c.id === "return");
  const callVis = connectorStroke(callConn?.state ?? "unused");
  const retVis = connectorStroke(retConn?.state ?? "unused");
  const hyd = layout.hydrator;
  const hydNativeMeta = EXEC_META[workflow.hydrator.native.kind] ?? EXEC_META.go;
  const hydMcpMeta = EXEC_META[workflow.hydrator.mcp.kind] ?? EXEC_META.llm;

  return (
    <section
      className="surface-card p-4"
      aria-label={workflow.summary || "Orchestrator workflow diagram"}
      data-testid="workflow-diagram"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
        <div>
          <h2 className="text-sm font-semibold">Orchestrator workflow</h2>
          {workflow.summary ? (
            <p className="text-xs text-[var(--muted)] mt-0.5">{workflow.summary}</p>
          ) : null}
        </div>
        <div className="flex flex-wrap items-center gap-1.5 text-[11px]" aria-label="Executor legend">
          {workflow.legend.map((item) => {
            const meta = EXEC_META[item.kind] ?? EXEC_META.go;
            return (
              <span key={item.kind} className={`wf-exec-tag ${meta.cls}`}>
                <span aria-hidden="true">{meta.symbol}</span>
                <span>{item.label || meta.label}</span>
                <span className="opacity-75 tabular-nums">{item.count}</span>
              </span>
            );
          })}
        </div>
      </div>

      <div className="wf-wrap">
        <div className="wf-board">
          {/* Top feedback arcs (e.g. replan) */}
          <svg
            viewBox={`0 0 ${layout.viewBoxWidth} ${layout.topHeight}`}
            className="w-full block overflow-visible"
            role="img"
            aria-label="Top workflow feedback loops"
          >
            <ArcLayer arcs={layout.topCycles} />
          </svg>

          {/* Module outline header strip + stage cards */}
          <div className="relative">
            {/* Rolled-up dotted Go-package module outlines */}
            <svg
              viewBox={`0 0 ${layout.viewBoxWidth} 126`}
              preserveAspectRatio="none"
              className="absolute inset-0 w-full h-full pointer-events-none"
              aria-hidden="true"
            >
              {layout.modules.map((mod) => (
                <g key={`${mod.id}:${mod.startIndex}`} data-module-id={mod.id} data-module-state={mod.state}>
                  <rect
                    x={mod.x}
                    y={2}
                    width={mod.width}
                    height={122}
                    rx={10}
                    fill="none"
                    className={moduleStrokeClass(mod.state)}
                    strokeWidth={1.5}
                    strokeDasharray="4 3"
                  />
                </g>
              ))}
            </svg>

            {/* Module labels row (aligned to exact module spans via flex proportions) */}
            <svg
              viewBox={`0 0 ${layout.viewBoxWidth} 20`}
              className="w-full block"
              aria-hidden="true"
            >
              {layout.modules.map((mod) => (
                <text
                  key={`${mod.id}:${mod.startIndex}`}
                  x={mod.x + 8}
                  y={14}
                  fontSize={10.5}
                  fontWeight={700}
                  fill={moduleTextColor(mod.state)}
                >
                  {mod.label}
                </text>
              ))}
            </svg>

            {/* Dynamic N-column stage cards */}
            <div className="flex items-stretch gap-1.5 px-1.5 pt-1 pb-2.5">
              {layout.stages.map(({ stage }) => {
                const tabTarget = targetTabForStage(stage);
                const cardCls = stageCardClass(stage);
                const content = (
                  <>
                    <div className="flex items-center justify-between gap-1 min-w-0">
                      <span className="text-xs font-semibold truncate">{stage.label}</span>
                      <StatusGlyph state={stage.state} tone={stage.tone} />
                    </div>
                    <ExecMicroTag kind={stage.kind} label={stage.kindLabel} />
                    <span className="text-[11px] text-[var(--muted)] leading-tight line-clamp-2 min-h-[1.6rem]">
                      {stage.caption || stage.stateLabel}
                    </span>
                  </>
                );

                if (stage.external && stage.href) {
                  return (
                    <a
                      key={stage.id}
                      href={stage.href}
                      target="_blank"
                      rel="noopener noreferrer"
                      aria-label={stage.ariaLabel || stage.label}
                      data-stage-id={stage.id}
                      data-stage-state={stage.state}
                      className={`flex-1 min-w-0 hover:brightness-110 transition ${cardCls}`}
                    >
                      {content}
                    </a>
                  );
                }

                if (tabTarget && onSelectTab) {
                  return (
                    <button
                      key={stage.id}
                      type="button"
                      onClick={() => onSelectTab(tabTarget)}
                      aria-label={stage.ariaLabel || stage.label}
                      data-stage-id={stage.id}
                      data-stage-state={stage.state}
                      className={`flex-1 min-w-0 cursor-pointer hover:brightness-110 transition ${cardCls}`}
                    >
                      {content}
                    </button>
                  );
                }

                return (
                  <div
                    key={stage.id}
                    data-stage-id={stage.id}
                    data-stage-state={stage.state}
                    className={`flex-1 min-w-0 ${cardCls}`}
                  >
                    {content}
                    <span className="sr-only">
                      Status: {stage.stateLabel || stage.state}
                    </span>
                  </div>
                );
              })}
            </div>
          </div>

          {/* Bottom SVG: Hydrator utility pod + vertical call/return arrows + bottom feedback arcs */}
          <svg
            viewBox={`0 0 ${layout.viewBoxWidth} ${layout.bottomHeight}`}
            className="w-full block overflow-visible"
            role="img"
            aria-label={workflow.hydrator.ariaLabel || "Hydrator pod and bottom feedback loops"}
          >
            {/* Hydrator vertical call & return connectors */}
            <g data-testid="hydrator-connectors">
              <path
                d={hyd.callPath}
                stroke={callVis.stroke}
                strokeWidth={1.5}
                strokeDasharray="4 3"
                fill="none"
                className={callVis.animated ? "wf-arc-animated" : undefined}
              />
              <path d={hyd.callArrow} fill={callVis.fill} />
              <text
                x={hyd.callX - 6}
                y={hyd.y / 2 + 3}
                textAnchor="end"
                fontSize={9.5}
                fill="var(--muted)"
              >
                {callConn?.label || "hydrate"}
              </text>

              <path
                d={hyd.returnPath}
                stroke={retVis.stroke}
                strokeWidth={1.5}
                strokeDasharray="4 3"
                fill="none"
                className={retVis.animated ? "wf-arc-animated" : undefined}
              />
              <path d={hyd.returnArrow} fill={retVis.fill} />
              <text
                x={hyd.returnX + 6}
                y={hyd.y / 2 + 3}
                textAnchor="start"
                fontSize={9.5}
                fill="var(--muted)"
              >
                {retConn?.label || "context"}
              </text>
            </g>

            {/* Off-flow Hydrator pod docked under planner */}
            <g data-testid="hydrator-pod" data-hydrator-state={hyd.state}>
              <rect
                x={hyd.x}
                y={hyd.y}
                width={hyd.width}
                height={hyd.height}
                rx={10}
                fill="var(--surface)"
                className={moduleStrokeClass(hyd.state)}
                strokeWidth={1.5}
                strokeDasharray="4 3"
              />
              <text
                x={hyd.x + 10}
                y={hyd.y + 16}
                fontSize={10.5}
                fontWeight={700}
                fill={moduleTextColor(hyd.state)}
              >
                {workflow.hydrator.label || "hydrator"}
              </text>
              {workflow.hydrator.triggers ? (
                <text
                  x={hyd.x + hyd.width - 10}
                  y={hyd.y + 16}
                  textAnchor="end"
                  fontSize={9.5}
                  fill="var(--faint)"
                >
                  {workflow.hydrator.triggers}
                </text>
              ) : null}

              {/* Native sub-card */}
              <g>
                <rect
                  x={hyd.x + 10}
                  y={hyd.y + 24}
                  width={Math.max(60, (hyd.width - 28) / 2)}
                  height={50}
                  rx={6}
                  fill="var(--raised)"
                  stroke={
                    workflow.hydrator.native.state === "done"
                      ? "var(--st-done)"
                      : workflow.hydrator.native.state === "active"
                        ? "var(--st-active)"
                        : workflow.hydrator.native.state === "need" &&
                            workflow.hydrator.native.tone === "fail"
                          ? "var(--st-fail)"
                          : "var(--line-strong)"
                  }
                  strokeWidth={1.25}
                />
                <text
                  x={hyd.x + 18}
                  y={hyd.y + 40}
                  fontSize={10.5}
                  fontWeight={600}
                  fill="var(--fg)"
                >
                  {workflow.hydrator.native.label || "Native"}
                </text>
                <text
                  x={hyd.x + 18}
                  y={hyd.y + 54}
                  fontSize={9.5}
                  fontWeight={600}
                  fill={`var(--ex-${workflow.hydrator.native.kind || "go"})`}
                >
                  {`${hydNativeMeta.symbol} ${workflow.hydrator.native.kindLabel || hydNativeMeta.label}`}
                </text>
                <text x={hyd.x + 18} y={hyd.y + 66} fontSize={9} fill="var(--muted)">
                  {(workflow.hydrator.native.caption || workflow.hydrator.native.stateLabel).slice(
                    0,
                    22,
                  )}
                </text>
              </g>

              {/* MCP sub-card */}
              <g>
                <rect
                  x={hyd.x + 18 + Math.max(60, (hyd.width - 28) / 2)}
                  y={hyd.y + 24}
                  width={Math.max(60, (hyd.width - 28) / 2)}
                  height={50}
                  rx={6}
                  fill="var(--raised)"
                  stroke={
                    workflow.hydrator.mcp.state === "done"
                      ? "var(--st-done)"
                      : workflow.hydrator.mcp.state === "active"
                        ? "var(--st-active)"
                        : workflow.hydrator.mcp.state === "need" &&
                            workflow.hydrator.mcp.tone === "fail"
                          ? "var(--st-fail)"
                          : "var(--line-strong)"
                  }
                  strokeWidth={1.25}
                />
                <text
                  x={hyd.x + 26 + Math.max(60, (hyd.width - 28) / 2)}
                  y={hyd.y + 40}
                  fontSize={10.5}
                  fontWeight={600}
                  fill="var(--fg)"
                >
                  {workflow.hydrator.mcp.label || "MCP"}
                </text>
                <text
                  x={hyd.x + 26 + Math.max(60, (hyd.width - 28) / 2)}
                  y={hyd.y + 54}
                  fontSize={9.5}
                  fontWeight={600}
                  fill={`var(--ex-${workflow.hydrator.mcp.kind || "llm"})`}
                >
                  {`${hydMcpMeta.symbol} ${workflow.hydrator.mcp.kindLabel || hydMcpMeta.label}`}
                </text>
                <text
                  x={hyd.x + 26 + Math.max(60, (hyd.width - 28) / 2)}
                  y={hyd.y + 66}
                  fontSize={9}
                  fill="var(--muted)"
                >
                  {(workflow.hydrator.mcp.caption || workflow.hydrator.mcp.stateLabel).slice(0, 22)}
                </text>
              </g>
            </g>

            {/* Off-flow Verifier pod docked under validator (Repro + Verify) */}
            {workflow.verifier && layout.verifier ? (() => {
              const ver = layout.verifier;
              const vdata = workflow.verifier;
              const rcConn = vdata.connectors.find((c) => c.id === "repro-call");
              const rrConn = vdata.connectors.find((c) => c.id === "repro-return");
              const vcConn = vdata.connectors.find((c) => c.id === "verify-call");
              const vrConn = vdata.connectors.find((c) => c.id === "verify-return");
              const rcVis = connectorStroke(rcConn?.state ?? "unused");
              const rrVis = connectorStroke(rrConn?.state ?? "unused");
              const vcVis = connectorStroke(vcConn?.state ?? "unused");
              const vrVis = connectorStroke(vrConn?.state ?? "unused");
              const reproMeta = EXEC_META[vdata.repro.kind] ?? EXEC_META.llm;
              const verifyMeta = EXEC_META[vdata.verify.kind] ?? EXEC_META.llm;
              const cardW = Math.max(60, (ver.width - 28) / 2);
              const subStroke = (st: ApiWorkflowStage) =>
                st.state === "done"
                  ? "var(--st-done)"
                  : st.state === "active"
                    ? "var(--st-active)"
                    : st.state === "need" && st.tone === "fail"
                      ? "var(--st-fail)"
                      : st.state === "need"
                        ? "var(--st-need)"
                        : "var(--line-strong)";

              return (
                <>
                  <g data-testid="verifier-connectors">
                    <path
                      d={ver.reproCallPath}
                      stroke={rcVis.stroke}
                      strokeWidth={1.5}
                      strokeDasharray="4 3"
                      fill="none"
                      className={rcVis.animated ? "wf-arc-animated" : undefined}
                    />
                    <path d={ver.reproCallArrow} fill={rcVis.fill} />
                    <path
                      d={ver.reproReturnPath}
                      stroke={rrVis.stroke}
                      strokeWidth={1.5}
                      strokeDasharray="4 3"
                      fill="none"
                      className={rrVis.animated ? "wf-arc-animated" : undefined}
                    />
                    <path d={ver.reproReturnArrow} fill={rrVis.fill} />

                    <path
                      d={ver.verifyCallPath}
                      stroke={vcVis.stroke}
                      strokeWidth={1.5}
                      strokeDasharray="4 3"
                      fill="none"
                      className={vcVis.animated ? "wf-arc-animated" : undefined}
                    />
                    <path d={ver.verifyCallArrow} fill={vcVis.fill} />
                    <path
                      d={ver.verifyReturnPath}
                      stroke={vrVis.stroke}
                      strokeWidth={1.5}
                      strokeDasharray="4 3"
                      fill="none"
                      className={vrVis.animated ? "wf-arc-animated" : undefined}
                    />
                    <path d={ver.verifyReturnArrow} fill={vrVis.fill} />
                  </g>

                  <g
                    data-testid="verifier-pod"
                    data-verifier-state={ver.state}
                    role={onSelectTab ? "button" : undefined}
                    tabIndex={onSelectTab ? 0 : undefined}
                    aria-label={vdata.ariaLabel || "Verifier pod"}
                    className={onSelectTab ? "cursor-pointer" : undefined}
                    onClick={onSelectTab ? () => onSelectTab("verification") : undefined}
                    onKeyDown={
                      onSelectTab
                        ? (e) => {
                            if (e.key === "Enter" || e.key === " ") {
                              e.preventDefault();
                              onSelectTab("verification");
                            }
                          }
                        : undefined
                    }
                  >
                    <rect
                      x={ver.x}
                      y={ver.y}
                      width={ver.width}
                      height={ver.height}
                      rx={10}
                      fill="var(--surface)"
                      className={moduleStrokeClass(ver.state)}
                      strokeWidth={1.5}
                      strokeDasharray="4 3"
                    />
                    <text
                      x={ver.x + 10}
                      y={ver.y + 16}
                      fontSize={10.5}
                      fontWeight={700}
                      fill={moduleTextColor(ver.state)}
                    >
                      {vdata.label || "verifier"}
                    </text>
                    {vdata.triggers ? (
                      <text
                        x={ver.x + ver.width - 10}
                        y={ver.y + 16}
                        textAnchor="end"
                        fontSize={9.5}
                        fill="var(--faint)"
                      >
                        {vdata.triggers}
                      </text>
                    ) : null}

                    {/* Repro sub-card */}
                    <g data-testid="verifier-repro-card" data-stage-state={vdata.repro.state}>
                      <rect
                        x={ver.x + 10}
                        y={ver.y + 24}
                        width={cardW}
                        height={50}
                        rx={6}
                        fill="var(--raised)"
                        stroke={subStroke(vdata.repro)}
                        strokeWidth={1.25}
                      />
                      <text
                        x={ver.x + 18}
                        y={ver.y + 40}
                        fontSize={10.5}
                        fontWeight={600}
                        fill="var(--fg)"
                      >
                        {vdata.repro.label || "Repro"}
                      </text>
                      <text
                        x={ver.x + 18}
                        y={ver.y + 54}
                        fontSize={9.5}
                        fontWeight={600}
                        fill={`var(--ex-${vdata.repro.kind || "llm"})`}
                      >
                        {`${reproMeta.symbol} ${vdata.repro.kindLabel || reproMeta.label}`}
                      </text>
                      <text x={ver.x + 18} y={ver.y + 66} fontSize={9} fill="var(--muted)">
                        {(vdata.repro.caption || vdata.repro.stateLabel).slice(0, 22)}
                      </text>
                    </g>

                    {/* Verify sub-card */}
                    <g data-testid="verifier-verify-card" data-stage-state={vdata.verify.state}>
                      <rect
                        x={ver.x + 18 + cardW}
                        y={ver.y + 24}
                        width={cardW}
                        height={50}
                        rx={6}
                        fill="var(--raised)"
                        stroke={subStroke(vdata.verify)}
                        strokeWidth={1.25}
                      />
                      <text
                        x={ver.x + 26 + cardW}
                        y={ver.y + 40}
                        fontSize={10.5}
                        fontWeight={600}
                        fill="var(--fg)"
                      >
                        {vdata.verify.label || "Verify"}
                      </text>
                      <text
                        x={ver.x + 26 + cardW}
                        y={ver.y + 54}
                        fontSize={9.5}
                        fontWeight={600}
                        fill={`var(--ex-${vdata.verify.kind || "llm"})`}
                      >
                        {`${verifyMeta.symbol} ${vdata.verify.kindLabel || verifyMeta.label}`}
                      </text>
                      <text x={ver.x + 26 + cardW} y={ver.y + 66} fontSize={9} fill="var(--muted)">
                        {(vdata.verify.caption || vdata.verify.stateLabel).slice(0, 22)}
                      </text>
                    </g>
                  </g>
                </>
              );
            })() : null}

            {/* Bottom nested feedback arcs (check-fix, review-fix, pr-fix, etc.) */}
            <ArcLayer arcs={layout.bottomCycles} />
          </svg>
        </div>
      </div>
    </section>
  );
}
