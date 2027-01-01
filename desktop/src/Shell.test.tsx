// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import Shell, { needsSetup, pageLoading, setupModeOf, teamSuggestionsAllowed } from "./Shell";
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

/** Presses a sidebar entry by name: every page is listed in the sidebar's three groups or at its foot. */
function pressSidebar(nav: HTMLElement, name: string) {
  fireEvent.click(within(nav).getByRole("button", { name }));
}
/** The sidebar's entries, in order: the three groups, then the foot. */
const SIDEBAR = ["Overview", "Decisions", "Workspace", "Activity", "Costs", "Rules", "Agents", "Upgrade to the Team plan", "Help", "Settings"];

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
/** Setup's first screen, Choose agents. */
const SETUP = "Choose your agents";
/** Setup's first screen with Claude Code chosen (agents ready to use are ticked by default) and Turn on Catalyst ready. */
async function walkToProtection() {
  await screen.findByRole("heading", { name: SETUP });
  expect((await screen.findByRole("checkbox", { name: "Use with Claude Code" })).getAttribute("aria-checked")).toBe("true");
  expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
  await waitFor(() => expect(setupButton("Turn on Catalyst").disabled).toBe(false));
}
/** Past Turn on Catalyst: Allow background checks, Continue, Catalyst is activated, then Go to Overview. */
async function finishFirstRun() {
  await screen.findByRole("heading", { name: "Allow background checks?" });
  await waitFor(() => expect(setupButton("Continue").disabled).toBe(false));
  fireEvent.click(setupButton("Continue"));
  await screen.findByRole("heading", { name: "Catalyst is activated" });
  fireEvent.click(setupButton("Go to Overview"));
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
  fireEvent.click(await screen.findByRole("button", { name: "Restore backup" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Choose backup…" }));
  fireEvent.change(await dialog.findByLabelText("Backup passphrase"), { target: { value: "backup fixture" } });
  fireEvent.click(dialog.getByRole("button", { name: "Review backup" }));
  fireEvent.click(await dialog.findByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(dialog.getByRole("button", { name: "Restore data" }));
}

describe("Shell", () => {
  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    markOnboardingComplete("standalone");
  });

  it("starts the setup wizard when no agent is protected yet", async () => {
    clearOnboardingProgress();
    const fresh = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: false, governed: false })) };
    renderWith(<Shell />, fakeCli({ status: { lines: [doc(fresh)] }, "status --summary": { lines: [doc(fresh)] }, ...overviewRoutes }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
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
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restore backup" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Export backup" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Settings…" })).toBeNull();
    expect(setupButton("Turn on Catalyst")).toBeTruthy();
    if (failed) await screen.findByText("Tool discovery failed");
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    menu.send("settings");
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restore backup" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Export backup" })).toBeTruthy();
    expect(screen.queryByText(/SQLite snapshot/i)).toBeNull();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    else await screen.findByRole("heading", { name: SETUP });
    await waitFor(() => expect(menu.states.length).toBeGreaterThan(0));
    menu.send("settings");
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    const release = cli.hold("session list");
    await restoreFromGeneral();
    expect(await screen.findByText("Loading your restored data…")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Overview" })).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
    await act(async () => release());
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(await screen.findByText("Restored fixture")).toBeTruthy();
    expect(screen.queryByText("Fix login")).toBeNull();
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    expect(apply).toHaveBeenCalledOnce();
    expect(!!screen.queryByRole("button", { name: "Connect agents…" })).toBe(!configured);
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
    expect(await screen.findByText("Couldn’t load your restored data")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry loading" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(await screen.findByText("Restored fixture")).toBeTruthy();
    const connect = screen.getByRole("button", { name: "Connect agents…" });
    fireEvent.click(connect);
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Back" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    const sections = within(screen.getByRole("navigation", { name: "Sections" }));
    pressSidebar(screen.getByRole("navigation", { name: "Sections" }), "Rules");
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/api"));
    expect(screen.queryByRole("button", { name: "Add rule" })).toBeNull();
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

  it("keeps consent out of setup and sets a fresh restored device up in Personal, asking nothing about an organization", async () => {
    clearOnboardingProgress();
    const device = { ...STATUS, mode: "cloud", analytics: { consent: "not_asked" }, tools: [] };
    const cli = fakeCli({ ...overviewRoutes, status: { lines: [doc(device)] }, "session list": sessionList([restoredSession]) });
    renderWith(<Shell />, cli, fakePlatform(cli, {
      backupTransfer: backupTransfer({ status: vi.fn().mockResolvedValue({ historyAvailable: true, recoveryRequired: false }) }),
      setupPrerequisites: vi.fn().mockResolvedValue({ tools: [], checker_options: [], mode: "cloud", setup_complete: false }),
    }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(screen.queryByText("Share app analytics to help improve Catalyst?")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Connect agents…" }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
    // Personal, with no question about an organization: teams connect from Settings.
    expect(screen.queryByRole("radio", { name: /Organization|Just Me/ })).toBeNull();
    expect(screen.queryByLabelText("Organization ID")).toBeNull();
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
    fireEvent.click(await screen.findByRole("button", { name: "Retry recovery" }));
    expect(await screen.findByText(/couldn’t finish recovering/i)).toBeTruthy();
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
    expect(screen.queryByRole("button", { name: "Retry loading" })).toBeNull();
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

  it("starts setup over at Choose agents after a relaunch part way through, and stays finished once Done", async () => {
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
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    expect(await screen.findByRole("heading", { name: "Allow background checks?" })).toBeTruthy();
    // Setup has no appearance switch: Appearance is in Settings.
    expect(screen.queryByRole("button", { name: /Switch to (dark|light) mode/ })).toBeNull();
    await finishFirstRun();
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(readOnboardingProgress()).toEqual({ schema_version: 2, complete: true, mode: "standalone" });
    secondRender.unmount();

    renderWith(<Shell />, fakeCli(mainRoutes));
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(screen.queryByText(/Step \d of \d/)).toBeNull();
  });

  it("sends a Mac set up by an earlier build through setup again from Choose agents", async () => {
    window.localStorage.clear();
    window.localStorage.setItem("openbox.onboarding.v1", JSON.stringify({ schema_version: 1, step: "complete", mode: "standalone" }));
    renderWith(<Shell />, fakeCli({ status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
    expect(screen.getByRole("heading", { name: SETUP })).toBeTruthy();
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

  it("asks for the organization’s details when a Mac in Organization mode goes through setup again", async () => {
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
    expect(await screen.findByLabelText("Organization ID")).toBeTruthy();
    expect(screen.getByRole("checkbox", { name: "Self-hosted" })).toBeTruthy();
    expect(screen.queryByRole("radio", { name: /Just me/ })).toBeNull();
  });

  it("performs only dedicated prerequisites before Done, including first launch and focus", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => ({ tools: [], checker_options: [] })) });
    renderWith(<Shell />, cli, platform);
    await screen.findByRole("heading", { name: SETUP });
    fireEvent.focus(window);
    expect(screen.queryByRole("button", { name: "Check this Mac" })).toBeNull();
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
    fireEvent.click(await screen.findByRole("button", { name: "Remove Catalyst…" }));
    expect(await screen.findByRole("heading", { name: "Remove Catalyst" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    expect(await screen.findByRole("alertdialog", { name: "Uninstall Catalyst?" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Cleanup needs attention")).toBeTruthy();
    expect(cli.calls).toEqual([{ args: ["uninstall", "--purge-home"], stdin: JSON.stringify({ confirm: true }) }]);
    expect(screen.getByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Back to setup" })).toBeNull();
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
    const banner = await screen.findByRole("region", { name: "Share app analytics to help improve Catalyst?" });
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(within(banner).getByRole("button", { name: "Not now" }));
    await vi.waitFor(() => expect(screen.queryByRole("region", { name: "Share app analytics to help improve Catalyst?" })).toBeNull());
    expect(cli.argsOf()).toContain("analytics disable");
  });

  it("does not ask when the answer is recorded or the CLI predates the question", async () => {
    for (const status of [{ ...STATUS, analytics: { consent: "granted" } }, STATUS]) {
      const cli = fakeCli({ status: { lines: [doc(status)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
      const { unmount } = renderWith(<Shell />, cli);
      await screen.findByRole("navigation", { name: "Sections" });
      expect(screen.queryByRole("region", { name: "Share app analytics to help improve Catalyst?" })).toBeNull();
      unmount();
    }
  });

  it("shows Send Feedback above Settings where this build can send it, with its shortcut, and opens the form", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    const platform = fakePlatform(cli, { feedbackEnabled: vi.fn(async () => true) });
    renderWith(<Shell />, cli, platform);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const row = await within(nav).findByRole("button", { name: "Send feedback" });
    expect(row.textContent).toContain("⇧⌘F");
    fireEvent.click(row);
    expect(await screen.findByRole("dialog", { name: "Send feedback" })).toBeTruthy();
  });

  it("shows only the registered shortcuts in the Windows sidebar and Help menu", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli, fakePlatform(cli, { strings: windowsStrings, feedbackEnabled: async () => true }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect((await within(nav).findByRole("button", { name: "Send feedback" })).textContent).toContain("Ctrl+Shift+F");
    expect(screen.getByRole("button", { name: "Collapse sidebar" }).title).toBe("Collapse sidebar");
    fireEvent.pointerDown(screen.getByRole("button", { name: "Help" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    const item = await screen.findByRole("menuitem", { name: /Send feedback/ });
    expect(item.textContent).toContain("Ctrl+Shift+F");
    expect(document.body.textContent).not.toContain("⌘");
  });

  it("offers Upgrade to Team Plan above Settings in Personal mode, and the organization once connected", async () => {
    const routes = { "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } };
    const personal = { ...STATUS, mode: "standalone", tools: STATUS.tools.map((tool) => ({ ...tool, mode: "standalone" })) };
    const cli = fakeCli({ status: { lines: [doc(personal)] }, "status --summary": { lines: [doc(personal)] }, ...routes });
    const { unmount } = renderWith(<Shell />, cli, fakePlatform(cli));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await within(nav).findByRole("button", { name: "Upgrade to the Team plan" })).toBeTruthy();
    unmount();
    const org = { ...STATUS, mode: "cloud" };
    const cloud = fakeCli({ status: { lines: [doc(org)] }, "status --summary": { lines: [doc(org)] }, ...routes });
    renderWith(<Shell />, cloud, fakePlatform(cloud));
    const nav2 = await screen.findByRole("navigation", { name: "Sections" });
    expect(await within(nav2).findByRole("button", { name: "Team plan · Manage" })).toBeTruthy();
    expect(within(nav2).queryByRole("button", { name: "Upgrade to the Team plan" })).toBeNull();
  });

  it("leaves Send Feedback out of the sidebar where this build has nowhere to send it", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli, fakePlatform(cli));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(within(nav).queryByRole("button", { name: "Send feedback" })).toBeNull();
  });

  it("reports each section shown for usage analytics, never the content on it", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": waiting, today: golden("today__busy.json.golden"), doctor: { lines: [doc({ findings: [] })] } });
    const platform = fakePlatform(cli);
    renderWith(<Shell />, cli, platform);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await vi.waitFor(() => expect(platform.track).toHaveBeenCalledWith("screen_viewed", { screen: "overview" }));
    pressSidebar(nav, "Rules");
    await vi.waitFor(() => expect(platform.track).toHaveBeenCalledWith("screen_viewed", { screen: "rules" }));
    expect(platform.track).toHaveBeenCalledWith("app_opened");
    for (const [name, props] of vi.mocked(platform.track).mock.calls) {
      expect(Object.keys(props ?? {})).toEqual(name === "app_opened" ? [] : ["screen"]);
    }
  });

  it("opens on Overview with Home, Work and Policy, and Upgrade, Help and Settings at its foot", async () => {
    localStorage.setItem("openbox.theme", "light");
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, "session list --state needs-you": waiting, doctor: { lines: [doc({ findings: [] })] } });
    renderWith(<Shell />, cli);
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    const buttons = within(nav).getAllByRole("button");
    expect(buttons.map((button) => button.getAttribute("aria-label"))).toEqual(SIDEBAR);
    expect([...nav.querySelectorAll('[data-slot="sidebar-group-label"]')].map((label) => label.textContent)).toEqual(["Home", "Work", "Policy"]);
    // The foot: the plan card, Help and Settings.
    const foot = nav.querySelector<HTMLElement>('[data-slot="sidebar-footer"]')!;
    expect(within(foot).getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(["Upgrade to the Team plan", "Help", "Settings"]);
    expect(foot.textContent).toContain("Shared rules and approvals");
    // No appearance switch, wordmark or mode footer: those live in Settings and About.
    expect(screen.queryByRole("button", { name: /Switch to (dark|light) mode/ })).toBeNull();
    // The Catalyst wordmark sits under the window's buttons, above the pages.
    expect(screen.getByRole("img", { name: "Catalyst" })).toBeTruthy();
    expect(within(nav).queryByText("Personal")).toBeNull();
    expect(within(nav).getByRole("button", { name: "Overview" }).getAttribute("aria-current")).toBe("page");
    expect(within(nav).queryByRole("button", { name: /Review/ })).toBeNull();
    // The CLI version shows once, in About OpenBox.
    expect(within(nav).queryByText(/1\.0\.0/)).toBeNull();
    fireEvent.click(within(nav).getByRole("button", { name: "Activity" }));
    expect(await screen.findByRole("heading", { name: "Activity" })).toBeTruthy();
    expect(cli.argsOf()).toContain("activity --since today");
    const previousCalls = [...cli.argsOf()];
    const protection = within(nav).getByRole("button", { name: "Agents" });
    fireEvent.click(protection);
    expect((await screen.findAllByRole("heading", { name: "Agents" })).length).toBeGreaterThan(0);
    expect(protection.getAttribute("aria-current")).toBe("page");
    // The sidebar is the same on every page: no sub-pages open under a place.
    expect(within(nav).getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(SIDEBAR);
    await waitFor(() => expect(cli.argsOf().slice(previousCalls.length)).toEqual(["status --summary"]));
    fireEvent.click(within(screen.getByRole("region", { name: "Diagnostics" })).getByRole("button", { name: "Open diagnostics" }));
    expect(await screen.findByText("All checks passed")).toBeTruthy();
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
      "session list": sessionList([entry]),
      "finops summary --query-stdin": fail("finops_disabled", "Costs is off"),
      doctor: { lines: [doc({ findings: [] })] },
    });
    renderWith(<Shell />, cli);
    const card = (await screen.findByRole("heading", { name: "Agents" })).closest('[data-slot="card"]') as HTMLElement;
    fireEvent.click(within(card).getByRole("button", { name: "Show all" }));
    expect(await screen.findByRole("region", { name: "Agents" })).toBeTruthy();
    const attention = screen.getByRole("region", { name: "Needs attention" });
    expect(within(attention).getByText("Finish relay setup")).toBeTruthy();
    fireEvent.click(within(attention).getByRole("button", { name: "Open diagnostics" }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Diagnostics" })).toBeTruthy();
    expect(await screen.findByText("All checks passed")).toBeTruthy();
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
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("heading", { name: "Settings" })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "Appearance" }).textContent).toBe("Dark");

    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.queryByRole("heading", { name: "Settings" })).toBeNull());
    expect(window.localStorage.getItem("openbox.theme")).toBeNull();
    // Nothing is held once Settings has closed.
    pressSidebar(nav, "Rules");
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
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Agents" }));
    const codex = within(screen.getByRole("region", { name: "Agents" })).getByText("Codex").closest('[data-slot="setting-row"]') as HTMLElement;
    fireEvent.click(within(codex).getByRole("button", { name: "Settings" }));
    expect(await screen.findByRole("heading", { name: "Settings" })).toBeTruthy();
    await waitFor(() => expect(screen.getByRole("tab", { name: "Codex" }).getAttribute("aria-selected")).toBe("true"));
  });

  it("opens a goal check's session on its Timeline tab, and a rule's activity in that rule's Edit rule", async () => {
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
      fireEvent.click(await screen.findByRole("tab", { name: "Rule activity" }));
      fireEvent.click(await screen.findByText("No backend edits"));
      const editor = await screen.findByRole("dialog", { name: "Edit rule" });
      expect((within(editor).getByLabelText("What should your agents never do?") as HTMLTextAreaElement).value).toBe("No backend edits");
      expect(within(nav).getByRole("button", { name: "Rules", hidden: true }).getAttribute("aria-current")).toBe("page");
    } finally {
      iso.mockRestore();
    }
  });

  describe("Back from a chat", () => {
    const check = (goal: string, provider: string) => ({
      session_ref: SESSION_REF, session_id: "s1", provider, project: "api", project_root: "/r/api", cause: "drift", goal_revision: 1,
      goal_context: "Goal revision 1", goal_text: goal, count: 1, outcome_counts: { blocked: 1, warned: 0, resolved: 0, retried: 0 },
      last_at: "2026-11-13T05:00:00Z", samples: [], route: { type: "open_session", session_ref: SESSION_REF },
    });
    const checks = (...goals: string[]) => ({ lines: [doc({ ...activity, groups: goals.map((goal) => check(goal, "codex")), page: { ...activity.page, total: goals.length } })] });
    const decision = (n: number) => ({
      id: `${SESSION_REF}:Q-${n}`, question_id: `Q-${n}`, session_ref: SESSION_REF, provider: "codex", kind: "judged", target: `src/${n}.ts`, summary: `Review change ${n}`,
      reason: "This action needs your decision.", asked_at: `2026-11-13T05:0${n}:00Z`, activity_id: `act-${n}`, action: { type: "answer", session_ref: SESSION_REF, question_id: `Q-${n}` },
    });
    const waiting = {
      ...attention, provider_counts: { codex: 2 }, total_groups: 1, total_items: 2, page: { ...attention.page, total: 1 },
      groups: [{
        session_ref: SESSION_REF, session_id: "s1", provider: "codex", project: "api", project_root: "/r/api", goal: "Fix login", kind: "judged", last_activity: "2026-11-13T05:00:00Z",
        item_count: 2, remaining_items: 0, items: [decision(1), decision(2)], route: { type: "open_session", session_ref: SESSION_REF },
      }],
    };
    const routes = () => ({
      status: { lines: [doc(STATUS)] },
      "status --summary": { lines: [doc(STATUS)] },
      ...overviewRoutes,
      "session list --all": sessionList([entry]),
      [`session show --session-ref ${SESSION_REF}`]: { lines: [doc({ ...entry, prompt_revision: 1, constraints: [] })] },
      [`timeline --session-ref ${SESSION_REF} --from-end`]: { lines: [JSON.stringify({ schema_version: 1, mode: "list", session_ref: SESSION_REF, snapshot: "snap", groups: [], page: { previous_cursor: "" } })] },
      "activity --since 7d": checks("Fix login"),
      "activity --since 7d --provider codex": checks("Fix login", "Fix logout"),
    });
    const goTo = async (section: string) => fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: new RegExp(`^${section}`) }));
    const back = async () => fireEvent.click(await screen.findByRole("button", { name: "Back" }));
    const chosen = (name: string) => screen.getByRole("radio", { name }).getAttribute("aria-checked");
    async function openFilteredActivity(cli: FakeCli) {
      renderWith(<Shell />, cli);
      await goTo("Activity");
      fireEvent.click(await screen.findByRole("radio", { name: "Last 7 days" }));
      fireEvent.click(screen.getByRole("radio", { name: "Codex" }));
      return screen.findByRole("button", { name: "View Fix logout" });
    }

    it("returns to Activity with its period and agent, on the row that opened the chat", async () => {
      fireEvent.click(await openFilteredActivity(fakeCli(routes())));
      expect((await screen.findByRole("tab", { name: "Timeline" })).getAttribute("aria-selected")).toBe("true");
      await back();
      expect(await screen.findByRole("heading", { name: "Activity" })).toBeTruthy();
      expect([chosen("Last 7 days"), chosen("Codex")]).toEqual(["true", "true"]);
      await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("button", { name: "View Fix logout" })));

      // The sidebar keeps them too.
      await goTo("Overview");
      await goTo("Activity");
      expect([chosen("Last 7 days"), chosen("Codex")]).toEqual(["true", "true"]);
    });

    it("puts focus on the page's title when the row that opened the chat is gone", async () => {
      const cli = fakeCli(routes());
      const row = await openFilteredActivity(cli);
      fireEvent.click(row);
      await screen.findByRole("tab", { name: "Timeline" });
      cli.routes["activity --since 7d --provider codex"] = checks("Fix login");
      await act(async () => { window.dispatchEvent(new Event("focus")); });
      await back();
      const title = await screen.findByRole("heading", { name: "Activity" });
      await waitFor(() => expect(screen.queryByRole("button", { name: "View Fix logout" })).toBeNull());
      expect(screen.getByRole("button", { name: "View Fix login" })).toBeTruthy();
      await waitFor(() => expect(document.activeElement).toBe(title));
    });

    it.each([
      ["Open chat", "Goal & rules"],
      ["See what led to this", "Timeline"],
    ])("returns to Decisions, with the same decision open, from %s", async (opener, tab) => {
      renderWith(<Shell />, fakeCli({ ...routes(), attention: { lines: [doc(waiting)] } }));
      await goTo("Decisions");
      fireEvent.click(await screen.findByRole("button", { name: /Review change 2/ }));
      const openers = () => screen.getAllByRole("button", { name: opener });
      fireEvent.click(openers().at(-1)!);
      expect((await screen.findByRole("tab", { name: tab })).getAttribute("aria-selected")).toBe("true");
      await back();
      expect(await screen.findByRole("heading", { name: "Decisions" })).toBeTruthy();
      await waitFor(() => expect(document.activeElement).toBe(openers().at(-1)));
      expect(openers()).toHaveLength(2);
    });

    it("returns to the same chat in Workspace from its full goal page", async () => {
      renderWith(<Shell />, fakeCli({ ...routes(), "session list": sessionList([entry]) }));
      await goTo("Workspace");
      fireEvent.click(await within(await screen.findByRole("navigation", { name: "Projects" })).findByText("Fix login"));
      fireEvent.click(await screen.findByRole("button", { name: "What Catalyst checked" }));
      fireEvent.click(await screen.findByRole("button", { name: "Open the full goal and rules" }));
      await screen.findByRole("tab", { name: "Goal & rules" });
      await back();
      expect(await screen.findByRole("button", { name: "Open the full goal and rules" })).toBeTruthy();
      expect(screen.queryByRole("tab", { name: "Goal & rules" })).toBeNull();
    });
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
    const protection = within(nav).getByRole("button", { name: "Agents" });
    fireEvent.click(protection);
    fireEvent.click(await screen.findByRole("button", { name: "Run Security Check" }));
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.click(protection);
    const checking = await screen.findByRole<HTMLButtonElement>("button", { name: "Checking…" });
    expect(checking.disabled).toBe(true);
    fireEvent.click(checking);
    expect(cli.argsOf().filter((arg) => arg === "scan")).toEqual(["scan"]);
    await act(async () => release());
    expect(await screen.findByRole("button", { name: "Retry Security Check" })).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Security Check" })).getAllByText("Checked")).toHaveLength(3);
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
      await act(async () => { fireEvent.click(nav.getByRole("button", { name: /^Workspace/ })); });
      await act(async () => { fireEvent.click(within(screen.getByRole("navigation", { name: "Projects" })).getByText("Fix login")); });
      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "What Catalyst checked" })); });
      await act(async () => {});
      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Open the full goal and rules" })); });
      expect(screen.getByRole("region", { name: "Off-goal questions" })).toBeTruthy();
      expect(screen.getByText("Include desktop?")).toBeTruthy();
      const before = tracked();
      const refreshed = ([statusCount, listCount, detailCount]: [number, number, number]): [number, number, number] => [statusCount + 1, listCount, detailCount + 1];
      pending = false;
      await act(async () => { window.dispatchEvent(new Event("focus")); window.dispatchEvent(new Event("focus")); });
      expect(tracked()).toEqual(refreshed(before));
      expect(screen.queryByText("Include desktop?")).toBeNull();
      expect(screen.queryByRole("region", { name: "Off-goal questions" })).toBeNull();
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

  it("ends a finished removal on Catalyst has been removed, with Quit, never on setup", async () => {
    let purged = false;
    const clean = { ...STATUS, analytics: { consent: "not_asked" }, tools: [], lanes: [], relay: { consent: "not_asked", available: true, active: false, providers: [] } };
    const cli = fakeCli({
      status: () => ({ lines: [doc(purged ? clean : STATUS)] }),
      ...overviewRoutes,
      "config schema": { lines: [doc({ keys: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
      "uninstall --purge-home": () => { purged = true; return ok(); },
    });
    const quit = vi.fn(async () => undefined);
    renderWith(<Shell />, cli, fakePlatform(cli, { quit }));
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: /^Settings/ }));
    await screen.findByRole("tab", { name: "General" });
    fireEvent.click(await screen.findByRole("button", { name: "Uninstall" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Catalyst has been removed" })).toBeTruthy();
    expect(screen.getByText("Catalyst, its checks and its history were removed from this Mac.")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Quit" }));
    expect(quit).toHaveBeenCalled();
    sessionStorage.clear();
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
    await screen.findByRole("tab", { name: "General" });
    await screen.findByRole("button", { name: "Uninstall" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("button", { name: "Finish cleanup" });
    const before = cli.calls.length;
    fireEvent(window, new Event("focus"));
    await waitFor(() => expect(cli.calls.length).toBeGreaterThan(before));
    await act(async () => { await Promise.resolve(); });
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    expect(screen.getByRole("button", { name: "Finish cleanup" })).toBeTruthy();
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
    await screen.findByRole("tab", { name: "General" });
    await screen.findByRole("button", { name: "Uninstall" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("button", { name: "Continue" });
    fireEvent(window, new Event("focus"));
    await act(async () => { await Promise.resolve(); });
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Catalyst has been removed" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Set up again" }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    expect(await screen.findByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    expect(cli.calls).toEqual([]);
    expect(screen.queryByText("Couldn't load settings")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open diagnostics" }));
    expect(await screen.findByText("No setup recovery is pending.")).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(within(screen.getByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Settings" }));
    fireEvent.click(await screen.findByRole("button", { name: "Resume removal" }));
    expect(await screen.findByRole("heading", { name: "Catalyst has been removed" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Set up again" }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    await screen.findByRole("tab", { name: "General" });
    await screen.findByRole("button", { name: "Uninstall" });
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    expect(await screen.findByRole("heading", { name: "Catalyst has been removed" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Set up again" }));
    expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
      expect(await screen.findByRole("heading", { name: SETUP })).toBeTruthy();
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
    await screen.findByRole("heading", { name: SETUP });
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
    fireEvent.click(await screen.findByRole("button", { name: "Resume removal" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("heading", { name: "Catalyst has been removed" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Set up again" }));
    await screen.findByRole("heading", { name: SETUP });
    expect(hasPendingUninstall()).toBe(false);
    expect(platform.uninstall.clearDesktopState).toHaveBeenCalledOnce();
    await walkToProtection();
    fireEvent.pointerDown(await screen.findByRole("combobox", { name: "Default model" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Claude Opus 5.5 · Claude Code (recommended)" }));
    await waitFor(() => expect(setupButton("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(setupButton("Turn on Catalyst"));
    await finishFirstRun();
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    expect(current.relay?.active).toBe(false);
    // Removal cleared the earlier answer, so setting up again starts with sharing on.
    expect(current.analytics?.consent).toBe("granted");
    expect(cli.argsOf().filter((args) => args === "uninstall --purge-home")).toHaveLength(2);
  });

  it("offers no removal during setup on a computer with nothing of Catalyst's on it", async () => {
    clearOnboardingProgress();
    const cli = fakeCli({});
    const clean = STATUS.tools.map((tool) => ({ ...tool, governed: false, hooks_state: "missing" }));
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => ({ tools: clean, checker_options: [] })) });
    renderWith(<Shell />, cli, platform);
    await screen.findByRole("heading", { name: SETUP });
    await waitFor(() => expect(platform.setupPrerequisites).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: "Remove Catalyst…" })).toBeNull();
  });

  it.each(["partial", "unavailable"])("opens the Windows uninstaller during %s setup without an early CLI read", async (scenario) => {
    clearOnboardingProgress();
    const cli = fakeCli({ "uninstall --purge-home": fail("cleanup_failed", "Cleanup needs attention") });
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) }, setupPrerequisites: vi.fn(async () => {
      if (scenario === "unavailable") throw new Error("Prerequisites unavailable");
      return { tools: STATUS.tools, checker_options: [] };
    }) });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Remove Catalyst…" }));
    expect(await screen.findByRole("heading", { name: "Remove Catalyst" })).toBeTruthy();
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Uninstall" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
    expect(platform.track).not.toHaveBeenCalled();
  });

  it("hands off Windows Settings uninstall and keeps the current view if the user cancels", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, ...overviewRoutes });
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(within(await screen.findByRole("navigation", { name: "Sections" })).getByRole("button", { name: "Settings" }));
    await screen.findByRole("tab", { name: "General" });
    fireEvent.click(await screen.findByRole("button", { name: "Uninstall" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(screen.queryByRole("heading", { name: SETUP })).toBeNull();
    expect(cli.argsOf().some((verb) => verb.startsWith("uninstall"))).toBe(false);
  });

  it("opens the Windows remover when returning to an interrupted uninstall", async () => {
    markUninstallPending();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { uninstall: { launch: vi.fn(async () => undefined) } });
    renderWith(<Shell />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Resume removal" }));
    await waitFor(() => expect(platform.uninstall.launch).toHaveBeenCalledOnce());
    expect(cli.calls).toEqual([]);
  });
});

describe("Shell sidebar", () => {
  const routes = { status: { lines: [doc(STATUS)] }, "status --summary": { lines: [doc(STATUS)] }, ...overviewRoutes, doctor: { lines: [doc({ findings: [] })] } };
  const SECTIONS = ["Overview", "Decisions", "Workspace", "Activity", "Costs", "Rules", "Agents", "Settings"];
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
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    const current = () => within(nav).getAllByRole("button").filter((b) => b.getAttribute("aria-current") === "page").map((b) => b.getAttribute("aria-label"));
    expect(current()).toEqual(["Overview"]);
    pressSidebar(nav, "Rules");
    await waitFor(() => expect(current()).toEqual(["Rules"]));
  });

  it.each([false, true])("keeps upcoming Windows Settings tabs visible and inert, including shortcuts (rail %s)", async (rail) => {
    windowWidth(rail);
    const cli = fakeCli({ ...routes, "config schema": { lines: [doc({ keys: [] })] }, "config get": { lines: [doc({ values: [] })] }, "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] } });
    const upcoming = new Set(["resources", "storage", "vault"]);
    renderWith(<Shell />, cli, fakePlatform(cli, { strings: windowsStrings, upcoming }));
    const nav = within(await screen.findByRole("navigation", { name: "Sections" }));
    // Resources, Storage and Vault are Settings tabs, never sidebar entries.
    for (const name of ["Resources", "Storage", "Vault"]) expect(nav.queryByRole("button", { name })).toBeNull();
    fireEvent.click(nav.getByRole("button", { name: "Settings" }));
    expect(await screen.findByRole("tab", { name: "General" })).toBeTruthy();
    for (const [name, key] of [["Resources", "8"], ["Storage", "9"], ["Vault", "0"]] as const) {
      const tab = screen.getByRole<HTMLButtonElement>("tab", { name });
      expect(tab.disabled).toBe(true);
      fireEvent.click(tab);
      fireEvent.keyDown(window, { key, metaKey: true });
      expect(screen.getByRole("tab", { name: "General" }).getAttribute("aria-selected")).toBe("true");
    }
    expect(cli.calls.some(({ args }) => upcoming.has(args[0]!))).toBe(false);
    const trigger = screen.getByRole("group", { name: "Resources" });
    fireEvent.pointerMove(trigger, { pointerType: "mouse" });
    expect((await screen.findByRole("tooltip")).textContent).toBe("Upcoming");
  });

  it("opens Resources, Storage and Vault as Settings tabs, with Settings current in the sidebar", async () => {
    const cli = fakeCli({ ...routes, "config schema": { lines: [doc({ keys: [] })] }, "config get": { lines: [doc({ values: [] })] }, "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] } });
    renderWith(<Shell />, cli);
    const nav = within(await screen.findByRole("navigation", { name: "Sections" }));
    fireEvent.keyDown(window, { key: "0", metaKey: true });
    expect(await screen.findByRole("heading", { name: "Settings", level: 1 })).toBeTruthy();
    await waitFor(() => expect(screen.getByRole("tab", { name: "Vault" }).getAttribute("aria-selected")).toBe("true"));
    expect(nav.getByRole("button", { name: "Settings" }).getAttribute("aria-current")).toBe("page");
  });

  it("keeps only Settings reachable while an uninstall is unfinished", async () => {
    markUninstallPending();
    const cli = fakeCli({
      ...routes,
      "config schema": { lines: [doc({ keys: [] })] },
      "config get": { lines: [doc({ values: [] })] },
      "safety show": { lines: [doc({ enabled: true, preset: "recommended", checks: [] })] },
    });
    const paused = { phase: "paused", eligible: true, busy: false, reason: "", message: "" } as const;
    const protectionLifecycle = { status: vi.fn(async () => paused), subscribe: vi.fn(async () => () => undefined), change: vi.fn() };
    renderWith(<Shell />, cli, fakePlatform(cli, { protectionLifecycle }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await screen.findByRole("button", { name: "Resume removal" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Resume" })).toBeNull();
    expect(protectionLifecycle.change).not.toHaveBeenCalled();
    const listed = within(nav).getAllByRole<HTMLButtonElement>("button").filter((button) => button.getAttribute("aria-label") !== "Help");
    expect(listed.filter((button) => !button.disabled).map((button) => button.getAttribute("aria-label"))).toEqual(["Settings"]);
    expect(listed.length).toBeGreaterThan(4);
    expect(within(nav).getByRole("button", { name: "Settings" }).getAttribute("aria-current")).toBe("page");
  });

  it("tells assistive tech why Protection carries an indicator", async () => {
    const reason = { code: "relay.pending", severity: "attention", subject: "relay", summary: "Finish relay setup", action: { type: "navigate", destination: "protection" } };
    const status = { ...STATUS, health_reasons: [reason] };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(status)] }, "status --summary": { lines: [doc(status)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await waitFor(() => expect(within(nav).getByText("Needs attention: Finish relay setup")).toBeTruthy());
    expect(within(nav).getByRole("button", { name: "Agents", description: "Needs attention: Finish relay setup" })).toBeTruthy();
  });

  it("counts the decisions waiting beside Decisions, and dots Protection while an agent's hooks still have to move", async () => {
    const review = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" }] };
    const waitingDecisions = { ...attention, total_groups: 1, total_items: 3 };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(review)] }, "status --summary": { lines: [doc(review)] }, attention: { lines: [doc(waitingDecisions)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const decisions = await within(nav).findByRole("button", { name: "Decisions, 3" });
    expect(decisions.closest("li")!.textContent).toBe("Decisions3");
    expect(within(nav).getByRole("button", { name: "Agents", description: "Codex needs attention" })).toBeTruthy();
  });

  it("dots Protection with the warn indicator while Catalyst is paused, ahead of agents whose hooks still have to move", async () => {
    const paused = { ...STATUS, protection_lifecycle: "paused", health: "paused", tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" }] };
    renderWith(<Shell />, fakeCli({ ...routes, status: { lines: [doc(paused)] }, "status --summary": { lines: [doc(paused)] } }));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const protection = await within(nav).findByRole("button", { name: "Agents", description: "Catalyst is paused. Resume it in Settings." });
    const dot = protection.closest("li")!.querySelector('[data-slot="sidebar-menu-badge"] [aria-hidden="true"]');
    expect(dot?.className).toContain("bg-dot-warning");
  });

  it("shows the full sidebar in a wide window and an 80px icon rail in a narrow one", async () => {
    windowWidth(false);
    const wide = renderWith(<Shell />, fakeCli(routes));
    const wideNav = await screen.findByRole("navigation", { name: "Sections" });
    expect(sidebarOf(wideNav)?.hasAttribute("data-rail")).toBe(false);
    expect(screen.getByRole("button", { name: "Collapse sidebar" })).toBeTruthy();
    wide.unmount();

    windowWidth(true);
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(sidebarOf(nav)?.hasAttribute("data-rail")).toBe(true);
    expect(sidebarOf(nav)?.getAttribute("class")?.split(/\s+/)).toContain("w-20");
    // Labels and group labels go, and so do Collapse and Expand: the narrow window holds the rail.
    // Every page keeps its name and a tooltip.
    expect(nav.querySelectorAll('[data-slot="sidebar-group-label"]')).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Collapse sidebar" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Expand sidebar" })).toBeNull();
    for (const name of SECTIONS) expect(within(nav).getByRole("button", { name })).toBeTruthy();
    fireEvent.click(within(nav).getByRole("button", { name: "Overview" }));
    fireEvent.focus(within(nav).getByRole("button", { name: "Rules" }));
    expect((await screen.findByRole("tooltip")).textContent).toBe("Rules");
  });

  it("collapses the sidebar to its rail and expands it again, and remembers the choice", async () => {
    windowWidth(false);
    window.localStorage.removeItem("catalyst.sidebar.rail");
    const first = renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    fireEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    expect(sidebarOf(nav)?.hasAttribute("data-rail")).toBe(true);
    first.unmount();
    renderWith(<Shell />, fakeCli(routes));
    const again = await screen.findByRole("navigation", { name: "Sections" });
    expect(sidebarOf(again)?.hasAttribute("data-rail")).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Expand sidebar" }));
    expect(sidebarOf(again)?.hasAttribute("data-rail")).toBe(false);
    window.localStorage.removeItem("catalyst.sidebar.rail");
  });

  it("hides and shows the sidebar with Show Sidebar and ⌃⌘S", async () => {
    windowWidth(false);
    renderWith(<Shell />, fakeCli(routes));
    await screen.findByRole("navigation", { name: "Sections" });
    fireEvent.keyDown(window, { key: "s", metaKey: true, ctrlKey: true });
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(screen.getByRole("button", { name: "Show sidebar" }).title).toContain("Show sidebar");
    fireEvent.click(screen.getByRole("button", { name: "Show sidebar" }));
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

  it("opens About Catalyst with the version, Software Update without starting a check, and Send Feedback", async () => {
    const { send, platform } = await open();
    send("about");
    const about = await screen.findByRole("dialog", { name: "About Catalyst" });
    expect(within(about).getByText("Version 1.0.0")).toBeTruthy();
    fireEvent.keyDown(about, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "About Catalyst" })).toBeNull());

    send("updates");
    const update = await screen.findByRole("dialog", { name: "Software update" });
    expect(within(update).getByRole("heading", { name: "Checking for updates…" })).toBeTruthy();
    expect(platform.updateChoose).not.toHaveBeenCalled();
    fireEvent.click(within(update).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Software update" })).toBeNull());

    send("feedback");
    expect(await screen.findByRole("dialog", { name: "Send feedback" })).toBeTruthy();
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
    const reads = () => cli.argsOf().filter((args) => args === "session list").length;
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
    fireEvent.click(await screen.findByRole("tab", { name: "Privacy" }));
    fireEvent.click(await screen.findByRole("switch", { name: "Save chat content" }));
    const saveBar = () => screen.queryByRole("region", { name: "Unsaved changes" });
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    const reads = () => cli.argsOf().filter((args) => args === "config get --provider codex").length;
    const before = reads();
    send("refresh");
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Save chat content" }).getAttribute("aria-checked")).toBe("true");
  });

  it("keeps an open Add rule and its text on Refresh while it reads the rules again", async () => {
    const repo = "/r/api";
    const { send, cli } = await open({
      "session list --all": sessionList([{ ...entry, project_root: repo }]),
      [`rules show --local --repo ${repo}`]: { lines: [doc({ mode: "standalone", repo, agent_id: "", files: [], rules: [], suppressions: [] })] },
      "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] },
      [`git-hooks status --repo ${repo}`]: { lines: [doc({ repository: repo, hooks_dir: `${repo}/.git/hooks`, ready: false, can_install: true, hooks: [] })] },
    });
    send("new-rule");
    const form = await screen.findByRole("form", { name: "Add rule" });
    fireEvent.change(within(form).getByRole("textbox", { name: "Rule" }), { target: { value: "Never touch the billing tables" } });
    const reads = () => cli.argsOf().filter((args) => args === `rules show --local --repo ${repo}`).length;
    const before = reads();
    send("refresh");
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
    expect(screen.getByRole("form", { name: "Add rule" })).toBe(form);
    expect((within(form).getByRole("textbox", { name: "Rule" }) as HTMLInputElement).value).toBe("Never touch the billing tables");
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
    fireEvent.click(within(nav).getByRole("button", { name: "Workspace" }));
    fireEvent.click(await within(screen.getByRole("navigation", { name: "Projects" })).findByText("Fix login"));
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
  const go = pressSidebar;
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
    go(nav, "Workspace");
    expect(await within(screen.getByRole("navigation", { name: "Projects" })).findByText("Fix login")).toBeTruthy();
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("finishes setup into Overview, with no Getting Started checklist and no tour", async () => {
    clearOnboardingProgress();
    renderSetupDone(fakeCli(routes));
    expect(await screen.findByRole("heading", { name: "Allow background checks?" })).toBeTruthy();
    await waitFor(() => expect(setupButton("Continue").disabled).toBe(false));
    // The footer is the way back and the way on, nothing else.
    expect(within(screen.getByRole("contentinfo")).getAllByRole("button").map((b) => b.textContent)).toEqual(["Decline", "Continue"]);
    await finishFirstRun();
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(currentPage(nav)).toBe("Overview");
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Getting started" })).toBeNull();
    await settle();
    expect(tours.started).toHaveLength(0);
    // Every page opens without a tour of its own, too.
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("offers Explore features, Tour This Page and Show Onboarding on every page", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    expect(await helpItems(nav)).toEqual(["Explore features", "Tour this page", "Show the welcome tour"]);
    fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    expect(await helpItems(nav)).toEqual(["Explore features", "Tour this page", "Show the welcome tour"]);
  });

  it("Explore features opens the features directory, and Open goes where the feature lives", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Explore features");
    const directory = await screen.findByRole("dialog", { name: "Explore features" });
    fireEvent.click(within(within(directory).getByRole("listitem", { name: "Rules" })).getByRole("button", { name: "Open" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Explore features" })).toBeNull());
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
  });

  it("Tour This Page on Overview runs Overview's own tour, over this Mac's page", async () => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(OVERVIEW_PAGE);
    // Over this Mac's own page: it never opens another.
    act(() => tours.started[0]!.navigate?.("attention"));
    expect(currentPage(nav)).toBe("Overview");
  });

  it("Tour This Page on a session's page runs the first-session tour there, choosing its tabs, and marks it done when finished", async () => {
    const { platform } = renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Workspace");
    fireEvent.click(await within(screen.getByRole("navigation", { name: "Projects" })).findByText("Fix login"));
    expect(await screen.findByRole("button", { name: "What Catalyst checked" })).toBeTruthy();
    await fromHelp(nav, "Tour this page");
    expect(await screen.findByRole("tab", { name: "Goal & rules" })).toBeTruthy();
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets).toEqual(SESSION);
    expect(tours.started[0]!.showView).toBeTypeOf("function");
    act(() => tours.started[0]!.onClose("done"));
    expect(readGettingStarted().sessionTour).toBe("done");
    expect(platform.track).toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "first" });
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(2));
    // The real tour moves focus into its popover and restores it to Help after Escape.
    const help = within(nav).getByRole("button", { name: "Help" });
    help.blur();
    act(() => tours.started[1]!.onClose("escape"));
    await waitFor(() => expect(document.activeElement).toBe(help));
    expect(platform.track).not.toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "replay" });
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(3));
    act(() => tours.started[2]!.onClose("done"));
    expect(platform.track).toHaveBeenCalledWith("tutorial_complete", { entry_point: "help", run: "replay" });
    expect(vi.mocked(platform.track).mock.calls.filter(([name]) => name === "tutorial_begin")).toHaveLength(3);
    expect(vi.mocked(platform.track).mock.calls.filter(([name]) => name === "tutorial_complete")).toHaveLength(2);
  });

  /** Past Show Onboarding's opening screens, into its tours; the window and its sidebar come back. */
  const showMeAround = async () => {
    fireEvent.click(await screen.findByRole("button", { name: "Show me around" }));
    return screen.findByRole("navigation", { name: "Sections" });
  };

  it("Show Onboarding opens its Welcome screen again, with nothing to install, and Close goes back with ? focused", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Show the welcome tour");
    expect(await screen.findByRole("heading", { name: "Welcome to Catalyst" })).toBeTruthy();
    expect(screen.queryByRole("navigation", { name: "Sections" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Turn on Catalyst" })).toBeNull();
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
    await fromHelp(nav, "Show the welcome tour");
    await screen.findByRole("heading", { name: "Welcome to Catalyst" });
    fireEvent.keyDown(window, { key: "Escape" });
    expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
    await settle();
    expect(tours.started).toHaveLength(0);
  });

  it("Show Onboarding replays the onboarding: Welcome, then the short first-run tour over Overview, and no page's tour then shows by itself", async () => {
    updateGettingStarted({ started: true });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    let nav = await screen.findByRole("navigation", { name: "Sections" });
    await fromHelp(nav, "Show the welcome tour");
    nav = await showMeAround();
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(currentPage(nav)).toBe("Overview");
    expect(tours.started[0]!.targets).toEqual(OVERVIEW);
    act(() => tours.started[0]!.onClose("done"));
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    await settle();
    expect(tours.started).toHaveLength(1);
  });

  it("starts no page's tour by itself, on any page or any visit; Tour This Page runs it", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    for (const page of ["Rules", "Settings", "Overview"]) {
      go(nav, page);
      await waitFor(() => expect(currentPage(nav)).toBe(page));
      await settle();
    }
    expect(tours.started).toHaveLength(0);
    go(nav, "Rules");
    await waitFor(() => expect(currentPage(nav)).toBe("Rules"));
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    expect(tours.started[0]!.targets[0]).toBe("page-rules");
    expect(tours.started[0]!.showView).toBeTypeOf("function");
  });

  it("ends a page's tour when the person opens another page, which starts none of its own", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Settings");
    await waitFor(() => expect(currentPage(nav)).toBe("Settings"));
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    go(nav, "Agents");
    await waitFor(() => expect(tours.started[0]!.stop).toHaveBeenCalledOnce());
    await settle();
    expect(tours.started).toHaveLength(1);
  });

  it("follows the person's clicks within a page's tour, into what they open there", async () => {
    updateGettingStarted({ started: true, sessionTour: "offered" });
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    go(nav, "Workspace");
    await waitFor(() => expect(currentPage(nav)).toBe("Workspace"));
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    fireEvent.click(await within(screen.getByRole("navigation", { name: "Projects" })).findByText("Fix login"));
    expect(await screen.findByRole("button", { name: "What Catalyst checked" })).toBeTruthy();
    await settle();
    expect(tours.started[0]!.stop).not.toHaveBeenCalled();
    expect(tours.started).toHaveLength(1);
  });

  it.each(["escape", "close", "overlay"] as const)("gives focus back to ? when a tour started from it ends with %s", async (reason) => {
    renderWith(<Shell />, fakeCli(routes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const help = within(nav).getByRole("button", { name: "Help" });
    await fromHelp(nav, "Tour this page");
    await waitFor(() => expect(tours.started).toHaveLength(1));
    (document.activeElement as HTMLElement | null)?.blur();
    act(() => tours.started[0]!.onClose(reason));
    await waitFor(() => expect(document.activeElement).toBe(help));
  });

  it("ends a session's tour when the person leaves the session, and then takes no focus", async () => {
    renderWith(<Shell />, fakeCli(sessionRoutes));
    const nav = await screen.findByRole("navigation", { name: "Sections" });
    const help = within(nav).getByRole("button", { name: "Help" });
    go(nav, "Workspace");
    fireEvent.click(await within(screen.getByRole("navigation", { name: "Projects" })).findByText("Fix login"));
    expect(await screen.findByRole("button", { name: "What Catalyst checked" })).toBeTruthy();
    await fromHelp(nav, "Tour this page");
    expect(await screen.findByRole("tab", { name: "Goal & rules" })).toBeTruthy();
    await waitFor(() => expect(tours.started).toHaveLength(1));
    (document.activeElement as HTMLElement | null)?.blur();
    go(nav, "Agents");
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
    expect(await screen.findByRole("heading", { name: "Setup was interrupted" })).toBeTruthy();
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
      fireEvent.click(await screen.findByRole("button", { name: "Show me around" }));
      await waitFor(() => expect(tours.started).toHaveLength(1));
      act(() => offer({ phase: "available", current: "1.0.0", version: "1.1.0" }));
      await settle();
      expect(screen.queryByText("A new version of Catalyst is available")).toBeNull();
      expect(tours.started[0]!.stop).not.toHaveBeenCalled();
      act(() => tours.started[0]!.onClose("close"));
      expect(await screen.findByText("A new version of Catalyst is available")).toBeTruthy();
    });

    it.each([["about", "About Catalyst"], ["feedback", "Send feedback"]] as const)("ends a running tour before opening %s chosen from the app menu, then opens it", async (id, name) => {
      const { send } = await open();
      await send("tour:product");
      fireEvent.click(await screen.findByRole("button", { name: "Show me around" }));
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
      fireEvent.click(await screen.findByRole("button", { name: "Show me around" }));
      expect(await screen.findByRole("navigation", { name: "Sections" })).toBeTruthy();
      await waitFor(() => expect(tours.started).toHaveLength(1));
    });

    it("drops both tour ids while setup shows", async () => {
      clearOnboardingProgress();
      const fresh = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: false, governed: false })) };
      const { send } = await open({ status: { lines: [doc(fresh)] }, "status --summary": { lines: [doc(fresh)] } }, () => screen.findByRole("heading", { name: SETUP }));
      await send("tour:product");
      await send("tour:page");
      await settle();
      expect(tours.started).toHaveLength(0);
      expect(screen.getByRole("heading", { name: SETUP })).toBeTruthy();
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

  beforeEach(() => {
    window.localStorage.clear();
    markOnboardingComplete("standalone");
    tours.started.length = 0;
  });

  it("offers no tour when the first session shows up: the person is already in it", async () => {
    updateGettingStarted({ started: true });
    const { platform } = renderWith(<Shell />, fakeCli(routes));
    await screen.findByRole("navigation", { name: "Sections" });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
    expect(tours.started).toHaveLength(0);
    expect(platform.track).not.toHaveBeenCalledWith("tutorial_offered");
  });

  it("shows neither Getting Started nor the offer on a Mac set up before them", async () => {
    renderWith(<Shell />, fakeCli(routes));
    await screen.findByRole("navigation", { name: "Sections" });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 50)); });
    expect(screen.queryByRole("region", { name: "Getting started" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Your first session" })).toBeNull();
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

describe("team suggestions", () => {
  const calm = { status: STATUS as unknown as StatusDoc, statusError: null, waiting: 0, reconciling: 0, scan: "idle", busy: false };

  it("are allowed on a calm Personal window", () => {
    expect(teamSuggestionsAllowed(calm)).toBe(true);
  });

  it.each([
    ["Organization mode", { status: { ...calm.status, mode: "cloud" } as StatusDoc }],
    ["a pending decision", { waiting: 1 }],
    ["decisions not read", { waiting: null }],
    ["a decision being reconciled", { reconciling: 1 }],
    ["a lost connection", { statusError: "lane down" }],
    ["no status", { status: null }],
    ["uncertain protection", { status: { ...calm.status, protection_lifecycle: "paused" } as StatusDoc }],
    ["a running check", { scan: "running" }],
    ["a failed check", { scan: "error" }],
    ["setup, sign-in, a finding, a window or a tour", { busy: true }],
  ])("are withheld for %s", (_, over) => {
    expect(teamSuggestionsAllowed({ ...calm, ...over })).toBe(false);
  });
});
