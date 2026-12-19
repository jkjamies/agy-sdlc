import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ApiClient } from "../../api/client";
import type { ApiRepoState, ApiRepoUIVerify, ApiVerifierState } from "../../api/types";
import { RepoUIVerifyTab } from "./RepoUIVerifyTab";
import { VerifierSection } from "./VerifierSection";

function sampleVerifier(): ApiVerifierState {
  return {
    mcpServer: "maestro",
    defaultMcpServer: "maestro",
    allowedTools: "",
    defaultTools: ["list_devices", "inspect_screen", "take_screenshot", "run", "cheat_sheet"],
    usingDefaultTools: true,
    recordVideo: true,
    defaultMode: "gate",
    maxVideoMb: "",
    maxScreenshotMb: "",
    maxScreenshots: "",
    defaultTimeout: "",
    defaultMaxVideoMb: 64,
    defaultMaxShotMb: 10,
    defaultMaxShots: 32,
    defaultTimeoutLabel: "15m0s",
  };
}

describe("VerifierSection", () => {
  it("submits updated global UI verifier settings", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();

    render(
      <VerifierSection
        client={client}
        verifier={sampleVerifier()}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    const serverInput = screen.getByPlaceholderText("maestro");
    fireEvent.change(serverInput, { target: { value: "maestro-local" } });
    fireEvent.click(screen.getByRole("button", { name: /Save verifier settings/i }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "verifier",
        expect.objectContaining({
          mcpServer: "maestro-local",
          defaultMode: "gate",
          recordVideo: true,
          defaultTools: false,
        }),
      );
    });
    expect(onToast).toHaveBeenCalledWith("ok", "Saved.");
    expect(onRefresh).toHaveBeenCalled();
  });

  it("toggles individual Maestro capability switches and submits filtered allowedTools", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved tools." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();

    render(
      <VerifierSection
        client={client}
        verifier={sampleVerifier()}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    const cheatSwitch = screen.getByRole("switch", { name: "Enable maestro/cheat_sheet" });
    fireEvent.click(cheatSwitch);
    fireEvent.click(screen.getByRole("button", { name: /Save verifier settings/i }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "verifier",
        expect.objectContaining({
          allowedTools: "list_devices\ninspect_screen\ntake_screenshot\nrun",
          defaultTools: false,
        }),
      );
    });
    expect(onToast).toHaveBeenCalledWith("ok", "Saved tools.");
  });

  it("rejects saving when all capabilities are turned off and no custom tools are provided", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();

    render(
      <VerifierSection
        client={client}
        verifier={sampleVerifier()}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    for (const tool of ["list_devices", "inspect_screen", "take_screenshot", "run", "cheat_sheet"]) {
      fireEvent.click(screen.getByRole("switch", { name: `Enable maestro/${tool}` }));
    }
    fireEvent.click(screen.getByRole("button", { name: /Save verifier settings/i }));

    expect(postSpy).not.toHaveBeenCalled();
    expect(onToast).toHaveBeenCalledWith(
      "error",
      "Enable at least one verifier MCP capability or add a custom tool.",
    );
  });

  it("toggles reproduceBugs in RepoUIVerifyTab and posts to repo/verify", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved repo." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();
    const repo = {
      name: "mobile-app",
      uiVerify: {
        enabled: true,
        provider: "maestro",
        platform: "ios",
        mode: "gate",
        appId: "com.acme.app",
        url: "",
        device: "",
        mcpServer: "",
        build: "",
        install: "",
        start: "",
        readyCheck: "",
        teardown: "",
        recordVideo: "inherit",
        strictDeviations: false,
        reproduceBugs: false,
        maxVerifyFixes: "1",
        timeout: "",
        model: "",
      },
    } as ApiRepoState;

    render(
      <RepoUIVerifyTab client={client} repo={repo} onToast={onToast} onRefresh={onRefresh} />,
    );
    const toggle = screen.getByRole("switch", { name: "Reproduce bugs before planning" });
    fireEvent.click(toggle);
    fireEvent.click(screen.getByRole("button", { name: /Save UI Verify/i }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "repo/verify",
        expect.objectContaining({
          repo: "mobile-app",
          provider: "maestro",
          reproduceBugs: true,
        }),
      );
    });
    expect(onToast).toHaveBeenCalledWith("ok", "Saved repo.");
  });
});

function sampleRepo(name: string, uiVerify?: Partial<ApiRepoUIVerify>): ApiRepoState {
  return {
    order: 1,
    name,
    cloneUrl: "",
    base: "main",
    account: "acct",
    accountOwner: "owner",
    fullName: `owner/${name}`,
    ambiguous: false,
    needsAccount: false,
    setUp: true,
    otherSetUp: false,
    baseSetUp: true,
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
    sandboxed: true,
    codeRabbitOff: false,
    codeRabbitDeepOff: false,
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
    uiVerify: {
      enabled: true,
      provider: "maestro",
      platform: "web",
      mode: "gate",
      appId: "",
      url: "http://127.0.0.1:3000",
      device: "",
      mcpServer: "",
      build: "",
      install: "",
      start: "",
      readyCheck: "",
      teardown: "",
      recordVideo: "inherit",
      strictDeviations: false,
      maxVerifyFixes: "",
      timeout: "",
      model: "",
      ...uiVerify,
    },
  };
}

describe("RepoUIVerifyTab", () => {
  it("preserves unsaved edits across same-repo refreshes, resets on repo change, and syncs after save", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();

    const { rerender } = render(
      <RepoUIVerifyTab
        client={client}
        repo={sampleRepo("web-app", { url: "http://127.0.0.1:3000" })}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    const urlInput = screen.getByPlaceholderText("http://127.0.0.1:3000") as HTMLInputElement;
    fireEvent.change(urlInput, { target: { value: "http://127.0.0.1:4173" } });
    expect(urlInput.value).toBe("http://127.0.0.1:4173");

    // Same-repo refresh with a new uiVerify object identity keeps the unsaved edit.
    rerender(
      <RepoUIVerifyTab
        client={client}
        repo={sampleRepo("web-app", { url: "http://127.0.0.1:3000" })}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );
    expect(urlInput.value).toBe("http://127.0.0.1:4173");

    // Saving clears dirty state so the subsequent refresh syncs with server values.
    fireEvent.click(screen.getByRole("button", { name: /Save UI Verify/i }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "repo/verify",
        expect.objectContaining({ repo: "web-app", url: "http://127.0.0.1:4173" }),
      );
    });
    rerender(
      <RepoUIVerifyTab
        client={client}
        repo={sampleRepo("web-app", { url: "http://127.0.0.1:8080" })}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );
    expect(urlInput.value).toBe("http://127.0.0.1:8080");

    // Switching to another repository resets dirty state and loads the new repository's values.
    fireEvent.change(urlInput, { target: { value: "http://127.0.0.1:9999" } });
    rerender(
      <RepoUIVerifyTab
        client={client}
        repo={sampleRepo("other-app", { url: "http://127.0.0.1:5000" })}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );
    expect(urlInput.value).toBe("http://127.0.0.1:5000");
  });

  it("configures Playwright provider capabilities and web repo allowedOrigins/viewport", async () => {
    const client = new ApiClient("/k/api");
    const postSpy = vi.spyOn(client, "postSetup").mockResolvedValue({ ok: true, message: "Saved." });
    const onToast = vi.fn();
    const onRefresh = vi.fn();

    const multiVerifier: ApiVerifierState = {
      ...sampleVerifier(),
      providers: {
        maestro: {
          name: "maestro",
          label: "Maestro (iOS / Android)",
          mcpServer: "",
          defaultMcpServer: "maestro",
          allowedTools: "",
          defaultTools: ["list_devices", "inspect_screen", "take_screenshot", "run", "cheat_sheet"],
          usingDefaultTools: true,
        },
        playwright: {
          name: "playwright",
          label: "Playwright (Web)",
          mcpServer: "",
          defaultMcpServer: "playwright",
          allowedTools: "",
          defaultTools: ["browser_navigate", "browser_snapshot", "browser_take_screenshot"],
          usingDefaultTools: true,
        },
      },
    };

    const { unmount } = render(
      <VerifierSection
        client={client}
        verifier={multiVerifier}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    const pwInput = screen.getByPlaceholderText("playwright");
    fireEvent.change(pwInput, { target: { value: "pw-local" } });
    fireEvent.click(screen.getByRole("switch", { name: "Enable pw-local/browser_snapshot" }));
    fireEvent.click(screen.getByRole("button", { name: /Save verifier settings/i }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "verifier",
        expect.objectContaining({
          providers: expect.objectContaining({
            playwright: expect.objectContaining({
              mcpServer: "pw-local",
              allowedTools: "browser_navigate\nbrowser_take_screenshot",
              defaultTools: false,
            }),
          }),
        }),
      );
    });
    unmount();

    render(
      <RepoUIVerifyTab
        client={client}
        repo={sampleRepo("next-web", {
          provider: "playwright",
          platform: "web",
          url: "http://127.0.0.1:$AGY_TARGET_PORT",
          allowedOrigins: "http://127.0.0.1:4000",
          viewport: "1440x900",
        })}
        onToast={onToast}
        onRefresh={onRefresh}
      />,
    );

    const vpInput = screen.getByPlaceholderText("1280x720") as HTMLInputElement;
    expect(vpInput.value).toBe("1440x900");
    fireEvent.change(vpInput, { target: { value: "1920x1080" } });
    const originsInput = screen.getByPlaceholderText("http://127.0.0.1:4000") as HTMLTextAreaElement;
    fireEvent.change(originsInput, { target: { value: "http://127.0.0.1:4000\nhttp://127.0.0.1:5000" } });
    fireEvent.click(screen.getByRole("button", { name: /Save UI Verify/i }));

    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith(
        "repo/verify",
        expect.objectContaining({
          repo: "next-web",
          provider: "playwright",
          platform: "web",
          viewport: "1920x1080",
          allowedOrigins: "http://127.0.0.1:4000\nhttp://127.0.0.1:5000",
        }),
      );
    });
  });
});
