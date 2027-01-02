import type { PlatformStrings } from "../types";

// Every macOS-specific sentence lives here so Linux and Windows can swap it.
export const macosStrings: PlatformStrings = {
  device: "Mac",
  sidebarShortcut: "⌃⌘S",
  feedback: {
    versions: "Include Catalyst and macOS versions",
    openShortcut: "⇧⌘F",
    sendShortcut: "⌘↩",
    captureShortcut: "Press ⇧⌘F any time you spot something else.",
    capturePermission: "To capture other apps with ⇧⌘F, allow Catalyst in System Settings › Privacy & Security › Screen Recording.",
  },
  adminTitle: "Administrator approval needed",
  adminExplain:
    "To see your browser chats, Catalyst needs to route web traffic through itself on this Mac. macOS will ask for your password.",
  uninstallAdmin: {
    explain: "Catalyst needs your password to put your network settings back.",
    unavailable: "This copy of Catalyst can’t finish removing itself. Download Catalyst again from openbox.ai, then remove it from there.",
    retryIntro: "To finish in Terminal instead, use the updated CLI. Quit Catalyst first, then run this command and approve the administrator prompt.",
  },
  adminApprove: "Continue",
  adminUnavailableTitle: "This copy of Catalyst can’t make system changes",
  adminUnavailable:
    "This copy of Catalyst isn’t allowed to change system settings. Download it again from openbox.ai. " +
    "Agent checks keep working. Nothing was changed.",
  adminCancelled: "You closed the macOS password prompt, so nothing was changed. You can try again any time.",
  adminManualIntro: "Or make the change yourself in Terminal, then press Check again:",
  adminStillPending: "macOS doesn’t show the change yet. Run the commands above, then check again.",
  hooksAdmin: {
    explain:
      "Catalyst puts its checks where only an administrator can change them, so an agent can’t turn them off. " +
      "macOS will ask for an administrator password once.",
    unavailable:
      "This copy of Catalyst isn’t allowed to change system settings. Download it again from openbox.ai. " +
      "Nothing was changed, and Catalyst keeps checking your agents.",
    stillPending: "Catalyst’s checks aren’t locked in yet. Try again.",
  },
  adminStep: {
    welcome: "Review what Catalyst will install. Administrator approval comes when installation starts.",
    waiting: "Enter an administrator’s name and password in the macOS prompt.",
    waitingAction: "Waiting for your password…",
    asksOnce: "macOS will ask you for administrator approval.",
    laterUpdates: "Later updates to these checks install by themselves. Catalyst accepts only newer versions signed by OpenBox.",
    enginePath: "/Library/Application Support/OpenBox/bin/openbox",
    museFound: "Found · set up in your own settings",
    userHooks: ["muse"],
    cancelledTitle: "The password prompt was closed",
    cancelledBody: "Catalyst needs an administrator’s password once, so agents can’t switch its checks off.",
    notAdmin: "Setting up Catalyst needs an administrator account, and this one isn’t. Ask whoever manages this Mac.",
    engineSignature: "This download of Catalyst is damaged. Download it again from openbox.ai. (Your Mac is fine.)",
    applyFailed: "The administrator step didn’t finish. Try again.",
  },
  notificationsSystem: "macOS still decides whether Catalyst’s notifications appear.",
  notificationSettings: "System Settings",
  resourcesUnavailable: null,
  vault: {
    unavailable: null,
    setupHint: "Stored in this Mac’s Keychain, never in Catalyst’s files. macOS asks you to confirm.",
    accountHint: "Saved in the Keychain on this Mac",
    remove: "Its secret is deleted from the Keychain and any access you gave to it ends now. macOS asks you to confirm.",
    approve: "Confirm in the macOS prompt to give this access.",
  },
  uninstallRemoves: [
    "Catalyst’s checks in Claude Code, Codex and Muse Code",
    "Catalyst’s background apps that count usage",
    "The network settings Catalyst changed for browser chats, if this Mac has them (asks for an administrator)",
    "All of Catalyst’s settings, sign-ins, findings and history on this Mac",
    "App preferences, saved folders, Security Check results, notifications, analytics ID and update choices",
  ],
  systemConfirm: "macOS asks for Touch ID or your password. An agent can’t answer it.",
  relayExplain: "Check Claude and ChatGPT chats in your browser and desktop apps. macOS will ask for your password.",
  relayHowItWorks:
    "Catalyst routes this Mac’s web traffic through itself so it can see these chats. Nothing is sent anywhere else. " +
    "To see Claude chats, set up Claude Code first; for ChatGPT, set up Codex. Some apps may bypass Catalyst. macOS asks for an administrator password, and may ask again.",
  relayAdds: [
    "Claude and ChatGPT in Safari, Chrome and other browsers",
    "Claude Desktop and Codex",
    "Other coding agents, where supported",
  ],
  relayUnavailable:
    "This copy of Catalyst can’t see browser chats. Agent checks keep working.",
  relayConfirm: {
    enable: "macOS asks for your administrator password, and may ask again.",
    disable: "macOS asks for your administrator password.",
  },
  proxyApproval: "Continue, then enter your password when macOS asks.",
};
