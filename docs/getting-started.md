# Getting started

Install Catalyst, connect one coding tool, and verify a fresh session before
adding the rest. See [what setup changes](footprint.md) for files, processes,
and network destinations.

Catalyst needs Git 2.34 or newer on your `PATH`. Check yours with `git --version`.
Catalyst finds each repository's rule files through Git and blocks the agent's
actions there when it cannot. With Git older than 2.36, that includes a
repository that has a line break in a worktree path.

## Choose a setup route

- **Desktop** provides guided setup and a visual test. Follow [Desktop setup](#desktop-setup).
- **Terminal** users on macOS or Linux can follow [CLI setup](#cli-setup).
- **Already set up?** Jump to [agent and terminal commands](#using-catalyst-through-an-agent).

## Desktop setup

1. Get the desktop app for your OS and CPU from the public
   [OpenBox Catalyst releases](https://github.com/OpenBox-AI/catalyst/releases)
   if available. On macOS, choose `OpenBox-arm64.zip` for Apple silicon or
   `OpenBox-amd64.zip` for Intel. On [Windows](#windows-install-for-all-users),
   choose the installer ending in `windows-arm64-setup.exe` or
   `windows-x64-setup.exe` for your processor. A CLI archive does not contain the app. On macOS, you can
   also [build Desktop from this checkout](contributing.md#desktop-development-macos).
2. On **Choose your agents**, select one coding tool. Wait for any download,
   select **Sign in…** and follow the provider’s instructions.
3. When you see **Signed in · Ready**, choose a model under **AI check**.
   Review **What is sent?**, then choose **Turn on Catalyst**.
4. Review **Allow background checks?** and choose **Continue**. Complete
   the system prompt. App analytics start on. To turn them off, open
   **Settings → Privacy → Share app analytics**. Initial setup can download a local Jev model.
5. Check **Agents** for **Checks on**, then start a fresh chat in your coding
   tool and look for it in **Overview → Recent chats**.
   [Try a first session](user-guide.md#set-up-and-verify-your-first-session)

For organization enrollment, confirm the [Developer role](#2-have-the-developer-role)
and follow [organization setup](#3-connect-your-organization). Self-hosted
installations need both backend and core URLs.

### Check for updates

Choose **Check for Updates…** in the Catalyst menu, or wait for the automatic
check at launch and then every hour. When there is a new version, Catalyst
opens a window with three choices:

- **Update now** downloads the update, installs it and restarts Catalyst. If a
  Workspace session is open, close it, then choose **Install and relaunch**.
- **Cancel** hides the window for one day. Cancelling the download does the same.
- **Skip this version** hides that version for good. Catalyst asks again when a
  later version is out. To install a skipped version, choose
  **Check for Updates…**.

Stable builds offer only newer stable releases.
A release candidate (RC) checks the public GitHub release list at
`api.github.com` and offers the newest stable version above your installed
version. If none qualifies, it offers the newest higher RC. For example,
0.3.0-rc.10 prefers 0.3.0 over 0.4.0-rc.1.

Older builds through 0.3.0-rc.11 check only the stable feed. To move from one
of those builds to a newer RC, install it once from
[Catalyst releases](https://github.com/OpenBox-AI/catalyst/releases).

### After an update

Reopen Desktop yourself. On a configured Mac with active protection, an update
installs the resource service if it was missing. A paused setup stays paused.
If launch reports **Reopen Catalyst yourself**, quit and launch from
the Dock or Finder. Follow the recovery message if a background check times out.

On a Mac, Catalyst updates its checks in the background after you approve this
once. If it asks, choose **Update checks** and enter your Mac password. It asks
when the [browser relay](operations.md#the-relay-is-optional-macos) is on, or
when its service is turned off in **System Settings → Login Items & Extensions**.
Turn the relay off before you choose **Update checks**.

**Agents → Catalyst background service** shows the result. On Windows, approve
each update there. Compatible updates retain approvals and authenticated rule modes.

**Repair checks** can replace the macOS approval key. Read the impact before
approving and re-confirm affected approvals or rule modes afterward. For
interrupted recovery, reopen the same build. If asked for a signed package,
install a trusted signed release. Verify a fresh session after the card
shows **Up to date**.

On Windows, if the Codex row offers **Set up** after an update, select it
and approve the administrator prompt. This replaces older hook commands that
can open a console for each Codex event. Choose **Verify → Use
Catalyst’s copy** to confirm that Codex sends a fresh event. To see when each
hook ran, open a recorded session’s **Timeline → Technical log** and inspect a
`hook.in` row for its event type and timestamp. Codex hooks also run when
Windows PowerShell is locked to Constrained Language mode. Only in that mode
does a missing Catalyst engine let Codex tool calls through instead of
blocking them.

### Windows: install for all users

Windows may show **Unknown publisher** for a self-signed installer. Before
granting administrator access, compare the signing certificate's SHA-256
fingerprint with the one below. It applies to v0.3.2 and stays the same until
a release announces a new certificate.

```text
14:7B:14:07:98:2F:9B:6C:87:4D:5F:71:16:8D:2F:E3:74:69:A8:E9:B8:60:41:CC:41:4D:A2:04:B1:3B:5B:8B
```

In PowerShell, this prints the installer's fingerprint without the colons.

```powershell
(Get-AuthenticodeSignature .\OpenBox_0.3.2_windows-x64-setup.exe).SignerCertificate.GetCertHashString('SHA256')
```

If they differ, do not run the installer. If you got this page and the installer
from the same place, confirm the fingerprint with your administrator too.
Catalyst checks the pinned signer without installing a Windows root certificate.

The Windows installer installs the Catalyst app for every account on the
machine, under `C:\Program Files\OpenBox Desktop`, and asks for administrator
rights once. Setup's administrator step needs that location: Windows raises
only a Catalyst CLI that sits where only an administrator can change it and
that carries Catalyst's pinned signature. That step then copies the engine the
managed hooks run into its own folder, `C:\Program Files\OpenBox`
([where the hooks go](#where-the-hooks-go)), which the app never installs
into. The engine is removed only by `openbox uninstall`'s administrator
step, together with the managed hooks that run it. An unsigned installer
cannot complete that step or repair approval after an interrupted setup.
See [Windows uninstall recovery](operations.md#windows-desktop).

If an earlier Catalyst build is installed for your account only, the installer
removes it first and keeps your settings, sign-in and history. If you approve
the prompt with a different administrator account, as a standard Windows
account must, the installer cannot see your account's copy. After it finishes,
quit that copy from the tray and run
`"%LOCALAPPDATA%\OpenBox\uninstall.exe" /UPDATE`, which removes it and keeps
your data. Do not remove it from **Installed apps** instead: a full uninstall
also deletes your Catalyst settings and history.

## Using Catalyst through an agent

In your project directory, ask the agent to check version, health, and the
current session. Desktop setup installs the CLI at these paths.

**macOS**

```bash
"$HOME/.local/bin/openbox" version --json
"$HOME/.local/bin/openbox" status --json
"$HOME/.local/bin/openbox" session show --json
```

On Windows, use the desktop-installed CLI from PowerShell:

```powershell
& "$env:USERPROFILE\.local\bin\openbox.exe" version --json
& "$env:USERPROFILE\.local\bin\openbox.exe" status --json
& "$env:USERPROFILE\.local\bin\openbox.exe" session show --json
```

### What an agent can do

Agents can read the current project’s status, safety settings, and session.
Use your **own terminal** for the machine-wide session list. Sign-in, changing
protected settings or session goals, and administrator prompts require a
person. For a numbered hold, follow the [instructions in the coding chat](operations.md#agent-decisions-for-catalyst-denials).
Check the exit status and validate the JSON response before continuing. A
`governed_session` refusal requires human action.

## CLI setup

### Before you start

Sign in to Claude Code, Codex, or Muse Code. Have an administrator available
to install the managed hooks. Personal mode works without an organization account.
For Organization mode, ask your administrator for the Developer role,
organization name, and platform URLs.

### 1. Install

**macOS source checkout.** Install the [build prerequisites](contributing.md#set-up).
From the repository root, build the CLI and its matching native confirmation
helper. Follow the pin instructions printed by the installer for a local
development build. Older archives without the helper cannot perform protected
changes.

```bash
OPENBOX_SRC="$PWD" bash install.sh
"$HOME/.local/bin/openbox" version
```

For the short commands below, add the install directory to this terminal’s PATH:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

**Linux and standalone macOS releases.** Install GitHub CLI independently
with support for `gh release verify` and `gh release verify-asset`. Authenticate
to github.com if needed. Choose the [immutable v0.3.2 release](https://github.com/OpenBox-AI/catalyst/releases/tag/v0.3.2)
or a later immutable release that retains the same installer checks. Earlier
installers, including v0.3.0-rc.11, lack these checks. In Bash or zsh, paste
the following block and enter the tag when prompted. The commands verify the
installer before running it.

```bash
(
  set -eu
  repo=github.com/OpenBox-AI/catalyst
  printf '%s' 'Release tag (vX.Y.Z) ' >&2
  IFS= read -r tag </dev/tty
  [[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]] || exit 1
  gh release verify "$tag" --repo "$repo"
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  gh release download "$tag" --repo "$repo" --pattern install.sh --dir "$work"
  gh release verify-asset "$tag" "$work/install.sh" --repo "$repo"
  OPENBOX_VERSION="$tag" bash "$work/install.sh"
)
```

The installer verifies the checksums and archive against the same GitHub
release, checks SHA-256 and requires the OpenBox publisher, executable
identifiers and hardened runtime on macOS. If verification fails, stop.
For development, explicitly build from a trusted checkout as shown above.

The [installer](../install.sh) documents version and install-directory
overrides. On Windows use the [all-users desktop route](#windows-install-for-all-users).

### 2. Have the Developer role

**Organization only.** Ask an organization administrator to assign the Developer
role and initialize the organization’s identity provider. Sign in as yourself.

### 3. Connect your organization

```sh
openbox auth
```

Confirm both API URLs, enter the organization name, then open the displayed
device-login URL and verify its code. Keep the hosted defaults only for the
hosted platform. The saved enrollment login is encrypted on macOS. On Windows and Linux it is plaintext and can be read by
processes running as you. [Login scope and expiry](credentials-and-secrets.md#your-saved-login)

### 4. Govern a tool

For a signed-in organization, run the command for the tool you want.
Repeat only for other tools you intend to enroll.

```sh
openbox init --provider codex
```

Use `claude-code` or `muse` in place of `codex` for those tools. Complete
the administrator prompt. If your organization requires MFA, complete the
additional browser login on the same machine.

If the Terminal CLI needs Jev-Style files that are missing beside it,
setup checks `/Applications/Catalyst.app` on macOS, followed by the older
`/Applications/OpenBox.app` location. On Windows it checks `OpenBox Desktop`
under Program Files. It uses that
package only when the two CLI files match byte for byte. If setup reports a
missing matching bundle, run setup from the installed app.

An existing tool identity is reused. To move a registered agent from another
machine, use the adoption prompt in your own terminal and provide its agent
ID, API key, and workload private-key file. Keep those credentials out of chat.

### Standalone mode (no account)

Skip organization sign-in. From your **own terminal**, run:

```sh
openbox init --provider codex --standalone
```

Repeat for another provider if needed. Personal mode keeps governance records
off the organization platform. Configured model providers still receive eligible
context. [Data and privacy](data-and-privacy.md#standalone-mode)

### Mode

An organization can lock `mode` to `cloud` in managed settings. A locked mode
takes precedence over local configuration, environment overrides, and
`--standalone`. [Deploy managed settings](../deployments/managed/README.md)

### Where the hooks go

Managed hooks and their engine live in administrator-owned locations. Your
own hooks can continue alongside them. An older user-level installation may
need another `init` to migrate. On macOS and Linux, Muse’s hooks remain in
its user settings. See the [per-provider paths](../deployments/managed/README.md#where-catalysts-hooks-go).
Linux has no code signatures: the administrator step installs only the CLI you
ran it from, and trusts that CLI as `install.sh` verified it. Windows requires the pinned signer
and a protected install location.

#### Development builds (macOS)

Only pin a build you trust and built yourself. Use the exact administrator
command printed by `install.sh` for the CLI it installed. A rebuilt development
engine has a different identity. A plain `go build` does not supply the
hardened signed engine and confirmation helper.

For a development **Desktop** build, use **Repair checks** when offered.
If the outgoing engine cannot transfer authenticated rule choices, Desktop
stops before replacing it. Keep the installed engine or use a compatible
signed build. Deliberately re-enrolling with a new key invalidates old
approvals and confirmed safety lowerings. Verify each tool and re-confirm
affected rule modes. [Desktop engine upgrade and recovery](../desktop/README.md)

**Downgrades** require a separate administrator decision on every system.
An administrator can authorize one downgrade by writing the exact target
version to `allow-engine-downgrade` in the administrator-owned Catalyst
directory (`/Library/Application Support/OpenBox`, `/opt/openbox`, or
`%ProgramData%\OpenBox`). Only administrators may write that file. The
install consumes a matching authorization. Remove an unused one.

### Codex differences

Codex uses administrator-owned requirements. It cannot pause a tool call for
approval, so an unresolved request blocks that call. A tool-call halt refuses
that call. A prompt halt stops the session. Hook payloads omit tool output.
[Provider coverage](coverage.md)

### Muse Code differences

Muse needs version 1.4.0 or later. Restart open sessions after setup.
On macOS and Linux the hooks are in `~/.config/muse/settings.json`. Windows
uses the managed hooks file and requires native verification. Re-running
`init` updates older hook sets and the telemetry service.

Muse’s telemetry is redirected to the local receiver and uninstall attempts
to restore the prior setting. A policy that disables telemetry can prevent
capture. Oversized hook events can bypass the hook entirely. Review
[Muse capture](data-and-privacy.md#muse-code) and
[verified integration limits](../internal/adapters/muse/README.md).

### 5. Confirm it

```sh
openbox doctor
openbox status --summary --json
```

Review each tool’s identity, hook status, recording services, and any reported
remediation. Start a new session in a project, then run `openbox session show --json`
from that directory. If nothing appears, check **Agents → Open diagnostics**
or [troubleshooting](operations.md#troubleshooting).

## Enroll scoped repository instructions

To preview repository instructions as rule candidates, run
`openbox rules candidates --provider codex --repo <absolute-working-directory>`.
Choose `codex`, `claude-code`, or `muse`. The preview shows the original file
and line, text, path scope, an example matching path, and any saved rule it
would replace. Inspect the original context before choosing a paragraph or
list item. Run the same command with `--confirm <candidate-id>` from your
own terminal to enroll it. This requires native developer confirmation and
uses the ordinary local rule compiler and probation policy. Existing active
Catalyst rules need no enrollment. The source files are never edited.
Changed source text requires a fresh preview and confirmation. A saved rule
remains in effect until changed or removed. When a changed paragraph moves
to a different line, review the old saved rule separately.
Discovery uses the default repository filename order documented for
[Codex](https://learn.chatgpt.com/docs/agent-configuration/agents-md),
[Claude Code](https://code.claude.com/docs/en/memory), and
[Muse Code](https://dev.meta.ai/docs/muse-code/configuration). It walks
from the checkout root to the selected directory. It omits machine-wide
instructions, imports, and custom client settings. A candidate does not
establish that a provider actually loaded the source. Confirmed rules use
normal Catalyst scopes across providers and the clone's linked worktrees.

## Next steps

- <a id="safety-check"></a>[Safety check](operations.md#safety-check)
- <a id="scan-this-mac"></a>[Scan this Mac](operations.md#scan-this-mac)
- <a id="changes-that-lower-protection"></a>[Changes that lower protection](operations.md#changes-that-lower-protection)
- <a id="settings"></a>[Settings](operations.md#settings)
- <a id="test-a-claude-code-safety-finding"></a>[Test a Claude Code safety finding](operations.md#test-a-claude-code-safety-finding)
- <a id="automation-and-ci"></a>[Automation and CI](operations.md#automation-and-ci)
- <a id="where-files-live"></a>[Where files live](operations.md#where-files-live)
- <a id="model-call-lanes"></a>[Model-call lanes](operations.md#model-call-lanes)
- <a id="the-relay-is-optional-macos"></a>[The relay is optional (macOS)](operations.md#the-relay-is-optional-macos)
- <a id="enforcement-in-practice"></a>[Enforcement in practice](operations.md#enforcement-in-practice)
- <a id="approvals"></a>[Approvals](operations.md#approvals)

<a id="local-goal-and-constraint-memory-macos"></a>
- <a id="goal-and-constraint-memory"></a>[Goal and constraint memory](operations.md#goal-and-constraint-memory)
- <a id="protect-files-for-one-session"></a>[Protect files for one session](operations.md#protect-files-for-one-session)
- <a id="answering-a-goal-drift-block"></a>[Answering a goal-drift block](operations.md#answering-a-goal-drift-block)
- <a id="uninstall"></a>[Uninstall](operations.md#uninstall)
- <a id="troubleshooting"></a>[Troubleshooting](operations.md#troubleshooting)
