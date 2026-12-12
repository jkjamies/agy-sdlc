import { describe, expect, it, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { AppShell } from "../components/AppShell";
import { AdoptModal } from "../components/AdoptModal";
import { parseBaseFromPath, parseRoute, buildHref } from "../router";
import { applyTheme, initTheme, THEME_STORAGE_KEY } from "../theme";
import type { ApiBoardResponse } from "../api/types";

const sampleBoard: ApiBoardResponse = {
  passes: {
    every: "2m",
    everyMs: 120000,
    last: "2026-10-15T08:59:00Z",
    lastAgo: "1m ago",
    took: "4s",
    tookMs: 4000,
    running: false,
    errors: [],
    tasks: true,
    untaken: "",
  },
  queue: {
    paused: false,
    pending: [{ taskId: "kw-2", since: "2026-10-15T08:58:00Z", seen: "", sinceAgo: "2m ago" }],
    claimed: [{ taskId: "kw-1", since: "2026-10-15T08:59:00Z", seen: "2026-10-15T08:59:50Z", sinceAgo: "1m ago" }],
    done: [],
  },
  untaken: "",
  problems: [],
  needs: [
    {
      id: "KW-1",
      state: "approval",
      displayState: "approval",
      displayStateClass: "approval",
      glyph: "hand",
      repo: "demo",
      repoFullName: "org/demo",
      accountId: "alice-app",
      accountOwner: "alice",
      ticket: { source: "jira", key: "KW-1", title: "Review plan", url: "https://example.atlassian.net/browse/KW-1" },
      source: "jira",
      kind: "feature",
      risk: "medium",
      reason: "waiting for approval",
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
      hasPlan: true,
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
      runsCount: 1,
      stageRunsCount: 1,
      displayTokens: 500,
      displayReviewStats: { cliReviews: 0, prReviews: 0, total: 0, critical: 0, major: 0, minor: 0, nitpick: 0, accepted: 0, rejected: 0, escalated: 0 },
      actions: { retry: false, reset: false, continue: false, approve: true, model: true, pauseRecord: false, cancel: true, drop: false, adopt: false },
    },
  ],
  working: [],
  open: [],
  done: [],
  doneRecentTotal: 0,
  doneTotal: 4,
  hasSetup: true,
  liveRefresh: true,
  now: "2026-10-15T09:00:00Z",
};

describe("router and theme", () => {
  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("parses v2 and root paths cleanly", () => {
    const v2Base = parseBaseFromPath("/abc123/v2/archive");
    expect(v2Base).toEqual({
      key: "abc123",
      spaPrefix: "/abc123/v2",
      apiPrefix: "/abc123/api",
      legacyPrefix: "/abc123",
    });
    expect(parseRoute("/abc123/v2/archive", "", v2Base)).toEqual({ view: "archive" });
    expect(parseRoute("/abc123/v2/record/KW-9/left", "", v2Base)).toEqual({ view: "record", id: "KW-9", tab: "workflow" });
    expect(parseRoute("/abc123/v2/record/KW-9", "#plan", v2Base)).toEqual({ view: "record", id: "KW-9", tab: "overview" });
    expect(buildHref(v2Base, { view: "usage" })).toBe("/abc123/v2/usage");

    const rootBase = parseBaseFromPath("/abc123/usage");
    expect(rootBase.spaPrefix).toBe("/abc123");
    expect(parseRoute("/abc123/usage", "", rootBase)).toEqual({ view: "usage" });
  });

  it("switches Auto, Light, and Dark themes and persists to localStorage", () => {
    expect(initTheme()).toBe("auto");
    applyTheme("light");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
    applyTheme("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    applyTheme("auto");
    expect(document.documentElement.dataset.theme).toBeUndefined();
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBeNull();
  });
});

describe("AppShell and AdoptModal", () => {
  it("renders sidebar heartbeat, badges, navigation, and theme switcher", () => {
    const onNavigate = vi.fn();
    const onThemeChange = vi.fn();
    const onTogglePause = vi.fn();
    const onOpenAdopt = vi.fn();
    const base = parseBaseFromPath("/k1/v2/");

    render(
      <AppShell
        base={base}
        route={{ view: "work" }}
        board={sampleBoard}
        sseStatus="live"
        theme="dark"
        pauseBusy={false}
        onNavigate={onNavigate}
        onThemeChange={onThemeChange}
        onTogglePause={onTogglePause}
        onOpenAdopt={onOpenAdopt}
      >
        <div>Body content</div>
      </AppShell>,
    );

    expect(screen.getByText("agy-sdlc")).toBeInTheDocument();
    expect(screen.getByText("Connected")).toBeInTheDocument();
    expect(screen.getByLabelText("1 items need you")).toHaveTextContent("1");
    fireEvent.click(screen.getByRole("button", { name: /Pause orchestrator/i }));
    expect(onTogglePause).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name: "Light" }));
    expect(onThemeChange).toHaveBeenCalledWith("light");
    fireEvent.click(screen.getByRole("button", { name: /Adopt a PR/i }));
    expect(onOpenAdopt).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("link", { name: /Usage/i }));
    expect(onNavigate).toHaveBeenCalledWith({ view: "usage" });
  });

  it("submits AdoptModal with PR reference", async () => {
    const onAdopt = vi.fn().mockResolvedValue(true);
    const onOpenChange = vi.fn();

    render(<AdoptModal open={true} onOpenChange={onOpenChange} onAdopt={onAdopt} />);

    const input = screen.getByLabelText(/Pull request URL/i);
    fireEvent.change(input, { target: { value: "org/repo#42" } });
    fireEvent.click(screen.getByRole("button", { name: /Adopt pull request/i }));

    expect(onAdopt).toHaveBeenCalledWith("org/repo#42");
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  });
});
