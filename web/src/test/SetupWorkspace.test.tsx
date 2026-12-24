import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ApiClient } from "../api/client";
import type { ApiSetupResponse } from "../api/types";
import { SetupWorkspace } from "../views/SetupWorkspace";

function makeSetupResponse(): ApiSetupResponse {
  return {
    accounts: [
      {
        id: "work",
        authMode: "app",
        modeLabel: "GitHub App",
        owner: "octo-work",
        clientId: "Iv1.abc",
        commitAuthor: "Work Bot <work@example.com>",
        api: "https://api.github.com",
        web: "https://github.com",
        reviewBotsMode: "inherit",
        reviewBots: "",
        maxRounds: "",
        capLabel: "",
        login: "octo-work",
        health: "ok",
        statusLabel: "Signed in",
        statusClass: "ok",
        notOwner: false,
        expired: false,
        wrongTokenType: false,
        hasRepoCache: true,
        renews: "",
        lasts: "",
        boundRepos: 1,
        problem: "",
      },
      {
        id: "personal",
        authMode: "token",
        modeLabel: "Fine-grained PAT",
        owner: "octo-me",
        clientId: "",
        commitAuthor: "",
        api: "https://api.github.com",
        web: "https://github.com",
        reviewBotsMode: "none",
        reviewBots: "",
        maxRounds: "",
        capLabel: "",
        login: "octo-me",
        health: "ok",
        statusLabel: "Token ok",
        statusClass: "ok",
        notOwner: false,
        expired: false,
        wrongTokenType: false,
        hasRepoCache: true,
        renews: "",
        lasts: "",
        boundRepos: 0,
        problem: "",
      },
    ],
    accountsProblem: "",
    defaults: {
      reviewBots: "coderabbitai[bot]",
      maxRounds: "4",
      capLabel: "needs-human",
      defaultMaxRounds: 4,
      defaultCapLabel: "needs-human",
      problem: "",
    },
    jira: {
      site: "https://acme.atlassian.net",
      email: "dev@acme.com",
      cloudId: "11111111-1111-1111-1111-111111111111",
      projects: "ENG",
      addProjects: "",
      projectOptions: [
        { key: "ENG", name: "Engineering", selected: true, manual: false },
        { key: "OPS", name: "Operations", selected: true, manual: true },
      ],
      hasSelected: true,
      active: true,
      preview: false,
      previewId: "",
      hasToken: true,
      off: false,
    },
    teams: { hasWebhook: true, off: false },
    repos: [
      {
        order: 1,
        name: "api",
        cloneUrl: "https://github.com/octo-work/api.git",
        base: "main",
        account: "work",
        accountOwner: "octo-work",
        fullName: "octo-work/api",
        ambiguous: false,
        needsAccount: false,
        setUp: true,
        otherSetUp: false,
        baseSetUp: true,
        model: "gemini-2.5-pro",
        limits: "",
        maxCheckFixes: "3",
        minorThreshold: "3",
        maxTokens: "200000",
        maxDuration: "20m",
        spendTokens: "",
        spendReviews: "",
        checks: ["go test ./..."],
        reviewers: [],
        ignoreChecks: [],
        tickets: true,
        sandboxed: true,
        reviewProvider: "coderabbit",
        codeRabbitOff: false,
        codeRabbitDeepOff: false,
        codeRabbitPrOff: false,
        codeRabbitMinSeverity: "",
        codeRabbitVerify: true,
        customBase: false,
        configured: true,
        starred: true,
        problem: "",
        sourcesLabel: "Issues",
        sourcesClass: "ok",
        intakeSummary: "GitHub Issues",
        codeRabbitLabel: "CLI + Verify",
        codeRabbitClass: "ok",
        reviewLabel: "Review: CodeRabbit",
        reviewClass: "ok",
      },
      {
        order: 2,
        name: "shared-sdk",
        cloneUrl: "",
        base: "main",
        account: "",
        accountOwner: "",
        fullName: "acme-org/shared-sdk",
        ambiguous: true,
        needsAccount: true,
        setUp: true,
        otherSetUp: false,
        baseSetUp: false,
        model: "",
        limits: "",
        maxCheckFixes: "",
        minorThreshold: "",
        maxTokens: "",
        maxDuration: "",
        spendTokens: "",
        spendReviews: "",
        checks: [],
        reviewers: [],
        ignoreChecks: [],
        tickets: false,
        sandboxed: false,
        reviewProvider: "coderabbit",
        codeRabbitOff: false,
        codeRabbitDeepOff: false,
        codeRabbitPrOff: false,
        codeRabbitMinSeverity: "",
        codeRabbitVerify: false,
        customBase: false,
        configured: true,
        starred: false,
        problem: "",
        sourcesLabel: "",
        sourcesClass: "",
        intakeSummary: "",
        codeRabbitLabel: "",
        codeRabbitClass: "",
        reviewLabel: "Review: CodeRabbit",
        reviewClass: "ok",
      },
    ],
    repoCounts: { total: 2, setUp: 2, starred: 1, needsAccount: 1 },
    agent: {
      default: "gemini-2.5-pro",
      route: "gemini-helium-high",
      triage: "gemini-4-neon-medium",
      plan: "gemini-2.5-pro",
      review: "",
      hydrator: "gemini-2.5-flash",
      builtin: "gemini-2.5-pro",
      builtinRoute: "gemini-helium-high",
      builtinTriage: "gemini-4-neon-high",
      builtinPlan: "gemini-2.5-pro",
      builtinReview: "gemini-4-neon-high",
      builtinHydrator: "gemini-2.5-flash",
      rules: "risk=high -> gemini-2.5-pro",
    },
    hydrator: {
      maxFileMb: "5",
      maxTotalMb: "20",
      maxFiles: "40",
      maxTokens: "80000",
      defaultFileMb: 5,
      defaultTotalMb: 20,
      defaultFiles: 40,
      defaultTokens: 80000,
      mcp: {
        synced: true,
        syncedAt: "2026-12-10T10:00:00Z",
        enabledCount: 1,
        totalTools: 2,
        standaloneCount: 1,
        pluginCount: 0,
        staleCacheDirs: 0,
        warnings: [],
        problem: "",
        servers: [
          {
            name: "docs",
            source: "standalone",
            plugin: "",
            transport: "stdio",
            status: "ok",
            badge: "standalone",
            cached: true,
            needsAttention: false,
            attentionLabel: "",
            enabledCount: 1,
            totalCount: 2,
            readTools: [
              {
                id: "1",
                spec: "docs:read",
                server: "docs",
                name: "read",
                description: "Read docs",
                readOnlyHint: true,
                enabled: true,
              },
            ],
            writeTools: [
              {
                id: "2",
                spec: "docs:write",
                server: "docs",
                name: "write",
                description: "Write docs",
                readOnlyHint: false,
                enabled: false,
              },
            ],
            writeEnabledCount: 0,
          },
        ],
        unlistedEnabled: [],
      },
    },
    schedules: [
      {
        id: "weekly-deps",
        repo: "api",
        title: "Weekly deps",
        prompt: "Update Go dependencies",
        cadence: "weekly",
        day: "monday",
        at: "09:00",
        when: "Mon 09:00",
        pr: true,
        branch: "main",
        off: false,
      },
    ],
    agy: {
      settings: "~/.gemini/settings.json",
      missing: ["allow:go test"],
      problem: "",
    },
    problem: "",
    notify: true,
    restart: true,
    now: "2026-12-10T10:05:00Z",
  };
}

describe("SetupWorkspace", () => {
  const base = { key: "k", spaPrefix: "/k", apiPrefix: "/k/api" };

  it("renders Repositories with categorized account filter, ambiguous quick-bind, and 3-tab drawer", async () => {
    const client = new ApiClient("/k/api");
    vi.spyOn(client, "getSetup").mockResolvedValue(makeSetupResponse());
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });

    render(
      <SetupWorkspace
        base={base}
        client={client}
        section="repos"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("setup-repos-section")).toBeInTheDocument();
    });

    // Categorized dropdown filters down to Needs account (_needs-account)
    fireEvent.change(screen.getByLabelText("Filter by GitHub account"), {
      target: { value: "_needs-account" },
    });
    expect(screen.getByText("acme-org/shared-sdk")).toBeInTheDocument();
    expect(screen.queryByText("octo-work/api")).not.toBeInTheDocument();

    // 1-click inline bind calls POST /setup/repo/account
    fireEvent.change(screen.getByLabelText("Bind shared-sdk to account"), {
      target: { value: "work" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Bind" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("repo/account", {
        repo: "shared-sdk",
        account: "work",
      });
    });

    // Open 3-tab Settings drawer and trigger Infer toolchain
    fireEvent.click(screen.getByRole("button", { name: /Settings/i }));
    expect(screen.getByTestId("repo-settings-drawer")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Infer toolchain" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("infer", { repo: "shared-sdk" });
    });
  });

  it("renders GitHub & Auth, Jira, Models, Hydrator, Schedules, Notifications, and System sections", async () => {
    const client = new ApiClient("/k/api");
    vi.spyOn(client, "getSetup").mockResolvedValue(makeSetupResponse());
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({
      ok: true,
      message: "OK",
      checks: [{ status: "ok", name: "git", detail: "git ok", fix: "" }],
    });

    const { rerender } = render(
      <SetupWorkspace
        base={base}
        client={client}
        section="github"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("setup-github-section")).toBeInTheDocument();
    });
    expect(screen.getByText("@octo-work")).toBeInTheDocument();
    expect(screen.getByText("@octo-me")).toBeInTheDocument();
    expect(screen.getByTestId("global-defaults-card")).toBeInTheDocument();

    for (const [sec, testId] of [
      ["jira", "setup-jira-section"],
      ["models", "setup-models-section"],
      ["hydrator", "setup-hydrator-section"],
      ["schedules", "setup-schedules-section"],
      ["notifications", "setup-notifications-section"],
      ["system", "setup-system-section"],
    ] as const) {
      rerender(
        <SetupWorkspace
          base={base}
          client={client}
          section={sec}
          rev={0}
          onNavigate={vi.fn()}
          onToast={vi.fn()}
          onBumpRev={vi.fn()}
        />,
      );
      expect(screen.getByTestId(testId)).toBeInTheDocument();
    }

    // Inline doctor runner executes POST /setup/doctor and displays checks
    fireEvent.click(screen.getByRole("button", { name: "Run doctor" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("doctor", {});
      expect(screen.getByText("git ok")).toBeInTheDocument();
    });
  });

  it("keeps Stop available when restart is false and offers Retry when Setup load fails", async () => {
    const client = new ApiClient("/k/api");
    const noRestart = makeSetupResponse();
    noRestart.restart = false;
    const getSpy = vi
      .spyOn(client, "getSetup")
      .mockRejectedValueOnce(new Error("timed out"))
      .mockResolvedValueOnce(noRestart);

    render(
      <SetupWorkspace
        base={base}
        client={client}
        section="system"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText(/Failed to load setup: timed out/i)).toBeInTheDocument();
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    await waitFor(() => {
      expect(screen.getByTestId("setup-system-section")).toBeInTheDocument();
    });
    expect(getSpy).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Restart" })).not.toBeInTheDocument();
  });

  it("offers 1h, 3h, 6h, and 12h cadences, disables Day/At when unused, and submits cleared fields", async () => {
    const client = new ApiClient("/k/api");
    vi.spyOn(client, "getSetup").mockResolvedValue(makeSetupResponse());
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved schedule." });

    render(
      <SetupWorkspace
        base={base}
        client={client}
        section="schedules"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("setup-schedules-section")).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole("button", { name: "New schedule" }));

    const cadenceSelect = screen.getByLabelText("Cadence") as HTMLSelectElement;
    const optionValues = Array.from(cadenceSelect.options).map((o) => ({ value: o.value, label: o.text }));
    expect(optionValues).toEqual([
      { value: "once", label: "Once" },
      { value: "1h", label: "Every 1 hour" },
      { value: "3h", label: "Every 3 hours" },
      { value: "6h", label: "Every 6 hours" },
      { value: "12h", label: "Every 12 hours" },
      { value: "daily", label: "Daily" },
      { value: "weekly", label: "Weekly" },
    ]);

    const daySelect = screen.getByLabelText("Day") as HTMLSelectElement;
    const atInput = screen.getByLabelText("At (HH:MM)") as HTMLInputElement;

    // Weekly enables both Day and At.
    expect(daySelect).not.toBeDisabled();
    expect(atInput).not.toBeDisabled();

    // Daily disables Day only.
    fireEvent.change(cadenceSelect, { target: { value: "daily" } });
    expect(daySelect).toBeDisabled();
    expect(atInput).not.toBeDisabled();

    // 6h disables both Day and At.
    fireEvent.change(cadenceSelect, { target: { value: "6h" } });
    expect(daySelect).toBeDisabled();
    expect(atInput).toBeDisabled();

    fireEvent.change(screen.getByLabelText("ID"), { target: { value: "six-hour-audit" } });
    fireEvent.change(screen.getByLabelText("Title"), { target: { value: "Six hour audit" } });
    fireEvent.change(screen.getByLabelText("Prompt"), { target: { value: "Check build health." } });
    fireEvent.click(screen.getByRole("button", { name: "Save schedule" }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("schedule", {
        id: "six-hour-audit",
        repo: "api",
        title: "Six hour audit",
        prompt: "Check build health.",
        cadence: "6h",
        day: "",
        at: "",
        pr: true,
      });
    });
  });

  it("manages Code Review providers, conditional CodeRabbit options, and Agent models Review field", async () => {
    const client = new ApiClient("/k/api");
    vi.spyOn(client, "getSetup").mockResolvedValue(makeSetupResponse());
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });

    const { rerender } = render(
      <SetupWorkspace
        base={base}
        client={client}
        section="repos"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("setup-repos-section")).toBeInTheDocument();
    });

    // Clicking the review chip opens the drawer directly on the Code Review tab.
    fireEvent.click(screen.getByRole("button", { name: "Code review provider for api" }));
    expect(screen.getByTestId("repo-settings-drawer")).toBeInTheDocument();
    expect(screen.getByTestId("review-provider-coderabbit")).toBeInTheDocument();

    // Update PR review toggle and minimum severity floor under CodeRabbit.
    fireEvent.click(screen.getByRole("switch", { name: "CodeRabbit PR review" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("coderabbit-pr", { repo: "api", on: false });
    });
    fireEvent.change(screen.getByLabelText("Minimum PR thread severity"), {
      target: { value: "major" },
    });
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("coderabbit-min-severity", {
        repo: "api",
        severity: "major",
      });
    });

    // Switch provider to Adversarial AGY -> hides CodeRabbit options and shows AGY summary.
    const agyButton = screen.getByRole("button", { name: "Adversarial AGY" });
    fireEvent.click(agyButton);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("review-provider", { repo: "api", provider: "agy" });
    });
    expect(agyButton).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByTestId("review-provider-agy")).toBeInTheDocument();
    expect(screen.queryByTestId("review-provider-coderabbit")).not.toBeInTheDocument();
    expect(screen.getByText("gemini-4-neon-high")).toBeInTheDocument();

    // Switch provider to Off -> shows draft-only notice.
    const offButton = screen.getByRole("button", { name: "Off" });
    fireEvent.click(offButton);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith("review-provider", { repo: "api", provider: "off" });
    });
    expect(offButton).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByTestId("review-provider-off")).toBeInTheDocument();

    // Close drawer and verify Agent models exposes and submits the Review field.
    fireEvent.click(screen.getByRole("button", { name: "Close drawer" }));
    rerender(
      <SetupWorkspace
        base={base}
        client={client}
        section="models"
        rev={0}
        onNavigate={vi.fn()}
        onToast={vi.fn()}
        onBumpRev={vi.fn()}
      />,
    );
    expect(screen.getByTestId("setup-models-section")).toBeInTheDocument();
    const reviewInput = screen.getByLabelText(/Review \(built-in: gemini-4-neon-high\)/i);
    fireEvent.change(reviewInput, { target: { value: "gemini-4-neon-medium" } });
    fireEvent.click(screen.getByRole("button", { name: "Save models" }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "agent-model",
        expect.objectContaining({
          review: "gemini-4-neon-medium",
        }),
      );
    });
  });
});
