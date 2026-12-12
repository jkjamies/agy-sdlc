import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { WorkBoard } from "../views/WorkBoard";
import { parseBaseFromPath } from "../router";
import type { ApiBoardResponse, ApiRow } from "../api/types";

function makeRow(overrides: Partial<ApiRow>): ApiRow {
  return {
    id: "KW-1",
    state: "approval",
    displayState: "approval",
    displayStateClass: "approval",
    glyph: "hand",
    repo: "demo",
    repoFullName: "org/demo",
    accountId: "alice-app",
    accountOwner: "alice",
    ticket: { source: "jira", key: "KW-1", title: "Demo ticket", url: "https://example.atlassian.net/browse/KW-1" },
    source: "jira",
    kind: "feature",
    risk: "medium",
    reason: "plan ready",
    noPr: false,
    pr: 0,
    prUrl: "",
    created: "2026-10-15T08:00:00Z",
    updated: "2026-10-15T08:55:00Z",
    updatedAgo: "5m ago",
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
    hasPlan: false,
    hasWorkerRun: false,
    approvalStamp: "2026-10-15T08:55:00Z",
    approvedLocally: false,
    model: "",
    modelWhy: "",
    liveActive: false,
    liveText: "",
    liveBudget: "",
    liveDetail: "",
    progressProblem: "",
    runsCount: 0,
    stageRunsCount: 0,
    displayTokens: 0,
    displayReviewStats: { cliReviews: 0, prReviews: 0, total: 0, critical: 0, major: 0, minor: 0, nitpick: 0, accepted: 0, rejected: 0, escalated: 0 },
    actions: { retry: false, reset: false, continue: false, approve: false, model: true, pauseRecord: false, cancel: false, drop: false, adopt: false },
    ...overrides,
  };
}

describe("WorkBoard", () => {
  it("renders KPIs, Needs you, Working, Open PRs, Queue, Done 7d, and triggers in-place actions", () => {
    const onNavigate = vi.fn();
    const onAction = vi.fn();
    const onResume = vi.fn();
    const base = parseBaseFromPath("/k1/v2/");

    const board: ApiBoardResponse = {
      passes: {
        every: "1m",
        everyMs: 60000,
        last: "2026-10-15T08:59:00Z",
        lastAgo: "1m ago",
        took: "2s",
        tookMs: 2000,
        running: false,
        errors: [],
        tasks: true,
        untaken: "",
      },
      queue: {
        paused: false,
        pending: [],
        claimed: [{ taskId: "kw-2", since: "2026-10-15T08:58:00Z", seen: "2026-10-15T08:59:50Z", sinceAgo: "2m ago" }],
        done: [],
      },
      untaken: "",
      problems: [],
      needs: [
        makeRow({
          id: "KW-1",
          hasPlan: true,
          actions: { retry: false, reset: false, continue: false, approve: true, model: true, pauseRecord: false, cancel: true, drop: false, adopt: false },
        }),
      ],
      working: [
        makeRow({
          id: "KW-2",
          state: "queued",
          displayState: "running",
          displayStateClass: "running",
          spinning: true,
          liveActive: true,
          liveText: "round 1 · agent step 3",
          ticket: { source: "jira", key: "KW-2", title: "In-flight worker", url: "" },
          actions: { retry: false, reset: false, continue: false, approve: false, model: true, pauseRecord: true, cancel: true, drop: false, adopt: false },
        }),
      ],
      open: [
        makeRow({
          id: "KW-3",
          state: "published",
          displayState: "ready to merge",
          displayStateClass: "ready-to-merge",
          pr: 42,
          prUrl: "https://github.com/org/demo/pull/42",
          ticket: { source: "jira", key: "KW-3", title: "Ready PR", url: "" },
          actions: { retry: false, reset: false, continue: false, approve: false, model: true, pauseRecord: false, cancel: false, drop: true, adopt: false },
        }),
      ],
      done: [
        makeRow({
          id: "KW-4",
          state: "merged",
          displayState: "merged",
          displayStateClass: "merged",
          ticket: { source: "jira", key: "KW-4", title: "Merged item", url: "" },
        }),
      ],
      doneRecentTotal: 1,
      doneTotal: 5,
      hasSetup: true,
      liveRefresh: true,
      now: "2026-10-15T09:00:00Z",
    };

    render(
      <WorkBoard
        base={base}
        board={board}
        loading={false}
        error={null}
        busyKey={null}
        pauseBusy={false}
        onNavigate={onNavigate}
        onAction={onAction}
        onResume={onResume}
      />,
    );

    expect(screen.getByText("Demo ticket")).toBeInTheDocument();
    expect(screen.getByText("ready to merge")).toBeInTheDocument();
    expect(screen.getByText("round 1 · agent step 3")).toBeInTheDocument();
    expect(screen.getAllByText("@alice").length).toBeGreaterThan(0);
    expect(screen.getByText("View archive (5)")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^Approve$/i }));
    expect(onAction).toHaveBeenCalledWith("approve", board.needs[0]);

    fireEvent.click(screen.getByRole("button", { name: /^Drop$/i }));
    expect(onAction).toHaveBeenCalledWith("drop", board.open[0]);
  });
});
