import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import type { ApiRecordResponse } from "../../api/types";
import { RecordVerificationTab } from "./RecordVerificationTab";

function baseRecord(): ApiRecordResponse {
  return {
    row: {
      id: "UI-1",
      state: "published",
      displayState: "Published",
      displayStateClass: "ok",
      glyph: "✓",
      repo: "demo",
      repoFullName: "acme/demo",
      accountId: "main",
      accountOwner: "alice",
      ticket: { source: "github", key: "#1", title: "Add login", url: "" },
      source: "github",
      kind: "feature",
      risk: "medium",
      reason: "",
      noPr: false,
      pr: 10,
      prUrl: "",
      created: "2026-12-12T00:00:00Z",
      updated: "2026-12-12T00:00:00Z",
      updatedAgo: "1m",
      running: false,
      done: false,
      doneTaskId: "",
      spinning: false,
      modelActive: false,
      modelWaiting: false,
      approvedPending: false,
      passLive: false,
      waiting: 0,
      retryIn: "",
      continuable: false,
      pruned: false,
      hasPlan: true,
      hasWorkerRun: true,
      approvalStamp: "",
      approvedLocally: false,
      model: "gemini-4-hydrogen-high",
      modelWhy: "",
      liveActive: false,
      liveText: "",
      liveBudget: "",
      liveDetail: "",
      progressProblem: "",
      runsCount: 1,
      stageRunsCount: 0,
      displayTokens: 100,
      displayReviewStats: {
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
      actions: {
        retry: false,
        reset: false,
        continue: false,
        approve: false,
        model: false,
        pauseRecord: false,
        cancel: false,
        drop: false,
        adopt: false,
      },
      plan: "Implement login",
      questions: [],
      discussion: [],
      runs: [],
      total: {
        runs: 1,
        rounds: 1,
        usage: {
          input: 100,
          output: 20,
          thinking: 0,
          cacheRead: 0,
          tokens: 120,
          cacheHitPct: 0,
          hasCacheHit: false,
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
        agentSeconds: 10,
        checkSeconds: 5,
        verifySeconds: 12,
        reviewSeconds: 0,
      },
    },
    history: [],
    addressing: [],
    workflow: {
      stages: [],
      modules: [],
      hydrator: {
        label: "hydrator",
        triggers: "",
        state: "todo",
        dockModuleId: "",
        native: {
          id: "native",
          label: "Native",
          group: "",
          moduleId: "",
          moduleLabel: "",
          kind: "go",
          kindLabel: "Go",
          state: "todo",
          stateLabel: "",
          tone: "",
          icon: "",
          caption: "",
          href: "",
          external: false,
          ariaLabel: "",
        },
        mcp: {
          id: "mcp",
          label: "MCP",
          group: "",
          moduleId: "",
          moduleLabel: "",
          kind: "llm",
          kindLabel: "LLM",
          state: "todo",
          stateLabel: "",
          tone: "",
          icon: "",
          caption: "",
          href: "",
          external: false,
          ariaLabel: "",
        },
        connectors: [],
        ariaLabel: "",
      },
      legend: [],
      cycles: [],
      summary: "",
    },
    pastPasses: [],
    problem: "",
    progressProblem: "",
    liveRefresh: false,
    hasSetup: true,
    now: "2026-12-12T00:00:00Z",
  };
}

describe("RecordVerificationTab", () => {
  it("renders empty state when no verification plan or result is present", () => {
    render(<RecordVerificationTab data={baseRecord()} />);
    expect(screen.getByTestId("record-verification-empty")).toBeTruthy();
  });

  it("renders plan scenarios, criteria verdicts, deviations, video, screenshots, and flows", () => {
    const data = baseRecord();
    data.verification = {
      plan: {
        summary: "Verify sign-in journey",
        scenarios: [
          {
            id: "V1",
            title: "Sign in happy path",
            kind: "happy_path",
            preconditions: ["Logged out"],
            steps: ["Tap Sign In"],
            expected: ["Home visible"],
          },
        ],
        notes: ["Uses staging build"],
      },
      result: {
        provider: "maestro",
        platform: "ios",
        phase: "verify",
        status: "passed_with_deviation",
        summary: "Sign-in succeeded with updated button text",
        modelId: "gemini-4-hydrogen-high",
        elapsedSeconds: 18,
        warnings: [],
        criteria: [
          {
            id: "V1",
            status: "passed_with_deviation",
            observed: "Home screen appeared",
            deviation: "Button says Continue instead of Sign In",
            evidenceFiles: ["after.png"],
            executedFlow: "login.yaml",
          },
        ],
        videoUrl: "/k/api/records/UI-1/verify-media/recording.mp4",
        videoBytes: 204800,
        screenshots: [
          {
            path: "after.png",
            url: "/k/api/records/UI-1/verify-media/after.png",
            label: "After sign in",
            capturedBy: "harness",
            bytes: 4096,
          },
        ],
        flows: [
          {
            path: "login.yaml",
            url: "/k/api/records/UI-1/verify-media/login.yaml",
          },
        ],
      },
    };
    render(<RecordVerificationTab data={data} />);
    expect(screen.getByTestId("record-verification-tab")).toBeTruthy();
    expect(screen.getByTestId("verification-deviations")).toBeTruthy();
    expect(screen.getByTestId("verification-criteria-table")).toBeTruthy();
    expect(screen.getByTestId("verification-video")).toBeTruthy();
    expect(screen.getByTestId("verification-screenshots")).toBeTruthy();
    expect(screen.getByTestId("verification-flows")).toBeTruthy();
    expect(screen.getByTestId("verification-plan-card")).toBeTruthy();
    expect(screen.getByText(/not a human approval or sign-off/i)).toBeTruthy();
  });

  it("renders Bug Reproduction card, Red->Green replay banner, and repro action buttons", () => {
    const data = baseRecord();
    data.row.actions.retryRepro = true;
    data.row.actions.skipRepro = true;
    data.repro = {
      needed: true,
      status: "not_reproduced",
      baseSha: "0123456789abcdef1234",
      summary: "Could not trigger login freeze on main",
      observed: "Inline error rendered cleanly",
      stepsTried: ["Launch app", "Tap Sign In"],
      videoUrl: "/k/api/records/UI-1/repro-media/repro.mp4",
      videoBytes: 102400,
      screenshots: [
        {
          path: "bug.png",
          url: "/k/api/records/UI-1/repro-media/bug.png",
          label: "Login screen",
          capturedBy: "harness",
          bytes: 2048,
        },
      ],
      flowPath: "repro.yaml",
      flowUrl: "/k/api/records/UI-1/repro-media/repro.yaml",
      attempts: 1,
      skipped: false,
      reproSeconds: 14.5,
    };
    data.verification = {
      result: {
        provider: "maestro",
        platform: "ios",
        phase: "verify",
        status: "passed",
        summary: "All good",
        modelId: "gemini-4",
        elapsedSeconds: 12,
        reproReplayStatus: "fixed",
        reproReplaySummary: "repro.yaml passed after fix",
        warnings: [],
        criteria: [],
        videoUrl: "",
        videoBytes: 0,
        screenshots: [],
        flows: [],
      },
    };
    const calls: string[] = [];
    render(
      <RecordVerificationTab
        data={data}
        busyKey={null}
        onAction={(kind) => calls.push(kind)}
      />,
    );
    expect(screen.getByTestId("repro-result-card")).toBeTruthy();
    expect(screen.getByTestId("repro-video")).toBeTruthy();
    expect(screen.getByTestId("repro-screenshots")).toBeTruthy();
    expect(screen.getByTestId("repro-flow")).toBeTruthy();
    expect(screen.getByText("Reproduction flow")).toBeTruthy();
    expect(screen.queryByText("Confirmed reproduction flow")).toBeNull();
    expect(screen.getByTestId("verification-repro-replay")).toBeTruthy();
    expect(screen.getByText("0123456789ab")).toBeTruthy();
    expect(screen.getByText("repro.yaml passed after fix")).toBeTruthy();

    screen.getByRole("button", { name: "Retry repro" }).click();
    screen.getByRole("button", { name: "Plan without repro" }).click();
    expect(calls).toEqual(["retry-repro", "skip-repro"]);
  });

  it("labels the reproduction flow as confirmed only when status is reproduced", () => {
    const data = baseRecord();
    data.repro = {
      needed: true,
      status: "reproduced",
      baseSha: "0123456789abcdef1234",
      summary: "Reproduced login freeze on main",
      observed: "Spinner hung indefinitely",
      stepsTried: ["Launch app", "Tap Sign In"],
      videoUrl: "",
      videoBytes: 0,
      screenshots: [],
      flowPath: "repro.yaml",
      flowUrl: "/k/api/records/UI-1/repro-media/repro.yaml",
      attempts: 1,
      skipped: false,
      reproSeconds: 8,
    };
    render(<RecordVerificationTab data={data} />);
    expect(screen.getByText("Confirmed reproduction flow")).toBeTruthy();
  });
});
