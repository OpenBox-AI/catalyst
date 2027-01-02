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
- Personal mode now stops five clear harms before they run: running a downloaded script that nobody read, adding a key that can sign in to your computer, sending all environment variables to a server, skipping a project's commit checks, and, on macOS and Linux, deleting your home folder or one of its main folders, such as Documents. You can change this in **Settings → Safety checks**.
- A clear rule that you set to **Ask** now asks you on the first try. Before, the agent first got advice, and you heard nothing if it then gave up. This doesn't apply while **Let my agent decide** is on.
- Files that an agent deletes in a Git project are backed up first. `openbox restore` brings them back.
- Protected files are also safe from Git commands that discard a whole folder, and Vault access ends with the chat it was given to.
- Claude cloud threads can use the Catalyst on your computer. They follow your rules, ask you in **Decisions** and add to your history. You set up the link yourself, and it is off until then. When you update from a release candidate, replace the Catalyst Cloud plugin too, or its threads stay blocked.
- The history of a Claude cloud thread now shows the result and output of each action. An action that you allowed no longer looks blocked.
- On macOS, Codex now stops an action when Catalyst is missing or was killed. If you update from 0.3, open **Agents** and choose **Update checks** next to Codex. macOS asks you to confirm it’s you, then for an administrator password.
- Updating the checks for Codex no longer damages Codex’s `config.toml` when another program has rewritten that file. If an earlier version damaged it, this update repairs it.
- The app looks for a new version every hour and asks before it updates. Choose **Update now**, **Cancel** to be asked again after a day, or **Skip this version**. It installs a new version only after it checked the signature.
- Moving or deleting the Catalyst folder in your home no longer ends your organization's checks. After you update, run `openbox init --provider <tool>` once for each organization tool. It asks for an administrator. The administrator's record also names the agent, so another enrollment on the same server is refused.
- A reply that a program your coding agent starts sends is refused where Catalyst can tell. It cannot tell a plain shell script from the agent's own hook, so such a script can still answer an ordinary hold. Hard blocks still need your confirmation in the system prompt.
- When Catalyst stops an action that sends a secret to another computer, such as all your environment variables, your reply in the chat is no longer enough to allow it. You also confirm it with Touch ID, your password or the system prompt. This also applies while **Let my agent decide** is on. Other questions still need only your reply.
- Searches limited to a file type, commands that first create a link, and a `find` whose results another command reads can no longer reach the sign-ins and signing keys that Catalyst saves on your device.
- A read-only vault grant refuses requests that ask the service to treat them as a change.
- On macOS, a background update is accepted only if it is the Catalyst app itself, signed with the release certificate.
- A chat rule such as "Do not push" now also holds a script, make target or package script that pushes or publishes. It follows a script into the files it imports, and also reads the task that `just`, `rake` or `task` runs, the program that `go run` is given, and a push made through a Git library.
- The same rule still cannot stop a compiled program that pushes. Protect the branch on the repository where a push must never happen.
- A test run that failed no longer satisfies a rule such as "run the tests before committing". On Codex this needs its session log, which ephemeral sessions do not have.
- On macOS, the Relay certificate now lasts one year instead of two and works only for the approved AI hosts. If you use the Relay, run `openbox relay disable`, update, then `openbox relay enable`. An administrator approves the new certificate.
- The Timeline no longer says that you allowed an action when only a chat reply did. It now shows whether the reply was confirmed in a system prompt.
- On macOS, Muse Code’s hooks now run the administrator-owned copy of Catalyst, and an administrator’s record says that your organization governs Muse Code. Run `openbox init --provider muse` once, or use the app, and approve one administrator prompt.
- On macOS, the saved login, API keys, workload keys and cached tokens are now encrypted. The key comes from the Keychain, which gives it to Catalyst only. Existing files are encrypted within ten minutes of the update, once the administrator-installed copy is the same version. A new sign-in is saved first and encrypted within the same time. The separate signing key files are not encrypted. An older Catalyst version cannot read the encrypted files, so sign in again after a downgrade.
- On a Mac with more than one login account, coding tools no longer send prompts or tool content to Catalyst's local telemetry port, and the Relay cannot be turned on, because another account could receive them. Catalyst turns the telemetry content off by itself within an hour, and from the next session of each tool. A Relay that is already on stays on until you run `openbox relay disable`, and `openbox doctor` warns about it. A Mac with the Guest account on, or one that is bound to a directory, counts as shared. Checks are not affected.
- When content capture is off, or Catalyst withholds an action’s content because it found a secret, the action now reaches your organization marked `content_withheld`. **Administrators:** add a policy that holds marked actions if a rule that reads commands or files is mandatory. Turning capture off now shows a warning.
- Each release now has a signed build record that ties every file to its source and build, and a list of all third-party packages.
- Claude Code now checks a certificate before it sends telemetry to Catalyst, so another account on the same computer cannot receive it by taking the port. Run `openbox init --provider claude-code` once, then start new sessions.
- When a command breaks a rule about files, the agent is now told at once even if the file was last changed some time ago. Before, it often learned only when it tried to commit.
- `openbox doctor` warns when Git on your computer could be replaced by an agent, and when turning off content capture can stop organization policies from matching.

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
