import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ApiClient } from "../api/client";
import type { ApiAddressingItem, ApiRecordResponse } from "../api/types";
import { AddressingList } from "../components/AddressingList";
import { LogTail } from "../components/LogTail";
import { RecordWorkspace } from "../views/RecordWorkspace";

function makeRecordResponse(): ApiRecordResponse {
  return {
    row: {
      id: "KW-42",
      state: "working",
      displayState: "Working",
      displayStateClass: "run",
      glyph: "●",
      repo: "app",
      repoFullName: "octo/app",
      accountId: "work",
      accountOwner: "octocat",
      ticket: {
        source: "jira",
        key: "KW-42",
        title: "Refactor streaming workflow",
        url: "https://jira.example.com/browse/KW-42",
      },
      source: "jira",
      kind: "feature",
      risk: "medium",
      reason: "Running checks in round 2",
      noPr: false,
      pr: 88,
      prUrl: "https://github.com/octo/app/pull/88",
      created: "2026-12-10T10:00:00Z",
      updated: "2026-12-10T10:05:00Z",
      updatedAgo: "2m ago",
      running: true,
      done: false,
      doneTaskId: "",
      spinning: true,
      modelActive: false,
      modelWaiting: false,
      approvedPending: false,
      passLive: true,
      waiting: 0,
      retryIn: "",
      continuable: false,
      pruned: false,
      hasPlan: true,
      hasWorkerRun: true,
      approvalStamp: "2026-12-10T10:01:00Z",
      approvedLocally: false,
      model: "gemini-2.5-pro",
      modelWhy: "override",
      liveActive: true,
      liveText: "Round 2 · checks",
      liveBudget: "1m 12s",
      liveDetail: "go test ./...",
      progressProblem: "",
      runsCount: 2,
      stageRunsCount: 1,
      displayTokens: 12400,
      displayReviewStats: {
        cliReviews: 1,
        prReviews: 0,
        total: 2,
        critical: 0,
        major: 1,
        minor: 1,
        nitpick: 0,
        accepted: 1,
        rejected: 0,
        escalated: 0,
      },
      actions: {
        retry: false,
        reset: true,
        continue: false,
        approve: true,
        model: true,
        pauseRecord: true,
        cancel: true,
        drop: false,
        adopt: false,
      },
      plan: "1. Add layout engine\n2. Render SVG arcs\n3. Add tests",
      questions: ["Should deploy wait on staging smoke test?"],
      discussion: ["Q: Which branch? A: main", "Q: Include dark mode? A: Yes"],
      runs: [
        {
          taskId: "kw-42-plan",
          stage: "plan",
          mode: "plan",
          finishedAt: "2026-12-10T10:01:00Z",
          inProgress: false,
          outcome: "done",
          modelId: "gemini-2.5-pro",
          modelLabel: "Gemini 2.5 Pro",
          modelEffort: "medium",
          why: "rule",
          rounds: 1,
          usage: {
            input: 4000,
            output: 1200,
            thinking: 500,
            cacheRead: 2000,
            tokens: 5200,
            cacheHitPct: 50,
            hasCacheHit: true,
          },
          reviewStats: {
            cliReviews: 0,
            prReviews: 0,
            total: 0,
            critical: 0,
            major: 0,
            minor: 0,
            nitpick: 0,
            accepted: 0,
            rejected: 0,
            escalated: 0,
          },
          agentSeconds: 18,
          checkSeconds: 0,
          reviewSeconds: 0,
        },
        {
          taskId: "kw-42",
          stage: "worker",
          mode: "implement",
          finishedAt: "",
          inProgress: true,
          outcome: "running",
          modelId: "gemini-2.5-pro",
          modelLabel: "Gemini 2.5 Pro",
          modelEffort: "high",
          why: "override",
          rounds: 2,
          usage: {
            input: 6000,
            output: 1200,
            thinking: 400,
            cacheRead: 3000,
            tokens: 7200,
            cacheHitPct: 50,
            hasCacheHit: true,
          },
          reviewStats: {
            cliReviews: 1,
            prReviews: 0,
            total: 2,
            critical: 0,
            major: 1,
            minor: 1,
            nitpick: 0,
            accepted: 1,
            rejected: 0,
            escalated: 0,
          },
          agentSeconds: 45,
          checkSeconds: 15,
          reviewSeconds: 12,
        },
      ],
      total: {
        runs: 2,
        rounds: 3,
        usage: {
          input: 10000,
          output: 2400,
          thinking: 900,
          cacheRead: 5000,
          tokens: 12400,
          cacheHitPct: 50,
          hasCacheHit: true,
        },
        reviewStats: {
          cliReviews: 1,
          prReviews: 0,
          total: 2,
          critical: 0,
          major: 1,
          minor: 1,
          nitpick: 0,
          accepted: 1,
          rejected: 0,
          escalated: 0,
        },
        agentSeconds: 63,
        checkSeconds: 15,
        reviewSeconds: 12,
      },
    },
    history: [
      { at: "2026-12-10T10:03:00Z", ago: "2m ago", from: "triaged", to: "working", why: "approved" },
      { at: "2026-12-10T10:00:00Z", ago: "5m ago", from: "", to: "triaged", why: "intake" },
    ],
    addressing: [],
    workflow: {
      summary: "Working in round 2",
      stages: [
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
          ariaLabel: "Plan",
        },
        {
          id: "agent",
          label: "Agent",
          group: "worker",
          moduleId: "worker",
          moduleLabel: "worker",
          kind: "llm",
          kindLabel: "LLM",
          state: "active",
          stateLabel: "Active",
          tone: "",
          icon: "run",
          caption: "Round 2",
          href: "",
          external: false,
          ariaLabel: "Agent",
        },
      ],
      modules: [
        { id: "triage", label: "planner", state: "done", stageIds: ["plan"] },
        { id: "worker", label: "worker", state: "active", stageIds: ["agent"] },
      ],
      hydrator: {
        label: "hydrator",
        triggers: "on plan",
        state: "done",
        dockModuleId: "triage",
        native: {
          id: "native",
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
          caption: "4 files",
          href: "",
          external: false,
          ariaLabel: "Native",
        },
        mcp: {
          id: "mcp",
          label: "MCP",
          group: "pre",
          moduleId: "hydrator",
          moduleLabel: "hydrator",
          kind: "llm",
          kindLabel: "LLM",
          state: "skipped",
          stateLabel: "Skipped",
          tone: "",
          icon: "skip",
          caption: "Not needed",
          href: "",
          external: false,
          ariaLabel: "MCP",
        },
        connectors: [
          { id: "call", label: "hydrate", state: "done" },
          { id: "return", label: "context", state: "done" },
        ],
        ariaLabel: "Hydrator",
      },
      legend: [{ kind: "llm", label: "LLM", count: 2 }],
      cycles: [],
    },
    activeBanner: {
      title: "Pass 1 · Round 2",
      mode: "implement",
      stage: "checks",
      step: "step 4: go test ./...",
      elapsed: "1m 12s",
      roundTokens: "7,200 tok",
    },
    live: {
      taskId: "kw-42",
      stage: "checks",
      mode: "implement",
      round: 2,
      maxRounds: 4,
      elapsed: "1m 12s",
      sourceLabel: "live",
      hasStep: true,
      stepNum: 4,
      stepTool: "bash",
      stepTarget: "go test",
      stepBreadcrumb: "step 4: go test ./...",
      agentReason: "",
      lastStep: "edited workflow.ts",
      queueNote: "",
      rateLimitWait: "",
      currentCheck: "go test ./...",
      checkIndex: 1,
      checkTotal: 2,
      reviewAttempt: 0,
      activeLog: "checks.log",
      activeLogAt: "/tmp/checks.log",
      activeTail: "ok github.com/jkjamies/agy-sdlc/internal/orchestrator/page",
      activeTailCut: true,
      usage: {
        input: 6000,
        output: 1200,
        thinking: 400,
        cacheRead: 3000,
        tokens: 7200,
        cacheHitPct: 50,
        hasCacheHit: true,
      },
      roundUsage: {
        input: 2000,
        output: 400,
        thinking: 100,
        cacheRead: 1000,
        tokens: 2400,
        cacheHitPct: 50,
        hasCacheHit: true,
      },
      gauges: [
        {
          label: "Wall clock",
          text: "1m 12s / 20m",
          sub: "",
          level: "ok",
          value: 72,
          cap: 1200,
          hasCap: true,
        },
      ],
      roundRows: [],
      roundChecks: [{ name: "go vet", ok: true, took: "2s", tookMs: 2000 }],
      reviewFindings: [],
      addressingRows: [
        {
          kind: "review",
          severity: "major",
          where: "internal/orchestrator/page/very/long/nested/package/handler_implementation.go:214",
          summary: "Check error return before flushing SSE frame",
          detail: "Detailed explanation of the flush check.",
          disclosureKey: "addr:1",
        },
      ],
    },
    left: {
      taskId: "kw-42",
      mode: "implement",
      startedAt: "2026-12-10T10:02:00Z",
      finishedAt: "2026-12-10T10:04:00Z",
      outcome: "done",
      reason: "",
      reviewSkippedReason: "",
      summary: "Implemented dynamic workflow diagram.",
      tokens: "7,200 tok",
      roundsMeta: "2 rounds",
      rounds: [],
      steps: "step 1: read\nstep 2: edit",
      stepsAt: "/tmp/steps.log",
      patch: "diff --git a/a.go b/a.go",
      patchLines: [
        { kind: "file", text: "diff --git a/a.go b/a.go" },
        { kind: "hunk", text: "@@ -1,2 +1,3 @@" },
        { kind: "add", text: "+func ok() bool { return true }" },
        { kind: "del", text: "-func bad() bool { return false }" },
      ],
      patchCut: true,
      patchAt: "/Users/me/.agy-sdlc/work/kw-42/patch.diff",
      missing: [],
      fromArchive: false,
    },
    checkHistory: {
      countLabel: "2 rounds",
      earlier: [
        {
          n: 1,
          disclosureKey: "chk:1",
          statusClass: "fail",
          statusLabel: "failed",
          summary: "1 failed",
          checks: [{ name: "go test", ok: false, took: "4s", tookMs: 4000 }],
          failed: "go test",
          tail: "FAIL TestFoo",
          tailAt: "/tmp/chk1.log",
          logPrefix: "r1",
        },
      ],
      latest: {
        n: 2,
        disclosureKey: "chk:2",
        statusClass: "ok",
        statusLabel: "passed",
        summary: "all passed",
        checks: [{ name: "go test", ok: true, took: "3s", tookMs: 3000 }],
        failed: "",
        tail: "",
        tailAt: "",
        logPrefix: "r2",
      },
    },
    reviewHistory: {
      countLabel: "1 round",
      earlier: [],
      latest: {
        n: 2,
        disclosureKey: "rev:2",
        statusClass: "ok",
        statusLabel: "clean",
        summary: "1 question",
        incomplete: "",
        findings: [
          {
            severityClass: "question",
            severityLabel: "question",
            where: "web/src/App.tsx:40",
            title: "Question: should this timeout be configurable?",
          },
        ],
      },
    },
    patchStats: {
      files: 1,
      added: 1,
      deleted: 1,
      hasStats: true,
      disclosureKey: "patch:KW-42",
    },
    multiPass: {
      totalPasses: 2,
      stagePasses: 1,
      workerPasses: 1,
      totalRounds: 3,
      totalDuration: "2m 10s",
      totalTokens: "12,400 tok",
      items: [
        {
          label: "Pass 1 (plan)",
          mode: "plan",
          taskId: "kw-42-plan",
          outcome: "done",
          rounds: "1",
          took: "18s",
          tokens: "5,200",
          active: false,
        },
      ],
    },
    pastPasses: [
      {
        number: 1,
        title: "Pass 1 · implement",
        disclosureKey: "past:1",
        taskId: "kw-42-p1",
        mode: "implement",
        outcome: "retry",
        reason: "check failed",
        summary: "Initial attempt",
        finishedAt: "2026-12-10T10:02:00Z",
        took: "42s",
        tokens: "3,100",
        rounds: [],
        steps: "step 1: init",
        stepsAt: "",
        missing: [],
      },
    ],
    problem: "",
    progressProblem: "",
    liveRefresh: true,
    hasSetup: true,
    now: "2026-12-10T10:05:00Z",
  };
}

describe("AddressingList", () => {
  it("renders stacked items with wrapping monospace paths and preserves expanded details across updates", () => {
    const items: ApiAddressingItem[] = [
      {
        kind: "review",
        severity: "major",
        where: "internal/orchestrator/page/subpkg/very_long_filename_without_spaces_for_wrapping.go:312",
        summary: "Wrap long paths cleanly",
        detail: "Full detail block",
        disclosureKey: "k1",
      },
    ];
    const { container, rerender } = render(<AddressingList items={items} />);
    const whereEl = container.querySelector(".addr-where");
    expect(whereEl).toHaveTextContent(items[0].where);

    const details = container.querySelector("details") as HTMLDetailsElement;
    expect(details.open).toBe(false);
    details.open = true;
    fireEvent(details, new Event("toggle"));
    expect(details.open).toBe(true);

    // Simulate SSE re-render with updated summary
    rerender(
      <AddressingList items={[{ ...items[0], summary: "Updated summary on SSE tick" }]} />,
    );
    expect(screen.getByText("Updated summary on SSE tick")).toBeInTheDocument();
    expect((container.querySelector("details") as HTMLDetailsElement).open).toBe(true);
  });
});

describe("LogTail smart auto-follow", () => {
  it("stays pinned at bottom until user scrolls up, then does not snap on new content", () => {
    const { container, rerender } = render(
      <LogTail title="Live output" content="line 1\nline 2" />,
    );
    const pre = container.querySelector("pre") as HTMLPreElement;
    Object.defineProperty(pre, "scrollHeight", { value: 500, configurable: true });
    Object.defineProperty(pre, "clientHeight", { value: 100, configurable: true });
    pre.scrollTop = 400;

    // User scrolls up to read earlier lines
    pre.scrollTop = 100;
    fireEvent.scroll(pre);
    expect(screen.getByRole("button", { name: /Follow tail/i })).toBeInTheDocument();

    // New SSE log lines arrive — must NOT snap scrollTop back to 500
    Object.defineProperty(pre, "scrollHeight", { value: 700, configurable: true });
    rerender(<LogTail title="Live output" content="line 1\nline 2\nline 3" />);
    expect(pre.scrollTop).toBe(100);

    // Clicking Follow tail jumps back to bottom
    fireEvent.click(screen.getByRole("button", { name: /Follow tail/i }));
    expect(pre.scrollTop).toBe(700);
  });
});

describe("RecordWorkspace", () => {
  it("renders all 5 tabs, deep links, model override, and contextual actions", async () => {
    const client = new ApiClient("/k/api");
    const rec = makeRecordResponse();
    vi.spyOn(client, "getRecord").mockResolvedValue(rec);
    vi.spyOn(client, "getModels").mockResolvedValue({
      ok: true,
      models: [
        { id: "gemini-2.5-pro", label: "Gemini 2.5 Pro" },
        { id: "claude-sonnet-4", label: "Claude Sonnet 4" },
      ],
    });
    const postSpy = vi.spyOn(client, "postAction").mockResolvedValue({
      ok: true,
      message: "Updated.",
    });

    const onAction = vi.fn();
    const onNavigate = vi.fn();
    const onToast = vi.fn();
    const onBumpRev = vi.fn();

    render(
      <RecordWorkspace
        base={{ key: "k", spaPrefix: "/k/v2", apiPrefix: "/k/api", legacyPrefix: "/k" }}
        client={client}
        id="KW-42"
        initialTab="workflow"
        rev={0}
        busyKey={null}
        onNavigate={onNavigate}
        onAction={onAction}
        onToast={onToast}
        onBumpRev={onBumpRev}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("record-workspace")).toBeInTheDocument();
    });

    // Header & identity badge
    expect(screen.getByText("KW-42")).toBeInTheDocument();
    expect(screen.getByText("Refactor streaming workflow")).toBeInTheDocument();
    expect(screen.getByText("@octocat")).toBeInTheDocument();
    expect(screen.getByTestId("active-banner")).toHaveTextContent("Pass 1 · Round 2");
    expect(screen.getByTestId("live-gauges")).toHaveTextContent("Wall clock");
    expect(screen.getByTestId("addressing-list")).toHaveTextContent(
      "Check error return before flushing SSE frame",
    );

    // Approve action triggers callback
    fireEvent.click(screen.getByRole("button", { name: "Approve plan" }));
    expect(onAction).toHaveBeenCalledWith("approve", rec.row);

    // Model override submits via POST /actions/model
    await waitFor(() => {
      expect(screen.getByLabelText("Model override")).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole("button", { name: "Let rules choose" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("model", { id: "KW-42", model: "" });
    });

    const clickTab = (name: RegExp) => {
      const tab = screen.getByRole("tab", { name });
      fireEvent.mouseDown(tab, { button: 0, ctrlKey: false });
      fireEvent.click(tab);
    };

    // Switch to Overview & Plan tab
    clickTab(/Overview & Plan/i);
    expect(screen.getByTestId("open-questions")).toHaveTextContent(
      "Should deploy wait on staging smoke test?",
    );
    expect(screen.getByTestId("plan-section")).toHaveTextContent("1. Add layout engine");
    expect(screen.getByText("Prior Q&A history (2)")).toBeInTheDocument();
    expect(screen.getByTestId("runs-table")).toHaveTextContent("Gemini 2.5 Pro");
    expect(screen.getByTestId("ticket-reviews-table")).toBeInTheDocument();
    const historyItems = screen.getByTestId("history-timeline").querySelectorAll("li");
    expect(historyItems[0]).toHaveTextContent("triaged → working");
    expect(historyItems[1]).toHaveTextContent("triaged");

    // Switch to Checks & Review tab
    clickTab(/Checks & Review/i);
    expect(screen.getByTestId("check-history")).toBeInTheDocument();
    expect(screen.getByTestId("review-history")).toHaveTextContent(
      "Question: should this timeout be configurable?",
    );

    // Switch to Patch Diff tab
    clickTab(/Patch Diff/i);
    expect(screen.getByTestId("patch-diff-card")).toHaveTextContent("truncated");
    expect(screen.getByTestId("patch-diff-card")).toHaveTextContent("+func ok() bool");

    // Switch to Passes tab
    clickTab(/Passes/i);
    expect(screen.getByTestId("multipass-overview")).toHaveTextContent("2 passes");
    expect(screen.getByTestId("past-passes")).toHaveTextContent("Pass 1 · implement");
  });

  it("opens Overview & Plan directly when deep-linked via #plan", async () => {
    const client = new ApiClient("/k/api");
    vi.spyOn(client, "getRecord").mockResolvedValue(makeRecordResponse());
    vi.spyOn(client, "getModels").mockResolvedValue({ ok: true, models: [] });

    render(
      <RecordWorkspace
        base={{ key: "k", spaPrefix: "/k/v2", apiPrefix: "/k/api", legacyPrefix: "/k" }}
        client={client}
        id="KW-42"
        initialTab="overview"
        rev={0}
        busyKey={null}
        onNavigate={vi.fn()}
        onAction={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("plan-section")).toBeInTheDocument();
    });
  });
});
