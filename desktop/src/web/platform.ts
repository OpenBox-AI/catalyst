// The Platform the app's screens get in a browser. Everything the desktop does natively (the app menu,
// notifications, the updater, removing the installed CLI, moving the app to the Trash, the
// administrator step, clearing desktop state, sending feedback and analytics) is a stand-in here: it
// never executes anything, and the ones a person triggers announce themselves through
// `onStandIn`, which the page's note shows. Nothing here imports Tauri.
import type { CliOutcome, CliRun } from "../cli/bridge";
import { stringsFor } from "../platform/strings";
import { disabledWorkspace } from "../platform/workspace";
import type { AdminReadiness, Platform, PlatformStrings } from "../platform/types";

/** A native-only action the browser answered in place, and what the page says about it. */
export interface StandIn { action: string; detail: string }

const STAND_IN_EVENT = "openbox-web:stand-in";
const target = new EventTarget();

/** Records a stand-in and tells the page; returns nothing, so a caller resolves as the app would. */
export function standIn(action: string, detail: string): void {
  target.dispatchEvent(new CustomEvent<StandIn>(STAND_IN_EVENT, { detail: { action, detail } }));
}

/** Calls back on every stand-in; returns the unsubscribe. */
export function onStandIn(listener: (s: StandIn) => void): () => void {
  const handler = (e: Event) => listener((e as CustomEvent<StandIn>).detail);
  target.addEventListener(STAND_IN_EVENT, handler);
  return () => target.removeEventListener(STAND_IN_EVENT, handler);
}

const DESKTOP_ONLY = "Desktop only: nothing ran in the browser.";

/** A run that never starts a process: the administrator step exists only inside the signed app. */
function adminStandIn(): CliRun {
  standIn("Administrator step", DESKTOP_ONLY);
  const outcome: CliOutcome = { kind: "error", code: "desktop_only", message: "The administrator step runs only in the Catalyst app." };
  return { events: { async *[Symbol.asyncIterator]() { /* no events */ } }, done: Promise.resolve(outcome) };
}

export type SetupPlatform = Pick<Platform, "setupPrerequisites" | "setupStatus" | "finishOnboarding" | "cancelSetup" | "retrySetupRecovery" | "removeSetupAdminHooks" | "onSetupState">;

export interface BrowserPlatformOptions {
  /** Simulation owns these methods; live browser setup intentionally remains native-only. */
  setup?: Partial<SetupPlatform>;
  agentDownloads?: Platform["agentDownloads"];
  /** How a simulated page answers the administrator step; live pages leave it out and get the stand-in. */
  runAdmin?: Platform["runAdmin"];
  /** Usage events; a stand-in that sends nothing unless a page (the tour) listens. */
  track?: Platform["track"];
  /** The folder picker: a page's fixed answer, or (live) a path typed into the browser's prompt. */
  chooseFolder?: Platform["chooseFolder"];
  /** The notifications choice the page starts with. */
  notificationsOn?: boolean;
  /** Whether Send Feedback is offered (it never sends from a browser). */
  feedback?: boolean;
  /** Override the browser's operating system wording for a preview. */
  strings?: PlatformStrings;
  /** Backup and restore: a fixture page's stand-in; live pages leave it out, so Settings hides it. */
  backupTransfer?: Platform["backupTransfer"];
}

/** The browser's Platform, with every operating-system action answered in place. */
export function browserPlatform(options: BrowserPlatformOptions = {}): Platform {
  let notificationsOn = options.notificationsOn ?? true;
  const readiness: AdminReadiness = options.runAdmin
    ? { ready: true, reason: null }
    : { ready: false, reason: "This page runs in a browser; the administrator step runs only in the Catalyst app." };
  return {
    strings: options.strings ?? stringsFor(navigator.userAgent),
    workspaceSession: disabledWorkspace,
    setupPrerequisites: async () => { throw new Error("Prerequisite checks are unavailable in this browser view. Open the Catalyst app."); },
    setupStatus: async () => ({ phase: "idle", message: "" }),
    finishOnboarding: async () => {
      standIn("Set up Catalyst", DESKTOP_ONLY);
      return { phase: "idle", message: "Setup runs only in the Catalyst app. Nothing on this computer was changed." };
    },
    cancelSetup: async () => ({ phase: "idle", message: "No native setup is running in this browser." }),
    retrySetupRecovery: async () => ({ phase: "recovery_required", message: "Open the Catalyst app to finish recovery." }),
    removeSetupAdminHooks: async () => ({ phase: "rolled_back", message: "Open the Catalyst app to remove administrator-owned hooks." }),
    onSetupState: async () => () => undefined,
    ...options.setup,
    ...(options.agentDownloads ? { agentDownloads: options.agentDownloads } : {}),
    openUrl: async (url) => {
      if (!url.startsWith("https://") && !url.startsWith("mailto:")) throw new Error("Catalyst only opens https and email links");
      window.open(url, "_blank", "noopener,noreferrer");
    },
    runAdmin: options.runAdmin ?? adminStandIn,
    adminReadiness: async () => readiness,
    uninstall: {
      launch: async () => {
        standIn("Remove Catalyst", DESKTOP_ONLY);
        throw new Error("Open the Catalyst desktop app to uninstall it.");
      },
    },
    notifications: {
      enabled: async () => notificationsOn,
      // The choice is kept for the page's lifetime; the app's notifier is not running here.
      setEnabled: async (enabled) => { notificationsOn = enabled; },
      openSettings: async () => standIn("Open notification settings", DESKTOP_ONLY),
    },
    installStatus: async () => null,
    onInstallStatus: async () => () => undefined,
    useBundledCli: async () => {
      standIn("Use this app's CLI", DESKTOP_ONLY);
      return { report: null, error: null, reinit_errors: [] };
    },
    chooseFolder: options.chooseFolder ?? (async (title) => window.prompt(`${title}\n\nType the folder's full path:`)?.trim() || null),
    updatePhase: async () => ({ phase: "idle" }),
    onUpdatePhase: () => () => undefined,
    updateChoose: async () => standIn("Software update", DESKTOP_ONLY),
    updateClose: async () => undefined,
    updateInstall: async () => standIn("Install update", DESKTOP_ONLY),
    track: options.track ?? (() => undefined),
    feedbackEnabled: async () => options.feedback ?? true,
    sendFeedback: async () => standIn("Send Feedback", "Desktop only: the feedback was not sent."),
    // A browser has no system-wide capture: the form offers the page's own screenshot.
    takeFeedbackCapture: async () => null,
    captureScreenArea: async () => null,
    screenCaptureAllowed: async () => false,
    ...(options.backupTransfer ? { backupTransfer: options.backupTransfer } : {}),
    // No `menu` and no `windowClose`: the window answers the menu's shortcuts from the keyboard.
  };
}
