import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ArchiveView } from "../views/ArchiveView";
import { UsageView } from "../views/UsageView";
import { parseBaseFromPath } from "../router";
import type { ApiClient } from "../api/client";
import type { ApiArchiveResponse, ApiUsageResponse } from "../api/types";

describe("ArchiveView and UsageView", () => {
  it("loads ArchiveView and filters by window and state", async () => {
    const archiveResp: ApiArchiveResponse = {
      doneTotal: 3,
      count7d: 1,
      count30d: 2,
      countAll: 3,
      window: "30d",
      state: "all",
      query: "",
      rows: [
        {
          id: "KW-9",
          state: "declined",
          displayState: "declined",
          displayStateClass: "declined",
          glyph: "x",
          repo: "demo",
          repoFullName: "org/demo",
          accountId: "a",
          accountOwner: "alice",
          ticket: { source: "jira", key: "KW-9", title: "Declined ticket", url: "" },
          source: "jira",
          kind: "bug",
          risk: "low",
          reason: "not workable",
          noPr: false,
          pr: 0,
          prUrl: "",
          created: "2026-10-10T09:00:00Z",
          updated: "2026-10-12T09:00:00Z",
          updatedAgo: "3d ago",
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
          approvalStamp: "",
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
          actions: { retry: true, reset: true, continue: false, approve: false, model: true, pauseRecord: false, cancel: false, drop: false, adopt: false },
        },
      ],
      matchingTotal: 1,
      page: 1,
      totalPages: 1,
      pageSize: 50,
      problems: [],
      now: "2026-10-15T09:00:00Z",
    };

    const getArchive = vi.fn().mockResolvedValue(archiveResp);
    const client = { getArchive } as unknown as ApiClient;
    const onAction = vi.fn();

    render(
      <ArchiveView
        base={parseBaseFromPath("/k1/v2/archive")}
        client={client}
        rev={0}
        busyKey={null}
        onNavigate={vi.fn()}
        onAction={onAction}
      />,
    );

    await waitFor(() => expect(screen.getByText("Declined ticket")).toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: /^7d/i }));
    await waitFor(() => expect(getArchive).toHaveBeenCalledWith(expect.objectContaining({ window: "7d" }), expect.any(AbortSignal)));

    fireEvent.click(screen.getByRole("button", { name: /^Retry$/i }));
    expect(onAction).toHaveBeenCalledWith("retry", archiveResp.rows[0]);
  });

  it("initializes ArchiveView filters and page from URL query parameters and syncs changes", async () => {
    const prevPath = window.location.pathname + window.location.search + window.location.hash;
    window.history.replaceState(null, "", "/k1/archive?window=all&state=declined&q=parser&page=2");
    try {
      const getArchive = vi.fn().mockResolvedValue({
        doneTotal: 3,
        count7d: 1,
        count30d: 2,
        countAll: 3,
        window: "all",
        state: "declined",
        query: "parser",
        rows: [],
        matchingTotal: 0,
        page: 2,
        totalPages: 2,
        pageSize: 50,
        problems: [],
        now: "2026-10-15T09:00:00Z",
      } as ApiArchiveResponse);
      const client = { getArchive } as unknown as ApiClient;

      render(
        <ArchiveView
          base={parseBaseFromPath("/k1/archive")}
          client={client}
          rev={0}
          busyKey={null}
          onNavigate={vi.fn()}
          onAction={vi.fn()}
        />,
      );

      await waitFor(() =>
        expect(getArchive).toHaveBeenCalledWith(
          { window: "all", state: "declined", q: "parser", page: 2 },
          expect.any(AbortSignal),
        ),
      );
      expect(window.location.search).toBe("?window=all&state=declined&q=parser&page=2");

      fireEvent.click(screen.getByRole("button", { name: /^7d/i }));
      await waitFor(() => expect(window.location.search).toBe("?window=7d&state=declined&q=parser"));
    } finally {
      window.history.replaceState(null, "", prevPath);
    }
  });

  it("loads UsageView and switches timeframes and breakdown tabs", async () => {
    const usageResp: ApiUsageResponse = {
      windows: [
        {
          days: 7,
          all: {
            key: "",
            runs: 3,
            rounds: 5,
            usage: { input: 2000, output: 500, thinking: 100, cacheRead: 2000, tokens: 2500, cacheHitPct: 50, hasCacheHit: true },
            reviewStats: { cliReviews: 2, prReviews: 1, total: 3, critical: 0, major: 1, minor: 2, nitpick: 0, accepted: 3, rejected: 0, escalated: 0 },
            agentSeconds: 60,
            checkSeconds: 20,
            reviewSeconds: 40,
          },
          byModel: [
            {
              key: "gemini-4-pro",
              runs: 3,
              rounds: 5,
              usage: { input: 2000, output: 500, thinking: 100, cacheRead: 2000, tokens: 2500, cacheHitPct: 50, hasCacheHit: true },
              reviewStats: { cliReviews: 2, prReviews: 0, total: 2, critical: 0, major: 1, minor: 1, nitpick: 0, accepted: 2, rejected: 0, escalated: 0 },
              agentSeconds: 60,
              checkSeconds: 20,
              reviewSeconds: 40,
            },
          ],
          byRepo: [
            {
              key: "demo",
              runs: 3,
              rounds: 5,
              usage: { input: 2000, output: 500, thinking: 100, cacheRead: 2000, tokens: 2500, cacheHitPct: 50, hasCacheHit: true },
              reviewStats: { cliReviews: 2, prReviews: 1, total: 3, critical: 0, major: 1, minor: 2, nitpick: 0, accepted: 3, rejected: 0, escalated: 0 },
              agentSeconds: 60,
              checkSeconds: 20,
              reviewSeconds: 40,
            },
          ],
          byStage: [],
          pr: { repo: "", opened: 2, merged: 1 },
          prByRepo: [],
          records: { repo: "", finished: 2, merged: 1, closed: 1, declined: 0 },
          recordsByRepo: [],
        },
        {
          days: 30,
          all: {
            key: "",
            runs: 10,
            rounds: 15,
            usage: { input: 10000, output: 2000, thinking: 0, cacheRead: 0, tokens: 12000, cacheHitPct: 0, hasCacheHit: false },
            reviewStats: { cliReviews: 5, prReviews: 2, total: 7, critical: 1, major: 2, minor: 3, nitpick: 1, accepted: 5, rejected: 1, escalated: 1 },
            agentSeconds: 200,
            checkSeconds: 50,
            reviewSeconds: 100,
          },
          byModel: [],
          byRepo: [],
          byStage: [],
          pr: { repo: "", opened: 5, merged: 4 },
          prByRepo: [],
          records: { repo: "", finished: 5, merged: 4, closed: 1, declined: 0 },
          recordsByRepo: [],
        },
      ],
      allTime: {
        key: "",
        runs: 20,
        rounds: 30,
        usage: { input: 20000, output: 4000, thinking: 0, cacheRead: 0, tokens: 24000, cacheHitPct: 0, hasCacheHit: false },
        reviewStats: { cliReviews: 8, prReviews: 4, total: 12, critical: 1, major: 3, minor: 4, nitpick: 2, accepted: 8, rejected: 2, escalated: 0 },
        agentSeconds: 400,
        checkSeconds: 100,
        reviewSeconds: 200,
      },
      allTimeByModel: [],
      allTimeByRepo: [],
      allTimeByStage: [],
      pr: { total: 8, merged: 6, open: 1, closed: 1, byRepo: [{ repo: "demo", total: 8, merged: 6, open: 1, closed: 1 }] },
      records: { total: 10, done: 8, merged: 6, closed: 1, declined: 1, openPr: 1, active: 1, byRepo: [{ repo: "demo", total: 10, done: 8, merged: 6, closed: 1, declined: 1, openPr: 1, active: 1 }] },
      problem: "",
      now: "2026-10-15T09:00:00Z",
    };

    const client = { getUsage: vi.fn().mockResolvedValue(usageResp) } as unknown as ApiClient;
    render(<UsageView client={client} rev={0} />);

    await waitFor(() => expect(screen.getByText("gemini-4-pro")).toBeInTheDocument());
    expect(screen.getByText(/Cache hit 50\.0%/i)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "All time" }));
    expect(screen.getByText("24,000")).toBeInTheDocument();
  });
});
