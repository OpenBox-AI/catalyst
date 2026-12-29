import { invoke, isTauri } from "@tauri-apps/api/core";
import { listen } from "@tauri-apps/api/event";
import { open } from "@tauri-apps/plugin-dialog";
import { openUrl } from "@tauri-apps/plugin-opener";
import { createBridge, tauriTransportFor } from "../cli/bridge";
import { isDevLoopbackUrl } from "./login-url";
import type { MenuBridge, MenuState } from "./menu";
import { stringsFor } from "./strings";
import { disabledWorkspace, type WorkspaceReply } from "./workspace";
import type { AgentDownload, AdminReadiness, InstallView, ManagedEngineStatus, NotificationsBridge, Platform, StartupUpgradeBridge, StartupUpgradeState, UpdatePhase, WindowCloseBridge } from "./types";

const admin = createBridge(tauriTransportFor("run_admin"));
/** Sent by `update.rs` on every update state change. */
const UPDATE_EVENT = "openbox://update";
/** Sent by the app menu with the chosen item's id (platform/menu.ts). */
const MENU_EVENT = "menu";

/** The native app menu; absent when this page runs outside the app (`vite dev` in a browser). */
const appMenu: MenuBridge | undefined = isTauri()
  ? {
      listen: (onCommand) => listen<string>(MENU_EVENT, (e) => onCommand(e.payload)),
      setState: (state: MenuState) => invoke("set_menu_state", { state }),
    }
  : undefined;

/** Sent by `close_guard.rs` when it held a close for the page's unsaved changes. */
const CLOSE_REQUESTED_EVENT = "openbox://close-requested";

const windowClose: WindowCloseBridge | undefined = isTauri()
  ? {
      setHeld: (held) => invoke("set_close_held", { held }),
      onCloseRequested: (listener) => listen(CLOSE_REQUESTED_EVENT, () => listener()),
      close: () => invoke("close_main_window"),
    }
  : undefined;

/** `notify.rs`'s choice and System Settings link; the settings URL is built natively, so the
 *  window's opener scope stays `https:` only. */
const notifications: NotificationsBridge = {
  enabled: () => invoke<boolean>("notifications_enabled"),
  setEnabled: (enabled) => invoke("set_notifications_enabled", { enabled }),
  openSettings: () => invoke("open_notification_settings"),
};

export const startupUpgrade: StartupUpgradeBridge = {
  managedEngine: {
    status: () => invoke("managed_engine_status"),
    reconcile: (update, recover) => invoke("reconcile_managed_engine", { update, recover }),
    subscribe: (listener) => listen<ManagedEngineStatus>("openbox://managed-engine", (e) => listener(e.payload)),
  },
  status: () => invoke("startup_upgrade_status"),
  retry: () => invoke("retry_startup_upgrade"),
  subscribe: (listener) => listen<StartupUpgradeState>("openbox://startup-upgrade", (e) => listener(e.payload)),
};

export const tauriPlatform: Platform = {
  workspaceAgentSupport: (provider) => invoke("workspace_agent_support", { provider }),
  workspaceSession: isTauri() ? async (request) => {
    try {
      return await invoke<WorkspaceReply>("workspace_session", { request: { ...request, version: 1 } });
    } catch {
      // The host may have accepted the action before the connection failed. Never replay it here.
      return { kind: "unsupported", reason: "ambiguous" };
    }
  } : disabledWorkspace,
  strings: stringsFor(navigator.userAgent),
  upcoming: isTauri() && import.meta.env.TAURI_ENV_PLATFORM === "windows"
    ? new Set(["vault", "relay"])
    : undefined,
  bundledSessions: {
    launch: (provider, workspace, external = false) => invoke("launch_bundled_agent", { provider, workspace, external }),
    status: (attempt) => invoke("bundled_protection_status", { attempt }),
    restart: (attempt) => invoke("restart_bundled_protection", { attempt }),
    cancel: (attempt) => invoke("cancel_bundled_protection", { attempt }),
  },
  protectionLifecycle: {
    status: () => invoke("protection_lifecycle_status"),
    change: (action) => invoke("change_protection_lifecycle", { action }),
    subscribe: (listener) => listen<import("./types").ProtectionLifecycleState>("openbox://protection-lifecycle", (e) => listener(e.payload)),
  },
  setupPrerequisites: (completed = false) => invoke("setup_prerequisites", { completed }),
  agentDownloads: {
    snapshots: () => invoke("runtime_downloads"),
    start: (provider) => invoke("start_runtime_download", { provider }),
    cancel: (provider) => invoke("cancel_runtime_download", { provider }),
    subscribe: (listener) => listen<AgentDownload>("openbox://agent-download", (e) => listener(e.payload)),
  },
  setupStatus: (checkRecovery = false) => invoke("setup_status", { checkRecovery }),
  finishOnboarding: (request) => invoke("finish_onboarding", { request }),
  cancelSetup: () => invoke("cancel_setup"),
  answerAdminAccess: (allow) => invoke("answer_admin_access", { allow }),
  retrySetupRecovery: () => invoke("retry_setup_recovery"),
  removeSetupAdminHooks: () => invoke("remove_setup_admin_hooks"),
  onSetupState: (listener) => listen<import("./types").SetupState>("openbox://setup", (e) => listener(e.payload)),
  openUrl: (url) => {
    if (isDevLoopbackUrl(url)) return invoke<void>("open_dev_login_url", { url });
    if (!url.startsWith("https://") && !url.startsWith("mailto:")) return Promise.reject(new Error("Catalyst only opens secure (https) and email links."));
    return openUrl(url);
  },
  // The transport sends the plan path as the single argument; Rust checks it.
  runAdmin: (planPath) => admin.runCli([planPath]),
  adminReadiness: () => invoke<AdminReadiness>("admin_readiness"),
  onRelayVpnChanged: isTauri() ? (listener) => listen("openbox-relay-vpn-changed", listener) : undefined,
  uninstall: import.meta.env.TAURI_ENV_PLATFORM === "darwin"
    ? { clearDesktopState: () => invoke("clear_desktop_state") }
    : {
        launch: async () => {
          if (import.meta.env.TAURI_ENV_PLATFORM !== "windows") {
            throw new Error("A desktop uninstaller is available on macOS and Windows.");
          }
          await invoke("launch_uninstaller");
        },
      },
  installStatus: () => invoke<InstallView | null>("install_status"),
  onInstallStatus: (listener) => listen<InstallView>("openbox://install", (e) => listener(e.payload)),
  useBundledCli: () => invoke<InstallView>("use_bundled_cli"),
  updateProviderCli: () => invoke<InstallView>("update_provider_cli"),
  updatePhase: () => invoke<UpdatePhase>("update_phase"),
  onUpdatePhase: (listener) => {
    const off = listen<UpdatePhase>(UPDATE_EVENT, (e) => listener(e.payload));
    return () => void off.then((f) => f());
  },
  updateChoose: (choice) => invoke("update_choose", { choice }),
  updateClose: () => invoke("update_close"),
  updateInstall: () => invoke("update_install"),
  track: (name, props) => void invoke("analytics_track", { name, props }).catch(() => undefined),
  feedbackEnabled: () => invoke<boolean>("feedback_enabled"),
  sendFeedback: (feedback) => invoke("feedback_send", { feedback }),
  takeFeedbackCapture: () => invoke<string | null>("feedback_take_capture"),
  captureScreenArea: () => invoke<string | null>("feedback_capture"),
  screenCaptureAllowed: () => invoke<boolean>("feedback_capture_allowed"),
  chooseFolder: async (title) => {
    const picked = await open({ directory: true, multiple: false, title });
    return typeof picked === "string" ? picked : null;
  },
  backupTransfer: isTauri() ? {
    status: () => invoke("backup_status"),
    recover: () => invoke("recover_backup"),
    choose: () => invoke("choose_backup"),
    export: (passphrase, appearance) => invoke("export_backup", { passphrase, appearance }),
    preview: (passphrase) => invoke("preview_backup", { passphrase }),
    apply: (request) => invoke("apply_backup", { request }),
    cancel: () => invoke("cancel_backup"),
  } : undefined,
  notifications,
  quit: () => invoke("quit_app"),
  menu: appMenu,
  windowClose,
};
