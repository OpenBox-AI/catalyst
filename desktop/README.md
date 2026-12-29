# OpenBox Catalyst desktop app

Use the [user guide](../docs/user-guide.md) to install and operate Desktop. This page is for developers working on the Tauri shell, React screens or native package.

[Develop locally](#develop) · [Preview safely in a browser](#the-web-page)

<a id="how-it-talks-to-openbox"></a>

## How it talks to the Catalyst CLI

The CLI owns governance and writes. The native runner accepts allowlisted commands, and the read-only store bridge can serve versioned history views. A missing or stale view falls back to the supported CLI read or refresh. The hooks keep working when the desktop window closes.

```mermaid
flowchart LR
  ui["Desktop screen"] --> bridge["Tauri bridge"]
  bridge -->|cached history| store[("Read-only views")]
  bridge -->|commands and fallback reads| cli["Catalyst CLI"]
  cli -->|reads and writes| state[("Local Catalyst state")]
```

[CLI bridge](src/cli/bridge.ts) · [Native command validation](src-tauri/src/argv.rs) · [Store reader](src-tauri/src/store.rs)

On macOS, Desktop uses its bundled CLI for Browser Chats changes and `status --summary`. This keeps the VPN check consistent across Settings and background notifications even when coding tools still use a different installed engine.

An interrupted macOS uninstall can leave no configured agents to trigger a startup upgrade. Uninstall and its administrator verification use the app’s bundled CLI unless the installed CLI is newer. This lets an updated app finish removal without reinstalling protection.

## Information architecture

| Work on | Start here |
|---|---|
| Navigation and screens | [Shell](src/Shell.tsx), [screen implementations](src/screens/) and the [user guide](../docs/user-guide.md) |
| Activity, decisions and session history | [Timeline contract](../api/timeline.v1.schema.json), [bridge types](src/cli/timeline-types.ts) and [timeline screen](src/screens/SessionTimeline.tsx) |
| Live peers and handoffs | [Live Now](src/screens/LiveNow.tsx) and [coordination boundaries](../docs/architecture.md#coordination-and-vault) |
| Protection, Vault and resources | [Capabilities and platform limits](../docs/capabilities.md) |
| Backup, restore and export | [Data controls](../docs/local-data-and-privacy.md) |
| Per-page tours | [Tour steps](src/ui/tours.ts), [tour engine](src/ui/tour.ts) and onboarding tours |

## Commit stamping

Desktop shows Git hook readiness and whether each agent can record commits. These checks answer different questions. Follow [commit stamping and verification](../docs/lineage.md#commit-stamping-is-automatic) before claiming a commit is attributable.

## Wording

Use **Personal** and **Organization** for modes, **Protected** for an active agent and **Paused** when protection is paused. Use title case for buttons, menus, tabs and dialog titles. Use sentence case for descriptions, labels and errors. Add an ellipsis when the action first needs more input.

Use `useDevice()` for “this Mac” or “this PC” and [platform strings](src/platform/strings.ts) for system prompts and keyboard shortcuts. The browser preview follows the browser’s operating system. To check both sets of wording on one computer, open [the Windows simulation](http://127.0.0.1:1430/?data=sim&os=windows) or [the macOS simulation](http://127.0.0.1:1430/?data=sim&os=macos). The same `os` option works with fixtures. It changes the wording only.

In the Windows desktop app, Resources, Vault and Settings → Browser Chats are disabled. Hover or focus a disabled entry to see **Upcoming**. Windows setup skips Vault and goes directly from **First scan** to **Agent Sync**. The [Tauri platform](src/platform/tauri.ts) controls availability separately from preview wording.

The Agent Sync switch in setup saves the choice for each selected agent, including when only Codex is selected. If a save fails, setup names the affected agents. Toggling again retries those agents.

## Appearance

The app follows the system appearance until the user chooses a theme. Compose screens from the [app kit](src/ui/) and [stock shadcn components](src/components/ui/). Keep upstream tokens unchanged, use the [theme mapping](src/styles/theme.css) and run the [component stock check](scripts/shadcn-stock-check.sh) for component changes.

## Session alignment

Show the hook's last observed session policy, its source and its observation time separately from the current configured mode. An environment override can make them differ. Treat an inconclusive check, a developer decision and an observed execution as distinct. [Coverage](../docs/coverage.md#desktop-coverage-observations)

## Security baseline

The webview has no general-purpose shell or filesystem access. Keep checks in the [native command boundary](src-tauri/src/argv.rs) even when the UI validates inputs. For approval-sensitive work test the paired, signed helper. A plain Go build cannot establish its identity. [Contributor invariants](../docs/contributor-invariants.md)

## Administrator steps and notifications

1. Startup inspects prerequisites. **Continue** on **Allow background checks?** starts the [native setup transaction](src-tauri/src/setup.rs) after any model confirmation. Personal setup prepares Jev alongside local installation. Organization setup prepares any required Jev model before the first administrator step, which provisions the protected engine and signing key before login. A separate administrator step installs the selected hooks after agent initialization. Interrupted setup uses the saved recovery journal.
2. An existing install compares its CLI and helpers with the bundle and preserves a newer compatible runtime. On a configured Mac with active protection, upgrade also repairs a missing resource service. [Startup upgrade](src-tauri/src/startup_upgrade.rs)
3. Use the [administrator boundary](src-tauri/src/admin.rs) for managed hooks or protected changes. On macOS a root service installs later check updates without a prompt. Update decision Quitting Desktop leaves protection active. Explicit Pause persists until Resume.
4. Test [notifications](src-tauri/src/notify.rs), optional analytics and [user-submitted feedback](src-tauri/src/feedback.rs) with their own consent and delivery paths. Browser fixtures do not exercise native prompts.

## Develop

For native builds, check the [Jev prerequisites](../docs/contributing.md#test-the-autonomous-action-judge-with-jev-style) first.
Before updating Tauri plugins, review the [temporary D-Bus patches](patches/README.md) and their Linux tests.

Follow [contributor setup](../docs/contributing.md#desktop-development-macos) for Go,
Node, Rust and macOS prerequisites. Run these commands from `desktop/`:

```bash
npm ci
./scripts/sync-fixtures.sh          # after a CLI golden changes
npx vitest run                    # UI tests against the CLI's JSON goldens
npm run lint                      # typecheck
cargo test --locked --manifest-path src-tauri/Cargo.toml  # runner, allow-list and installer tests
npm run web:build                 # dist-web/openbox-web.html: the simulated app, one offline file
```

Run one interactive route at a time, from `desktop/`, and stop its server with
Ctrl-C when finished:

```bash
npm run tauri dev                 # compiles the bundled CLI, then runs the app
```

When testing sign-in with `npm run tauri dev`, the identity provider can use HTTP on
`localhost` or a loopback IP address. Packaged apps require HTTPS for sign-in links.

Or use `npm run web` for the browser UI on `http://127.0.0.1:1430` (see below).
The browser UI is live by default and can change your actual Catalyst setup.
Use `http://127.0.0.1:1430/?data=sim` to work with the in-memory simulation.

### The web page

From `desktop/`, run `npm run web`, then choose a URL. Stop the server with Ctrl-C.

| Data source | URL | Effect |
|---|---|---|
| Simulation | `http://127.0.0.1:1430/?data=sim` | In-memory setup and changes. No developer state is read or written. |
| Fixtures | `http://127.0.0.1:1430/?data=fixtures&section=Workspace` | Repeatable screen states for visual checks. |
| Live (default) | `http://127.0.0.1:1430/` | Executes the installed CLI or `OPENBOX_BIN`. Writes change the real machine. |

Native installation, notifications and updates need the installed app. `npm run web:build` produces the offline simulation. [Live bridge](src/web/live/server.ts) · [Fixture options](src/web/fixtures.ts)

### Workspace conversation trial

Drag the right edge of the chat list, or focus the divider and use the
Left and Right Arrow keys. The list keeps its share of the whole window
as you resize it, within limits that keep both panes usable. Click the chevron
halfway down the divider to hide the list. Click the chevron on the left
edge of the chat to reopen the list at the same proportion.
In compact windows, use **Browse projects** to open the list.

Workspace groups recorded sessions from linked Git worktrees under the main
checkout when Git metadata identifies it. Independent clones stay separate.
If the link cannot be verified, Workspace shows the recorded folder. Each
session still opens in its own checkout.

Expand a session to see recorded subagents. A child appears on its own
if its parent cannot be identified. Searching or filtering expands matching branches.
The **Workspace view** menu starts on **Legacy list**, where **Show background
chats** reveals recorded background tasks. Four optional views let you
inspect session origins while coverage for external agents is being verified.

| View | What appears |
|---|---|
| Chats | Confirmed Workspace and external conversations, their linked children and sessions waiting for your decision |
| Unconfirmed | Records without enough evidence, including unsupported client modes, older sessions and children missing a parent |
| Background | Confirmed tasks such as Codex security scans and Muse reminder observers, with linked children |
| All activity | All retained sessions available to Workspace, including earlier suggestions hidden in Legacy list |

External chats can appear after the agent saves evidence of an interactive
turn. Claude Code needs a human-origin turn, Codex needs a matching interactive
thread with a submitted turn, and Muse Code needs a matching terminal history
entry. A provider may omit or rotate this evidence. Check **Unconfirmed** if a
conversation is missing. These indicators help organize chats and cannot
authenticate who sent a message.

The agent, search and status filters still apply. Clear filters or open
**Decisions** to check for other waiting actions. Switch back to **Legacy
list** if the connected CLI lacks the new views. Changing views preserves history.

From your own terminal, use `openbox session list --json --workspace-view chats`.
The accepted views are `chats`, `unconfirmed`, `background` and `all`. Add
`--workspace-agent claude-code`, `--workspace-agent codex` or `--workspace-agent muse`
to narrow a view before pagination. The existing `--all` flag disables pagination.
View responses include `workspace_view`, `origin_version` (1) and an `origin_reason`
on each record. Omitting the view preserves the existing list contract.

In the offline build or simulation, open **Workspace → New Session**, choose
Codex and send “Update README”. Allow the simulated request to see the diff.
Type `$` for Codex skills or `/` for commands. Claude Code uses `/`.
These examples use in-memory scenarios. Browser live mode and nested practice
sessions cannot launch agents.

The native trial uses [runtime qualification](src-tauri/src/workspace/qualification.rs).
The macOS and Windows apps can start a conversation with a verified agent installation. Release and debug builds follow the same rule. Muse Code requires
a verified Meta subscription with Keychain sign-in and no API key override. Check the account and trusted folder before
starting. The first message is optional. After starting, select a command with
the arrow keys and Enter or Tab, then press Enter to send. Shift+Enter adds a
line. Escape dismisses the list. Stop requests cancellation. An agent permission
applies only to that request. Selecting a session under **Projects** or
**Project activity** returns you to its open conversation when Workspace
can identify a single connected match. Otherwise, you see read-only history.
Drafts and open conversations are held in memory for the app session.

In a qualified native session you can also do the following.

- Choose, paste or drop text and images. For a supported recording, select
  timestamped frames and check the previews before sending. Audio and other
  frames stay out of the message. The composer accepts up to eight items
  within an 88 KiB encoded attachment budget. Use a smaller crop if needed.
- Type `@src/main.rs:2-8` to preview lines from the trusted project. Confirm
  the selection before sending. A changed selection needs a fresh preview.
- Queue a follow-up during a turn. Editing pauses the queue. Check pending
  decisions, interruptions and connection errors before resuming it.
  Ask and Plan stay unavailable without verified provider tool restrictions.
- Open **Review changes** to compare the folder with the start of the
  conversation or inspect one of the latest four turns. A revision request
  shares the file path, side, line number, review version and comment.
  Refresh and reselect the line if the comparison changed. Command exit
  codes alone cannot establish which tests passed.
- Use **Manual recovery preview** to compare earlier text before closing.
  The comparison can include edits by other people or tools. Coverage is
  bounded and automatic undo is unavailable. Quitting discards checkpoints,
  queued work and live approvals. Recorded history remains read-only.

See [Workspace privacy](../docs/data-and-privacy.md#workspace-desktop-trial)
for what stays in memory and what reaches the agent.

To test Catalyst decisions in simulation, start Claude Code or Codex and send
“Review protected README”. Choose **Review in Governance** or open **Decisions**
to answer the same request. **Allow Once** records a decision. Verify execution
separately in Timeline. The simulation does not modify files.

Live Governance requires the provider-confirmed session ID, agent, project and
matching Catalyst reference. Missing evidence leaves the conversation unlinked.
**Check Connection** reads the original run again without submitting the draft.
A disconnected process may require a new session. A confirmed account change
clears in-memory conversations. Catalyst and the agent may retain their own
records. A managed engine that cannot be verified as current prevents a live
start. Check Protection before retrying.
