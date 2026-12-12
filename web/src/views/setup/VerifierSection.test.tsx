import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ApiClient } from "../../api/client";
import type { ApiVerifierState } from "../../api/types";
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
});
