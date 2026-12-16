// @vitest-environment jsdom
// The browser Platform's desktop-only actions are stand-ins: none reaches Tauri, the network or a
// process, the ones a person triggers say so on the page, and the administrator step refuses.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";

const invoke = vi.fn();
vi.mock("@tauri-apps/api/core", () => ({ invoke, isTauri: () => false, Channel: class {} }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn() }));

const { browserPlatform, onStandIn } = await import("./platform");

afterEach(() => vi.restoreAllMocks());

describe("browser platform: desktop-only features are stand-ins that never execute", () => {
  it("answers every native-only action in place and announces it", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch");
    const heard: string[] = [];
    const off = onStandIn((s) => heard.push(s.action));
    const platform = browserPlatform();

    await expect(platform.uninstall.launch?.()).rejects.toThrow("desktop app");
    await platform.notifications.openSettings();
    await platform.useBundledCli();
    await platform.updateChoose("install");
    await platform.updateInstall();
    await platform.updateClose();
    await platform.sendFeedback({ message: "hello" });
    platform.track("app_opened");
    const admin = platform.runAdmin("/tmp/plan.json");
    off();

    expect(heard).toEqual([
      "Uninstall OpenBox", "Open notification settings",
      "Use this app's CLI", "Software update", "Install update", "Send Feedback", "Administrator step",
    ]);
    expect(await admin.done).toEqual({ kind: "error", code: "desktop_only", message: "The administrator step runs only in the OpenBox app." });
    expect(await platform.adminReadiness()).toEqual({ ready: false, reason: expect.stringContaining("only in the OpenBox app") });
    expect(await platform.updatePhase()).toEqual({ phase: "idle" });
    expect(await platform.installStatus()).toBeNull();
    expect(platform.menu).toBeUndefined();
    expect(platform.windowClose).toBeUndefined();
    expect(invoke).not.toHaveBeenCalled();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("keeps the notifications choice in the page and opens only https links", async () => {
    const open = vi.spyOn(window, "open").mockImplementation(() => null);
    const platform = browserPlatform({ notificationsOn: false });
    expect(await platform.notifications.enabled()).toBe(false);
    await platform.notifications.setEnabled(true);
    expect(await platform.notifications.enabled()).toBe(true);
    await expect(platform.openUrl("file:///etc/passwd")).rejects.toThrow("https");
    await platform.openUrl("https://docs.openbox.ai");
    expect(open).toHaveBeenCalledWith("https://docs.openbox.ai", "_blank", "noopener,noreferrer");
    expect(invoke).not.toHaveBeenCalled();
  });

  it.each([["Windows NT", "PC"], ["Macintosh", "Mac"]])("uses %s wording and runs nothing for live browser uninstall", async (userAgent, device) => {
    vi.spyOn(navigator, "userAgent", "get").mockReturnValue(userAgent);
    expect(browserPlatform().strings.device).toBe(device);
    const { desktopOnlyStandIns } = await import("./live/client");
    const { createBridge } = await import("../cli/bridge");
    const { markUninstallPending, hasPendingUninstall } = await import("../desktop-reset");
    const inner = { run: vi.fn() };
    const heard: string[] = [];
    const off = onStandIn((s) => heard.push(s.action));
    const bridge = createBridge(desktopOnlyStandIns(inner));
    for (const args of [["uninstall", "--purge-home"], ["admin-finalize", "--plan", "/tmp/plan.json"]]) {
      // The screen marks an uninstall pending before it runs the CLI.
      markUninstallPending();
      const outcome = await bridge.runCli(args).done;
      expect(outcome).toMatchObject({ kind: "error", code: "desktop_only", message: expect.stringContaining(`Nothing on this ${device} was changed`) });
      expect(hasPendingUninstall()).toBe(false);
    }
    off();
    expect(heard).toEqual(["Uninstall OpenBox", "Uninstall OpenBox"]);
    expect(inner.run).not.toHaveBeenCalled();
    expect(invoke).not.toHaveBeenCalled();
    // Every other command reaches the live bridge.
    inner.run.mockResolvedValue({ code: 0, stderr: "" });
    await desktopOnlyStandIns(inner).run(["status", "--summary"], undefined, () => undefined);
    expect(inner.run).toHaveBeenCalledTimes(1);
  });

  it("does not pretend a live browser completed native installation", async () => {
    const platform = browserPlatform();
    const result = await platform.finishOnboarding({ providers: ["claude-code"], mode: "standalone", default_model: { provider: "claude-code", model: "m", effort: "default" }, notifications: false, analytics: false });
    expect(result.phase).toBe("idle");
    expect(result.message).toContain("only in the OpenBox app");
    expect(invoke).not.toHaveBeenCalled();
  });

  it("imports nothing that could run a native command", () => {
    // jsdom gives import.meta an http URL; vitest runs from the desktop folder.
    const source = readFileSync(join(process.cwd(), "src", "web", "platform.ts"), "utf8");
    expect(source).not.toMatch(/from\s+["'](@tauri-apps|node:child_process|child_process)/);
  });
});
