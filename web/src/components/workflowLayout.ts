import type {
  ApiWorkflow,
  ApiWorkflowCycle,
  ApiWorkflowModule,
  ApiWorkflowStage,
} from "../api/types";

export const WORKFLOW_VIEWBOX_WIDTH = 1000;

export type RolledStatus = "fail" | "need" | "active" | "done" | "todo";

export interface StageSlot {
  stage: ApiWorkflowStage;
  index: number;
  x: number; // center x in viewBox units
  left: number;
  width: number;
}

export interface ModuleBox {
  id: string;
  label: string;
  state: RolledStatus;
  startIndex: number;
  endIndex: number;
  x: number;
  width: number;
}

export interface HydratorLayout {
  dockModuleId: string;
  state: RolledStatus;
  x: number;
  y: number;
  width: number;
  height: number;
  callX: number;
  returnX: number;
  callPath: string;
  callArrow: string;
  returnPath: string;
  returnArrow: string;
}

export interface VerifierLayout {
  dockModuleId: string;
  state: RolledStatus;
  x: number;
  y: number;
  width: number;
  height: number;
  reproCallPath: string;
  reproCallArrow: string;
  reproReturnPath: string;
  reproReturnArrow: string;
  verifyCallX: number;
  verifyReturnX: number;
  verifyCallPath: string;
  verifyCallArrow: string;
  verifyReturnPath: string;
  verifyReturnArrow: string;
}

export interface CycleArcLayout {
  cycle: ApiWorkflowCycle;
  track: "top" | "bottom";
  lane: number;
  fromX: number;
  toX: number;
  arcY: number;
  midX: number;
  midY: number;
  path: string;
  arrowPath: string;
}

export interface WorkflowLayout {
  viewBoxWidth: number;
  colWidth: number;
  stages: StageSlot[];
  modules: ModuleBox[];
  hydrator: HydratorLayout;
  verifier?: VerifierLayout;
  topCycles: CycleArcLayout[];
  bottomCycles: CycleArcLayout[];
  topHeight: number;
  bottomHeight: number;
}

export function rollupStatus(stages: Array<{ state: string; tone?: string }>): RolledStatus {
  let hasNeed = false;
  let hasActive = false;
  let hasDone = false;
  for (const s of stages) {
    if (s.state === "need" && s.tone === "fail") {
      return "fail";
    }
    if (s.state === "need") {
      hasNeed = true;
    } else if (s.state === "active") {
      hasActive = true;
    } else if (s.state === "done") {
      hasDone = true;
    }
  }
  if (hasNeed) return "need";
  if (hasActive) return "active";
  if (hasDone) return "done";
  return "todo";
}

function normalizeRolledStatus(raw: string | undefined, fallback: RolledStatus): RolledStatus {
  if (raw === "fail" || raw === "need" || raw === "active" || raw === "done" || raw === "todo") {
    return raw;
  }
  if (raw === "warn") return "need";
  return fallback;
}

function round1(v: number): number {
  return Math.round(v * 10) / 10;
}

function buildModuleBoxes(
  modules: ApiWorkflowModule[],
  slots: StageSlot[],
  indexById: Map<string, number>,
  colWidth: number,
): ModuleBox[] {
  const inset = Math.min(4, colWidth * 0.05);
  const out: ModuleBox[] = [];
  for (const mod of modules) {
    const indices: number[] = [];
    for (const sid of mod.stageIds) {
      const idx = indexById.get(sid);
      if (idx !== undefined) {
        indices.push(idx);
      }
    }
    if (indices.length === 0) {
      for (const slot of slots) {
        if (slot.stage.moduleId === mod.id) {
          indices.push(slot.index);
        }
      }
    }
    if (indices.length === 0) continue;
    const sorted = Array.from(new Set(indices)).sort((a, b) => a - b);
    const spans: number[][] = [];
    for (const idx of sorted) {
      const last = spans[spans.length - 1];
      if (last && idx === last[last.length - 1] + 1) {
        last.push(idx);
      } else {
        spans.push([idx]);
      }
    }
    for (const span of spans) {
      const startIndex = span[0];
      const endIndex = span[span.length - 1];
      const memberStages = span.map((i) => slots[i].stage);
      const computed = rollupStatus(memberStages);
      const x = round1(startIndex * colWidth + inset);
      const width = round1((endIndex - startIndex + 1) * colWidth - inset * 2);
      out.push({
        id: mod.id,
        label: mod.label,
        state: normalizeRolledStatus(spans.length === 1 ? mod.state : undefined, computed),
        startIndex,
        endIndex,
        x,
        width: Math.max(16, width),
      });
    }
  }
  return out;
}

function computeHydratorLayout(
  wf: ApiWorkflow,
  modules: ModuleBox[],
  colWidth: number,
  viewBoxWidth: number,
): HydratorLayout {
  const dockId = wf.hydrator.dockModuleId || "triage";
  const dockMod = modules.find((m) => m.id === dockId);
  const defaultWidth = Math.min(viewBoxWidth - 16, Math.max(240, colWidth * 2.56));
  const width = dockMod
    ? round1(Math.min(viewBoxWidth - 16, Math.max(240, dockMod.width - 36)))
    : round1(defaultWidth);
  const shiftLeft = dockMod ? round1(Math.min(Math.max(0, dockMod.x - 8), colWidth * 0.96)) : 0;
  const x = dockMod
    ? round1(Math.max(8, Math.min(dockMod.x - shiftLeft, viewBoxWidth - width - 8)))
    : round1(Math.min(8, Math.max(8, viewBoxWidth - width - 8)));
  const y = 56;
  const height = 84;

  // Keep call & return vertical connectors inside the overlap between hydrator and its dock module (planner).
  const overlapLeft = dockMod ? Math.max(x + 16, dockMod.x + 12) : x + 16;
  const overlapRight = dockMod
    ? Math.min(x + width - 16, dockMod.x + dockMod.width - 12)
    : x + width - 16;
  const centerX = overlapRight > overlapLeft ? (overlapLeft + overlapRight) / 2 : x + width / 2;
  const span = Math.max(44, overlapRight - overlapLeft);
  const sep = Math.min(40, Math.max(22, span * 0.3));
  const callX = round1(centerX - sep);
  const returnX = round1(centerX + sep);

  const rolled = rollupStatus([wf.hydrator.native, wf.hydrator.mcp]);
  const state = normalizeRolledStatus(wf.hydrator.state, rolled);

  return {
    dockModuleId: dockId,
    state,
    x,
    y,
    width,
    height,
    callX,
    returnX,
    callPath: `M ${callX} 0 L ${callX} ${y - 6}`,
    callArrow: `M ${round1(callX - 4.5)} ${y - 8} L ${callX} ${y - 1} L ${round1(callX + 4.5)} ${y - 8} Z`,
    returnPath: `M ${returnX} ${y} L ${returnX} 7`,
    returnArrow: `M ${round1(returnX - 4.5)} 9 L ${returnX} 2 L ${round1(returnX + 4.5)} 9 Z`,
  };
}

interface PlacedCycle {
  cycle: ApiWorkflowCycle;
  fromIdx: number;
  toIdx: number;
  fromX: number;
  toX: number;
  lane: number;
}

function assignFanAndLanes(
  cycles: ApiWorkflowCycle[],
  slots: StageSlot[],
  indexById: Map<string, number>,
  colWidth: number,
  initialLaneSpans?: Map<number, Array<[number, number]>>,
): PlacedCycle[] {
  const valid = cycles
    .map((cycle, order) => {
      const fromIdx = indexById.get(cycle.from);
      const toIdx = indexById.get(cycle.to);
      if (fromIdx === undefined || toIdx === undefined) return null;
      return { cycle, fromIdx, toIdx, order };
    })
    .filter((item): item is { cycle: ApiWorkflowCycle; fromIdx: number; toIdx: number; order: number } => item !== null);

  // Sort by declared depth ascending, then span width ascending, then declaration order.
  valid.sort((a, b) => {
    if (a.cycle.depth !== b.cycle.depth) return a.cycle.depth - b.cycle.depth;
    const spanA = Math.abs(a.fromIdx - a.toIdx);
    const spanB = Math.abs(b.fromIdx - b.toIdx);
    if (spanA !== spanB) return spanA - spanB;
    return a.order - b.order;
  });

  // Compute arrival offsets for cycles sharing a target stage (`to`).
  const byTarget = new Map<string, typeof valid>();
  for (const item of valid) {
    const arr = byTarget.get(item.cycle.to) ?? [];
    arr.push(item);
    byTarget.set(item.cycle.to, arr);
  }
  const toOffset = new Map<string, number>();
  const step = Math.min(18, Math.max(8, colWidth * 0.18));
  for (const group of byTarget.values()) {
    if (group.length <= 1) continue;
    // Order so shorter loops arrive closer to the departure side and outer loops fan outward.
    const sorted = [...group].sort((a, b) => {
      const spanA = Math.abs(a.fromIdx - a.toIdx);
      const spanB = Math.abs(b.fromIdx - b.toIdx);
      if (spanA !== spanB) return spanA - spanB;
      return a.order - b.order;
    });
    const dir = sorted[0].fromIdx >= sorted[0].toIdx ? 1 : -1;
    const mid = (sorted.length - 1) / 2;
    sorted.forEach((item, idx) => {
      // Closest span (idx 0) gets offset toward departure side (+dir), furthest fans away (-dir).
      const offset = (mid - idx) * step * dir;
      toOffset.set(item.cycle.id, offset);
    });
  }

  // Compute departure offsets for cycles sharing a source stage (`from`).
  const bySource = new Map<string, typeof valid>();
  for (const item of valid) {
    const arr = bySource.get(item.cycle.from) ?? [];
    arr.push(item);
    bySource.set(item.cycle.from, arr);
  }
  const fromOffset = new Map<string, number>();
  for (const group of bySource.values()) {
    if (group.length <= 1) continue;
    const mid = (group.length - 1) / 2;
    group.forEach((item, idx) => {
      fromOffset.set(item.cycle.id, (idx - mid) * (step * 0.8));
    });
  }

  // Assign non-overlapping horizontal lanes.
  const laneSpans = new Map<number, Array<[number, number]>>();
  if (initialLaneSpans) {
    for (const [laneIdx, spans] of initialLaneSpans) {
      laneSpans.set(
        laneIdx,
        spans.map(([a, b]) => [a, b]),
      );
    }
  }
  const placed: PlacedCycle[] = [];
  for (const item of valid) {
    const fromX = round1(slots[item.fromIdx].x + (fromOffset.get(item.cycle.id) ?? 0));
    const toX = round1(slots[item.toIdx].x + (toOffset.get(item.cycle.id) ?? 0));
    const lo = Math.min(fromX, toX) - 10;
    const hi = Math.max(fromX, toX) + 10;

    let lane = Math.max(0, item.cycle.depth);
    while (true) {
      const occupied = laneSpans.get(lane) ?? [];
      const collides = occupied.some(([a, b]) => lo <= b && hi >= a);
      if (!collides) {
        occupied.push([lo, hi]);
        laneSpans.set(lane, occupied);
        break;
      }
      lane++;
    }
    placed.push({
      cycle: item.cycle,
      fromIdx: item.fromIdx,
      toIdx: item.toIdx,
      fromX,
      toX,
      lane,
    });
  }
  return placed;
}

const TOP_ARC_BASE_OFFSET = 32;
const TOP_ARC_LANE_STEP = 34;

function buildTopArc(item: PlacedCycle, topHeight: number): CycleArcLayout {
  const arcY = round1(topHeight - TOP_ARC_BASE_OFFSET - item.lane * TOP_ARC_LANE_STEP);
  const dx = item.toX - item.fromX;
  const sign = dx >= 0 ? 1 : -1;
  const r = round1(Math.min(12, Math.abs(dx) / 3, Math.max(4, (topHeight - arcY) / 2)));
  const startY = topHeight;
  const endY = round1(topHeight - 7);
  const path =
    `M ${item.fromX} ${startY} ` +
    `L ${item.fromX} ${round1(arcY + r)} ` +
    `Q ${item.fromX} ${arcY} ${round1(item.fromX + sign * r)} ${arcY} ` +
    `L ${round1(item.toX - sign * r)} ${arcY} ` +
    `Q ${item.toX} ${arcY} ${item.toX} ${round1(arcY + r)} ` +
    `L ${item.toX} ${endY}`;
  const arrowPath = `M ${round1(item.toX - 4.5)} ${round1(topHeight - 9)} L ${item.toX} ${round1(topHeight - 1)} L ${round1(item.toX + 4.5)} ${round1(topHeight - 9)} Z`;
  return {
    cycle: item.cycle,
    track: "top",
    lane: item.lane,
    fromX: item.fromX,
    toX: item.toX,
    arcY,
    midX: round1((item.fromX + item.toX) / 2),
    midY: arcY,
    path,
    arrowPath,
  };
}

const BOTTOM_ARC_BASE_Y = 30;
const BOTTOM_ARC_LANE_STEP = 36;

function bottomArcY(lane: number): number {
  return round1(BOTTOM_ARC_BASE_Y + lane * BOTTOM_ARC_LANE_STEP);
}

function buildSteppedConnector(
  fromX: number,
  fromY: number,
  toX: number,
  toY: number,
  busY: number,
): string {
  const dx = toX - fromX;
  if (Math.abs(dx) < 2) {
    return `M ${fromX} ${fromY} L ${toX} ${toY}`;
  }
  const signX = dx > 0 ? 1 : -1;
  const signY1 = busY >= fromY ? 1 : -1;
  const signY2 = toY >= busY ? 1 : -1;
  const r = round1(
    Math.min(
      6,
      Math.abs(dx) / 3,
      Math.abs(busY - fromY) / 2,
      Math.abs(toY - busY) / 2,
    ),
  );
  if (r < 2) {
    return `M ${fromX} ${fromY} L ${fromX} ${busY} L ${toX} ${busY} L ${toX} ${toY}`;
  }
  return (
    `M ${fromX} ${fromY} ` +
    `L ${fromX} ${round1(busY - signY1 * r)} ` +
    `Q ${fromX} ${busY} ${round1(fromX + signX * r)} ${busY} ` +
    `L ${round1(toX - signX * r)} ${busY} ` +
    `Q ${toX} ${busY} ${toX} ${round1(busY + signY2 * r)} ` +
    `L ${toX} ${toY}`
  );
}

function computeVerifierLayout(
  wf: ApiWorkflow,
  slots: StageSlot[],
  indexById: Map<string, number>,
  modules: ModuleBox[],
  hydrator: HydratorLayout,
  colWidth: number,
  viewBoxWidth: number,
): VerifierLayout | undefined {
  if (!wf.verifier) return undefined;
  const dockId = wf.verifier.dockModuleId || "validator";
  const dockMod = modules.find((m) => m.id === dockId);
  const desiredWidth = Math.min(viewBoxWidth - 16, Math.max(240, colWidth * 2.64));
  const minX = round1(hydrator.x + hydrator.width + 24);
  const rawX = dockMod
    ? round1(dockMod.x - colWidth * 1.98)
    : round1(viewBoxWidth - desiredWidth - 8);
  const x = round1(Math.max(minX, Math.min(rawX, viewBoxWidth - desiredWidth - 8)));
  const width = round1(Math.min(desiredWidth, Math.max(160, viewBoxWidth - x - 8)));
  const y = 56;
  const height = 84;

  // Repro connects under Plan across two strictly planar horizontal buses (Call on lower-left y=26, Return on upper-right y=13 -> zero crossovers).
  const triageIdx = indexById.get("triage");
  const planIdx = indexById.get("plan");
  const reproSourceX =
    planIdx !== undefined
      ? round1(slots[planIdx].x - colWidth * 0.13)
      : triageIdx !== undefined
        ? round1(slots[triageIdx].x + colWidth * 0.35)
        : round1(hydrator.x + hydrator.width + 24);
  const reproCallStartX = round1(Math.max(hydrator.returnX + 36, reproSourceX - 13));
  const reproRetEndX = round1(reproCallStartX + 26);
  const reproTargetX = round1(x + width * 0.254);
  const reproCallTargetX = round1(reproTargetX - 13);
  const reproRetStartX = round1(reproTargetX + 13);
  const callBusY = reproCallStartX <= reproCallTargetX ? 26 : 13;
  const retBusY = reproCallStartX <= reproCallTargetX ? 13 : 26;

  const reproCallPath = buildSteppedConnector(reproCallStartX, 0, reproCallTargetX, y - 6, callBusY);
  const reproCallArrow = `M ${round1(reproCallTargetX - 4.5)} ${y - 8} L ${reproCallTargetX} ${y - 1} L ${round1(reproCallTargetX + 4.5)} ${y - 8} Z`;
  const reproReturnPath = buildSteppedConnector(reproRetStartX, y, reproRetEndX, 7, retBusY);
  const reproReturnArrow = `M ${round1(reproRetEndX - 4.5)} 9 L ${reproRetEndX} 2 L ${round1(reproRetEndX + 4.5)} 9 Z`;

  // Verify connects straight vertically inside the overlap between validator and the Verify sub-card.
  const verifyLeft = dockMod ? Math.max(x + width * 0.54, dockMod.x + 10) : x + width * 0.58;
  const verifyRight = dockMod
    ? Math.min(x + width - 16, dockMod.x + dockMod.width - 10)
    : x + width - 16;
  const verifyAnchorX =
    verifyRight > verifyLeft ? round1((verifyLeft + verifyRight) / 2) : round1(x + width * 0.74);
  const verifyHalfGap = round1(Math.min(13, Math.max(8, (verifyRight - verifyLeft) * 0.32)));
  const verifyCallX = round1(verifyAnchorX - verifyHalfGap);
  const verifyReturnX = round1(verifyAnchorX + verifyHalfGap);

  const rolled = rollupStatus([wf.verifier.repro, wf.verifier.verify]);
  const state = normalizeRolledStatus(wf.verifier.state, rolled);

  return {
    dockModuleId: dockId,
    state,
    x,
    y,
    width,
    height,
    reproCallPath,
    reproCallArrow,
    reproReturnPath,
    reproReturnArrow,
    verifyCallX,
    verifyReturnX,
    verifyCallPath: `M ${verifyCallX} 0 L ${verifyCallX} ${y - 6}`,
    verifyCallArrow: `M ${round1(verifyCallX - 4.5)} ${y - 8} L ${verifyCallX} ${y - 1} L ${round1(verifyCallX + 4.5)} ${y - 8} Z`,
    verifyReturnPath: `M ${verifyReturnX} ${y} L ${verifyReturnX} 7`,
    verifyReturnArrow: `M ${round1(verifyReturnX - 4.5)} 9 L ${verifyReturnX} 2 L ${round1(verifyReturnX + 4.5)} 9 Z`,
  };
}

function detourXAroundPods(
  x: number,
  pods: Array<{ x: number; width: number }>,
  viewBoxWidth: number,
): number {
  for (const pod of pods) {
    const podLeft = pod.x - 6;
    const podRight = pod.x + pod.width + 6;
    if (x >= podLeft && x <= podRight) {
      const leftEdge = round1(pod.x - 10);
      const rightEdge = round1(pod.x + pod.width + 10);
      const canLeft = leftEdge >= 8;
      const canRight = rightEdge <= viewBoxWidth - 8;
      if (canLeft && canRight) {
        return Math.abs(x - leftEdge) <= Math.abs(rightEdge - x) ? leftEdge : rightEdge;
      }
      return canRight ? rightEdge : leftEdge;
    }
  }
  return x;
}

function buildBottomArc(
  item: PlacedCycle,
  pods: Array<{ x: number; y: number; width: number }>,
  viewBoxWidth: number,
): CycleArcLayout {
  const arcY = bottomArcY(item.lane);
  const minPodY = pods.reduce((m, p) => Math.min(m, p.y), 34);
  const channelY = round1(Math.max(14, minPodY - 12));
  const startLegX = detourXAroundPods(item.fromX, pods, viewBoxWidth);
  const endLegX = detourXAroundPods(item.toX, pods, viewBoxWidth);

  const dx = endLegX - startLegX;
  const sign = dx >= 0 ? 1 : -1;
  const vertRoom = startLegX !== item.fromX || endLegX !== item.toX ? arcY - channelY : arcY;
  const r = Math.abs(dx) < 2 ? 0 : round1(Math.min(12, Math.abs(dx) / 3, Math.max(4, vertRoom / 2)));

  const parts: string[] = [`M ${item.fromX} 0`];
  if (startLegX !== item.fromX) {
    parts.push(`L ${item.fromX} ${channelY}`, `L ${startLegX} ${channelY}`);
  }
  if (r > 0) {
    parts.push(
      `L ${startLegX} ${round1(arcY - r)}`,
      `Q ${startLegX} ${arcY} ${round1(startLegX + sign * r)} ${arcY}`,
      `L ${round1(endLegX - sign * r)} ${arcY}`,
      `Q ${endLegX} ${arcY} ${endLegX} ${round1(arcY - r)}`,
    );
  } else {
    parts.push(`L ${startLegX} ${arcY}`, `L ${endLegX} ${arcY}`);
  }
  if (endLegX !== item.toX) {
    parts.push(`L ${endLegX} ${channelY}`, `L ${item.toX} ${channelY}`);
  }
  parts.push(`L ${item.toX} 7`);

  const path = parts.join(" ");
  const arrowPath = `M ${round1(item.toX - 4.5)} 9 L ${item.toX} 1 L ${round1(item.toX + 4.5)} 9 Z`;
  return {
    cycle: item.cycle,
    track: "bottom",
    lane: item.lane,
    fromX: item.fromX,
    toX: item.toX,
    arcY,
    midX: round1((startLegX + endLegX) / 2),
    midY: arcY,
    path,
    arrowPath,
  };
}

export function computeWorkflowLayout(
  wf: ApiWorkflow,
  viewBoxWidth: number = WORKFLOW_VIEWBOX_WIDTH,
): WorkflowLayout {
  const count = wf.stages.length;
  const colWidth = count > 0 ? viewBoxWidth / count : viewBoxWidth;
  const slots: StageSlot[] = wf.stages.map((stage, index) => ({
    stage,
    index,
    x: round1((index + 0.5) * colWidth),
    left: round1(index * colWidth),
    width: round1(colWidth),
  }));
  const indexById = new Map<string, number>();
  slots.forEach((s) => indexById.set(s.stage.id, s.index));

  const modules = buildModuleBoxes(wf.modules, slots, indexById, colWidth);
  const hydrator = computeHydratorLayout(wf, modules, colWidth, viewBoxWidth);
  const verifier = computeVerifierLayout(wf, slots, indexById, modules, hydrator, colWidth, viewBoxWidth);

  const rawTop = wf.cycles.filter((c) => c.track === "top");
  const rawBottom = wf.cycles.filter((c) => c.track !== "top");

  const placedTop = assignFanAndLanes(rawTop, slots, indexById, colWidth);
  const pods: Array<{ x: number; y: number; width: number; height: number }> = [hydrator];
  if (verifier) {
    pods.push(verifier);
  }
  const podClearanceY = pods.reduce((m, p) => Math.max(m, p.y + p.height + 18), 0);
  const bottomObstacles = new Map<number, Array<[number, number]>>();
  for (let l = 0; bottomArcY(l) < podClearanceY; l++) {
    bottomObstacles.set(
      l,
      pods.map((p) => [p.x - 6, p.x + p.width + 6] as [number, number]),
    );
  }
  const placedBottom = assignFanAndLanes(rawBottom, slots, indexById, colWidth, bottomObstacles);

  const maxTopLane = placedTop.reduce((m, c) => Math.max(m, c.lane), -1);
  const topHeight = maxTopLane >= 0 ? Math.max(64, 50 + maxTopLane * TOP_ARC_LANE_STEP) : 28;
  const topCycles = placedTop.map((item) => buildTopArc(item, topHeight));

  const bottomCycles = placedBottom.map((item) => buildBottomArc(item, pods, viewBoxWidth));
  const maxBottomArcY = bottomCycles.reduce((m, c) => Math.max(m, c.arcY), 0);
  const maxPodBottomY = pods.reduce((m, p) => Math.max(m, p.y + p.height), 0);
  const bottomHeight = Math.max(
    maxPodBottomY + 12,
    maxBottomArcY > 0 ? maxBottomArcY + 26 : 0,
  );

  return {
    viewBoxWidth,
    colWidth: round1(colWidth),
    stages: slots,
    modules,
    hydrator,
    verifier,
    topCycles,
    bottomCycles,
    topHeight,
    bottomHeight,
  };
}
