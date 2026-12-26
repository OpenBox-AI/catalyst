// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, mismatch, renderWith } from "../testing/harness";
import type { Platform } from "../platform/types";
import { clearUninstallPending, markUninstallPending } from "../desktop-reset";
import { useScanController } from "../app-context";
import { SCAN_SUMMARY_STORAGE_KEY, type LastScanSummary } from "../scan-summary";
import Uninstall from "./Uninstall";

const plan = "/Users/dev/.openbox/admin/un.json";
const purge = "uninstall --purge-home";
const cleanStatus = {
  ...STATUS,
  tools: STATUS.tools.map((t) => ({ ...t, installed: true, governed: false })),
  lanes: [],
  relay: { consent: "not_asked", available: true, active: false, providers: [] },
  analytics: { consent: "not_asked" },
  admin_pending: false,
};
const clean = { lines: [doc(cleanStatus)] };
const uninstallResult = { lines: [ev("result", { ok: true, changed: true, pending_admin: false })] };

beforeEach(clearUninstallPending);

function start() {
  fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
  fireEvent.click(screen.getByRole("button", { name: "Continue" }));
}

function UninstallWithScan({ onUninstalled }: { onUninstalled: () => void }) {
  const scan = useScanController();
  return <><p>cached findings {scan.summary?.counts.findings ?? "none"}</p><Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} /></>;
}

describe("macOS in-app uninstall", () => {
  it("purges Catalyst state, keeps the app CLI, and reports completion", async () => {
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    const platform = fakePlatform(cli);
    const onUninstalled = vi.fn(() => expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce());
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli, platform);
    start();
    await waitFor(() => expect(cli.calls.length).toBeGreaterThan(0));
    expect(cli.calls[0]).toEqual({ args: ["uninstall", "--purge-home"], stdin: JSON.stringify({ confirm: true }) });
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(screen.queryByRole("button", { name: /move.*trash/i })).toBeNull();
  });

  it("recovers a retained setup journal before an explicit uninstall retry", async () => {
    const cli = fakeCli({
      [purge]: [fail("setup_recovery_pending", "Setup recovery is still pending. Choose Retry Recovery."), uninstallResult],
      status: clean,
    });
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "Restore the interrupted setup before uninstalling." })),
      retrySetupRecovery: vi.fn<Platform["retrySetupRecovery"]>(async () => ({ phase: "rolled_back", message: "Local settings restored. An organization registration still needs administrator review.", error: "Remote registration cleanup could not finish for Claude Code." })),
    });
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli, platform);
    expect(cli.calls).toEqual([]);
    expect(platform.setupStatus).not.toHaveBeenCalled();
    start();
    fireEvent.click(await screen.findByRole("button", { name: "Recover setup" }));
    await waitFor(() => expect(platform.retrySetupRecovery).toHaveBeenCalledOnce());
    expect(await screen.findByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(screen.getByText("Local settings restored. An organization registration still needs administrator review.")).toBeTruthy();
    expect(screen.getByText("Remote registration cleanup could not finish for Claude Code.")).toBeTruthy();
    expect(cli.argsOf()).toEqual([purge]);
    expect(onUninstalled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
  });

  it("can finish a protection change from removal, then waits for an explicit retry", async () => {
    markUninstallPending();
    const cli = fakeCli({
      [purge]: [fail("uninstall_protection_pending", "Protection change pending"), uninstallResult],
      status: clean,
    });
    const active = { phase: "active", eligible: true, busy: false, message: "", reason: "" } as const;
    const change = vi.fn(async () => active).mockRejectedValueOnce(new Error("Couldn’t restore the service."));
    const platform = fakePlatform(cli, {
      protectionLifecycle: { status: async () => active, subscribe: async () => () => undefined, change },
    });
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Resume removal" }));
    const resume = await screen.findByRole("button", { name: "Resume protection" });
    expect(change).not.toHaveBeenCalled();
    fireEvent.click(resume);
    expect(await screen.findByText("Couldn’t restore the service.")).toBeTruthy();
    expect(platform.uninstall.clearDesktopState).not.toHaveBeenCalled();
    fireEvent.click(resume);
    const retry = await screen.findByRole("button", { name: "Resume removal" });
    expect(change.mock.calls).toEqual([["resume"], ["resume"]]);
    expect(cli.argsOf()).toEqual([purge]);
    fireEvent.click(retry);
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, purge, "status --summary"]);
  });

  it("offers retained setup recovery when reopening an unfinished uninstall", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "Restore the interrupted setup before uninstalling." })),
      retrySetupRecovery: vi.fn<Platform["retrySetupRecovery"]>(async () => ({ phase: "recovery_required", message: "A changed file still needs attention.", error: "Recovery: Claude settings changed after setup; restore the conflicting file first." })),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Recover setup" }));
    expect(platform.setupStatus).toHaveBeenCalledWith(true);
    expect(await screen.findByText(/A changed file still needs attention/)).toBeTruthy();
    expect(screen.getByText("Recovery: Claude settings changed after setup; restore the conflicting file first.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Recover setup" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Resume removal" })).toBeNull();
    expect(cli.calls).toEqual([]);
  });

  it("rechecks an unreadable journal before allowing an uninstall retry", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>().mockRejectedValueOnce(new Error("Access is denied")).mockResolvedValue({ phase: "idle", message: "" }),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    expect(await screen.findByText("Couldn’t check setup. Try again, or open Diagnostics.")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Details/ })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Resume removal" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(await screen.findByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
  });

  it("shows the last telemetry failure on relaunch and returns to setup after verified cleanup", async () => {
    const reason = "Lane cleanup could not finish.\ntelemetry: scheduled task ai.openbox.telemetry: the task principal does not match the current Windows account";
    const first = renderWith(<Uninstall onUninstalled={vi.fn()} />, fakeCli({ [purge]: fail("lane_cleanup_failed", reason) }));
    start();
    expect((await screen.findByRole("alert")).textContent).toContain(reason);
    await screen.findByRole("button", { name: "Resume removal" });
    first.unmount();
    const onUninstalled = vi.fn();
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli);
    expect((await screen.findByRole("alert")).textContent).toContain(reason);
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, "status --summary"]);
  });

  it("shows the recovery conflict instead of the earlier uninstall guard error", async () => {
    const cli = fakeCli({ [purge]: fail("setup_recovery_pending", "Choose Retry Recovery before uninstalling.") });
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "Restore the interrupted setup." })),
      retrySetupRecovery: vi.fn<Platform["retrySetupRecovery"]>(async () => ({ phase: "recovery_required", message: "Restoration remains incomplete.", error: "The Claude settings file conflicts with its setup backup." })),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    start();
    fireEvent.click(await screen.findByRole("button", { name: "Recover setup" }));
    expect(await screen.findByText("The Claude settings file conflicts with its setup backup.")).toBeTruthy();
    expect(screen.queryByText("Choose Retry Recovery before uninstalling.")).toBeNull();
  });

  it("shows the current uninstall failure instead of a completed setup's old error", async () => {
    const cli = fakeCli({ [purge]: fail("confirm_unavailable", "The uninstall confirmation helper could not be found.") });
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "rolled_back", message: "Previous settings restored.", error: "The earlier setup could not start telemetry." })),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    start();
    await waitFor(() => expect(platform.setupStatus).toHaveBeenCalledOnce());
    expect(await screen.findByText("The uninstall confirmation helper could not be found.")).toBeTruthy();
    expect(screen.queryByText("The earlier setup could not start telemetry.")).toBeNull();
    expect(screen.getByRole("button", { name: "Resume removal" })).toBeTruthy();
  });

  it("clears all desktop preferences and session storage before completion", async () => {
    localStorage.setItem("openbox.theme", "dark");
    localStorage.setItem("openbox.commit-stamping.repository", "/old/repository");
    localStorage.setItem("openbox.future-preference", "old");
    sessionStorage.setItem("old-session", "old");
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    const onUninstalled = vi.fn(() => {
      expect(localStorage.getItem("openbox.theme")).toBeNull();
      expect(localStorage.getItem("openbox.commit-stamping.repository")).toBeNull();
      expect(localStorage.getItem("openbox.future-preference")).toBeNull();
      expect(sessionStorage.length).toBe(0);
    });
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli);
    start();
    await waitFor(() => expect(onUninstalled).toHaveReturned());
  });

  it("retries notification cleanup without repeating the successful home purge", async () => {
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    let attempts = 0;
    const platform = fakePlatform(cli, {
      uninstall: { clearDesktopState: vi.fn(async () => {
        attempts += 1;
        if (attempts === 1) throw new Error("notification state is locked");
      }) },
    });
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli, platform);
    start();

    expect((await screen.findByRole("alert")).textContent).toContain("Couldn’t finish clearing Catalyst’s history. Try again, or open Diagnostics.");
    fireEvent.click(screen.getByRole("button", { name: /Details/ }));
    expect(screen.getByRole("alert").textContent).toContain("notification state is locked");
    expect(onUninstalled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Finish cleanup" }));

    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledTimes(2);
    expect(cli.argsOf().filter((args) => args === purge)).toEqual([purge]);
  });

  it.each([
    { name: "onboarding checkpoint", key: "openbox.onboarding.v1" },
    { name: "scan summary", key: SCAN_SUMMARY_STORAGE_KEY },
  ])("retries failed $name cleanup without repeating the successful home purge", async ({ key }) => {
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    const onUninstalled = vi.fn();
    const originalRemove = Storage.prototype.removeItem;
    let failOnce = true;
    const remove = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(function (this: Storage, storageKey: string) {
      if (storageKey === key && failOnce) {
        failOnce = false;
        throw new Error(`${key} is locked`);
      }
      return originalRemove.call(this, storageKey);
    });
    try {
      renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli);
      start();

      expect((await screen.findByRole("alert")).textContent).toContain("Couldn’t finish clearing Catalyst’s history.");
      fireEvent.click(screen.getByRole("button", { name: /Details/ }));
      expect(screen.getByRole("alert").textContent).toContain(`${key} is locked`);
      expect(onUninstalled).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole("button", { name: "Finish cleanup" }));

      await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
      expect(cli.argsOf().filter((args) => args === purge)).toEqual([purge]);
    } finally {
      remove.mockRestore();
    }
  });

  it("clears the cached and in-memory scan summary before returning to onboarding", async () => {
    const summary: LastScanSummary = {
      schema_version: 1,
      scanned_at: "2026-11-13T06:00:00Z",
      outcome: "complete",
      counts: { scanned: 1, skipped: 0, truncated: 0, unavailable: 0, findings: 2 },
      severity_counts: { high: 2 },
      max_severity: "high",
      corpus_version: "v4.2.4",
    };
    window.localStorage.setItem(SCAN_SUMMARY_STORAGE_KEY, JSON.stringify(summary));
    let cacheAtCallback: string | null | undefined;
    const onUninstalled = vi.fn(() => { cacheAtCallback = window.localStorage.getItem(SCAN_SUMMARY_STORAGE_KEY); });
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    renderWith(<UninstallWithScan onUninstalled={onUninstalled} />, cli);
    expect(screen.getByText("cached findings 2")).toBeTruthy();
    start();

    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cacheAtCallback).toBeNull();
    expect(screen.getByText("cached findings none")).toBeTruthy();
  });

  it("resumes the purge after the administrator step before reporting completion", async () => {
    const onUninstalled = vi.fn();
    const needsAdmin = { lines: [ev("step", { name: "system proxy", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })] };
    const cli = fakeCli({
      [purge]: [needsAdmin, uninstallResult],
      [`admin-apply --plan ${plan}`]: { lines: [ev("result", { ok: true })] },
      [`admin-finalize --plan ${plan}`]: { lines: [ev("result", { ok: true, confirmed: true })] },
      status: clean,
    });
    const { platform } = renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli);
    start();
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminTitle });
    expect(dialog.textContent).toContain(platform.strings.uninstallAdmin!.explain);
    expect(dialog.textContent).not.toContain("trust its local certificate");
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
  });

  it("finishes removing paused agent checks after an interrupted approval without turning protection on", async () => {
    markUninstallPending();
    const needsAdmin = { lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })] };
    const cli = fakeCli({
      [purge]: [needsAdmin, uninstallResult],
      [`admin-apply --plan ${plan}`]: { lines: [ev("result", { ok: true })] },
      [`admin-finalize --plan ${plan}`]: { lines: [ev("result", { ok: true, confirmed: true })] },
      status: clean,
    });
    const paused = { phase: "paused", eligible: true, busy: false, reason: "", message: "" } as const;
    const change = vi.fn();
    const platform = fakePlatform(cli, {
      protectionLifecycle: { status: async () => paused, subscribe: async () => () => undefined, change },
    });
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Resume removal" }));
    fireEvent.click(await screen.findByRole("button", { name: "Not now" }));
    expect(await screen.findByText(/removing the checks for your agents/)).toBeTruthy();
    expect(platform.uninstall.clearDesktopState).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Finish removal" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(change).not.toHaveBeenCalled();
    expect(cli.argsOf()).toEqual([purge, `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, purge, "status --summary"]);
  });

  const manual = ["sudo networksetup -setautoproxystate Wi-Fi off", "sudo security delete-certificate -Z ABC123 /Library/Keychains/System.keychain"];
  const needsAdmin = { lines: [ev("step", { name: "system PAC", status: "needs_admin", plan, manual }), ev("result", { ok: true, pending_admin: true })] };

  it("never offers a Continue this build cannot run, and finishes from the terminal commands", async () => {
    const onUninstalled = vi.fn();
    const cli = fakeCli({
      [purge]: [needsAdmin, uninstallResult],
      [`admin-finalize --plan ${plan}`]: { lines: [ev("result", { ok: true, confirmed: true })] },
      status: clean,
    });
    const reason = "this build of the app has no signing team, so it cannot verify the OpenBox CLI it would run as an administrator";
    const platform = fakePlatform(cli, { adminReadiness: vi.fn(async () => ({ ready: false, reason })) });
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} />, cli, platform);
    start();
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminUnavailableTitle });
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(dialog.textContent).toContain(reason);
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Technical fix (for advanced users)" }));
    expect(dialog.textContent).toContain(manual[1]);
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).not.toContain(`admin-apply --plan ${plan}`);
    expect(cli.argsOf()).toEqual([purge, `admin-finalize --plan ${plan}`, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
  });

  it("offers a standalone uninstall command even with an older CLI and no stale plan recheck", async () => {
    const cli = fakeCli({
      [purge]: { lines: [ev("step", { name: "system PAC", status: "needs_admin", plan, manual: ["openbox uninstall   # rerun in a terminal; administrator approval is required"] }), ev("result", { ok: true, pending_admin: true })] },
    });
    const platform = fakePlatform(cli, { adminReadiness: vi.fn(async () => ({ ready: false, reason: "unavailable" })) });
    const writeText = vi.fn(async () => undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
      start();
      fireEvent.click(await screen.findByRole("button", { name: "Technical fix (for advanced users)" }));
      fireEvent.click(screen.getByRole("button", { name: "Copy commands" }));
      expect(writeText).toHaveBeenCalledWith("openbox uninstall");
      expect(screen.getByRole("dialog").textContent).toContain("Quit Catalyst");
      expect(screen.queryByRole("button", { name: "Check again" })).toBeNull();
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("explains a closed password prompt and offers a way back in", async () => {
    const cli = fakeCli({
      [purge]: needsAdmin,
      [`admin-apply --plan ${plan}`]: { lines: [], code: 1, stderr: "0:180: execution error: User canceled. (-128)" },
      [`admin-finalize --plan ${plan}`]: { lines: [ev("result", { ok: true, confirmed: true })] },
      status: clean,
    });
    const { platform } = renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    start();
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Continue" }));
    expect((await screen.findByRole("alert")).textContent).toBe(platform.strings.adminCancelled);
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Technical fix (for advanced users)" }));
    expect(screen.getByRole("dialog").textContent).toContain(manual[0]);
    fireEvent.click(screen.getByRole("button", { name: "Not now" }));
    fireEvent.click(await screen.findByRole("button", { name: "Finish removal" }));
    expect(await screen.findByRole("button", { name: "Continue" })).toBeTruthy();
    expect(platform.uninstall.clearDesktopState).not.toHaveBeenCalled();
  });

  it.each([
    {
      name: "a governed coding tool",
      status: { ...cleanStatus, tools: cleanStatus.tools.map((t, i) => (i === 0 ? { ...t, governed: true } : t)) },
    },
    {
      name: "a lane record, even when it is down",
      status: { ...cleanStatus, lanes: [{ lane: "codex", addr: "127.0.0.1:7071", up: false }] },
    },
    {
      name: "an active relay",
      status: { ...cleanStatus, relay: { consent: "granted", available: true, active: true, providers: ["codex"] } },
    },
    {
      name: "administrator residue",
      status: { ...cleanStatus, admin_pending: true },
    },
    {
      name: "an unfinished protection removal",
      status: { ...cleanStatus, protection_lifecycle: "uninstalling" },
    },
    { name: "analytics consent", status: { ...cleanStatus, analytics: { consent: "granted" } } },
    { name: "Relay consent", status: { ...cleanStatus, relay: { ...cleanStatus.relay, consent: "declined" } } },
  ])("does not complete while $name remains", async ({ status }) => {
    const onOpenHealth = vi.fn();
    const onUninstalled = vi.fn();
    const cli = fakeCli({ [purge]: uninstallResult, status: { lines: [doc(status)] } });
    const { platform } = renderWith(<Uninstall onOpenHealth={onOpenHealth} onUninstalled={onUninstalled} />, cli);
    start();
    fireEvent.click(await screen.findByRole("button", { name: "Open diagnostics" }));
    expect(onOpenHealth).toHaveBeenCalledOnce();
    expect(onUninstalled).not.toHaveBeenCalled();
    expect(platform.uninstall.clearDesktopState).not.toHaveBeenCalled();
  });

  it("lists each item as removed, retained, failed or unknown, and keeps the counts across a restart", async () => {
    const partial = { lines: [
      ev("step", { name: "hooks", status: "done", detail: "/Users/dev/.claude/settings.json (claude, present)" }),
      ev("step", { name: "Relay", status: "done", detail: "residual Relay trust or service requires administrator cleanup" }),
      ev("step", { name: "removed", status: "done", detail: "Catalyst hooks from /Users/dev/.claude/settings.json" }),
      ev("step", { name: "kept", status: "done", detail: "/Users/dev/.openbox (deleting the Catalyst home waits until every uninstall step succeeds)" }),
      ev("step", { name: "NOT removed", status: "failed", detail: "the codex lane" }),
      ev("error", { code: "lane_cleanup_failed", message: "Lane cleanup could not finish." }),
    ] };
    const first = renderWith(<Uninstall onUninstalled={vi.fn()} />, fakeCli({ [purge]: partial }));
    start();
    const receipt = await screen.findByRole("region", { name: "What was removed" });
    const outcomes = [...receipt.querySelectorAll("[data-outcome]")].map((li) => li.getAttribute("data-outcome"));
    expect(outcomes).toEqual(["failed", "unknown", "retained", "removed"]);
    expect(within(receipt).getByText("the codex lane")).toBeTruthy();
    expect(within(receipt).getByText(/Old browser chats setup/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Resume removal" })).toBeTruthy();
    first.unmount();

    // Reopened after the window closed: the item details are gone, the counts are not, and nothing runs.
    const cli = fakeCli({ [purge]: { lines: [ev("step", { name: "removed", status: "done", detail: "the codex lane" }), ev("result", { ok: true, pending_admin: false })] }, status: clean });
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli);
    expect((await screen.findByText(/The last removal attempt reported/)).textContent).toContain("1 failed, 1 unknown, 1 kept, 1 removed");
    expect(cli.calls).toEqual([]);
    expect(onUninstalled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
  });

  it("links each planned item to its reported outcome and leaves out files that were never there", async () => {
    const step = (name: string, item: string, outcome: string, status = "done") => ev("step", { name, status, item, kind: "hooks", outcome, detail: `${name} ${item}` });
    const lines = [
      ev("step", { name: "hooks", status: "done", detail: "/Users/dev/.codex/hooks.json (codex, absent)" }),
      step("hooks", "/Users/dev/.claude/settings.json", "planned"),
      step("history", "/Users/dev/trace", "planned"),
      step("app data", "/Users/dev/app", "planned"),
      step("home", "/Users/dev/.openbox", "planned"),
      step("removed", "/Users/dev/.claude/settings.json", "removed"),
      step("NOT removed", "/Users/dev/app", "failed", "failed"),
      step("deleted", "/Users/dev/app", "removed"),
      step("kept", "/Users/dev/.openbox", "retained"),
      ev("error", { code: "lane_cleanup_failed", message: "Lane cleanup could not finish." }),
    ];
    renderWith(<Uninstall onUninstalled={vi.fn()} />, fakeCli({ [purge]: { lines } }));
    start();
    const receipt = await screen.findByRole("region", { name: "What was removed" });
    expect([...receipt.querySelectorAll("[data-outcome]")].map((li) => [li.getAttribute("data-outcome"), li.querySelector("[data-user-content]")?.textContent])).toEqual([
      ["failed", "NOT removed /Users/dev/app"],
      ["unknown", "history /Users/dev/trace"],
      ["retained", "kept /Users/dev/.openbox"],
      ["removed", "removed /Users/dev/.claude/settings.json"],
    ]);
  });

  it("names what is still left, the legacy browser relay on its own, instead of finishing", async () => {
    const status = { ...cleanStatus, relay: { consent: "granted", available: true, active: true, providers: ["codex"] } };
    const onUninstalled = vi.fn();
    renderWith(<Uninstall onUninstalled={onUninstalled} />, fakeCli({ [purge]: uninstallResult, status: { lines: [doc(status)] } }));
    start();
    const left = await screen.findByRole("list", { name: "Still to remove" });
    expect([...left.querySelectorAll("li")].map((li) => li.textContent)).toEqual(["Old browser chats setup", "Browser chats choice cleared"]);
    expect(onUninstalled).not.toHaveBeenCalled();
  });

  it("is one row that says what goes, and the alert says what stops, what goes and what stays", () => {
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    const row = screen.getByText("Uninstall Catalyst").closest('[data-slot="uninstall-row"]') as HTMLElement;
    expect(row.textContent).toContain("Remove the app, its checks and local history.");
    fireEvent.click(within(row).getByRole("button", { name: "Uninstall" }));
    const dialog = screen.getByRole("alertdialog", { name: "Uninstall Catalyst?" });
    expect(dialog.textContent).toContain("Catalyst checks everything is gone before saying it’s done.");
    expect(dialog.textContent).toContain("Your Mac will ask for your password.");
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Continue" })).toBeTruthy();
    expect(dialog.textContent).not.toContain("the local trace included");
  });

  it("lists what goes under What else is removed?: the history too, and the proxy only where this Mac has one", () => {
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    const dialog = screen.getByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "What else is removed?" }));
    const removed = screen.getByRole("dialog", { name: "What else is removed?" });
    expect(removed.textContent).toContain("Copies you exported separately stay where you saved them.");
    expect(removed.textContent).toContain("findings and history on this Mac");
    expect(removed.textContent).toContain("if this Mac has them");
  });

  it("says macOS asks for Touch ID or the password, which an agent cannot answer", () => {
    const { platform } = renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    const dialog = screen.getByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "What else is removed?" }));
    expect(screen.getByRole("dialog", { name: "What else is removed?" }).textContent).toContain(platform.strings.systemConfirm);
    expect(platform.strings.systemConfirm).toContain("Touch ID");
  });

  it("closes the confirmation on Keep Catalyst without running anything", () => {
    const cli = fakeCli({});
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    expect(screen.getByRole("alertdialog", { name: "Uninstall Catalyst?" })).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.getByRole("button", { name: "Uninstall" })).toBeTruthy();
    expect(cli.calls).toHaveLength(0);
  });

  it("shows a refusal", async () => {
    const refused = fail("governed_session", "uninstall cannot run from inside a governed agent session");
    const cli = fakeCli({ [purge]: refused });
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    start();
    expect((await screen.findByRole("alert")).textContent).toContain("governed agent session");
    expect(await screen.findByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("explains a schema mismatch and disables the button while running", async () => {
    const cli = fakeCli({ [purge]: mismatch });
    const release = cli.hold(purge);
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    start();
    const button = screen.getByRole("button", { name: "Continue" }) as HTMLButtonElement;
    await waitFor(() => expect(button.disabled).toBe(true));
    release();
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step. Update Catalyst, then reopen it.");
  });
});

describe("Windows external uninstall", () => {
  it("opens the platform uninstaller without running a purge or changing setup", async () => {
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("shows the launch failure and retries the same native entry", async () => {
    const cli = fakeCli({});
    const launch = vi.fn().mockRejectedValueOnce(new Error("Could not open the installer")).mockResolvedValue(undefined);
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, fakePlatform(cli, { uninstall: { launch } }));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    expect(await screen.findByText("Could not open the installer")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(launch).toHaveBeenCalledTimes(2));
    expect(cli.calls).toEqual([]);
  });

  it("opens the remover for a previously interrupted install without starting setup", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(screen.getByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
  });
});
