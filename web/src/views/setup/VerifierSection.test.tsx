import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ApiClient } from "../../api/client";
import type { ApiRepoState, ApiVerifierState } from "../../api/types";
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
