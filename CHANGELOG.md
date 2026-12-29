# Changelog

What changed for users in each OpenBox Catalyst release, newest first.

## 0.3.4

This release has security fixes. Update as soon as you can, then start new agent sessions.

- Settings inside a project can no longer change which Catalyst install checks your Personal sessions, or where those checks are sent.
- Coding agents are refused when they try to read or change the sign-ins and signing keys that Catalyst saves on your device.
- Catalyst runs Git from a trusted location and ignores file monitor programs that a repository names in its Git settings.
- `openbox safety show` now says what Lockdown does in Personal mode: it warns, like Recommended.
- Setup and Settings now say that prompts, replies and commands are saved on your device by default, unencrypted, and how to turn that off.
- Catalyst asks you about a rule conflict only when the action is critical. For a harmless one your agent gets one correction.
- A rule against pushing now also catches a push hidden inside another command.
- The command line downloads include the licence notices for the rules and third-party parts.
- Live Workspace chats now start in the official app on macOS and Windows. Earlier releases showed “Live Workspace chats are unavailable” on every computer. Claude Code chats need a Claude Team plan for now.
- New installs share app analytics by default, never your code or prompts. To turn this off, go to **Settings → Privacy → Share app analytics**. If you update from an earlier version, your current setting stays.
- On macOS, Catalyst asks for an administrator password once more to update its protected checks. After that, new versions of the checks install in the background. Repairs still ask for the password.

## 0.3.2

- When a rule you give in chat forbids a critical action, such as "do not publish anything", Catalyst now asks you before that action runs, even when its on-device check is off or unsure.
- On macOS, Catalyst confirms some explicit limits directly, such as "edit only this file" or a protected database, and asks you before an action breaks one. On Windows the on-device check still decides these.
- Catalyst checks your goal and the most relevant rules first, so they are less likely to be missed when time runs out.
- Publishing dry runs with npm, pnpm and cargo no longer count as publishing under a chat rule.
- Your coding agent gets a reminder when its edits drift from your goal.
- The standalone command line tool now reports the correct version. In 0.3.1 it reported 0.3.1-rc.1.
