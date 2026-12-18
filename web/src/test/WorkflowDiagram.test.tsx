import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { ApiWorkflow } from "../api/types";
import { WorkflowDiagram } from "../components/WorkflowDiagram";
import { computeWorkflowLayout } from "../components/workflowLayout";

function sampleWorkflow(failed = false): ApiWorkflow {
  return {
    summary: failed ? "Stopped at Checks (check-fix cap hit)" : "Running Checks (check-fix 1/3)",
    stages: [
      {
        id: "intake",
        label: "Intake",
        group: "pre",
        moduleId: "",
        moduleLabel: "",
        kind: "go",
        kindLabel: "Go",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "Jira",
        href: "",
        external: false,
        ariaLabel: "Intake done",
      },
      {
        id: "route",
        label: "Route",
        group: "pre",
        moduleId: "triage",
        moduleLabel: "planner",
        kind: "go",
        kindLabel: "Go",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "1 repo",
        href: "",
        external: false,
        ariaLabel: "Route done",
      },
      {
        id: "triage",
        label: "Triage",
        group: "pre",
        moduleId: "triage",
        moduleLabel: "planner",
        kind: "llm",
        kindLabel: "LLM",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "bug · low",
        href: "",
        external: false,
        ariaLabel: "Triage done",
      },
      {
        id: "plan",
        label: "Plan",
        group: "pre",
        moduleId: "triage",
        moduleLabel: "planner",
        kind: "llm",
        kindLabel: "LLM",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "Ready",
        href: "#plan",
        external: false,
        ariaLabel: "Plan done",
      },
      {
        id: "approval",
        label: "Approval",
        group: "pre",
        moduleId: "",
        moduleLabel: "",
        kind: "human",
        kindLabel: "Human",
        state: "done",
        stateLabel: "Approved",
        tone: "",
        icon: "check",
        caption: "Approved",
        href: "",
        external: false,
        ariaLabel: "Approval done",
      },
      {
        id: "agent",
        label: "Agent",
        group: "worker",
        moduleId: "worker",
        moduleLabel: "worker",
        kind: "llm",
        kindLabel: "LLM",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "Round 2",
        href: "",
        external: false,
        ariaLabel: "Agent done",
      },
      {
        id: "checks",
        label: "Checks",
        group: "worker",
        moduleId: "validator",
        moduleLabel: "validator",
        kind: "go",
        kindLabel: "Go",
        state: failed ? "need" : "active",
        stateLabel: failed ? "Failed" : "Running",
        tone: failed ? "fail" : "",
        icon: failed ? "x" : "run",
        caption: failed ? "go test failed" : "go test",
        href: "",
        external: false,
        ariaLabel: failed ? "Checks failed" : "Checks active",
      },
      {
        id: "review",
        label: "Review",
        group: "worker",
        moduleId: "validator",
        moduleLabel: "validator",
        kind: "cli",
        kindLabel: "CLI",
        state: "todo",
        stateLabel: "Pending",
        tone: "",
        icon: "dot",
        caption: "CodeRabbit",
        href: "",
        external: false,
        ariaLabel: "Review todo",
      },
      {
        id: "open_pr",
        label: "Open PR",
        group: "pr",
        moduleId: "publisher",
        moduleLabel: "publisher",
        kind: "go",
        kindLabel: "Go",
        state: "todo",
        stateLabel: "Pending",
        tone: "",
        icon: "dot",
        caption: "PR #77",
        href: "https://github.com/octo/app/pull/77",
        external: true,
        ariaLabel: "Open PR #77",
      },
      {
        id: "merged",
        label: "Merged",
        group: "pr",
        moduleId: "",
        moduleLabel: "",
        kind: "human",
        kindLabel: "Human",
        state: "todo",
        stateLabel: "Pending",
        tone: "",
        icon: "dot",
        caption: "Merge gate",
        href: "",
        external: false,
        ariaLabel: "Merged todo",
      },
    ],
    modules: [
      { id: "triage", label: "planner", state: "done", stageIds: ["route", "triage", "plan"] },
      { id: "worker", label: "worker", state: "done", stageIds: ["agent"] },
      {
        id: "validator",
        label: "validator",
        state: failed ? "fail" : "active",
        stageIds: ["checks", "review"],
      },
      { id: "publisher", label: "publisher", state: "todo", stageIds: ["open_pr"] },
    ],
    hydrator: {
      label: "hydrator",
      triggers: "on triage + plan",
      state: "done",
      dockModuleId: "triage",
      native: {
        id: "hydrator_native",
        label: "Native",
        group: "pre",
        moduleId: "hydrator",
        moduleLabel: "hydrator",
        kind: "go",
        kindLabel: "Go",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "12 files",
        href: "",
        external: false,
        ariaLabel: "Native hydration done",
      },
      mcp: {
        id: "hydrator_mcp",
        label: "MCP",
        group: "pre",
        moduleId: "hydrator",
        moduleLabel: "hydrator",
        kind: "llm",
        kindLabel: "LLM",
        state: "done",
        stateLabel: "Done",
        tone: "",
        icon: "check",
        caption: "2 tools",
        href: "",
        external: false,
        ariaLabel: "MCP hydration done",
      },
      connectors: [
        { id: "call", label: "hydrate", state: "done" },
        { id: "return", label: "context", state: "done" },
      ],
      ariaLabel: "Hydrator pod",
    },
    legend: [
      { kind: "llm", label: "LLM", count: 4 },
      { kind: "go", label: "Go", count: 5 },
      { kind: "cli", label: "CLI", count: 1 },
      { kind: "human", label: "Human", count: 2 },
    ],
    cycles: [
      {
        id: "replan",
        label: "replan",
        from: "approval",
        to: "plan",
        track: "top",
        depth: 0,
        state: "unused",
        count: 0,
        cap: 0,
        badge: "replan",
        ariaLabel: "Replan unused",
      },
      {
        id: "check-fix",
        label: "check-fix",
        from: "checks",
        to: "agent",
        track: "top",
        depth: 0,
        state: failed ? "warn" : "active",
        count: failed ? 3 : 1,
        cap: 3,
        badge: failed ? "! check-fix 3/3" : "check-fix 1/3",
        ariaLabel: failed ? "check-fix cap hit 3/3" : "check-fix active 1/3",
      },
      {
        id: "review-fix",
        label: "review-fix",
        from: "review",
        to: "agent",
        track: "top",
        depth: 1,
        state: "unused",
        count: 0,
        cap: 1,
        badge: "review-fix 0/1",
        ariaLabel: "review-fix unused",
      },
      {
        id: "pr-fix",
        label: "PR fix",
        from: "open_pr",
        to: "agent",
        track: "top",
        depth: 2,
        state: "unused",
        count: 0,
        cap: 0,
        badge: "PR fix",
        ariaLabel: "PR fix unused",
      },
    ],
  };
}

describe("computeWorkflowLayout", () => {
  it("computes dynamic geometry for 10 stages with fanned top feedback arcs and docked hydrator below", () => {
    const layout = computeWorkflowLayout(sampleWorkflow(false));
    expect(layout.stages).toHaveLength(10);
    expect(layout.colWidth).toBe(100);
    expect(layout.stages[0].x).toBe(50);
    expect(layout.stages[9].x).toBe(950);

    // Module boxes span exact stage columns
    const planner = layout.modules.find((m) => m.id === "triage");
    expect(planner).toBeDefined();
    expect(planner!.startIndex).toBe(1);
    expect(planner!.endIndex).toBe(3);

    // Hydrator shifts slightly left for breathing room while keeping call & return arrows anchored inside planner
    expect(layout.hydrator.x).toBeLessThanOrEqual(planner!.x);
    expect(layout.hydrator.callX).toBeGreaterThanOrEqual(planner!.x);
    expect(layout.hydrator.returnX).toBeLessThanOrEqual(planner!.x + planner!.width);
    expect(layout.hydrator.callX).toBeLessThan(layout.hydrator.returnX);

    // All 4 feedback arcs sit on top; the 3 arcs targeting `agent` fan to distinct `toX` and strictly decreasing `arcY` (upward lanes)
    expect(layout.topCycles).toHaveLength(4);
    expect(layout.bottomCycles).toHaveLength(0);
    const agentArcs = layout.topCycles.filter((c) => c.cycle.to === "agent");
    expect(agentArcs).toHaveLength(3);
    expect(new Set(agentArcs.map((c) => c.toX)).size).toBe(3);
    expect(agentArcs[0].arcY).toBeGreaterThan(agentArcs[1].arcY);
    expect(agentArcs[1].arcY).toBeGreaterThan(agentArcs[2].arcY);
  });

  it("scales cleanly to 12 stages with an extra injected stage and feedback cycle", () => {
    const wf = sampleWorkflow(false);
    wf.stages.splice(8, 0, {
      id: "security",
      label: "Security",
      group: "worker",
      moduleId: "validator",
      moduleLabel: "validator",
      kind: "cli",
      kindLabel: "CLI",
      state: "todo",
      stateLabel: "Pending",
      tone: "",
      icon: "dot",
      caption: "SAST",
      href: "",
      external: false,
      ariaLabel: "Security todo",
    });
    wf.stages.push({
      id: "deploy",
      label: "Deploy",
      group: "pr",
      moduleId: "publisher",
      moduleLabel: "publisher",
      kind: "go",
      kindLabel: "Go",
      state: "todo",
      stateLabel: "Pending",
      tone: "",
      icon: "dot",
      caption: "Rollout",
      href: "",
      external: false,
      ariaLabel: "Deploy todo",
    });
    wf.modules = wf.modules.map((m) =>
      m.id === "validator"
        ? { ...m, stageIds: ["checks", "review", "security"] }
        : m.id === "publisher"
          ? { ...m, stageIds: ["open_pr", "deploy"] }
          : m,
    );
    wf.cycles.push({
      id: "sec-fix",
      label: "sec-fix",
      from: "security",
      to: "agent",
      track: "top",
      depth: 1, // Deliberately collides with review-fix depth to test auto-lane bump
      state: "unused",
      count: 0,
      cap: 2,
      badge: "",
      ariaLabel: "sec-fix unused",
    });

    const layout = computeWorkflowLayout(wf);
    expect(layout.stages).toHaveLength(12);
    expect(layout.colWidth).toBeCloseTo(83.3, 1);
    expect(layout.topCycles).toHaveLength(5);
    // Non-contiguous `publisher` (open_pr at 9, deploy at 11 with merged at 10) splits into 2 spans
    const pubSpans = layout.modules.filter((m) => m.id === "publisher");
    expect(pubSpans).toHaveLength(2);
    expect(pubSpans.map((s) => [s.startIndex, s.endIndex])).toEqual([
      [9, 9],
      [11, 11],
    ]);
    // All 4 top arcs arriving at `agent` must have unique fanned `toX` and unique `arcY`
    const agentArcs = layout.topCycles.filter((c) => c.cycle.to === "agent");
    expect(agentArcs).toHaveLength(4);
    expect(new Set(agentArcs.map((c) => c.toX)).size).toBe(4);
    expect(new Set(agentArcs.map((c) => c.arcY)).size).toBe(4);
  });

  it("keeps crossing and non-crossing bottom feedback arcs on distinct rows below the Hydrator pod", () => {
    const wf = sampleWorkflow(false);
    wf.cycles.push(
      {
        id: "cross-hydrator",
        label: "cross-hydrator",
        from: "open_pr",
        to: "intake",
        track: "bottom",
        depth: 0,
        state: "used",
        count: 1,
        cap: 0,
        badge: "1",
        ariaLabel: "cross-hydrator used",
      },
      {
        id: "deep-non-crossing",
        label: "deep-non-crossing",
        from: "open_pr",
        to: "agent",
        track: "bottom",
        depth: 3,
        state: "used",
        count: 1,
        cap: 0,
        badge: "1",
        ariaLabel: "deep-non-crossing used",
      },
    );
    const layout = computeWorkflowLayout(wf);
    const crossing = layout.bottomCycles.find((c) => c.cycle.id === "cross-hydrator")!;
    const deepNonCrossing = layout.bottomCycles.find((c) => c.cycle.id === "deep-non-crossing")!;
    expect(crossing).toBeDefined();
    expect(deepNonCrossing).toBeDefined();
    expect(crossing.arcY).toBeGreaterThan(layout.hydrator.y + layout.hydrator.height);
    expect(crossing.arcY).not.toBe(deepNonCrossing.arcY);
    expect(new Set(layout.bottomCycles.map((c) => c.arcY)).size).toBe(layout.bottomCycles.length);
  });

  it("keeps bottom feedback vertical legs clear of the Hydrator pod for 20-stage and pod-targeted cycles", () => {
    const wf = sampleWorkflow(false);
    for (let i = 0; i < 10; i++) {
      wf.stages.push({
        id: `extra_${i}`,
        label: `Extra ${i}`,
        group: "pr",
        moduleId: "publisher",
        moduleLabel: "publisher",
        kind: "go",
        kindLabel: "Go",
        state: "todo",
        stateLabel: "Pending",
        tone: "",
        icon: "dot",
        caption: "",
        href: "",
        external: false,
        ariaLabel: `Extra ${i} todo`,
      });
    }
    wf.cycles.push({
      id: "plan-recheck",
      label: "plan-recheck",
      from: "open_pr",
      to: "plan",
      track: "bottom",
      depth: 0,
      state: "used",
      count: 1,
      cap: 0,
      badge: "plan-recheck 1",
      ariaLabel: "plan-recheck used",
    });

    const layout = computeWorkflowLayout(wf);
    const { x: hx, y: hy, width: hw, height: hh } = layout.hydrator;

    // Parse every linear segment (M/L/Q endpoints) of each bottom arc path and verify none cuts through the Hydrator pod.
    for (const arc of layout.bottomCycles) {
      const tokens = arc.path.match(/[MLQ]|-?\d+(?:\.\d+)?/g) ?? [];
      const pts: Array<[number, number]> = [];
      for (let i = 0; i < tokens.length; ) {
        const cmd = tokens[i++];
        if (cmd === "M" || cmd === "L") {
          pts.push([Number(tokens[i++]), Number(tokens[i++])]);
        } else if (cmd === "Q") {
          // Skip control point, include endpoint.
          i += 2;
          pts.push([Number(tokens[i++]), Number(tokens[i++])]);
        }
      }
      for (let i = 1; i < pts.length; i++) {
        const [x1, y1] = pts[i - 1];
        const [x2, y2] = pts[i];
        const minX = Math.min(x1, x2);
        const maxX = Math.max(x1, x2);
        const minY = Math.min(y1, y2);
        const maxY = Math.max(y1, y2);
        const overlapsPod = maxX > hx && minX < hx + hw && maxY > hy && minY < hy + hh;
        expect(overlapsPod, `${arc.cycle.id} segment (${x1},${y1})->(${x2},${y2}) overlaps Hydrator`).toBe(false);
      }
    }
  });
});

describe("WorkflowDiagram component", () => {
  it("renders orthogonal status vs executor micro-tags and failure cap pill", () => {
    const onSelectTab = vi.fn();
    const { container } = render(
      <WorkflowDiagram workflow={sampleWorkflow(true)} onSelectTab={onSelectTab} />,
    );

    // Failed cap badge renders `! check-fix 3/3`
    expect(screen.getByText("! check-fix 3/3")).toBeInTheDocument();

    // Validator module outline rolls up to `fail`, checks card gets fail styling
    const validatorMod = container.querySelector('[data-module-id="validator"]');
    expect(validatorMod).toHaveAttribute("data-module-state", "fail");
    const checksBtn = container.querySelector('[data-stage-id="checks"]');
    expect(checksBtn).toHaveClass("wf-card-fail");

    // Executor micro-tags exist distinctly for LLM, CLI, Human, Go (including Native/MCP)
    expect(container.querySelectorAll(".wf-exec-llm").length).toBeGreaterThan(0);
    expect(container.querySelectorAll(".wf-exec-cli").length).toBeGreaterThan(0);
    expect(container.querySelectorAll(".wf-exec-human").length).toBeGreaterThan(0);
    expect(container.querySelectorAll(".wf-exec-go").length).toBeGreaterThan(0);
    expect(screen.getByText("Native")).toBeInTheDocument();
    expect(screen.getByText("MCP")).toBeInTheDocument();

    // Clicking Plan jumps to overview; clicking Checks jumps to checks
    fireEvent.click(container.querySelector('[data-stage-id="plan"]')!);
    expect(onSelectTab).toHaveBeenCalledWith("overview");
    fireEvent.click(checksBtn!);
    expect(onSelectTab).toHaveBeenCalledWith("checks");

    // External Open PR renders safe anchor
    const prLink = container.querySelector('[data-stage-id="open_pr"]');
    expect(prLink?.tagName).toBe("A");
    expect(prLink).toHaveAttribute("href", "https://github.com/octo/app/pull/77");
    expect(prLink).toHaveAttribute("rel", "noopener noreferrer");
  });

  it("renders docked off-flow verifier pod (Repro & Verify) below while feedback arcs sit above, and jumps to verification tab on click", () => {
    const wf = sampleWorkflow(false);
    wf.verifier = {
      label: "verifier",
      triggers: "repro · verify",
      state: "active",
      dockModuleId: "validator",
      repro: {
        id: "verifier_repro",
        label: "Repro",
        group: "pre",
        moduleId: "verifier",
        moduleLabel: "verifier",
        kind: "llm",
        kindLabel: "LLM",
        state: "done",
        stateLabel: "done",
        tone: "",
        icon: "check",
        caption: "reproduced",
        href: "",
        external: false,
        ariaLabel: "Repro done",
      },
      verify: {
        id: "verifier_verify",
        label: "Verify",
        group: "worker",
        moduleId: "verifier",
        moduleLabel: "verifier",
        kind: "llm",
        kindLabel: "LLM",
        state: "active",
        stateLabel: "active",
        tone: "",
        icon: "run",
        caption: "verifying UI",
        href: "",
        external: false,
        ariaLabel: "Verify active",
      },
      connectors: [
        { id: "repro-call", label: "triage calls repro", state: "done" },
        { id: "repro-return", label: "repro returns to plan", state: "done" },
        { id: "verify-call", label: "validator calls verify", state: "active" },
        { id: "verify-return", label: "verify returns to publisher", state: "active" },
      ],
      ariaLabel: "Verifier pod",
    };
    const layout = computeWorkflowLayout(wf);
    expect(layout.verifier).toBeTruthy();
    expect(layout.verifier!.x).toBeGreaterThan(layout.hydrator.x + layout.hydrator.width);
    expect(layout.topCycles).toHaveLength(4);
    expect(layout.bottomCycles).toHaveLength(0);
    // Option B: pods sit at y=56, verifier shifts left for short connectors, and Repro call/return have zero crossovers.
    expect(layout.hydrator.y).toBe(56);
    expect(layout.verifier!.y).toBe(56);
    expect(layout.verifier!.x).toBeLessThan(430);

    const parsePts = (d: string): Array<[number, number]> => {
      const tokens = d.match(/[MLQ]|-?\d+(?:\.\d+)?/g) ?? [];
      const pts: Array<[number, number]> = [];
      for (let i = 0; i < tokens.length; ) {
        const cmd = tokens[i++];
        if (cmd === "M" || cmd === "L") {
          pts.push([Number(tokens[i++]), Number(tokens[i++])]);
        } else if (cmd === "Q") {
          i += 2;
          pts.push([Number(tokens[i++]), Number(tokens[i++])]);
        }
      }
      return pts;
    };
    const orient = (a: [number, number], b: [number, number], c: [number, number]) =>
      (b[0] - a[0]) * (c[1] - a[1]) - (b[1] - a[1]) * (c[0] - a[0]);
    const segsCross = (
      a1: [number, number],
      a2: [number, number],
      b1: [number, number],
      b2: [number, number],
    ) => {
      const o1 = orient(a1, a2, b1);
      const o2 = orient(a1, a2, b2);
      const o3 = orient(b1, b2, a1);
      const o4 = orient(b1, b2, a2);
      return o1 * o2 < 0 && o3 * o4 < 0;
    };
    const callPts = parsePts(layout.verifier!.reproCallPath);
    const retPts = parsePts(layout.verifier!.reproReturnPath);
    for (let i = 1; i < callPts.length; i++) {
      for (let j = 1; j < retPts.length; j++) {
        expect(segsCross(callPts[i - 1], callPts[i], retPts[j - 1], retPts[j])).toBe(false);
      }
    }

    const onSelectTab = vi.fn();
    const { container } = render(<WorkflowDiagram workflow={wf} onSelectTab={onSelectTab} />);
    expect(container.querySelectorAll('[data-testid="hydrator-connectors"] text')).toHaveLength(0);
    const pod = screen.getByTestId("verifier-pod");
    expect(pod).toHaveAttribute("data-verifier-state", "active");
    expect(screen.getByTestId("verifier-repro-card")).toHaveAttribute("data-stage-state", "done");
    expect(screen.getByTestId("verifier-verify-card")).toHaveAttribute("data-stage-state", "active");
    fireEvent.click(pod);
    expect(onSelectTab).toHaveBeenCalledWith("verification");
  });
});
