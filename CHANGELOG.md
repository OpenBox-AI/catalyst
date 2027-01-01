# Changelog

What changed for users in each OpenBox Catalyst release, newest first.

## 0.4.0

- Catalyst has a new desktop app for macOS and Windows. It replaces the 0.3 app when you update, and keeps your setup, history, rules and connected agents. Choose your light or dark theme once more after the update.
- The Workspace is made for reading. Open any chat of Claude Code, Codex or Muse to see the conversation, what the agent did and what Catalyst decided. Very long chats open and scroll without waiting.
- Pages, filters and searches show their results sooner.
- Workspace and Home list only the chats you wrote in, with their subagents and anything that waits for your answer. Sessions that agents, scripts or Catalyst itself started are under **All activity** in the Workspace menu.
- Catalyst’s background services use much less memory on computers with many processor cores.
- When you only ask an agent to list or count files, **Goal & rules** no longer shows your planning and development rules as pending. Paths in a Mac’s temporary folder no longer show as a redacted secret.
- When a rule that warns describes how to work and also says what not to do, such as “Scout the code first. Do not keep legacy code.”, Catalyst now reminds your agent of the whole rule and checks only the “do not” part. Reading files no longer shows “Rule check could not decide” because of such a rule.
- The app no longer needs Microsoft WebView2 on Windows.
- Personal mode now stops four clear harms before they run: running a downloaded script that nobody read, adding a key that can sign in to your computer, sending all environment variables to a server, and skipping a project's commit checks. You can change this in **Settings → Safety checks**.
- A clear rule that you set to **Ask** now asks you on the first try. Before, the agent first got advice, and you heard nothing if it then gave up. This doesn't apply while **Let my agent decide** is on.
- Files that an agent deletes in a Git project are backed up first. `openbox restore` brings them back.
- Protected files are also safe from Git commands that discard a whole folder, and Vault access ends with the chat it was given to.
- Claude cloud threads can use the Catalyst on your computer. They follow your rules, ask you in **Decisions** and add to your history. You set up the link yourself, and it is off until then. When you update from a release candidate, replace the Catalyst Cloud plugin too, or its threads stay blocked.
- The history of a Claude cloud thread now shows the result and output of each action. An action that you allowed no longer looks blocked.
- On macOS, Codex now stops an action when Catalyst is missing or was killed. If you update from 0.3, open **Agents** and choose **Update checks** next to Codex. macOS asks you to confirm it’s you, then for an administrator password.
- Updating the checks for Codex no longer damages Codex’s `config.toml` when another program has rewritten that file. If an earlier version damaged it, this update repairs it.
- The app looks for a new version every hour and asks before it updates. Choose **Update now**, **Cancel** to be asked again after a day, or **Skip this version**. It installs a new version only after it checked the signature.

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
