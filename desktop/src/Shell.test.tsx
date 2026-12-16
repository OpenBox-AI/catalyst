// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import Shell, { needsSetup, pageLoading, setupModeOf } from "./Shell";
import type { StatusDoc } from "./cli/types";
import { hasPendingUninstall, markUninstallPending } from "./desktop-reset";
import { clearOnboardingProgress, markOnboardingComplete, readOnboardingProgress } from "./onboarding-progress";
import { readGettingStarted, updateGettingStarted } from "./getting-started";
import type { MenuBridge, MenuState } from "./platform/menu";
import { windowsStrings } from "./platform/windows/strings";
import type { BackupTransfer, Platform, SetupPrerequisites, UpdatePhase } from "./platform/types";
import { STATUS, STALE_INDEX, doc, ev, fail, fakeCli, fakePlatform, ok, pageInfo, renderWith, sessionList, type FakeCli } from "./testing/harness";
import type { TourCloseReason, TourOptions } from "./ui/tour";
import { GETTING_STARTED_TARGET, HELP_TARGET, sidebarTarget } from "./ui/tours";

// The tour engine is driver.js (covered in ui/tour.test.ts); here each start is recorded instead, with
// the steps it was given, its onClose and the stop it returned.
type StartedTour = { targets: (string | undefined)[]; onClose: (reason: TourCloseReason) => void; navigate?: (place: string) => void; loading?: () => boolean; showView?: (name: string) => void; stop: () => void };
const tours = vi.hoisted(() => ({ started: [] as StartedTour[] }));
vi.mock("./ui/tour", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./ui/tour")>()),
  startTour: (steps: { element?: unknown }[], { onClose, onShown, navigate, loading, showView }: TourOptions) => {
    const stop = vi.fn();
    onShown?.();
    tours.started.push({ targets: steps.map((s) => (typeof s.element === "string" ? s.element.replace(/^\[data-tour="([^"]*)"\]$/, "$1") : undefined)), onClose, navigate, loading, showView, stop });
    return stop;
  },
}));

const golden = (name: string) => ({ lines: [readFileSync(join(__dirname, "cli/__fixtures__", name), "utf8").trim()] });
/** A setup step's footer button. */
const setupButton = (name: string) => within(screen.getByRole("contentinfo")).getByRole<HTMLButtonElement>("button", { name });
const SESSION_REF = `sref1_${"a".repeat(64)}`;
const waiting = sessionList([
  { session_id: "s1", session_ref: SESSION_REF, tool: "codex", project_root: "/r/api", updated_at: "2026-11-10T09:00:00Z", goal: { source: "cli", text: "x", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: true },
]);
const accepted = { authority: "accepted", text: "Fix login", status: "active", revision: 1 };
const entry = { session_id: "s1", session_ref: SESSION_REF, tool: "codex", project_root: "/r/api", updated_at: "2026-11-10T09:00:00Z", goal: accepted, active_constraints: 0, pending_extraction: false, pending_question: false };
const activity = {
  since: "2026-11-13T00:00:00Z",
  summary: { blocked: 0, warned: 0, resolved: 0, retried: 0, history_gaps: 0 },
  groups: [],
  page: { number: 1, size: 6, total: 0, pages: 1, as_of: "2026-11-13T06:00:00Z" },
};
const attention = {
  as_of: "2026-11-13T06:00:00Z",
  provider_counts: {},
  total_groups: 0,
  total_items: 0,
  groups: [],
  page: { number: 1, size: 5, total: 0, pages: 1, as_of: "2026-11-13T06:00:00Z" },
};
const overviewRoutes = {
  "config get --checker-options": { lines: [doc({ provider: "", env_visibility: "app_only", values: [], checker_options: [{ provider: "claude-code", available: true, models: [{ model: "claude-opus-5-5", efforts: ["default", "high"], provider: "claude-code" }] }] })] },
  "attention": { lines: [doc(attention)] },
  "activity --since today": { lines: [doc(activity)] },
  "session list --state needs-you": sessionList([]),
  "session list --state on-track": sessionList([]),
};

/** Explicit setup fixtures: each installed agent is signed in and offers a verified catalogue. */
function setupPlatform(cli: FakeCli): Platform {
  const platform = fakePlatform(cli);
  const read = platform.setupPrerequisites;
  platform.setupPrerequisites = vi.fn(async () => {
    const doc = await read();
    const options = doc.tools.filter((t) => t.installed).map((t) => ({ provider: t.provider, available: true,
      models: [{ model: t.provider === "codex" ? "gpt-6-codex" : "claude-opus-5-5", efforts: ["default"] }] }));
    const first = doc.tools.find((t) => t.selected) ?? doc.tools[0];
    return { ...doc, tools: doc.tools.map((t) => ({ ...t, sign_in: "signed_in" })), checker_options: options,
      default_model: first ? { provider: first.provider, model: first.provider === "codex" ? "gpt-6-codex" : "claude-opus-5-5", effort: "default" } : undefined } satisfies SetupPrerequisites;
  });
  return platform;
}
/** From Welcome to the protection settings: the administrator step for Claude Code, Just Me, then its agents. */
async function walkToProtection() {
  fireEvent.click(setupButton("Get Started"));
  await screen.findByRole("heading", { name: "Choose the agents to protect" });
  fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
  await waitFor(() => expect(setupButton("Continue").disabled).toBe(false));
  fireEvent.click(setupButton("Continue"));
  expect((await screen.findByRole("radio", { name: /Just Me/ })).getAttribute("aria-checked")).toBe("true");
  fireEvent.click(setupButton("Continue"));
  await screen.findByRole("heading", { name: "Connect your agents" });
  await waitFor(() => expect(setupButton("Continue").disabled).toBe(false));
  expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  fireEvent.click(setupButton("Continue"));
  expect(await screen.findByRole("heading", { name: "Turn on protection" })).toBeTruthy();
}
/** A first run past protection: the scan, the Vault and Multiplayer skipped, then Open OpenBox. */
async function finishFirstRun() {
  await screen.findByText("Step 5 of 8");
  await waitFor(() => expect(setupButton("Continue").disabled).toBe(false));
  fireEvent.click(setupButton("Continue"));
  await screen.findByRole("heading", { name: "Keep keys out of your agents’ reach" });
  fireEvent.click(setupButton("Continue"));
  await screen.findByRole("heading", { name: "Run agents side by side" });
  fireEvent.click(setupButton("Continue"));
  fireEvent.click(await within(screen.getByRole("contentinfo")).findByRole("button", { name: "Open OpenBox" }));
}
function renderSetupDone(cli: FakeCli) { return renderWith(<Shell setupStep="done" />, cli, setupPlatform(cli)); }

/** The native app menu: records the order of listen and set_menu_state, and sends menu ids. */
function nativeMenu() {
  const order: string[] = [];
  const states: MenuState[] = [];
  let deliver: (id: string) => void = () => undefined;
  const bridge: MenuBridge = {
    listen: vi.fn(async (onCommand: (id: string) => void) => {
      // Registration takes a moment; nothing may be sent before it completes.
      await new Promise((resolve) => setTimeout(resolve, 5));
      deliver = onCommand;
      order.push("listen");
      return () => {
        deliver = () => undefined;
      };
    }),
    setState: vi.fn(async (state: MenuState) => {
      order.push("setState");
      states.push(state);
    }),
  };
  return { bridge, order, states, send: (id: string) => act(() => deliver(id)) };
}

const restoredSession = { ...entry, archived: true, goal: { ...accepted, text: "Restored fixture" } };

function backupTransfer(overrides: Partial<BackupTransfer> = {}): BackupTransfer {
  return {
    status: vi.fn().mockResolvedValue({ historyAvailable: false, recoveryRequired: false }),
    recover: vi.fn(), choose: vi.fn().mockResolvedValue("selected"), export: vi.fn(),
    preview: vi.fn().mockResolvedValue({
      handle: "fixture-handle", populated: true, createdAt: "2026-11-26T00:00:00Z", sourceVersion: "1.0.0",
      retentionDays: 7, destinationRetentionDays: 7, entries: 2, sessions: 1,
    }),
    apply: vi.fn().mockResolvedValue({ status: "restored" }), cancel: vi.fn(),
    ...overrides,
  };
}

async function restoreFromGeneral() {
  fireEvent.click(await screen.findByRole("button", { name: "Restore Backup" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Choose Backup…" }));
  fireEvent.change(await dialog.findByLabelText("Backup passphrase"), { target: { value: "backup fixture" } });
  fireEvent.click(dialog.getByRole("button", { name: "Review Backup" }));
  fireEvent.click(await dialog.findByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(dialog.getByRole("button", { name: "Restore Data" }));
}

describe("Shell", () => {
  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
  });

  it("starts the setup wizard when no agent is protected yet", async () => {
    clearOnboardingProgress();
    const fresh = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: false, governed: false })) };
    renderWith(<Shell />, fakeCli({ status: { lines: [doc(fresh)] }, "status --summary": { lines: [doc(fresh)] }, ...overviewRoutes }));
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  });

  it("keeps the configured workspace available while protection is intentionally paused", async () => {
    // Pause leaves the administrator-owned hooks installed, so paused agents stay governed.
    const paused = { ...STATUS, protection_lifecycle: "paused", health: "paused", tools: STATUS.tools.map((t) => ({ ...t, selected: true, governed: true, hooks_state: "managed" })) };
    const cli = fakeCli({ ...overviewRoutes, "status --summary": { lines: [doc(paused)] } });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      setupPrerequisites: vi.fn().mockResolvedValue({
        protection_suspended: true, setup_complete: true, tools: paused.tools, checker_options: [],
      }),
    }));
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
  });

  it.each([false, true])("opens General Settings from the native menu before setup (prerequisite failure: %s)", async (failed) => {
    clearOnboardingProgress();
    const cli = fakeCli({});
    const menu = nativeMenu();
    const platform = fakePlatform(cli, {
      menu: menu.bridge,
      setupPrerequisites: failed
        ? vi.fn().mockRejectedValue(new Error("Tool discovery failed"))
        : vi.fn().mockResolvedValue({ tools: [], checker_options: [], setup_complete: false }),
      backupTransfer: {
        status: vi.fn().mockResolvedValue({ historyAvailable: false, recoveryRequired: false }),
        recover: vi.fn(), choose: vi.fn(), export: vi.fn(), preview: vi.fn(), apply: vi.fn(), cancel: vi.fn(),
      },
    });
    renderWith(<Shell />, cli, platform);
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restore Backup" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Export Backup" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Settings…" })).toBeNull();
    expect(setupButton("Get Started")).toBeTruthy();
    if (failed) await screen.findByText("Tool discovery failed");
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    menu.send("settings");
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restore Backup" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Export Backup" })).toBeTruthy();
    expect(screen.queryByText(/SQLite snapshot/i)).toBeNull();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    fireEvent.click(await screen.findByRole("button", { name: "Get Started" }));
    expect(await screen.findByRole("heading", { name: "Choose the agents to protect" })).toBeTruthy();
    menu.send("settings");
    expect(screen.queryByRole("tab", { name: "General" })).toBeNull();
  });

  it.each([false, true])("opens Overview automatically after restore (configured: %s)", async (configured) => {
    if (!configured) clearOnboardingProgress();
    let committed = false;
    const device = configured ? STATUS : { ...STATUS, tools: [] };
    const cli = fakeCli({
      ...overviewRoutes,
      "status --summary": { lines: [doc(device)] },
      "session list": () => committed ? sessionList([restoredSession]) : sessionList([entry]),
    });
    const menu = nativeMenu();
    const apply = vi.fn(async () => { committed = true; return { status: "restored" as const }; });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      menu: menu.bridge,
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: device.tools, checker_options: [], setup_complete: configured }),
      backupTransfer: backupTransfer({
        apply,
        status: vi.fn(async () => ({ historyAvailable: committed, recoveryRequired: false })),
      }),
    }));
    if (configured) await screen.findByText("Fix login");
    else await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" });
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    menu.send("settings");
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    const release = cli.hold("session list");
    await restoreFromGeneral();
    expect(await screen.findByText("Loading restored workspace…")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Overview" })).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    await act(async () => release());
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(await screen.findByText("Restored fixture")).toBeTruthy();
    expect(screen.queryByText("Fix login")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
    expect(apply).toHaveBeenCalledOnce();
    expect(!!screen.queryByRole("button", { name: "Connect Coding Tools…" })).toBe(!configured);
  });

  it("reloads an already restored workspace and only reads local data before connection", async () => {
    clearOnboardingProgress();
    const archivedReply = { lines: [doc({ sessions: [restoredSession], page: pageInfo(1), index: STALE_INDEX })] };
    const device = { ...STATUS, mode: "cloud", tools: STATUS.tools.map((tool) => ({ ...tool, selected: true, governed: false })) };
    const cli = fakeCli({
      ...overviewRoutes,
      "status --summary": { lines: [doc({ ...device, index: STALE_INDEX })] },
      "session list": [fail("read_failed", "could not read archive"), archivedReply],
      "session list --all": archivedReply,
      "rules show --local --repo /r/api": { lines: [doc({ rules: [] })] },
      "config get": { lines: [doc({ values: [] })] },
    });
    const transfer = backupTransfer({ status: vi.fn().mockResolvedValue({ historyAvailable: true, recoveryRequired: false }) });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      backupTransfer: transfer,
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: device.tools, checker_options: [], setup_complete: false }),
    }));
    expect(await screen.findByText("Couldn’t load the restored workspace")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry Loading" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(await screen.findByText("Restored fixture")).toBeTruthy();
    const connect = screen.getByRole("button", { name: "Connect Coding Tools…" });
    fireEvent.click(connect);
    expect(await screen.findByRole("heading", { name: "Which agents should OpenBox protect?" })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Back" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    const sections = within(screen.getByRole("navigation", { name: "Sections" }));
    fireEvent.click(sections.getByRole("button", { name: "Rules" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/api"));
    expect(screen.queryByRole("button", { name: "Add Rule" })).toBeNull();
    expect(cli.argsOf().filter((args) => args.startsWith("rules show"))).toEqual(["rules show --local --repo /r/api"]);
    fireEvent.click(sections.getByRole("button", { name: "Settings" }));
    await waitFor(() => expect(cli.argsOf()).toContain("config get"));
    expect(cli.argsOf().filter((args) => args.startsWith("config get"))).toEqual(["config get"]);
    expect(transfer.choose).not.toHaveBeenCalled();
    expect(transfer.apply).not.toHaveBeenCalled();
    expect(cli.argsOf()).not.toContain("index refresh");
    expect(cli.argsOf()).not.toContain("lms status");
    expect(readOnboardingProgress()).toBeNull();
  });

  it("keeps consent in setup and defaults a fresh restored device to Personal", async () => {
    clearOnboardingProgress();
    const device = { ...STATUS, mode: "cloud", analytics: { consent: "not_asked" }, tools: [] };
    const cli = fakeCli({ ...overviewRoutes, status: { lines: [doc(device)] }, "session list": sessionList([restoredSession]) });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      backupTransfer: backupTransfer({ status: vi.fn().mockResolvedValue({ historyAvailable: true, recoveryRequired: false }) }),
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: [], checker_options: [], mode: "cloud", setup_complete: false }),
    }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(screen.queryByText("Share app analytics with OpenBox?")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Connect Coding Tools…" }));
    expect((await screen.findByRole("radio", { name: "Just Me" })).getAttribute("aria-checked")).toBe("true");
    const organization = screen.getByRole("radio", { name: "My Organization" });
    fireEvent.click(organization);
    expect(organization.getAttribute("aria-checked")).toBe("true");
  });

  it("shows interrupted backup recovery before entering the workspace", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({});
    const transfer = backupTransfer({
      status: vi.fn().mockResolvedValue({ historyAvailable: false, recoveryRequired: true }),
      recover: vi.fn().mockResolvedValue({ historyAvailable: false, recoveryRequired: true }),
    });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      backupTransfer: transfer,
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: [], checker_options: [], setup_complete: false }),
    }));
    fireEvent.click(await screen.findByRole("button", { name: "Retry Recovery" }));
    expect(await screen.findByText(/couldn’t finish recovery/i)).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(transfer.recover).toHaveBeenCalledOnce();
  });

  it("keeps verified setup usable when only the backup-status request fails", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({ ...overviewRoutes, status: { lines: [doc(STATUS)] }, "session list": sessionList([]) });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      backupTransfer: backupTransfer({ status: vi.fn().mockRejectedValue("busy") }),
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: STATUS.tools, checker_options: [], setup_complete: true }),
    }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry Loading" })).toBeNull();
  });

  it("resumes a verified native completion receipt without rewriting onboarding choices", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, ...overviewRoutes });
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => ({ tools: STATUS.tools, checker_options: [], setup_complete: true })) });
    renderWith(<Shell />, cli, platform);
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(readOnboardingProgress()).toBeNull();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("starts setup over at Welcome after a relaunch part way through, and stays finished once Done", async () => {
    clearOnboardingProgress();
    const fresh = {
      ...STATUS,
      tools: STATUS.tools.map((tool) => ({ ...tool, selected: false, governed: false })),
      relay: { consent: "not_asked" as const, available: true, active: false, providers: [] },
    };
    const protectedStatus = {
      ...fresh,
      tools: fresh.tools.map((tool) => ({ ...tool, selected: tool.provider === "claude-code", governed: tool.provider === "claude-code" })),
    };
    const first = fakeCli({
      status: [{ lines: [doc(fresh)] }, { lines: [doc(protectedStatus)] }],
      "status --summary": [{ lines: [doc(fresh)] }, { lines: [doc(protectedStatus)] }],
      ...overviewRoutes,
      "init --provider claude-code --standalone": ok(),
    });
    const firstRender = renderWith(<Shell />, first, setupPlatform(first));
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    await walkToProtection();
    expect(readOnboardingProgress()).toBeNull();
    firstRender.unmount();

    // The agent is protected now, but setup was not finished, so it starts again from the beginning.
    const mainRoutes = {
      status: { lines: [doc(protectedStatus)] },
      "status --summary": { lines: [doc(protectedStatus)] },
      ...overviewRoutes,
      today: golden("today__busy.json.golden"),
      doctor: { lines: [doc({ findings: [] })] },
    };
    const secondRender = renderSetupDone(fakeCli(mainRoutes));
    expect(await screen.findByRole("heading", { name: "Ready to protect your agents" })).toBeTruthy();
    // Setup has no appearance switch: Appearance is in Settings.
    expect(screen.queryByRole("button", { name: /Switch to (dark|light) mode/ })).toBeNull();
    await waitFor(() => expect(setupButton("Protect My Agents").disabled).toBe(false));
    fireEvent.click(setupButton("Protect My Agents"));
    await finishFirstRun();
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(readOnboardingProgress()).toEqual({ schema_version: 2, complete: true, mode: "standalone" });
    secondRender.unmount();

    renderWith(<Shell />, fakeCli(mainRoutes));
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(screen.queryByText(/Step \d of \d/)).toBeNull();
  });

  it("sends a Mac set up by an earlier build through setup again from Welcome", async () => {
    window.localStorage.clear();
    window.localStorage.setItem("openbox.onboarding.v1", JSON.stringify({ schema_version: 1, step: "complete", mode: "standalone" }));
    renderWith(<Shell />, fakeCli({ status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes }));
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  });

  it("runs setup until it is finished in this build, and again once nothing is protected", () => {
    const done = { schema_version: 2 as const, complete: true as const, mode: "standalone" as const };
    const unprotected = { ...STATUS, tools: STATUS.tools.map((tool) => ({ ...tool, governed: false })) };
    expect(needsSetup(null, STATUS)).toBe(true);
    expect(needsSetup(done, STATUS)).toBe(false);
    expect(needsSetup(done, unprotected)).toBe(true);
  });

  it("starts the Mode step on Organization only for a Mac already protected in Organization mode", () => {
    const unprotected = { ...STATUS, tools: STATUS.tools.map((tool) => ({ ...tool, governed: false })) };
    expect(setupModeOf({ ...STATUS, mode: "cloud" })).toBe("org");
    expect(setupModeOf({ ...unprotected, mode: "cloud" })).toBe("standalone");
    expect(setupModeOf(STATUS)).toBe("standalone");
  });

  it("registers agents with the organization when a Mac in Organization mode goes through setup again", async () => {
    clearOnboardingProgress();
    const cloud = { ...STATUS, mode: "cloud" };
    const cli = fakeCli({
      status: { lines: [doc(cloud)] },
      "status --summary": { lines: [doc(cloud)] },
      ...overviewRoutes,
      "init --provider claude-code": ok(),
      "auth --login": ok(),
    });
    renderWith(<Shell setupStep="agents" />, cli);
    expect((await screen.findByRole("radio", { name: /Organization/ })).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("Your company's rules, approvals and dashboard.")).toBeTruthy();
  });

  it("performs only dedicated prerequisites before Done, including first launch and focus", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => ({ tools: [], checker_options: [] })) });
    renderWith(<Shell />, cli, platform);
    await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" });
    fireEvent.focus(window);
    expect(screen.queryByRole("button", { name: "Scan This Mac" })).toBeNull();
    expect(cli.calls).toEqual([]);
    expect(platform.track).not.toHaveBeenCalled();
    expect(platform.useBundledCli).not.toHaveBeenCalled();
    expect(platform.installStatus).not.toHaveBeenCalled();
  });

  it.each(["partial", "unavailable"])("opens confirmed uninstall during %s setup without an early CLI read", async (scenario) => {
    clearOnboardingProgress();
    const cli = fakeCli({ "uninstall --purge-home": fail("cleanup_failed", "Cleanup needs attention") });
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => {
      if (scenario === "unavailable") throw new Error("Prerequisites unavailable");
      return { tools: STATUS.tools, checker_options: [] };
    }) });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Uninstall OpenBox…" }));
    expect(await screen.findByRole("heading", { name: "Remove OpenBox" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    expect(await screen.findByRole("alertdialog", { name: "Uninstall OpenBox?" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    expect(await screen.findByText("Cleanup needs attention")).toBeTruthy();
    expect(cli.calls).toEqual([{ args: ["uninstall", "--purge-home"], stdin: JSON.stringify({ confirm: true }) }]);
    expect(screen.getByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Back to Setup" })).toBeNull();
    expect(platform.track).not.toHaveBeenCalled();
  });

  it("asks a Mac set up before the usage-data question once, and not after it is answered", async () => {
    const asked = { ...STATUS, analytics: { consent: "not_asked" } };
    const cli = fakeCli({
      status: [{ lines: [doc(asked)] }, { lines: [doc({ ...STATUS, analytics: { consent: "declined" } })] }],
      "session list --all": waiting,
      today: golden("today__busy.json.golden"),
      doctor: { lines: [doc({ findings: [] })] },
      "analytics disable": { lines: [ev("result", { ok: true })] },
    });
    renderWith(<Shell />, cli);
    // A banner on Overview, not a dialog in the way.
    const banner = await screen.findByRole("region", { name: "Share app analytics with OpenBox?" });
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(within(banner).getByRole("button", { name: "Not Now" }));
    await vi.waitFor(() => expect(screen.queryByRole("region", { name: "Share app analytics with OpenBox?" })).toBeNull());
    expect(cli.argsOf()).toContain("analytics disable");
  });

  it("does not ask when the answer is recorded or the CLI predates the question", async () => {
    for (const status of [{ ...STATUS, analytics: { consent: "granted" } }, STATUS]) {
      const cli = fakeCli({ status: { lines: [doc(status)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
      const { unmount } = renderWith(<Shell />, cli);
      await screen.findByRole("navigation", { name: "Sections" });
      expect(screen.queryByRole("region", { name: "Share app analytics with OpenBox?" })).toBeNull();
      unmount();
    }
  });

  it("shows Send Feedback above Settings where this build can send it, with its shortcut, and opens the form", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    const platform = fakePlatform(cli, { feedbackEnabled: vi.fn(async () => true) });
    renderWith(<Shell />, cli, platform);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const row = await within(nav).findByRole("button", { name: "Send Feedback" });
    expect(row.textContent).toContain("⇧⌘F");
    fireEvent.click(row);
    expect(await screen.findByRole("dialog", { name: "Send Feedback" })).toBeTruthy();
  });

  it("shows only the registered shortcuts in the Windows sidebar and Help menu", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli, fakePlatform(cli, { strings: windowsStrings, feedbackEnabled: async () => true }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect((await within(nav).findByRole("button", { name: "Send Feedback" })).textContent).toContain("Ctrl+Shift+F");
    const hide = screen.getByRole("button", { name: "Hide Sidebar" });
    expect(hide.title).toBe("Hide Sidebar");
    fireEvent.click(hide);
    const show = screen.getByRole("button", { name: "Show Sidebar" });
    expect(show.title).toBe("Show Sidebar");
    fireEvent.click(show);
    fireEvent.pointerDown(screen.getByRole("button", { name: "Help" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    const item = await screen.findByRole("menuitem", { name: /Send Feedback/ });
    expect(item.textContent).toContain("Ctrl+Shift+F");
    expect(document.body.textContent).not.toContain("⌘");
  });

  it("leaves Send Feedback out of the sidebar where this build has nowhere to send it", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli, fakePlatform(cli));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(within(nav).queryByRole("button", { name: "Send Feedback" })).toBeNull();
  });

  it("reports each section shown for usage analytics, never the content on it", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    const platform = fakePlatform(cli);
    renderWith(<Shell />, cli, platform);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await vi.waitFor(() => expect(platform.track).toHaveBeenCalledWith("screen_viewed", { screen: "overview" }));
    fireEvent.click(within(nav).getByRole("button", { name: /Rules/ }));
    await vi.waitFor(() => expect(platform.track).toHaveBeenCalledWith("screen_viewed", { screen: "rules" }));
    expect(platform.track).toHaveBeenCalledWith("app_opened");
    for (const [name, props] of vi.mocked(platform.track).mock.calls) {
      expect(Object.keys(props ?? {})).toEqual(name === "app_opened" ? [] : ["screen"]);
    }
  });

  it("opens on Overview with every place in the sidebar, grouped, and Settings at its foot", async () => {
    localStorage.setItem("openbox.theme", "light");
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, "session list --state needs-you": waiting, doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    const buttons = within(nav).getAllByRole("button");
    expect(buttons.map((button) => button.querySelector("span")?.textContent)).toEqual(["Overview", "Decisions", "Sessions", "Activity", "FinOps", "Rules", "Protection", "Resources", "Storage", "Vault", "Settings", undefined]);
    expect(buttons.map((button) => button.getAttribute("aria-label"))).toEqual(["Overview", "Decisions", "Sessions", "Activity", "FinOps", "Rules", "Protection", "Resources", "Storage", "Vault", "Settings", "Help"]);
    expect([...nav.querySelectorAll('[data-slot="sidebar-group-label"]')].map((label) => label.textContent)).toEqual(["Home", "Work", "Policy", "Machine"]);
    // The foot: Settings, and beside it the ? button, an icon with its name for assistive tech.
    const foot = nav.querySelector<HTMLElement>('[data-slot="sidebar-footer"]')!;
    expect(foot.textContent).toBe("Settings");
    expect(within(foot).getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(["Settings", "Help"]);
    // No appearance switch, wordmark or mode footer: those live in Settings and About.
    expect(screen.queryByRole("button", { name: /Switch to (dark|light) mode/ })).toBeNull();
    expect(screen.queryByRole("img", { name: "OpenBox" })).toBeNull();
    expect(within(nav).queryByText("Personal")).toBeNull();
    expect(within(nav).getByRole("button", { name: "Overview" }).getAttribute("aria-current")).toBe("page");
    expect(within(nav).queryByRole("button", { name: /Review/ })).toBeNull();
    // The CLI version shows once, in About OpenBox.
    expect(within(nav).queryByText(/1\.0\.0/)).toBeNull();
    fireEvent.click(within(nav).getByRole("button", { name: "Activity" }));
    expect(await screen.findByRole("heading", { name: "Activity" })).toBeTruthy();
    expect(cli.argsOf()).toContain("activity --since today");
    const previousCalls = [...cli.argsOf()];
    const protection = within(nav).getByRole("button", { name: "Protection" });
    fireEvent.click(protection);
    expect(await screen.findByRole("heading", { name: "Protection" })).toBeTruthy();
    expect(protection.getAttribute("aria-current")).toBe("page");
    await waitFor(() => expect(cli.argsOf().slice(previousCalls.length)).toEqual(["status --summary"]));
    fireEvent.click(screen.getByRole("tab", { name: "Diagnostics" }));
    expect(await screen.findByText("All Checks Passed")).toBeTruthy();
    expect(protection.getAttribute("aria-current")).toBe("page");
  });

  it("opens Protection from Overview's Protection card, where a problem leads to Diagnostics", async () => {
    const degraded = {
      ...STATUS,
      health: "warn",
      problems: ["Finish relay setup"],
      health_reasons: [{ code: "relay.pending", severity: "attention", subject: "relay", summary: "Finish relay setup", action: { type: "navigate", destination: "protection" } }],
    };
    const cli = fakeCli({
      status: { lines: [doc(degraded)] },
      "status --summary": { lines: [doc(degraded)] },
      ...overviewRoutes,
      "session list": sessionList([]),
      "finops summary --query-stdin": fail("finops_disabled", "FinOps is off"),
      doctor: { lines: [doc({ findings: [] })] },
    });
    renderWith(<Shell />, cli);
    const card = (await screen.findByRole("heading", { name: "Protection" })).closest('[data-slot="card"]') as HTMLElement;
    fireEvent.click(await within(card).findByRole("button", { name: /Codex/ }));
    expect(await screen.findByRole("tab", { name: "Agents" })).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Agents" }).getAttribute("aria-selected")).toBe("true");
    const attention = screen.getByRole("region", { name: "Needs Attention" });
    expect(within(attention).getByText("Finish relay setup")).toBeTruthy();
    fireEvent.click(within(attention).getByRole("button", { name: "Open Diagnostics" }));
    expect(screen.getByRole("tab", { name: "Diagnostics" }).getAttribute("aria-selected")).toBe("true");
    expect(await screen.findByText("All Checks Passed")).toBeTruthy();
  });

  it("asks before the sidebar leaves Settings with unsaved changes: Cancel stays, Discard leaves", async () => {
    const cli = fakeCli({
      status: { lines: [doc(STATUS)] },
      "status --summary": { lines: [doc(STATUS)] },
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
    });
    renderWith(<Shell />, cli);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    fireEvent.click(within(nav).getByRole("button", { name: "Settings" }));
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeTruthy();
    fireEvent.pointerDown(screen.getByRole("combobox", { name: "Appearance" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Dark" }));
    expect(await screen.findByRole("region", { name: "Unsaved changes" })).toBeTruthy();

    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save Your Changes?" })).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("heading", { name: "Settings" })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "Appearance" }).textContent).toBe("Dark");

    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save Your Changes?" })).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Settings" })).toBeNull());
    expect(window.localStorage.getItem("openbox.theme")).toBeNull();
    // Nothing is held once Settings has closed.
    fireEvent.click(within(nav).getByRole("button", { name: "Rules" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("opens an agent's Settings tab from its Settings button on Protection", async () => {
    const cli = fakeCli({
      status: { lines: [doc(STATUS)] },
      "status --summary": { lines: [doc(STATUS)] },
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "config get --provider codex": { lines: [doc({ provider: "codex", values: [] })] },
    });
    renderWith(<Shell />, cli);
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Protection" }));
    const codex = within(screen.getByRole("region", { name: "Protected" })).getByText("Codex").closest('[data-slot="setting-row"]') as HTMLElement;
    fireEvent.click(within(codex).getByRole("button", { name: "Settings" }));
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeTruthy();
    await waitFor(() => expect(screen.getByRole("tab", { name: "Codex" }).getAttribute("aria-selected")).toBe("true"));
  });

  it("opens a goal check's session on its Timeline tab, and a rule's activity in that rule's Edit Rule", async () => {
    const check = {
      session_ref: SESSION_REF, session_id: "s1", provider: "codex", project: "api", project_root: "/r/api", cause: "drift", goal_revision: 1,
      goal_context: "Goal revision 1", goal_text: "Fix login", count: 1, outcome_counts: { blocked: 1, warned: 0, resolved: 0, retried: 0 },
      last_at: "2026-11-13T05:00:00Z", samples: [], route: { type: "open_session", session_ref: SESSION_REF },
    };
    const repoRule = {
      rule_uid: "r1", rule_revision_uid: "r", status_revision_uid: "s", scope_type: "repo", scope_ref: "", label: "no-backend", status: "active", instruction: "No backend edits",
      trigger: null, check: null, check_kind: "", on_violation: "block", on_timeout: "allow", reason_policy: "", owner: "", reference: "", method: "exact", authority: "repo", source_file: ".openbox/constraints.yaml",
    };
    const review = {
      window: "7 days", since: "2026-11-06T00:00:00Z", settings_file: "", page: { number: 1, size: 10, total: 1, pages: 1, as_of: "2026-11-13T06:00:00Z" },
      rules: [{ rule: "no-backend", title: "No backend edits", kind: "rule", category: "rule", blocked: 1, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: "2026-11-13T05:00:00Z" }],
    };
    const iso = vi.spyOn(Date.prototype, "toISOString").mockReturnValue("2026-11-13T06:00:00Z");
    try {
      const cli = fakeCli({
        status: { lines: [doc(STATUS)] },
        "status --summary": { lines: [doc(STATUS)] },
        ...overviewRoutes,
        "activity --since today": { lines: [doc({ ...activity, groups: [check], page: { ...activity.page, total: 1 } })] },
        [`session show --session-ref ${SESSION_REF}`]: { lines: [doc({ ...entry, prompt_revision: 1, constraints: [] })] },
        [`timeline --session-ref ${SESSION_REF} --from-end`]: { lines: [JSON.stringify({ schema_version: 1, mode: "list", session_ref: SESSION_REF, snapshot: "snap", groups: [], page: { previous_cursor: "" } })] },
        "review --since 7d --as-of 2026-11-13T06:00:00Z": { lines: [doc(review)] },
        "session list --all": sessionList([entry]),
        "rules show --local --repo /r/api": { lines: [doc({ mode: "standalone", repo: "/r/api", agent_id: "", files: [], rules: [repoRule], suppressions: [] })] },
        "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] },
        "git-hooks status --repo /r/api": { lines: [doc({ repository: "/r/api", hooks_dir: "/r/api/.git/hooks", ready: true, can_install: true, hooks: [] })] },
      });
      renderWith(<Shell />, cli);
      const nav = await screen.findByRole("navigation", { name: "Sections" });
      fireEvent.click(within(nav).getByRole("button", { name: "Activity" }));
      fireEvent.click(await screen.findByText("Fix login"));
      expect(await screen.findByRole("tab", { name: "Timeline" })).toBeTruthy();
      expect(screen.getByRole("tab", { name: "Timeline" }).getAttribute("aria-selected")).toBe("true");

      fireEvent.click(within(nav).getByRole("button", { name: "Activity" }));
      fireEvent.click(await screen.findByRole("tab", { name: "Rule Activity" }));
      fireEvent.click(await screen.findByText("No backend edits"));
      const editor = await screen.findByRole("dialog", { name: "Edit Rule" });
      expect((within(editor).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe("No backend edits");
      expect(within(nav).getByRole("button", { name: "Rules", hidden: true }).getAttribute("aria-current")).toBe("page");
    } finally {
      iso.mockRestore();
    }
  });

  it("keeps an in-flight scan after leaving Protection and refuses a duplicate run", async () => {
    const cli = fakeCli({
      status: { lines: [doc(STATUS)] },
      "status --summary": { lines: [doc(STATUS)] },
      ...overviewRoutes,
      doctor: { lines: [doc({ findings: [] })] },
      scan: golden("scan__clean.json.golden"),
    });
    const release = cli.hold("scan");
    renderWith(<Shell />, cli);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const protection = within(nav).getByRole("button", { name: "Protection" });
    fireEvent.click(protection);
    fireEvent.click(screen.getByRole("tab", { name: "Scan" }));
    fireEvent.click(screen.getByRole("button", { name: "Scan This Mac" }));
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(protection);
    fireEvent.click(screen.getByRole("tab", { name: "Scan" }));
    expect(screen.getByText("Scanning this Mac")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Scan This Mac" }));
    expect(cli.argsOf().filter((arg) => arg === "scan")).toEqual(["scan"]);
    await act(async () => release());
    expect(await screen.findByText("No Findings")).toBeTruthy();
    expect(cli.argsOf().filter((arg) => arg === "scan")).toEqual(["scan"]);
  });

  it("refreshes one status, session list, and active session on focus and while visible", async () => {
    vi.useFakeTimers();
    let visibility: DocumentVisibilityState = "visible";
    const visibilityState = vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
    let pending = true;
    const list = () => sessionList([{ ...entry, pending_question: pending }]);
    const cli = fakeCli({
      status: () => ({ lines: [doc({ ...STATUS, counts: { ...STATUS.counts, blocked_today: pending ? 1 : 2 } })] }),
      "status --summary": () => ({ lines: [doc({ ...STATUS, counts: { ...STATUS.counts, blocked_today: pending ? 1 : 2 } })] }),
      "session list": list,
      ...overviewRoutes,
      "session list --state needs-you": list,
      [`session show --session-ref ${SESSION_REF}`]: () => ({ lines: [doc({ ...entry, prompt_revision: 1, constraints: [], drift: { status: "active", segment: 1, files_in_segment: 1, confirmations: 0, questions: pending ? [{ id: "D-1", question: "Include desktop?", at: entry.updated_at, goal_revision: 1 }] : [] } })] }),
      "config get --provider codex": { lines: [doc({ provider: "codex", values: [] })] },
      doctor: { lines: [doc({ findings: [] })] },
    });
    const tracked = (): [number, number, number] => [
      cli.argsOf().filter((arg) => arg === "status --summary").length,
      cli.argsOf().filter((arg) => arg === "session list").length,
      cli.argsOf().filter((arg) => arg === `session show --session-ref ${SESSION_REF}`).length,
    ];
    try {
      const { unmount } = renderWith(<Shell />, cli);
      await act(async () => {});
      const nav = within(screen.getByRole("navigation", { name: "Sections" }));
      await act(async () => { fireEvent.click(nav.getByRole("button", { name: /^Sessions/ })); });
      await act(async () => { fireEvent.click(within(screen.getByRole("main")).getByText("Fix login")); });
      expect(screen.getByRole("region", { name: "Off-Goal Questions" })).toBeTruthy();
      expect(screen.getByText("Include desktop?")).toBeTruthy();
      const before = tracked();
      const refreshed = ([statusCount, listCount, detailCount]: [number, number, number]): [number, number, number] => [statusCount + 1, listCount, detailCount + 1];
      pending = false;
      await act(async () => { window.dispatchEvent(new Event("focus")); window.dispatchEvent(new Event("focus")); });
      expect(tracked()).toEqual(refreshed(before));
      expect(screen.queryByText("Include desktop?")).toBeNull();
      expect(screen.queryByRole("region", { name: "Off-Goal Questions" })).toBeNull();
      expect(nav.queryByRole("button", { name: /Review/ })).toBeNull();

      const focused = tracked();
      visibility = "hidden";
      await act(async () => {
        document.dispatchEvent(new Event("visibilitychange"));
        window.dispatchEvent(new Event("focus"));
        await vi.advanceTimersByTimeAsync(120_000);
      });
      expect(tracked()).toEqual(focused);

      visibility = "visible";
      await act(async () => { document.dispatchEvent(new Event("visibilitychange")); });
      expect(tracked()).toEqual(refreshed(focused));
      await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
      expect(tracked()).toEqual(refreshed(refreshed(focused)));
      unmount();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(tracked()).toEqual(refreshed(refreshed(focused)));
    } finally {
      visibilityState.mockRestore();
      vi.useRealTimers();
    }
  });

  it("keeps unfinished cleanup visible when a foreground status refresh sees no governed tools", async () => {
    let purged = false;
    const clean = { ...STATUS, analytics: { consent: "not_asked" }, tools: [], lanes: [], relay: { consent: "not_asked", available: true, active: false, providers: [] } };
    const cli = fakeCli({
      status: () => ({ lines: [doc(purged ? clean : STATUS)] }),
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "uninstall --purge-home": () => { purged = true; return ok(); },
    });
    const platform = fakePlatform(cli, { uninstall: { clearDesktopState: vi.fn(async () => { throw new Error("desktop state locked"); }) } });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: /^Settings/ }));
    await screen.findByRole("button", { name: "Uninstall…" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    await screen.findByRole("button", { name: "Finish Cleanup" });
    const before = cli.calls.length;
    fireEvent(window, new Event("focus"));
    await waitFor(() => expect(cli.calls.length).toBeGreaterThan(before));
    await act(async () => { await Promise.resolve(); });
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
    expect(screen.getByRole("button", { name: "Finish Cleanup" })).toBeTruthy();
  });

  it("keeps the administrator step mounted after hooks disappear and finishes the remaining purge", async () => {
    let removedHooks = false;
    let purges = 0;
    const plan = "/Users/dev/.openbox/admin/uninstall.json";
    const clean = { ...STATUS, analytics: { consent: "not_asked" }, tools: [], lanes: [], relay: { consent: "not_asked", available: true, active: false, providers: [] } };
    const cli = fakeCli({
      status: () => ({ lines: [doc(removedHooks ? { ...clean, admin_pending: purges === 1 } : STATUS)] }),
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "config get": { lines: [doc({ values: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "uninstall --purge-home": () => {
        removedHooks = true;
        purges += 1;
        return purges === 1 ? { lines: [ev("step", { name: "system PAC", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })] } : ok();
      },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<Shell />, cli);
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Settings" }));
    await screen.findByRole("button", { name: "Uninstall…" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    await screen.findByRole("button", { name: "Continue" });
    fireEvent(window, new Event("focus"));
    await act(async () => { await Promise.resolve(); });
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(purges).toBe(2);
  });

  it("resumes an interrupted uninstall after relaunch and can return from Diagnostics to retry", async () => {
    localStorage.setItem("openbox.uninstall-pending", "true");
    const clean = { ...STATUS, analytics: { consent: "not_asked" }, tools: [], lanes: [], relay: { consent: "not_asked", available: true, active: false, providers: [] } };
    const cli = fakeCli({
      status: { lines: [doc(clean)] },
      doctor: { lines: [doc({ findings: [] })] },
      "config schema": { lines: [doc({ keys: [] })] },
      "config get": { lines: [doc({ values: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "uninstall --purge-home": ok(),
    });
    renderWith(<Shell />, cli);
    expect(await screen.findByRole("button", { name: "Retry Uninstall" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
    expect(cli.calls).toEqual([]);
    expect(screen.queryByText("Couldn't load settings")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open Diagnostics" }));
    await screen.findByRole("heading", { name: "Protection" });
    expect(await screen.findByText("No setup recovery is pending.")).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(within(screen.getByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Settings" }));
    fireEvent.click(await screen.findByRole("button", { name: "Retry Uninstall" }));
    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(localStorage.getItem("openbox.uninstall-pending")).toBeNull();
  });

  it("returns from Settings uninstall to onboarding step 1 while retaining the CLI", async () => {
    let purged = false;
    const clean = {
      ...STATUS,
      tools: STATUS.tools.map((tool) => ({ ...tool, installed: true, selected: false, governed: false })),
      lanes: [],
      relay: { consent: "not_asked", available: true, active: false, providers: [] },
      analytics: { consent: "not_asked" },
      admin_pending: false,
    };
    const cli = fakeCli({
      status: () => ({ lines: [doc(purged ? clean : STATUS)] }),
      "status --summary": () => ({ lines: [doc(purged ? clean : STATUS)] }),
      ...overviewRoutes,
      doctor: { lines: [doc({ findings: [] })] },
      "config schema": { lines: [doc({ keys: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "config get --provider claude-code": { lines: [doc({ provider: "claude-code", env_visibility: "app_only", values: [] })] },
      "uninstall --purge-home": () => {
        purged = true;
        return { lines: [ev("result", { ok: true, changed: true, pending_admin: false })] };
      },
    });
    const platform = fakePlatform(cli);
    localStorage.setItem("openbox.theme", "dark");
    renderWith(<Shell />, cli, platform);

    const nav = await screen.findByRole("navigation", { name: "Sections" });
    fireEvent.click(within(nav).getByRole("button", { name: /^Settings/ }));
    await screen.findByRole("button", { name: "Uninstall…" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));

    expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    expect(readOnboardingProgress()).toBeNull();
    expect(localStorage.getItem("openbox.theme")).toBeNull();
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    const uninstall = cli.calls.find((call) => call.args.join(" ") === "uninstall --purge-home");
    expect(uninstall).toEqual({ args: ["uninstall", "--purge-home"], stdin: JSON.stringify({ confirm: true }) });
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
  });

  it("can open setup when saved progress storage is unavailable", async () => {
    const read = vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("storage unavailable"); });
    try {
      const fresh = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: false, governed: false })) };
      renderWith(<Shell />, fakeCli({ status: { lines: [doc(fresh)] }, "status --summary": { lines: [doc(fresh)] }, ...overviewRoutes }));
      expect(await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    } finally {
      read.mockRestore();
    }
  });

  it("keeps recovered setup open when the previous completion checkpoint outlives removed hooks", async () => {
    let current = { ...STATUS, tools: STATUS.tools.map((tool) => ({ ...tool, selected: false, governed: false })) };
    const cli = fakeCli({
      status: () => ({ lines: [doc({ ...current })] }),
      ...overviewRoutes,
      "config set": ok(),
      "init --provider claude-code --standalone": () => {
        current = { ...current, tools: current.tools.map((tool) => ({ ...tool, selected: true, governed: true })) };
        return ok();
      },
    });
    renderWith(<Shell />, cli, setupPlatform(cli));
    await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" });
    expect(readOnboardingProgress()?.complete).toBe(true);
    expect(cli.calls).toEqual([]);
    await walkToProtection();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  });

  it("resumes interrupted uninstall after relaunch and completes every setup choice", async () => {
    markUninstallPending();
    const clean: StatusDoc = {
      ...STATUS,
      tools: STATUS.tools.map((tool) => ({ ...tool, selected: false, governed: false })),
      lanes: [], admin_pending: false,
      relay: { consent: "not_asked", available: true, active: false, providers: [] },
      analytics: { consent: "not_asked" },
    };
    let current: StatusDoc = { ...clean, admin_pending: true, analytics: { consent: "granted" } };
    const plan = "/Users/dev/.openbox/admin/retry.json";
    let adminDone = false;
    const cli = fakeCli({
      status: () => ({ lines: [doc({ ...current })] }),
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "config get": { lines: [doc({ values: [] })] },
      "config set": ok(),
      "uninstall --purge-home": () => {
        if (!adminDone) return { lines: [ev("step", { name: "system proxy", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })] };
        current = clean;
        return ok({ pending_admin: false });
      },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: () => { adminDone = true; return ok({ confirmed: true }); },
      "init --provider claude-code --standalone": () => {
        current = { ...clean, tools: clean.tools.map((tool) => ({ ...tool, selected: true, governed: true })) };
        return ok();
      },
      "analytics disable": () => { current = { ...current, analytics: { consent: "declined" } }; return ok(); },
    });
    const platform = setupPlatform(cli);
    platform.finishOnboarding = vi.fn<Platform["finishOnboarding"]>(async (request) => {
      current = { ...clean, tools: clean.tools.map((t) => ({ ...t, selected: request.providers.includes(t.provider), governed: request.providers.includes(t.provider) })), analytics: { consent: request.analytics ? "granted" : "declined" } };
      return { phase: "complete", message: "Verified", mode: request.mode };
    });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Retry Uninstall" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { name: "Set up OpenBox Catalyst" });
    expect(hasPendingUninstall()).toBe(false);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
    await walkToProtection();
    fireEvent.pointerDown(await screen.findByRole("combobox", { name: "Default model" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Claude Opus 5.5 · Claude Code" }));
    fireEvent.click(screen.getByRole("switch", { name: "Notifications" }));
    await waitFor(() => expect(setupButton("Protect My Agents").disabled).toBe(false));
    fireEvent.click(setupButton("Protect My Agents"));
    await finishFirstRun();
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(current.relay?.active).toBe(false);
    expect(current.analytics?.consent).toBe("declined");
    expect(cli.argsOf().filter((args) => args === "uninstall --purge-home")).toHaveLength(2);
  });

  it.each(["partial", "unavailable"])("opens the Windows uninstaller during %s setup without an early CLI read", async (scenario) => {
    clearOnboardingProgress();
    const cli = fakeCli({ "uninstall --purge-home": fail("cleanup_failed", "Cleanup needs attention") });
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) }, setupPrerequisites: vi.fn(async () => {
      if (scenario === "unavailable") throw new Error("Prerequisites unavailable");
      return { tools: STATUS.tools, checker_options: [] };
    }) });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Uninstall OpenBox…" }));
    expect(await screen.findByRole("heading", { name: "Remove OpenBox" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall…" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
    expect(platform.track).not.toHaveBeenCalled();
  });

  it("hands off Windows Settings uninstall and keeps the current view if the user cancels", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, ...overviewRoutes });
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Settings" }));
    fireEvent.click(await screen.findByRole("button", { name: "Uninstall…" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(screen.queryByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeNull();
    expect(cli.argsOf().some((verb) => verb.startsWith("uninstall"))).toBe(false);
  });

  it("opens the Windows remover when returning to an interrupted uninstall", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Retry Uninstall" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
  });
});

describe("Shell sidebar", () => {
  const routes = { status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, doctor: { lines: [doc({ findings: [] })] } };
  const SECTIONS = ["Overview", "Decisions", "Sessions", "Activity", "FinOps", "Resources", "Rules", "Protection", "Settings"];
  const sidebarOf = (nav: HTMLElement) => nav.closest<HTMLElement>('[data-slot="sidebar"]');
  /** Answers the shell's narrow-window query; every other media query (shadcn's mobile one included) stays false. */
  const windowWidth = (narrow: boolean) =>
    vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: narrow && query === "(max-width: 900px)",
      media: query,
      onchange: null,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      addListener: () => undefined,
      removeListener: () => undefined,
      dispatchEvent: () => false,
    }));

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
    vi.restoreAllMocks();
  });

  it("is a navigation landmark whose sections are named buttons, with the current one marked", async () => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    for (const name of SECTIONS) expect(within(nav).getByRole("button", { name })).toBeTruthy();
    const current = () => within(nav).getAllByRole("button").filter((b) => b.getAttribute("aria-current") === "page").map((b) => b.getAttribute("aria-label"));
    expect(current()).toEqual(["Overview"]);
    fireEvent.click(within(nav).getByRole("button", { name: "Rules" }));
    await waitFor(() => expect(current()).toEqual(["Rules"]));
  });

  it.each([false, true])("keeps upcoming Windows sections visible and inert, including shortcuts (rail %s)", async (rail) => {
    windowWidth(rail);
    const cli = fakeCli(routes);
    const upcoming = new Set(["resources", "storage", "vault"]);
    renderWith(<Shell />, cli, fakePlatform(cli, { strings: windowsStrings, upcoming }));
    const nav = within(await screen.findByRole("navigation", { name: "Sections" }));
    for (const [name, key] of [["Resources", "8"], ["Storage", "9"], ["Vault", "0"]] as const) {
      const button = nav.getByRole<HTMLButtonElement>("button", { name });
      expect(button.disabled).toBe(true);
      fireEvent.click(button);
      fireEvent.keyDown(window, { key, metaKey: true });
      expect(nav.getByRole("button", { name: "Overview" }).getAttribute("aria-current")).toBe("page");
    }
    expect(cli.calls.some(({ args }) => upcoming.has(args[0]!))).toBe(false);
    const trigger = nav.getByRole("group", { name: "Resources" });
    if (rail) fireEvent.focus(trigger);
    else fireEvent.pointerMove(trigger, { pointerType: "mouse" });
    expect((await screen.findByRole("tooltip")).textContent).toBe("Upcoming");
    fireEvent.click(nav.getByRole("button", { name: "Protection" }));
    expect(await screen.findByRole("tab", { name: "Scan" })).toBeTruthy();
  });

  it("keeps only Settings reachable while an uninstall is unfinished", async () => {
    markUninstallPending();
    const cli = fakeCli({
      ...routes,
      "config schema": { lines: [doc({ keys: [] })] },
      "config get": { lines: [doc({ values: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
    });
    renderWith(<Shell />, cli);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const disabled = SECTIONS.filter((name) => within(nav).getByRole<HTMLButtonElement>("button", { name }).disabled);
    expect(disabled).toEqual(SECTIONS.filter((name) => name !== "Settings"));
    expect(within(nav).getByRole("button", { name: "Settings" }).getAttribute("aria-current")).toBe("page");
  });

  it("tells assistive tech why Protection carries an indicator", async () => {
    const reason = { code: "relay.pending", severity: "attention", subject: "relay", summary: "Finish relay setup", action: { type: "navigate", destination: "protection" } };
    const status = { ...STATUS, health_reasons: [reason] };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(status)] }, "status --summary": { lines: [doc(status)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(within(nav).getByText("Protection needs attention: Finish relay setup")).toBeTruthy());
    expect(within(nav).getByRole("button", { name: "Protection", description: "Protection needs attention: Finish relay setup" })).toBeTruthy();
  });

  it("counts the decisions waiting beside Decisions, and dots Protection while an agent's hooks still have to move", async () => {
    const review = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" }] };
    const waitingDecisions = { ...attention, total_groups: 1, total_items: 3 };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(review)] }, "status --summary": { lines: [doc(review)] }, attention: { lines: [doc(waitingDecisions)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const decisions = within(nav).getByRole("button", { name: "Decisions" }).closest("li")!;
    await waitFor(() => expect(decisions.querySelector('[data-slot="sidebar-menu-badge"]')?.textContent).toBe("3"));
    expect(within(nav).getByRole("button", { name: "Protection", description: "Codex Needs Attention" })).toBeTruthy();
  });

  it("dots Protection with the warn indicator while OpenBox is paused, ahead of agents whose hooks still have to move", async () => {
    const paused = { ...STATUS, protection_lifecycle: "paused", health: "paused", tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" }] };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(paused)] }, "status --summary": { lines: [doc(paused)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const protection = await within(nav).findByRole("button", { name: "Protection", description: "OpenBox is paused. Resume it in Settings." });
    const dot = protection.closest("li")!.querySelector('[data-slot="sidebar-menu-badge"] [aria-hidden="true"]');
    expect(dot?.className).toContain("bg-dot-warning");
  });

  it("shows the full sidebar in a wide window and an 80px icon rail in a narrow one", async () => {
    windowWidth(false);
    const wide = renderWith(<Shell />, fakeCli(routes));
    const wideNav = await screen.findByRole("navigation", { name: "Sections" });
    expect(sidebarOf(wideNav)?.hasAttribute("data-rail")).toBe(false);
    expect(screen.getByRole("button", { name: "Hide Sidebar" })).toBeTruthy();
    wide.unmount();

    windowWidth(true);
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(sidebarOf(nav)?.hasAttribute("data-rail")).toBe(true);
    expect(sidebarOf(nav)?.getAttribute("class")?.split(/\s+/)).toContain("w-20");
    // Labels, group labels and Hide Sidebar go; every place keeps its name and a tooltip.
    expect(nav.querySelectorAll('[data-slot="sidebar-group-label"]')).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Hide Sidebar" })).toBeNull();
    for (const name of SECTIONS) expect(within(nav).getByRole("button", { name })).toBeTruthy();
    fireEvent.focus(within(nav).getByRole("button", { name: "Rules" }));
    expect((await screen.findByRole("tooltip")).textContent).toBe("Rules");
  });

  it("hides and shows the sidebar with its own button, Show Sidebar and ⌃⌘S", async () => {
    windowWidth(false);
    renderWith(<Shell />, fakeCli(routes));
    await screen.findByRole("navigation", { name: "Sections" });
    fireEvent.click(screen.getByRole("button", { name: "Hide Sidebar" }));
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show Sidebar" }));
    expect(screen.getByRole("navigation", { name: "Sections" })).toBeTruthy();
    fireEvent.keyDown(window, { key: "s", metaKey: true, ctrlKey: true });
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    fireEvent.keyDown(window, { key: "s", metaKey: true, ctrlKey: true });
    expect(screen.getByRole("navigation", { name: "Sections" })).toBeTruthy();
  });

  it("gives ⌘B and Ctrl+B nothing to do, and leaves their default to a text field", async () => {
    windowWidth(false);
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const field = document.createElement("input");
    document.body.append(field);
    try {
      for (const modifier of [{ metaKey: true }, { ctrlKey: true }]) {
        // fireEvent returns false when a listener cancelled the default action.
        expect(fireEvent.keyDown(field, { key: "b", ...modifier })).toBe(true);
        fireEvent.keyDown(window, { key: "b", ...modifier });
        expect(sidebarOf(nav)?.isConnected).toBe(true);
        expect(sidebarOf(nav)?.hasAttribute("data-rail")).toBe(false);
      }
    } finally {
      field.remove();
    }
  });
});

describe("Shell menu", () => {
  const routes = { status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, doctor: { lines: [doc({ findings: [] })] } };

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
    vi.restoreAllMocks();
  });

  async function open(over: Parameters<typeof fakeCli>[0] = {}) {
    const menu = nativeMenu();
    const cli = fakeCli({ ...routes, ...over });
    const platform = fakePlatform(cli, { menu: menu.bridge });
    renderWith(<Shell />, cli, platform);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    return { ...menu, cli, platform, nav };
  }

  const current = (nav: HTMLElement) => within(nav).getAllByRole("button").filter((b) => b.getAttribute("aria-current") === "page").map((b) => b.getAttribute("aria-label"));

  it("listens for the menu before telling it anything, then tells it the window's state once at load", async () => {
    const { order, states } = await open();
    expect(order.slice(0, 2)).toEqual(["listen", "setState"]);
    // Overview has read its data by then, so its page tour has something to show.
    expect(states[0]).toEqual({ section: "overview", sessionOpen: false, sessionReleased: false, sidebarHidden: false, finopsColumns: [] });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
    expect(states).toHaveLength(1);
  });

  it("goes to the section a View item names and tells the menu which one is checked", async () => {
    const { send, nav, states } = await open();
    send("section:activity");
    expect(await screen.findByRole("heading", { name: "Activity" })).toBeTruthy();
    expect(current(nav)).toEqual(["Activity"]);
    await waitFor(() => expect(states.at(-1)?.section).toBe("activity"));
    send("settings");
    await waitFor(() => expect(current(nav)).toEqual(["Settings"]));
    await waitFor(() => expect(states.at(-1)?.section).toBe("settings"));
  });

  it("hides the sidebar from View and tells the menu to offer Show Sidebar", async () => {
    const { send, states } = await open();
    send("toggle-sidebar");
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    await waitFor(() => expect(states.at(-1)?.sidebarHidden).toBe(true));
    // While the menu exists, the keyboard is the menu's: the window does not answer its shortcuts too.
    fireEvent.keyDown(window, { key: "s", metaKey: true, ctrlKey: true });
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  });

  it("opens About OpenBox with the version, Software Update without starting a check, and Send Feedback", async () => {
    const { send, platform } = await open();
    send("about");
    const about = await screen.findByRole("dialog", { name: "About OpenBox" });
    expect(within(about).getByText("Version 1.0.0")).toBeTruthy();
    fireEvent.click(within(about).getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "About OpenBox" })).toBeNull());

    send("updates");
    const update = await screen.findByRole("dialog", { name: "Software Update" });
    expect(within(update).getByRole("heading", { name: "Checking for updates…" })).toBeTruthy();
    expect(platform.updateChoose).not.toHaveBeenCalled();
    fireEvent.click(within(update).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Software Update" })).toBeNull());

    send("feedback");
    expect(await screen.findByRole("dialog", { name: "Send Feedback" })).toBeTruthy();
  });

  it("attaches a new shortcut capture to an already open draft", async () => {
    const { send, platform } = await open();
    const url = "data:image/png;base64,QUJD";
    await send("feedback");
    fireEvent.change(await screen.findByLabelText("Feedback"), { target: { value: "Keep my draft" } });
    vi.mocked(platform.takeFeedbackCapture).mockResolvedValueOnce(url);
    await send("feedback");
    expect((await screen.findByRole("img", { name: "Your capture" })).getAttribute("src")).toBe(url);
    expect((screen.getByLabelText("Feedback") as HTMLTextAreaElement).value).toBe("Keep my draft");
  });

  it("focuses the screen's search field on Find", async () => {
    const { send } = await open();
    const field = document.createElement("input");
    field.setAttribute("data-search", "");
    screen.getByRole("main").append(field);
    send("find");
    expect(document.activeElement).toBe(field);
  });

  it("re-reads the current screen on Refresh", async () => {
    const { send, cli } = await open();
    await screen.findByRole("heading", { name: "Overview" });
    const reads = () => cli.argsOf().filter((args) => args === "session list --state needs-you").length;
    await waitFor(() => expect(reads()).toBeGreaterThan(0));
    const before = reads();
    send("refresh");
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
  });

  it("keeps an unsaved Settings change on Refresh while it reads the settings again", async () => {
    const bool = (key: string) => ({ key, scope: "tool", type: "bool", applies: "immediate", advanced: false });
    const value = (key: string, v: unknown) => ({ key, value: v, source: "default", read_only: false });
    const { send, cli } = await open({
      "config schema": { lines: [doc({ keys: [bool("content_capture"), bool("findings"), bool("telemetry")] })] },
      "safety show": golden("safety__show.json.golden"),
      "config get --provider codex": { lines: [doc({ provider: "codex", env_visibility: "app_only", checker_options: [], values: [value("content_capture", false), value("findings", true), value("telemetry", true)] })] },
    });
    send("settings");
    fireEvent.click(await screen.findByRole("tab", { name: "Codex" }));
    fireEvent.click(await screen.findByRole("switch", { name: "Capture prompts and command text" }));
    const saveBar = () => screen.queryByRole("region", { name: "Unsaved changes" });
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    const reads = () => cli.argsOf().filter((args) => args === "config get --provider codex").length;
    const before = reads();
    send("refresh");
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Capture prompts and command text" }).getAttribute("aria-checked")).toBe("true");
  });

  it("keeps an open Add Rule and its text on Refresh while it reads the rules again", async () => {
    const repo = "/r/api";
    const { send, cli } = await open({
      "session list --all": sessionList([{ ...entry, project_root: repo }]),
      [`rules show --local --repo ${repo}`]: { lines: [doc({ mode: "standalone", repo, agent_id: "", files: [], rules: [], suppressions: [] })] },
      "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] },
      [`git-hooks status --repo ${repo}`]: { lines: [doc({ repository: repo, hooks_dir: `${repo}/.git/hooks`, ready: false, can_install: true, hooks: [] })] },
    });
    send("new-rule");
    const dialog = await screen.findByRole("dialog", { name: "Add Rule" });
    fireEvent.change(within(dialog).getByLabelText("Rule"), { target: { value: "Never touch the billing tables" } });
    const reads = () => cli.argsOf().filter((args) => args === `rules show --local --repo ${repo}`).length;
    const before = reads();
    send("refresh");
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    expect(screen.getByRole("dialog", { name: "Add Rule" })).toBe(dialog);
    expect((within(dialog).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe("Never touch the billing tables");
  });

  it("acts once on a menu id that arrives while the window is still reading its status", async () => {
    const menu = nativeMenu();
    const cli = fakeCli(routes);
    const release = cli.hold("status --summary");
    const platform = fakePlatform(cli, { menu: menu.bridge });
    renderWith(<Shell />, cli, platform);
    await waitFor(() => expect(menu.order).toEqual(["listen", "setState"]));
    // Native replays an id chosen while the window was closed right after the first state.
    menu.send("section:attention");
    await act(async () => release());
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(current(nav)).toEqual(["Decisions"]));
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    await waitFor(() => expect(current(nav)).toEqual(["Overview"]));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
    expect(current(nav)).toEqual(["Overview"]);
    const shown = vi.mocked(platform.track).mock.calls.filter(([event, props]) => event === "screen_viewed" && props?.screen === "attention");
    expect(shown).toHaveLength(1);
  });

  it("opens Rules for New Rule… and Choose Repository…, from any section", async () => {
    const { send, nav } = await open();
    send("new-rule");
    await waitFor(() => expect(current(nav)).toEqual(["Rules"]));
    send("section:overview");
    await waitFor(() => expect(current(nav)).toEqual(["Overview"]));
    send("choose-repository");
    await waitFor(() => expect(current(nav)).toEqual(["Rules"]));
  });

  it("tells the menu a session page is open, so it adds the Session menu", async () => {
    const SESSION = `sref1_${"b".repeat(64)}`;
    const row = { ...entry, session_ref: SESSION };
    const { nav, states } = await open({
      "session list": sessionList([row]),
      [`session show --session-ref ${SESSION}`]: { lines: [doc({ ...row, prompt_revision: 1, constraints: [], drift: { status: "active", segment: 1, files_in_segment: 1, confirmations: 0, questions: [] } })] },
      "config get --provider codex": { lines: [doc({ provider: "codex", values: [] })] },
    });
    fireEvent.click(within(nav).getByRole("button", { name: "Sessions" }));
    fireEvent.click(await within(screen.getByRole("main")).findByText("Fix login"));
    await waitFor(() => expect(states.at(-1)).toEqual(expect.objectContaining({ section: "sessions", sessionOpen: true })));
  });
});

describe("Shell without the native menu", () => {
  const routes = { status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, doctor: { lines: [doc({ findings: [] })] } };

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
  });

  it("answers the menu's shortcuts from the keyboard, so a browser or the replay page can be driven", async () => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const current = () => within(nav).getAllByRole("button").filter((b) => b.getAttribute("aria-current") === "page").map((b) => b.getAttribute("aria-label"));
    expect(fireEvent.keyDown(window, { key: "2", metaKey: true })).toBe(false);
    await waitFor(() => expect(current()).toEqual(["Decisions"]));
    fireEvent.keyDown(window, { key: ",", metaKey: true });
    await waitFor(() => expect(current()).toEqual(["Settings"]));
    fireEvent.keyDown(window, { key: "1", metaKey: true });
    await waitFor(() => expect(current()).toEqual(["Overview"]));
    // Keys the menu does not own keep their default.
    expect(fireEvent.keyDown(window, { key: "c", metaKey: true })).toBe(true);
  });
});

describe("Shell tours", () => {
  const routes = { status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, doctor: { lines: [doc({ findings: [] })] } };
  const sessionShow = { lines: [doc({ ...entry, prompt_revision: 1, constraints: [], drift: { status: "active", segment: 1, files_in_segment: 1, confirmations: 0, questions: [] } })] };
  const sessionRoutes = { ...routes, "session list": sessionList([entry]), [`session show --session-ref ${SESSION_REF}`]: sessionShow };
  const OVERVIEW = [GETTING_STARTED_TARGET, sidebarTarget("sessions"), sidebarTarget("attention"), HELP_TARGET];
  const SESSION = ["session-goal", "session-tabs-timeline", "session-timeline", undefined, HELP_TARGET];
  /** Overview's own tour: its header, today's numbers, Getting Started, Sessions and where the tours are. */
  const OVERVIEW_PAGE = ["page-overview", "overview-metrics", GETTING_STARTED_TARGET, sidebarTarget("sessions"), HELP_TARGET];
  /** Lets every pending read and effect settle, so "nothing started" is not just "not started yet". */
  const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
  const go = (nav: HTMLElement, name: string) => fireEvent.click(within(nav).getByRole("button", { name }));
  const currentPage = (nav: HTMLElement) => within(nav).getAllByRole("button").find((b) => b.getAttribute("aria-current") === "page")?.getAttribute("aria-label");
  /** Opens the sidebar's ? menu and returns its items' names. */
  const helpItems = async (nav: HTMLElement) => {
    fireEvent.pointerDown(within(nav).getByRole("button", { name: "Help" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    return (await screen.findAllByRole("menuitem")).map((item) => item.textContent);
  };
  /** Chooses `item` from the sidebar's ? menu. */
  const fromHelp = async (nav: HTMLElement, item: string) => {
    fireEvent.pointerDown(within(nav).getByRole("button", { name: "Help" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: item }));
  };

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
    tours.started.length = 0;
  });

  it("starts no tour by itself on a Mac set up before the onboarding", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await settle();
    go(nav, "Sessions");
    expect(await screen.findByText("Fix login")).toBeTruthy();
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("finishes setup into Overview, Getting Started and the short first-run tour over this Mac's own page", async () => {
    clearOnboardingProgress();
    renderSetupDone(fakeCli(routes));
    expect(await screen.findByRole("heading", { name: "Ready to protect your agents" })).toBeTruthy();
    await waitFor(() => expect(setupButton("Protect My Agents").disabled).toBe(false));
    // The footer is the way back and the way on, nothing else.
    expect(within(screen.getByRole("contentinfo")).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back", "Protect My Agents"]);
    fireEvent.click(setupButton("Protect My Agents"));
    await finishFirstRun();
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(currentPage(nav)).toBe("Overview");
    expect(await screen.findByRole("region", { name: "Getting Started" })).toBeTruthy();
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(OVERVIEW);
    await settle();
    expect(tours.started).toHaveLength(1);
    act(() => tours.started[0]!.onClose("close"));
  });

  it("offers Tour This Page and Show Onboarding on every page", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await helpItems(nav)).toEqual(["Tour This Page", "Show Onboarding"]);
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    expect(await helpItems(nav)).toEqual(["Tour This Page", "Show Onboarding"]);
  });

  it("Tour This Page on Overview runs Overview's own tour, over this Mac's page", async () => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(OVERVIEW_PAGE);
    // Over this Mac's own page: it never opens another.
    act(() => tours.started[0]!.navigate?.("attention"));
    expect(currentPage(nav)).toBe("Overview");
  });

  it("Tour This Page on a session's page runs the first-session tour there, choosing its tabs, and marks it done when finished", async () => {
    const { platform } = renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Sessions");
    fireEvent.click(await screen.findByText("Fix login"));
    expect(await screen.findByRole("tab", { name: "Goal & Rules" })).toBeTruthy();
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(SESSION);
    expect(tours.started[0]!.showView).toBeTypeOf("function");
    act(() => tours.started[0]!.onClose("done"));
    expect(readGettingStarted().sessionTour).toBe("done");
    expect(platform.track).toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "first" });
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(2));
    // The real tour moves focus into its popover and restores it to Help after Escape.
    const help = within(nav).getByRole("button", { name: "Help" });
    help.blur();
    act(() => tours.started[1]!.onClose("escape"));
    await waitFor(() => expect(document.activeElement).toBe(help));
    expect(platform.track).not.toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "replay" });
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(3));
    act(() => tours.started[2]!.onClose("done"));
    expect(platform.track).toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "replay" });
    expect(vi.mocked(platform.track).mock.calls.filter(([name]) => name === "tutorial_begin")).toHaveLength(3);
    expect(vi.mocked(platform.track).mock.calls.filter(([name]) => name === "tutorial_complete")).toHaveLength(2);
  });

  /** Past Show Onboarding's opening screens, into its tours; the window and its sidebar come back. */
  const showMeAround = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "Show Me Around" }));
    return screen.findByRole("navigation", { name: "Sections" });
  };

  it("Show Onboarding opens its Welcome screen again, with nothing to install, and Close goes back with ? focused", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Show Onboarding");
    expect(await screen.findByRole("heading", { name: "Welcome to OpenBox" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Protect My Agents" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Get Started" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    const back = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(document.activeElement).toBe(within(back).getByRole("button", { name: "Help" })));
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("Escape closes Show Onboarding's screens without a tour", async () => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Show Onboarding");
    await screen.findByRole("heading", { name: "Welcome to OpenBox" });
    fireEvent.keyDown(window, { key: "Escape" });
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("Show Onboarding replays the onboarding: Welcome, then the short first-run tour over Overview, and every page's own tour shows again", async () => {
    updateGettingStarted({ started: true, toured: ["rules", "vault"] });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    let nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Show Onboarding");
    nav = await showMeAround();
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(currentPage(nav)).toBe("Overview");
    expect(tours.started[0]!.targets).toEqual(OVERVIEW);
    expect(readGettingStarted().toured).toEqual([]);
    act(() => tours.started[0]!.onClose("done"));
    // Rules' own tour shows again, the next time the person opens it.
    go(nav, "Rules");
    await waitFor(() => expect(tours.started).toHaveLength(2));
    expect(tours.started[1]!.targets[0]).toBe("page-rules");
  });

  it("shows a page's own tour by itself the first time the person opens it, once, however it ends", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await settle();
    // Not on Overview, whose first visit has the first-run tour after setup.
    expect(tours.started).toHaveLength(0);
    go(nav, "Rules");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets[0]).toBe("page-rules");
    expect(tours.started[0]!.showView).toBeTypeOf("function");
    expect(readGettingStarted().toured).toEqual(["rules"]);
    act(() => tours.started[0]!.onClose("close"));
    go(nav, "Vault");
    await waitFor(() => expect(tours.started).toHaveLength(2));
    expect(tours.started[1]!.targets[0]).toBe("page-vault");
    act(() => tours.started[1]!.onClose("escape"));
    // Back on a page already toured: no tour.
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    await settle();
    expect(tours.started).toHaveLength(2);
    // Tour This Page still takes it again.
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(3));
    expect(tours.started[2]!.targets[0]).toBe("page-rules");
  });

  it("ends a page's own tour when the person opens another page, which then shows its own", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Settings");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    go(nav, "Protection");
    await waitFor(() => expect(tours.started[0]!.stop).toHaveBeenCalledOnce());
    await waitFor(() => expect(tours.started).toHaveLength(2));
    expect(tours.started[1]!.targets[0]).toBe("page-protection");
    expect(readGettingStarted().toured).toEqual(["settings", "protection"]);
  });

  it("follows the person's clicks within a page's own tour, into what they open there", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Sessions");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    fireEvent.click(await screen.findByText("Fix login"));
    expect(await screen.findByRole("tab", { name: "Goal & Rules" })).toBeTruthy();
    await settle();
    expect(tours.started[0]!.stop).not.toHaveBeenCalled();
    expect(tours.started).toHaveLength(1);
  });

  it("holds a page's own tour while a window of the app's is open", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    const menu = { states: [] as MenuState[], deliver: (_id: string) => undefined as void };
    const bridge: MenuBridge = {
      listen: vi.fn(async (onCommand: (id: string) => void) => { menu.deliver = onCommand; return () => undefined; }),
      setState: vi.fn(async (state: MenuState) => { menu.states.push(state); }),
    };
    const cli = fakeCli(sessionRoutes);
    renderWith(<Shell />, cli, fakePlatform(cli, { menu: bridge }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    act(() => menu.deliver("about"));
    await screen.findByRole("dialog", { name: /About OpenBox/ });
    act(() => menu.deliver("section:rules"));
    await waitFor(() => expect(menu.states.at(-1)?.section).toBe("rules"));
    await settle();
    expect(tours.started).toHaveLength(0);
    expect(nav).toBeTruthy();
  });

  it.each(["escape", "close", "overlay"] as const)("gives focus back to ? when a tour started from it ends with %s", async (reason) => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const help = within(nav).getByRole("button", { name: "Help" });
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    (document.activeElement as HTMLElement | null)?.blur();
    act(() => tours.started[0]!.onClose(reason));
    await waitFor(() => expect(document.activeElement).toBe(help));
  });

  it("ends a session's tour when the person leaves the session, and then takes no focus", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const help = within(nav).getByRole("button", { name: "Help" });
    go(nav, "Sessions");
    fireEvent.click(await screen.findByText("Fix login"));
    expect(await screen.findByRole("tab", { name: "Goal & Rules" })).toBeTruthy();
    await fromHelp(nav, "Tour This Page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    (document.activeElement as HTMLElement | null)?.blur();
    go(nav, "Protection");
    await waitFor(() => expect(tours.started[0]!.stop).toHaveBeenCalledOnce());
    await settle();
    expect(document.activeElement).not.toBe(help);
  });

  it("counts the page as loading for the tour only while its page-level placeholder shows, not a card's own", () => {
    const loading = `<div data-slot="loading" role="status"></div>`;
    document.body.innerHTML = `<div data-slot="window-content"><div data-slot="card">${loading}</div></div>`;
    expect(pageLoading()).toBe(false);
    document.body.innerHTML = `<div data-slot="window-content">${loading}</div>`;
    expect(pageLoading()).toBe(true);
    // A placeholder outside the page's content (a sheet, a dialog) is not the page's.
    document.body.innerHTML = `<div data-slot="window-content"></div>${loading}`;
    expect(pageLoading()).toBe(false);
  });

  it("keeps incomplete native setup out of the window and its tours", async () => {
    clearOnboardingProgress();
    const cli = fakeCli(routes);
    const platform = setupPlatform(cli);
    platform.setupStatus = vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "Restoration is incomplete." }));
    renderWith(<Shell setupStep="done" />, cli, platform);
    expect(await screen.findByRole("heading", { name: "Setup needs recovery" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(readOnboardingProgress()).toBeNull();
    expect(tours.started).toHaveLength(0);
  });

  describe("from the app menu", () => {
    function nativeMenu() {
      const states: MenuState[] = [];
      let deliver: (id: string) => void = () => undefined;
      const bridge: MenuBridge = {
        listen: vi.fn(async (onCommand: (id: string) => void) => {
          deliver = onCommand;
          return () => undefined;
        }),
        setState: vi.fn(async (state: MenuState) => {
          states.push(state);
        }),
      };
      return { bridge, states, send: (id: string) => act(() => deliver(id)) };
    }
    async function open(over: Parameters<typeof fakeCli>[0] = {}, wait: () => Promise<unknown> = () => screen.findByRole("navigation", { name: "Sections" })) {
      const menu = nativeMenu();
      const cli = fakeCli({ ...routes, ...over });
      renderWith(<Shell />, cli, fakePlatform(cli, { menu: menu.bridge }));
      await wait();
      await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
      return menu;
    }

    it("Tour This Page tours whichever page is shown", async () => {
      const { send } = await open();
      const nav = screen.getByRole("navigation", { name: "Sections" });
      go(nav, "Rules");
      await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
      await send("tour:page");
      await waitFor(() => expect(tours.started).toHaveLength(1));
      expect(tours.started[0]!.targets[0]).toBe("page-rules");
      expect(tours.started[0]!.showView).toBeTypeOf("function");
    });

    it("holds back an update offer that arrives on its own during a tour, without ending it, and shows it once the tour ends", async () => {
      const menu = nativeMenu();
      let offer: (phase: UpdatePhase) => void = () => undefined;
      const cli = fakeCli(routes);
      renderWith(<Shell />, cli, fakePlatform(cli, { menu: menu.bridge, onUpdatePhase: vi.fn((listener: (phase: UpdatePhase) => void) => { offer = listener; return () => undefined; }) }));
      await screen.findByRole("navigation", { name: "Sections" });
      await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
      await menu.send("tour:product");
      fireEvent.click(await screen.findByRole("button", { name: "Show Me Around" }));
      await waitFor(() => expect(tours.started).toHaveLength(1));
      act(() => offer({ phase: "available", current: "1.0.0", version: "1.1.0" }));
      await settle();
      expect(screen.queryByText("A new version of OpenBox is available!")).toBeNull();
      expect(tours.started[0]!.stop).not.toHaveBeenCalled();
      act(() => tours.started[0]!.onClose("close"));
      expect(await screen.findByText("A new version of OpenBox is available!")).toBeTruthy();
    });

    it.each([["about", "About OpenBox"], ["feedback", "Send Feedback"]] as const)("ends a running tour before opening %s chosen from the app menu, then opens it", async (id, name) => {
      const { send } = await open();
      await send("tour:product");
      fireEvent.click(await screen.findByRole("button", { name: "Show Me Around" }));
      await waitFor(() => expect(tours.started).toHaveLength(1));
      await send(id);
      await waitFor(() => expect(tours.started[0]!.stop).toHaveBeenCalledOnce());
      expect(await screen.findByRole("dialog", { name: new RegExp(name) })).toBeTruthy();
    });

    it("leaves focus where it is when a tour from the app menu ends", async () => {
      const { send } = await open();
      await send("tour:page");
      await waitFor(() => expect(tours.started).toHaveLength(1));
      const before = document.activeElement;
      act(() => tours.started[0]!.onClose("close"));
      await settle();
      expect(document.activeElement).toBe(before);
    });

    it("Show Onboarding brings a hidden sidebar back for the tour to point at", async () => {
      const { send } = await open();
      await send("toggle-sidebar");
      expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
      await send("tour:product");
      fireEvent.click(await screen.findByRole("button", { name: "Show Me Around" }));
      expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
      await waitFor(() => expect(tours.started).toHaveLength(1));
    });

    it("drops both tour ids while setup shows", async () => {
      clearOnboardingProgress();
      const fresh = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: false, governed: false })) };
      const { send } = await open({ status: { lines: [doc(fresh)] }, "status --summary": { lines: [doc(fresh)] } }, () => screen.findByRole("heading", { name: "Set up OpenBox Catalyst" }));
      await send("tour:product");
      await send("tour:page");
      await settle();
      expect(tours.started).toHaveLength(0);
      expect(screen.getByRole("heading", { name: "Set up OpenBox Catalyst" })).toBeTruthy();
    });
  });
});

describe("Shell first five minutes", () => {
  const sessionShow = { lines: [doc({ ...entry, prompt_revision: 1, constraints: [], drift: { status: "active", segment: 1, files_in_segment: 1, confirmations: 0, questions: [] } })] };
  const routes = {
    status: { lines: [doc(STATUS)] },
    "status --summary": { lines: [doc(STATUS)] },
    ...overviewRoutes,
    "session list": sessionList([entry]),
    [`session show --session-ref ${SESSION_REF}`]: sessionShow,
    doctor: { lines: [doc({ findings: [] })] },
  };
  const offer = () => screen.findByRole("region", { name: "Your first session" });

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
    tours.started.length = 0;
  });

  it("offers the first-session tour once a session shows up after setup, and Show Me tours that session over its own page", async () => {
    updateGettingStarted({ started: true });
    const { platform } = renderWith(<Shell />, fakeCli(routes));
    const card = await offer();
    expect(vi.mocked(platform.track).mock.calls.filter(([name]) => name === "tutorial_offered")).toEqual([["tutorial_offered"]]);
    expect(within(card).getByText("Fix login")).toBeTruthy();
    fireEvent.click(within(card).getByRole("button", { name: "Show Me" }));
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(["session-goal", "session-tabs-timeline", "session-timeline", undefined, HELP_TARGET]);
    // Over the person's own session: the tour chooses its tabs itself and opens no other page.
    expect(tours.started[0]!.showView).toBeTypeOf("function");
    expect(screen.queryByText("Example Data")).toBeNull();
    // Asked to open its place (its first control not drawn yet), it stays on the session's page.
    act(() => tours.started[0]!.navigate?.("session"));
    expect(await screen.findByRole("tab", { name: "Goal & Rules" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
    expect(readGettingStarted().sessionTour).toBe("offered");
    expect(platform.track).toHaveBeenCalledWith("tutorial_begin", { entry_point: "offer" });
    expect(platform.track).not.toHaveBeenCalledWith("tutorial_complete", expect.anything());
    act(() => tours.started[0]!.onClose("done"));
    expect(readGettingStarted().sessionTour).toBe("done");
    expect(platform.track).toHaveBeenCalledWith("tutorial_complete", { entry_point: "offer", run: "first" });
  });

  it("keeps the tour for later from Getting Started once the offer is put off, and never offers it again", async () => {
    updateGettingStarted({ started: true });
    const { unmount } = renderWith(<Shell />, fakeCli(routes));
    fireEvent.click(within(await offer()).getByRole("button", { name: "Later" }));
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
    expect(readGettingStarted().sessionTour).toBe("offered");
    const card = await screen.findByRole("region", { name: "Getting Started" });
    expect(within(card).getByText("2 of 4")).toBeTruthy();
    unmount();
    renderWith(<Shell />, fakeCli(routes));
    const again = await screen.findByRole("region", { name: "Getting Started" });
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
    // Closed before its end, the tour stays to do.
    fireEvent.click(within(again).getByRole("button", { name: "Show Me" }));
    await waitFor(() => expect(tours.started).toHaveLength(1));
    act(() => tours.started[0]!.onClose("close"));
    expect(readGettingStarted().sessionTour).toBe("offered");
  });

  it("shows neither Getting Started nor the offer on a Mac set up before them", async () => {
    renderWith(<Shell />, fakeCli(routes));
    await screen.findByRole("navigation", { name: "Sections" });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(screen.queryByRole("region", { name: "Getting Started" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
  });

  it("hides Getting Started for good with Hide, and opens Protection's scan from it", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(routes));
    const card = await screen.findByRole("region", { name: "Getting Started" });
    fireEvent.click(within(card).getByRole("button", { name: "Scan" }));
    expect(readGettingStarted().scanned).toBe(true);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(within(nav).getAllByRole("button").find((b) => b.getAttribute("aria-current") === "page")?.getAttribute("aria-label")).toBe("Protection"));
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(within(await screen.findByRole("region", { name: "Getting Started" })).getByRole("button", { name: "Hide" }));
    expect(screen.queryByRole("region", { name: "Getting Started" })).toBeNull();
    expect(readGettingStarted().dismissed).toBe(true);
  });

  it("shows a BETA badge in the sidebar of a private beta build only", async () => {
    const { unmount } = renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(within(nav.parentElement!).queryByText("BETA")).toBeNull();
    unmount();
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    onTestFinished(() => { vi.unstubAllEnvs(); });
    renderWith(<Shell />, fakeCli(routes));
    expect(await screen.findByText("BETA")).toBeTruthy();
  });
});
