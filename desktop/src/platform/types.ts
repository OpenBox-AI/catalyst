import type { Appearance } from "../theme";
import type { CheckerOption, EventLine, StatusTool } from "../cli/types";
import type { CliRun } from "../cli/bridge";
import type { MenuBridge } from "./menu";

/** Every operating-system wording the screens show; one file per platform. */
export interface PlatformStrings {
  feedback: { versions: string; openShortcut: string; sendShortcut: string; captureShortcut: string | null; capturePermission: string | null };
  sidebarShortcut: string | null;
  /** This computer in the operating system's own word: "Mac", "PC". Screens say "this Mac", "Scan This PC". */
  device: string;
  adminTitle: string;
  adminExplain: string;
  uninstallAdmin?: { explain: string; unavailable: string; retryIntro: string };
  adminApprove: string;
  /** Shown instead of the approval when this build cannot run the administrator step. */
  adminUnavailableTitle: string;
  adminUnavailable: string;
  /** The developer closed the operating system's password prompt. */
  adminCancelled: string;
  /** Introduces the CLI's own commands for doing the step in a terminal instead. */
  adminManualIntro: string;
  /** "Check again" found the change still not made. */
  adminStillPending: string;
  /** The administrator step that installs, moves or removes OpenBox's hooks in an agent's
   *  administrator-owned settings, in place of adminExplain, adminUnavailable and adminStillPending. */
  hooksAdmin: { explain: string; unavailable: string; stillPending: string };
  /** Setup's administrator step, which installs the engine with one administrator prompt: what to do while the
   *  system's prompt is open, where the engine goes, and the system-specific sentences of each outcome.
   *  Fixed copy around them says "{device}" (`withDevice`). */
  adminStep: {
    welcome: string;
    /** The page's lede while the prompt is open. */
    waiting: string;
    /** The Continue button's label while the prompt is open. */
    waitingAction: string;
    /** Under the agents, before the prompt: it is asked for once, for every agent ticked. */
    asksOnce: string;
    /** What the approval allows from then on, or null when every update asks again. */
    laterUpdates: string | null;
    /** The administrator-owned engine's path. */
    enginePath: string;
    /** Muse Code's row once found: where its hooks go on this system. */
    museFound: string;
    /** The agents with no administrator-owned settings on this system: setup writes their hooks into
     *  the person's own settings. */
    userHooks: readonly string[];
    cancelledTitle: string;
    cancelledBody: string;
    notAdmin: string;
    engineSignature: string;
    applyFailed: string;
  };
  /** Under the notifications switch: the operating system still decides whether a notification appears. */
  notificationsSystem: string;
  notificationSettings: string;
  /** Why memory management is missing on this system, or null. Runaway protection is there either way. */
  resourcesUnavailable: string | null;
  vault: {
    unavailable: string | null;
    setupHint: string;
    accountHint: string;
    remove: string;
    approve: string;
  };
  uninstallRemoves: string[];
  /** Shown before a change that lowers protection: the CLI asks the operating system's own prompt to confirm it. */
  systemConfirm: string;
  /** The optional relay lane: what it does in a line, how it works, what it adds, and why it may be unavailable. */
  relayExplain: string;
  relayHowItWorks: string;
  relayAdds: string[];
  relayUnavailable: string;
  relayConfirm: { enable: string; disable: string };
  proxyApproval: string;
}

/** The app's install of its bundled CLI, as `install.rs` reports it. */
export interface InstallView {
  report: {
    decision: { action: "install" | "current" | "installed_newer"; reason?: string };
    bundled_version: string;
    installed_version: string | null;
    cli_path: string;
    replaced: boolean;
    confirm_installed: boolean;
  } | null;
  error: string | null;
  reinit_errors: string[];
  provider_runtime_update?: "required" | "newer_installed";
}

/** The app update window's state, as `update.rs` sends it. */
export type UpdatePhase =
  | { phase: "idle" }
  | { phase: "checking" }
  | { phase: "up_to_date"; current: string }
  | { phase: "available"; current: string; version: string }
  | { phase: "downloading"; version: string; downloaded: number; total: number | null }
  | { phase: "ready"; version: string; reason?: string | null }
  | { phase: "installing"; version: string }
  | { phase: "failed"; message: string };

/** Whether this build can run the administrator step, as `admin.rs` decides it. */
export interface AdminReadiness {
  ready: boolean;
  reason: string | null;
}

/** Choices stay in the webview until Done hands this request to native setup. */
/**
 * What setup's administrator step reports. When it did not finish, `kind` is what the page words
 * (`cancelled`, `not_admin`, `engine_signature`, `apply_failed`, `failed`) and `detail` the raw
 * text kept behind "Show technical details". `may_have_applied` false means nothing changed.
 */
export interface AdminStepOutcome {
  ok: boolean;
  prompted: boolean;
  kind?: "cancelled" | "not_admin" | "engine_signature" | "apply_failed" | "failed";
  detail?: string;
  may_have_applied: boolean;
}

export interface SetupRequest {
  providers: string[];
  mode: "standalone" | "org";
  default_model: { provider: string; model: string; effort: string };
  organization?: { backend_url: string; core_url: string; organization: string };
  notifications: boolean;
  analytics: boolean;
}

/** Dedicated read-only discovery; never use maintenance-capable status/config reads for setup. */
export interface SetupPrerequisites {
  protection_suspended?: boolean;
  recovery_required?: boolean;
  setup_complete?: boolean;
  setup_blocked_reason?: string;
  transaction?: string;
  tools: StatusTool[];
  checker_options: CheckerOption[];
  default_model?: SetupRequest["default_model"];
  mode?: "standalone" | "cloud";
}

/** Native Workspace preflight. Missing names a build or source restriction, or a required CLI capability. */
export interface AgentSupport {
  provider: string;
  installed: boolean;
  version?: string | null;
  source?: string | null;
  ok: boolean;
  missing?: string | null;
}

export interface SetupState {
  jev?: { received: number; total: number };
  admin_failure?: AdminStepOutcome;
  phase: "idle" | "running" | "awaiting_browser" | "rolling_back" | "rolled_back" | "recovery_required" | "complete";
  message: string;
  mode?: SetupRequest["mode"];
  error?: string | null;
  events?: EventLine[];
  browser?: { url: string | null; code: string | null } | null;
  admin_plan?: string | null;
  /** Agents whose administrator-owned hooks a rolled-back setup left installed; Remove takes them out. */
  admin_cleanup?: string[];
  /** A running setup's place: `done` of `total` planned stages, and what runs now. */
  progress?: { done: number; total: number; label: string } | null;
  /** Setup waits for "Allow administrator access?": the system asks for the password only after
   *  Continue (`answerAdminAccess(true)`). "hooks" installs protection; "enrollment" an organisation. */
  awaiting_admin?: "hooks" | "enrollment" | null;
}

export interface ProtectionAttempt {
  attempt: string;
  workspace: string;
}

export interface BundledSessions {
  launch(provider: string, workspace: string | null, external?: boolean): Promise<ProtectionAttempt | null>;
  status(attempt: string): Promise<{ verified: boolean; session_id?: string | null }>;
  restart(attempt: string): Promise<void>;
  cancel(attempt: string): Promise<void>;
}

export interface BackupPreview {
  handle: string;
  populated: boolean;
  createdAt: string;
  sourceVersion: string;
  retentionDays: number;
  destinationRetentionDays: number;
  entries: number;
  sessions: number;
  repositories?: string[];
  sourceMode?: "standalone" | "cloud";
  sourceOrganization?: string;
  sessionsOutsideSourceRetention?: number;
  sessionsOutsideDestinationRetention?: number;
  /** What the restore does to the personal rules; absent from an older CLI. */
  rules?: BackupRuleChanges;
}

/** A personal rule a restore adds, removes or changes: its id and title, never its text or check. */
export interface BackupRuleChange {
  id: string;
  title: string;
}

export interface BackupRuleChanges {
  added: BackupRuleChange[];
  removed: BackupRuleChange[];
  changed: BackupRuleChange[];
  /** The restore removes or weakens a rule, so the CLI asks the system's prompt to confirm it. */
  loosening: boolean;
}

export interface BackupStatus {
  historyAvailable: boolean;
  recoveryRequired: boolean;
  setupChoices?: RestoredSetupChoice[];
  setupChoicesUnavailable?: boolean;
}

export interface RestoredSetupChoice {
  provider: string;
  changes: {
    content_capture?: boolean;
    finops?: boolean;
    "local_constraints.enabled"?: boolean;
    "local_constraints.action"?: "block" | "notify";
  };
}

export interface BackupTransfer {
  status(): Promise<BackupStatus>;
  recover(): Promise<BackupStatus>;
  choose(): Promise<"selected" | "cancelled">;
  export(passphrase: string, appearance: Appearance): Promise<"saved" | "cancelled">;
  preview(passphrase: string): Promise<BackupPreview>;
  apply(request: { handle: string; keepRetention: boolean }): Promise<{ status: "restored"; appearance?: Appearance }>;
  cancel(): Promise<void>;
}

export interface StartupUpgradeState {
  phase: "checking" | "upgrading" | "preparing_protection" | "ready" | "blocked";
  message: string;
  reason?: "governed_session" | "startup_timeout";
  /** The previous startup attempt is still finishing safely. */
  retry_pending?: boolean;
}

export interface ManagedEngineStatus {
  state: "unmanaged" | "current" | "available" | "updating" | "recovery" | "blocked";
  message: string;
  recovery_impact?: string;
  components?: Array<{ name: string; state: "current" | "stale" | "missing" | "unverified" }>;
}

export interface ManagedEngineBridge {
  status(): Promise<ManagedEngineStatus>;
  reconcile(update: boolean, recover?: boolean): Promise<ManagedEngineStatus>;
  /** The result of an update that ran in the background. */
  subscribe?(listener: (status: ManagedEngineStatus) => void): Promise<() => void>;
}

export interface StartupUpgradeBridge {
  managedEngine?: ManagedEngineBridge;
  status(): Promise<StartupUpgradeState>;
  retry(): Promise<StartupUpgradeState>;
  subscribe(listener: (state: StartupUpgradeState) => void): Promise<() => void>;
}

export interface ProtectionLifecycleState {
  phase: "checking" | "active" | "preparing" | "pausing" | "paused" | "resuming" | "uninstalling" | "recovery_required";
  eligible: boolean;
  reason: string;
  message: string;
  busy: boolean;
  pending_admin?: boolean;
}

export interface ProtectionLifecycleBridge {
  status(): Promise<ProtectionLifecycleState>;
  change(action: "pause" | "resume"): Promise<ProtectionLifecycleState>;
  subscribe(listener: (state: ProtectionLifecycleState) => void): Promise<() => void>;
}

export interface AgentDownload {
  provider: string;
  phase: "downloading" | "cancelling" | "cancelled" | "failed" | "ready";
  received: number;
  total: number;
  error?: string;
}

export interface AgentDownloads {
  snapshots(): Promise<AgentDownload[]>;
  start(provider: string): Promise<AgentDownload>;
  cancel(provider: string): Promise<void>;
  subscribe(listener: (download: AgentDownload) => void): Promise<() => void>;
}

/** What the screens may ask of the shell besides running the CLI. */
export interface Platform {
  workspaceSimulation?: boolean;
  workspaceSession: import("./workspace").WorkspaceSession;
  /** Whether the Workspace can run this agent as installed. Absent where it can't be asked. */
  workspaceAgentSupport?(provider: string): Promise<AgentSupport>;
  strings: PlatformStrings;
  /** Section and settings tab IDs visible but unavailable in this app build. */
  upcoming?: ReadonlySet<string>;
  bundledSessions?: BundledSessions;
  agentDownloads?: AgentDownloads;
  protectionLifecycle?: ProtectionLifecycleBridge;
  setupPrerequisites(completed?: boolean): Promise<SetupPrerequisites>;
  setupStatus(checkRecovery?: boolean): Promise<SetupState>;
  finishOnboarding(request: SetupRequest): Promise<SetupState>;
  cancelSetup(): Promise<SetupState>;
  /** Answers "Allow administrator access?" while setup waits (`awaiting_admin`): Continue or Not now. */
  answerAdminAccess?(allow: boolean): Promise<void>;
  retrySetupRecovery(): Promise<SetupState>;
  /** Takes out the administrator-owned hooks a rolled-back setup left (`admin_cleanup`). */
  removeSetupAdminHooks(): Promise<SetupState>;
  onSetupState(listener: (state: SetupState) => void): Promise<() => void>;
  openUrl(url: string): Promise<void>;
  /** Runs `admin-apply --plan <path>` as an administrator through the signed copy inside the app. */
  runAdmin(planPath: string): CliRun;
  /** Checked before any password prompt, so a build that would refuse never offers one. */
  adminReadiness(): Promise<AdminReadiness>;
  onRelayVpnChanged?(listener: () => void): Promise<() => void>;
  /** macOS verifies cleanup inside the app. Windows hands off to the installed uninstaller. */
  uninstall:
    | { clearDesktopState(): Promise<void>; launch?: never }
    | { launch(): Promise<void>; clearDesktopState?: never };
  /** Whether OpenBox posts notifications, and the way to macOS's own notification settings. */
  notifications: NotificationsBridge;
  /** Quits the app, where the platform can: the last step after Catalyst is removed. */
  quit?: () => Promise<void>;
  installStatus(): Promise<InstallView | null>;
  onInstallStatus(listener: (view: InstallView) => void): Promise<() => void>;
  /** Replaces a newer installed CLI with this app's copy, after the developer confirmed it. */
  useBundledCli(): Promise<InstallView>;
  updateProviderCli?: () => Promise<InstallView>;
  /** Asks the developer to pick a folder; null when they cancel. */
  chooseFolder(title: string): Promise<string | null>;
  backupTransfer?: BackupTransfer;
  /** The app update window's state now; idle when updates are off. */
  updatePhase(): Promise<UpdatePhase>;
  /** Calls back on every update state change; returns the unsubscribe. */
  onUpdatePhase(listener: (phase: UpdatePhase) => void): () => void;
  /** The answer to an offered update: update now, ask again in a day, or never offer this version again. */
  updateChoose(choice: "install" | "later" | "skip"): Promise<void>;
  /** Stops a download, or closes a result. An update that was on offer is offered again after a day. */
  updateClose(): Promise<void>;
  /** Installs a downloaded, verified update whose install could not start by itself, and relaunches the app. */
  updateInstall(): Promise<void>;
  /**
   * Reports a screen or setup step for usage analytics. Never fails: the app
   * keeps it only while the developer agrees (`openbox analytics enable`) and
   * an endpoint is configured, and drops it otherwise.
   */
  track(name: AnalyticsEvent, props?: Record<string, string>): void;
  /** Whether this build has somewhere to send feedback; without it the menu item is hidden. */
  feedbackEnabled(): Promise<boolean>;
  /** Sends the developer's feedback; rejects with a sentence to show when it was not saved. */
  sendFeedback(feedback: FeedbackInput): Promise<void>;
  /** The capture ⇧⌘F took before it opened Send Feedback, once; null when there is none. */
  takeFeedbackCapture(): Promise<string | null>;
  /** macOS's interactive screenshot, for Retake: a PNG data URL, null when the developer pressed esc;
   *  rejects with "not_allowed" when Screen Recording is off (macOS has just asked for it). */
  captureScreenArea(): Promise<string | null>;
  /** Whether macOS lets OpenBox capture other apps' windows. */
  screenCaptureAllowed(): Promise<boolean>;
  /** The native app menu, only when running inside the app. Without it the window answers the menu's
   *  shortcuts from the keyboard, so a browser or the replay page can be driven the same way. */
  menu?: MenuBridge;
  /** Closing the main window while a screen has unsaved changes, only when running inside the app. */
  windowClose?: WindowCloseBridge;
}

/**
 * OpenBox's own notifications (`notify.rs`): the on/off choice is kept in the app's data folder and
 * read by the notifier on every pass. macOS still decides whether a notification OpenBox posts appears.
 */
export interface NotificationsBridge {
  /** The saved choice; on until the developer turns it off. */
  enabled(): Promise<boolean>;
  /** Saves the choice; the notifier follows it from its next notice. */
  setEnabled(enabled: boolean): Promise<void>;
  /** Opens System Settings → Notifications at OpenBox. */
  openSettings(): Promise<void>;
}

/**
 * The main window's close, held while a screen has unsaved changes (`close_guard.rs`): native
 * prevents the close and asks the page, which saves or discards, then closes the window itself.
 */
export interface WindowCloseBridge {
  /** Whether closing the window waits for the page; false lets it close as always. */
  setHeld(held: boolean): Promise<void>;
  /** Listens for a close native held; resolves once the listener is registered, with its unlisten. */
  onCloseRequested(listener: () => void): Promise<() => void>;
  /** Closes the main window now, past the hold. */
  close(): Promise<void>;
}

/** What "Send Feedback" sends: the message, an optional reply address and up to five images. */
export interface FeedbackInput {
  message: string;
  email?: string;
  /** `data:image/png;base64,…` or `data:image/jpeg;base64,…` URLs. */
  images?: string[];
  /** `openbox status`'s mode, for context. */
  mode?: string;
  /** What kind of feedback it is. */
  kind?: FeedbackKind;
  /** Whether the OpenBox and macOS versions go with it; on unless false. */
  include_versions?: boolean;
}
export type FeedbackKind = "broke" | "confusing" | "idea" | "other";

/** The usage events the app sends; the Rust side allow-lists the same names. */
export type AnalyticsEvent =
  | "app_opened" | "onboarding_step" | "screen_viewed" | "governed_session_started"
  | "tutorial_offered" | "tutorial_begin" | "tutorial_complete" | "feedback_sent"
  | "agent_protected" | "protection_scan_completed" | "decision_resolved" | "rule_changed"
  | "finops_receipt_opened";
