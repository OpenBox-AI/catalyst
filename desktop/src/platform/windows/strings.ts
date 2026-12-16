import type { PlatformStrings } from "../types";

const relayUnavailable = "Browser Chats isn’t available on Windows. Agent protection keeps working.";
const vaultUnavailable = "Vault isn’t available on Windows.";

// Keep the Windows catalog complete so a new macOS instruction cannot leak into it.
export const windowsStrings: PlatformStrings = {
  device: "PC",
  sidebarShortcut: null,
  feedback: { versions: "Include OpenBox version", openShortcut: "Ctrl+Shift+F", sendShortcut: "Ctrl+Enter", captureShortcut: null, capturePermission: null },
  adminTitle: "Administrator approval needed",
  adminExplain: "Windows requires administrator approval to change these settings on this PC.",
  adminApprove: "Continue",
  adminUnavailableTitle: "This copy of OpenBox can't make system changes",
  adminUnavailable: "OpenBox couldn’t get administrator approval. Your Windows settings are unchanged.",
  adminCancelled: "You closed the Windows administrator prompt. Nothing was changed. You can try again any time.",
  adminManualIntro: "Or run these commands in a terminal, then choose Check Again.",
  adminStillPending: "Windows hasn't applied the change yet. Run the commands above, then check again.",
  hooksAdmin: {
    explain: "Windows will ask for administrator approval to install OpenBox’s hooks where agents can’t switch them off.",
    unavailable: "OpenBox couldn’t get administrator approval to change the hooks. Any hooks already installed keep working.",
    stillPending: "OpenBox's hooks aren't in the administrator-owned settings yet. Try again.",
  },
  // Windows' administrator (UAC) prompt: an administrator chooses Yes; anyone else has an
  // administrator enter their name and password there. Muse Code has an administrator-owned hooks
  // file on Windows, so its row reads like the others.
  adminStep: {
    welcome: "Review what OpenBox will install. Approve the Windows administrator prompt once, when installation starts.",
    waiting: "Approve the Windows administrator prompt. If this account isn’t an administrator, an administrator enters their name and password there.",
    waitingAction: "Waiting for Approval…",
    asksOnce: "During installation, OpenBox asks for Windows administrator approval once for all selected agents.",
    enginePath: "C:\\Program Files\\OpenBox\\openbox.exe",
    museFound: "Found on this PC",
    cancelledTitle: "The administrator prompt was closed",
    cancelledBody: "OpenBox needs an administrator's approval once, to put its engine where agents can't switch it off.",
    notAdmin: "Installing OpenBox's engine needs a Windows administrator, and this account isn't one.",
    engineSignature: "Its engine isn't signed the way Windows needs before OpenBox runs it with administrator rights. This is a problem with the download, not with your PC.",
    applyFailed: "Windows ran the administrator step, but it didn't finish.",
  },
  notificationsSystem: "Windows still decides whether OpenBox's notifications appear.",
  notificationSettings: "Windows Settings",
  resourcesUnavailable: "Resource management isn’t available on Windows.",
  vault: {
    unavailable: vaultUnavailable,
    setupHint: "Leave the key blank and choose Continue to skip this step.",
    accountHint: vaultUnavailable,
    remove: vaultUnavailable,
    approve: vaultUnavailable,
  },
  uninstallRemoves: [
    "OpenBox hooks in Claude Code, Codex and Muse Code",
    "OpenBox scheduled tasks and the approval service",
    "OpenBox settings, credentials, findings and history on this PC",
  ],
  systemConfirm: "Windows asks you to confirm in the OpenBox window on the secure desktop. An agent can't answer it.",
  relayExplain: relayUnavailable,
  relayHowItWorks: relayUnavailable,
  relayAdds: [],
  relayUnavailable,
  relayConfirm: { enable: relayUnavailable, disable: relayUnavailable },
  proxyApproval: "Continue to approve the change in the Windows administrator prompt.",
};
