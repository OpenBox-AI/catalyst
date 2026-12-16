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
  fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
  fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
}

function UninstallWithScan({ onUninstalled }: { onUninstalled: () => void }) {
  const scan = useScanController();
  return <><p>cached findings {scan.summary?.counts.findings ?? "none"}</p><Uninstall onOpenHealth={() => undefined} onUninstalled={onUninstalled} /></>;
}

describe("macOS in-app uninstall", () => {
  it("purges OpenBox state, keeps the app CLI, and reports completion", async () => {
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
    fireEvent.click(await screen.findByRole("button", { name: "Retry Recovery" }));
    await waitFor(() => expect(platform.retrySetupRecovery).toHaveBeenCalledOnce());
    expect(await screen.findByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
    expect(screen.getByText("Local settings restored. An organization registration still needs administrator review.")).toBeTruthy();
    expect(screen.getByText("Remote registration cleanup could not finish for Claude Code.")).toBeTruthy();
    expect(cli.argsOf()).toEqual([purge]);
    expect(onUninstalled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Retry Uninstall" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
  });

  it("offers retained setup recovery when reopening an unfinished uninstall", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "Restore the interrupted setup before uninstalling." })),
      retrySetupRecovery: vi.fn<Platform["retrySetupRecovery"]>(async () => ({ phase: "recovery_required", message: "A changed file still needs attention.", error: "Recovery: Claude settings changed after setup; restore the conflicting file first." })),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Retry Recovery" }));
    expect(platform.setupStatus).toHaveBeenCalledWith(true);
    expect(await screen.findByText(/A changed file still needs attention/)).toBeTruthy();
    expect(screen.getByText("Recovery: Claude settings changed after setup; restore the conflicting file first.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Retry Recovery" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry Uninstall" })).toBeNull();
    expect(cli.calls).toEqual([]);
  });

  it("rechecks an unreadable journal before allowing an uninstall retry", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, {
      setupStatus: vi.fn<Platform["setupStatus"]>().mockRejectedValueOnce(new Error("Access is denied")).mockResolvedValue({ phase: "idle", message: "" }),
    });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    expect(await screen.findByText(/Could not check the setup journal.*Access is denied/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry Uninstall" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    expect(await screen.findByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
  });

  it("shows the last telemetry failure on relaunch and returns to setup after verified cleanup", async () => {
    const reason = "Lane cleanup could not finish.\ntelemetry: scheduled task ai.openbox.telemetry: the task principal does not match the current Windows account";
    const first = renderWith(<Uninstall onUninstalled={vi.fn()} />, fakeCli({ [purge]: fail("lane_cleanup_failed", reason) }));
    start();
    expect((await screen.findByRole("alert")).textContent).toContain(reason);
    await screen.findByRole("button", { name: "Retry Uninstall" });
    first.unmount();
    const onUninstalled = vi.fn();
    const cli = fakeCli({ [purge]: uninstallResult, status: clean });
    renderWith(<Uninstall onUninstalled={onUninstalled} />, cli);
    expect((await screen.findByRole("alert")).textContent).toContain(reason);
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Retry Uninstall" }));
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
    fireEvent.click(await screen.findByRole("button", { name: "Retry Recovery" }));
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
    expect(screen.getByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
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

    expect((await screen.findByRole("alert")).textContent).toContain("notification state is locked");
    expect(onUninstalled).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Finish Cleanup" }));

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

      expect((await screen.findByRole("alert")).textContent).toContain(`${key} is locked`);
      expect(onUninstalled).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole("button", { name: "Finish Cleanup" }));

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
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([purge, `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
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
    expect(dialog.textContent).toContain(manual[1]);
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    await waitFor(() => expect(onUninstalled).toHaveBeenCalledOnce());
    expect(cli.argsOf()).not.toContain(`admin-apply --plan ${plan}`);
    expect(cli.argsOf()).toEqual([purge, `admin-finalize --plan ${plan}`, purge, "status --summary"]);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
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
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    expect((await screen.findByRole("alert")).textContent).toBe(platform.strings.adminCancelled);
    expect(screen.getByRole("dialog").textContent).toContain(manual[0]);
    fireEvent.click(screen.getByRole("button", { name: "Not now" }));
    fireEvent.click(await screen.findByRole("button", { name: "Finish Uninstall" }));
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
    { name: "analytics consent", status: { ...cleanStatus, analytics: { consent: "granted" } } },
    { name: "Relay consent", status: { ...cleanStatus, relay: { ...cleanStatus.relay, consent: "declined" } } },
  ])("does not complete while $name remains", async ({ status }) => {
    const onOpenHealth = vi.fn();
    const onUninstalled = vi.fn();
    const cli = fakeCli({ [purge]: uninstallResult, status: { lines: [doc(status)] } });
    const { platform } = renderWith(<Uninstall onOpenHealth={onOpenHealth} onUninstalled={onUninstalled} />, cli);
    start();
    fireEvent.click(await screen.findByRole("button", { name: "Open Diagnostics" }));
    expect(onOpenHealth).toHaveBeenCalledOnce();
    expect(onUninstalled).not.toHaveBeenCalled();
    expect(platform.uninstall.clearDesktopState).not.toHaveBeenCalled();
  });

  it("is one row with no explaining sentence, and the alert says it in one sentence", () => {
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    const row = screen.getByText("Uninstall OpenBox").closest('[data-slot="setting-row"]') as HTMLElement;
    expect(row.querySelector("p")).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Uninstall…" }));
    const dialog = screen.getByRole("alertdialog", { name: "Uninstall OpenBox?" });
    expect(dialog.textContent).toContain("Protection turns off for every agent, and OpenBox's settings, history and credentials are removed from this Mac.");
    expect(dialog.textContent).not.toContain("the local trace included");
  });

  it("lists what goes under Show Details: the history too, and the proxy only where this Mac has one", () => {
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    const dialog = screen.getByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Show Details" }));
    expect(dialog.textContent).toContain("history on this Mac, the local trace included");
    expect(dialog.textContent).toContain("if this Mac has them");
  });

  it("says macOS asks for Touch ID or the password, which an agent cannot answer", () => {
    const { platform } = renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    const dialog = screen.getByRole("alertdialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Show Details" }));
    expect(dialog.textContent).toContain(platform.strings.systemConfirm);
    expect(platform.strings.systemConfirm).toContain("Touch ID");
  });

  it("closes the confirmation on Cancel without running anything", () => {
    const cli = fakeCli({});
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    expect(screen.getByRole("alertdialog", { name: "Uninstall OpenBox?" })).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(screen.getByRole("button", { name: "Uninstall…" })).toBeTruthy();
    expect(cli.calls).toHaveLength(0);
  });

  it("shows a refusal", async () => {
    const refused = fail("governed_session", "uninstall cannot run from inside a governed agent session");
    const cli = fakeCli({ [purge]: refused });
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    start();
    expect((await screen.findByRole("alert")).textContent).toContain("governed agent session");
    expect(await screen.findByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("explains a schema mismatch and disables the button while running", async () => {
    const cli = fakeCli({ [purge]: mismatch });
    const release = cli.hold(purge);
    renderWith(<Uninstall onOpenHealth={() => undefined} onUninstalled={() => undefined} />, cli);
    start();
    const button = screen.getByRole("button", { name: "Uninstall" }) as HTMLButtonElement;
    await waitFor(() => expect(button.disabled).toBe(true));
    release();
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });
});

describe("Windows external uninstall", () => {
  it("opens the platform uninstaller without running a purge or changing setup", async () => {
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("shows the launch failure and retries the same native entry", async () => {
    const cli = fakeCli({});
    const launch = vi.fn().mockRejectedValueOnce(new Error("Could not open the installer")).mockResolvedValue(undefined);
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, fakePlatform(cli, { uninstall: { launch } }));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    expect(await screen.findByText("Could not open the installer")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry Uninstall" }));
    await waitFor(() => expect(launch).toHaveBeenCalledTimes(2));
    expect(cli.calls).toEqual([]);
  });

  it("opens the remover for a previously interrupted install without starting setup", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Uninstall onUninstalled={vi.fn()} />, cli, platform);
    fireEvent.click(screen.getByRole("button", { name: "Retry Uninstall" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
  });
});
