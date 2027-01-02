import type { PlatformStrings } from "../types";

const relayUnavailable = "Browser chats aren’t available on Windows yet. Agent checks keep working.";
const vaultUnavailable = "Vault isn’t available on Windows.";

// Keep the Windows catalog complete so a new macOS instruction cannot leak into it.
export const windowsStrings: PlatformStrings = {
  device: "PC",
  sidebarShortcut: null,
  feedback: { versions: "Include Catalyst version", openShortcut: "Ctrl+Shift+F", sendShortcut: "Ctrl+Enter", captureShortcut: null, capturePermission: null },
  adminTitle: "Administrator approval needed",
  adminExplain: "Windows requires administrator approval to change these settings on this PC.",
  adminApprove: "Continue",
  adminUnavailableTitle: "This copy of Catalyst can’t make system changes",
  adminUnavailable: "Catalyst couldn’t get administrator approval. Your Windows settings are unchanged.",
  adminCancelled: "You closed the Windows administrator prompt. Nothing was changed. You can try again any time.",
  adminManualIntro: "Or run these commands in a terminal, then choose Check again.",
  adminStillPending: "Windows hasn’t applied the change yet. Run the commands above, then check again.",
  hooksAdmin: {
    explain: "Windows will ask for administrator approval so agents can’t switch Catalyst’s checks off.",
    unavailable: "Catalyst couldn’t get administrator approval. Nothing was changed, and Catalyst keeps checking your agents.",
    stillPending: "Catalyst’s checks aren’t locked in yet. Try again.",
  },
  // Windows' administrator (UAC) prompt: an administrator chooses Yes; anyone else has an
  // administrator enter their name and password there. Muse Code has an administrator-owned hooks
  // file on Windows, so its row reads like the others.
  adminStep: {
    welcome: "Review what Catalyst will install. Approve the Windows administrator prompt once, when installation starts.",
    waiting: "Approve the Windows administrator prompt. If this account isn’t an administrator, an administrator enters their name and password there.",
    waitingAction: "Waiting for approval…",
    asksOnce: "Windows will ask you for administrator approval.",
    laterUpdates: null,
    enginePath: "C:\\Program Files\\OpenBox\\openbox.exe",
    museFound: "Found on this PC",
    userHooks: [],
    cancelledTitle: "The administrator prompt was closed",
    cancelledBody: "Catalyst needs an administrator’s approval once, so agents can’t switch its checks off.",
    notAdmin: "Setting up Catalyst needs an administrator account, and this one isn’t. Ask whoever manages this PC.",
    engineSignature: "This download of Catalyst is damaged. Download it again from openbox.ai. (Your PC is fine.)",
    applyFailed: "The administrator step didn’t finish. Try again.",
  },
  notificationsSystem: "Windows still decides whether Catalyst’s notifications appear.",
  notificationSettings: "Windows Settings",
  resourcesUnavailable: "On Windows, Catalyst stops runaway commands but doesn’t manage memory.",
  vault: {
    unavailable: vaultUnavailable,
    setupHint: "Leave the key blank and choose Continue to skip this step.",
    accountHint: vaultUnavailable,
    remove: vaultUnavailable,
    approve: vaultUnavailable,
  },
  uninstallRemoves: [
    "Catalyst’s checks in Claude Code, Codex and Muse Code",
    "Catalyst’s background tasks",
    "All of Catalyst’s settings, sign-ins, findings and history on this PC",
  ],
  systemConfirm: "Windows asks you to confirm on a separate screen. An agent can’t answer it.",
  relayExplain: relayUnavailable,
  relayHowItWorks: relayUnavailable,
  relayAdds: [],
  relayUnavailable,
  relayConfirm: { enable: relayUnavailable, disable: relayUnavailable },
  proxyApproval: "Continue to approve the change in the Windows administrator prompt.",
};
