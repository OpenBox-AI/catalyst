import type { PlatformStrings } from "../types";

// Every macOS-specific sentence lives here so Linux and Windows can swap it.
export const macosStrings: PlatformStrings = {
  device: "Mac",
  sidebarShortcut: "⌃⌘S",
  feedback: {
    versions: "Include OpenBox and macOS versions",
    openShortcut: "⇧⌘F",
    sendShortcut: "⌘↩",
    captureShortcut: "Press ⇧⌘F any time you spot something else.",
    capturePermission: "To capture other apps with ⇧⌘F, allow OpenBox in System Settings → Privacy & Security → Screen Recording.",
  },
  adminTitle: "Administrator approval needed",
  adminExplain:
    "OpenBox needs to change the system proxy setting and trust its local certificate in the System keychain. " +
    "macOS will ask for an administrator password and may ask again to approve certificate trust.",
  adminApprove: "Continue",
  adminUnavailableTitle: "This copy of OpenBox can't make system changes",
  adminUnavailable:
    "Changing the system proxy setting and the System keychain needs a signed OpenBox app, and this one isn't. " +
    "Agent protection keeps working. Nothing was changed.",
  adminCancelled: "You closed the macOS password prompt, so nothing was changed. You can try again any time.",
  adminManualIntro: "Or make the change yourself in Terminal, then press Check Again:",
  adminStillPending: "macOS doesn't show the change yet. Run the commands above, then check again.",
  hooksAdmin: {
    explain:
      "OpenBox's hooks go in settings only an administrator can change, so an agent can't switch them off. " +
      "macOS will ask for an administrator password once.",
    unavailable:
      "Changing settings only an administrator can change needs a signed OpenBox app, and this one isn't. " +
      "Nothing was changed, and any hooks already installed keep working.",
    stillPending: "OpenBox's hooks aren't in the administrator-owned settings yet. Try again.",
  },
  adminStep: {
    welcome: "Review what OpenBox will install. Administrator approval comes when installation starts.",
    waiting: "Enter an administrator’s name and password in the macOS prompt.",
    waitingAction: "Waiting for Your Password…",
    asksOnce: "During installation, OpenBox asks for your Mac password once for all selected agents.",
    enginePath: "/Library/Application Support/OpenBox/bin/openbox",
    museFound: "Found · its hooks stay in your own settings on macOS",
    cancelledTitle: "The password prompt was closed",
    cancelledBody: "OpenBox needs an administrator's password once, to put its engine where agents can't switch it off.",
    notAdmin: "Installing OpenBox's engine needs a macOS administrator, and this account isn't one.",
    engineSignature: "Its engine isn't signed the way macOS needs before OpenBox runs it with administrator rights. This is a problem with the download, not with your Mac.",
    applyFailed: "macOS ran the administrator step, but it didn't finish.",
  },
  notificationsSystem: "macOS still decides whether OpenBox's notifications appear.",
  notificationSettings: "System Settings",
  resourcesUnavailable: null,
  vault: {
    unavailable: null,
    setupHint: "Stored in this Mac’s Keychain, never in OpenBox’s files. macOS asks you to confirm.",
    accountHint: "Saved in the Keychain on this Mac",
    remove: "Its secret is deleted from the Keychain and any access you gave to it ends now. macOS asks you to confirm.",
    approve: "Confirm in the macOS prompt to give this access.",
  },
  uninstallRemoves: [
    "OpenBox hooks in Claude Code, Codex and Muse Code",
    "The local model-call lanes and their login items",
    "The system proxy setting and the OpenBox certificate in the System keychain, if this Mac has them (asks for an administrator)",
    "The entire OpenBox home directory and all state inside it, including settings, credentials, findings and history on this Mac, the local trace included",
    "Desktop preferences, saved folders, scan results, notification history and setting, analytics identity and update choices",
  ],
  systemConfirm: "macOS asks for Touch ID or your password. An agent can't answer it.",
  relayExplain: "Watch Claude and ChatGPT in browsers and desktop apps. macOS will ask for your password.",
  relayHowItWorks:
    "OpenBox points this Mac's system proxy at a local relay and trusts its certificate in the System keychain. " +
    "Apps and browsers that follow the system proxy then send their AI requests through OpenBox, which records them " +
    "and can stop them. Every other site passes through untouched. macOS asks for an administrator password and may ask again to approve certificate trust.",
  relayAdds: [
    "Claude and ChatGPT in Safari, Chrome and other browsers",
    "The Claude and ChatGPT desktop apps",
    "Any coding agent that follows the system proxy",
  ],
  relayUnavailable:
    "This copy of OpenBox can't watch browser chats. Agent protection keeps working.",
  relayConfirm: {
    enable: "macOS asks for your administrator password, and may ask again to trust the certificate.",
    disable: "macOS asks for your administrator password.",
  },
  proxyApproval: "Continue to approve the system proxy change in macOS.",
};
