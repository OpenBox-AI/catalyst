# Provider coverage

Check the [Claude Code](../internal/adapters/claude-code/capabilities.go), [Codex](../internal/adapters/codex/capabilities.go) and [Muse Code](../internal/adapters/muse/capabilities.go) profiles for supported hooks. Use the [evidence table](#5-evidence-what-is-proven-and-by-what) to distinguish a tested mapping from behavior observed in a live provider.

## Desktop coverage observations

1. Run `openbox status --json` to inspect hook installation and the latest coverage observations.
2. Check the observation time and provider version. A managed hook can be installed without having run. Missing data from an older CLI stays unknown.
3. For a specific decision, open the session timeline. The last observed goal policy belongs to that session. A policy verdict alone does not prove execution or OS isolation.

## 1. Lifecycle coverage matrix

All three adapters handle session start/end, prompts, pre-tool calls, tool results and subagent starts. The differences below affect what a consumer can safely infer.

| Surface | Claude Code | Codex | Muse Code |
|---|---|---|---|
| Tool outcome | Separate success and failure hooks | Post-tool output alone does not establish success | Separate success and failure hooks. Post-tool runs asynchronously. |
| Permission denial event | Auto-mode classifier denials only | No corresponding event | No corresponding event |
| API error | `StopFailure` | No corresponding event | `StopFailure`, without error text |
| Turn end | Reply, eligible thinking and usage | Reply, eligible thinking and usage | Reply and eligible thinking. Usage comes from telemetry. |
| Pre-send model gate | No native hook | No native hook | `PreLLMCall` can refuse the request. `PostLLMCall` supplies finish metadata. |
| Commit evidence | Git post-commit hook | Same | The [Git hook tests](../cmd/openbox/commitmuse_test.go) cover session lookup by tool-use ID. The Muse profile still reports `commit.binding` as unsupported. Live attribution remains unverified. |

Claude's additional lifecycle hooks are [signals](../internal/adapters/claude-code/hookevent.go). `WorktreeCreate` is deliberately excluded because its stdout belongs to the worktree creator. Muse folds a child into the parent's run only when a journal link exists. [Muse fixtures and remaining gaps](../internal/adapters/muse/README.md)

## 1a. `/clear` and `--resume` are different, and only one continues a run

For Claude Code, `/clear` starts an unrelated session. `--resume` continues the session with a new run ID linked to its predecessor, carrying the goal forward. A prior HALT applies only to the old run. A turn stop or compaction does not mean the session ended. Muse resume behavior varies by version and entry point. If the first observed event lacks a session start, its adapter can open the run.

Wire lineage and local memory are separate. A reported clear starts fresh on Claude Code, Codex and Muse Code. Repository, personal and organization policies still apply. To keep your goal and temporary constraints, type `OpenBox continue after clear` as a standalone prompt immediately before clearing. Clear within two minutes without another prompt. A changed ID requires one eligible session ending within ten seconds in the same checkout, provider and agent. Codex and Muse may omit a specific end reason. Check the carried memory with `openbox session show`. Session approvals and file protection presets expire even when the provider reuses the ID. [Local session memory](local-data-and-privacy.md)

## 1b. Model-call coverage matrix

| Provider | Usage evidence | Boundaries |
|---|---|---|
| Claude Code | OTLP and turn records | Content depends on capture and the available local records. The macOS relay sees only traffic following the system PAC. |
| Codex | OTLP completion records and turn deltas | The relay becomes the elected producer only after an observed call through the committed PAC. A shared-host request needs an unambiguous carrier. |
| Muse Code | OTLP `model_call` records | Turn hooks do not carry usage. On measured Muse 1.4.15, the tool ignored the system PAC. The pre-send gate is separate from usage. |

Browser Chats on macOS recognizes Claude conversation completions and ChatGPT conversation submissions with a valid conversation or first-message identifier. They use the privacy settings of Claude Code and Codex respectively. A first ChatGPT message remains separate if the server does not supply a usable conversation ID. Browser chats cannot elect the Codex tool relay. Codex Responses calls require their own thread identifier and election evidence.

For Claude’s split requests, Catalyst matches a submitted prompt to a streamed text reply by conversation and assistant message ID. It keeps one pending prompt per conversation in memory for matching for up to ten minutes. An acknowledgment, a history read or an incomplete stream alone cannot establish a completed turn. Clients using other protocols or bypassing the system proxy may be absent. [Check the relay](operations.md#the-relay-is-optional-macos)

One elected lane reports a model call. Hooks, telemetry and relay use distinct activity IDs so one producer cannot silently overwrite another. Capture-off omits bodies. A missing call or body is a coverage gap. [Lane architecture](architecture.md#model-call-lanes) · [Wire mapping](mapping.md#model-turns)

## 2. Field-derivation rules

Use native IDs to correlate tool attempts. Tool class and MCP server come from the native tool name. Status requires a native outcome. A string that looks like a failure is insufficient evidence. Model/token fields depend on available usage and FinOps settings. Text, thinking and tool bodies follow capture and redaction policy. [Field homes](mapping.md#3-field-homes-where-every-deveventspan-field-goes)

## System scan coverage

One-shot Scan checks eligible installed or governed agents and known project roots. A project is known when an agent had a session in it during the last week, or when Catalyst saw one of its connected tools. Your home folder, folders that no longer exist and projects of sessions excluded from recording are left out. When no project is known, the result says that no project folder was checked.

Claude Code and Codex readers inspect supported hook, MCP, instruction and skill locations.

- **Claude Code.** Besides hooks, the scan reads the settings that run a command: `statusLine`, `subagentStatusLine`, `fileSuggestion`, `apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport`, `gcpAuthRefresh`, `otelHeadersHelper` and `proxyAuthHelper`. In your own settings it also reads `customHeadersHelper`, `processWrapper` and `sshHostCommands`, and in managed settings `policyHelper`. It reads subagents and custom commands in `.claude/agents` and `.claude/commands`, up to five folders deep, with the hooks and MCP servers that they define. Subagents and commands of plugins are not read and count as additional instructions in `not_covered`.
- **Codex.** In your own `config.toml` the scan also reads `notify`, `otel.headers_helper` and the sign-in commands of model providers, which Codex ignores in a project. It reads the instructions of custom agents in `agents` and a project's `.codex/agents`.
- **Muse Code.** Its documentation names no other setting that runs a command, and no folder for subagents or custom commands.

For Codex that includes the hooks and MCP servers in a project's own `.codex/config.toml` and `.codex/hooks.json`; the same files in folders inside a project are not read and are reported as a gap. Muse Code reads supported hook and MCP configurations, the project files `AGENTS.md`, `CLAUDE.md`, `.agents/AGENTS.md`, `.claude/CLAUDE.md` and `.agents/memory/MEMORY.md`, its own skills and the skill folders it shares with Claude Code and Codex. Muse Code documents no location for personal rules and memory or for plugin skills, so those remain gaps, as do remote MCP identities and unknown project roots.

`not_covered` lists what the scan never reads for each agent. It does not make the scan incomplete. The outcome is `partial` only when something in scope was skipped, shortened or unavailable, and `incomplete_kinds` names the kinds affected.

```sh
openbox scan --json
```

Read `not_covered` and any incomplete coverage before interpreting a clean result. Optional deep scanning needs Semgrep and configured rule packs. A model review adds advice. [Artifact discovery and limits](../internal/safety/systemscan/) · [Runtime checks](operations.md#safety-check)

## Coordination across agents

Claude Code, Codex and Muse Code receive local peer context at session start and
on prompts when the peer summary changes. Claude Code and Codex can also
receive an overlap notice after an observed edit. Muse records the edit, but its
asynchronous post-tool hook cannot deliver a notice at that point. These notes
give agents context and do not block edits or reserve files.

Local peers across linked worktrees do not require a resource service. Optional
Organization presence uses that service to exchange summaries with the platform.
The [shared hook logic](../internal/adapters/common/hookflow/multiplayer.go)
owns what triggers a note. See personal handoffs
and team presence for the separate boundaries.

## Resource lane, vault and storage cleanup coverage

The resource lane, the vault
run on macOS and Linux. On Windows, the scheduled scanner runs runaway protection only: the rows below about a refused retry, a stopped command and the reminder apply there, the other lane rows do not. It has not been tested on a real Windows computer yet. Scratch storage also has a Windows implementation using the scheduled scanner. Native Windows qualification is pending. Every step
fails open: a lane that is absent, slow or of another version lets the call go
on, and none of these steps decides a governance verdict. A memory hold is
applied only after the safety check and the local and per-call checks have let
the call through.

| Hook step | Claude Code | Codex | Muse Code |
|---|---|---|---|
| Lease gate before a heavy shell command | `PreToolUse` on `Bash` and `Monitor` | `PreToolUse` on its shell tools (`shell`, `exec_command`, `local_shell`) | `PreToolUse` on its shell tool |
| Renew leases and pass on the lane's questions | `PostToolUse`, `UserPromptSubmit` (as `additionalContext`) | `PostToolUse`, `UserPromptSubmit` | `UserPromptSubmit`, `PreLLMCall` (its `PostToolUse` is async, so it only renews there) |
| Run marker and process limit (not on Windows) | `SessionStart`, through `CLAUDE_ENV_FILE` | none: it would have to change the command, and saved permission rules would stop matching | none, for the same reason |
| Refuse an unchanged retry of a command that ran away | `PreToolUse` | `PreToolUse` | `PreToolUse` |
| Tell the agent that a command was stopped | `PostToolUse`, `PostToolUseFailure`, `UserPromptSubmit` | `PostToolUse`, `UserPromptSubmit` | `UserPromptSubmit`, `PreLLMCall` |
| Remind once of an unfixed runaway | in the `Stop` hold (queued in Personal mode) | same | same |
| Release resource leases | `SessionEnd` | `SessionEnd` (clamped to 3 s by Codex; the lane is asked first) | `SessionEnd` |
| End the Vault access the chat's agent process was given | `SessionEnd`, before the leases (0.4 s of the hook's 1 s) | same | same |
| Scratch folder told at session start | `SessionStart`, and `TMPDIR` pointed at it through `CLAUDE_ENV_FILE` | `SessionStart`, told only (no session environment file) | `SessionStart`, told only |
| Record paths a call created | `PreToolUse` / `PostToolUse` on write tools and shell commands | same | same |
| Ask once to clean up | in the `Stop` hold (queued as an advisory in Personal mode) | in the `Stop` hold | in the `Stop` hold |
| Record an end for the observed run | `SessionEnd`, in a detached `openbox storage collect` | same (detached because Codex clamps `SessionEnd` to 3 s) | same (detached because Muse ends the hook as the session exits) |
| Vault | `openbox vault run`, which any agent's shell can call; approval only in the Catalyst app, Touch ID on macOS | same | same |

What these do not cover: a heavy command started outside a shell tool call
(by the developer, or by a program the agent started earlier) gets no lease
and is found only by the lane's sweep, then asked about; a path created by a
glob, a variable or a template is not recorded, since what it becomes is not
known before the call runs; an end event alone cannot authorize a move. Only a managed producer can release verified disposable output automatically. Unclassified files remain available for review.

### Runaway protection coverage

The stop runs in the resource
lane and is the same for every agent. What was tested so far:

| | macOS arm64 | macOS x64 | Windows arm64 | Windows x64 |
|---|---|---|---|---|
| Claude Code | Automated tests only | Not tested | Not tested | Not tested |
| Codex | Automated tests only, stop only | Not tested | Not tested | Not tested |
| Muse Code | Automated tests only, stop only | Not tested | Not tested | Not tested |

The automated tests end real, capped groups of processes and drive each agent's
hook code. A capped replay of the incident behind this feature ended in about
three seconds on macOS arm64. None of this runs a live agent session. Windows
support is built and tested only with made-up processes, not on a real Windows
computer. On Linux x64, the same automated tests pass, including those that end
real, capped groups of processes. Linux arm64 is built but not tested.

## 3. Bounded non-goals

- Codex hosted tools and `write_stdin` can lack a pre-tool hook. Muse post-tool notices cannot stop an action that already ran.
- On macOS and Linux, a missing or killed Catalyst engine stops gated Codex actions. If a hook times out, Codex runs the action. Setup adds this to older installs with one administrator prompt.
- A missing hook, model call, tool result or file event does not prove that nothing happened. Catalyst never synthesizes a successful result from silence.
- Native hooks and model-call lanes cover different surfaces. Compaction signals do not reveal what was discarded. Subagent boundaries do not supply a complete process tree.
- The macOS relay depends on system proxy participation. A client can bypass it. Filesystem access by other processes running as the developer remains outside this boundary.
- The local telemetry and Relay ports (8789 and 8790) are fixed, because each tool’s settings and the macOS proxy setting name them. On a computer that several people sign in to, another account can hold a port while the service is down and receive that tool’s telemetry, or serve a different proxy script. Setup, `openbox doctor` and `openbox status` check that the telemetry listener is yours, and `openbox relay` checks the Relay’s certificate. They report a stranger. They cannot stop a tool from sending to it. After a return to a release from before this check, that release’s own service is reported as a stranger too, because it cannot answer; update Catalyst, or delete `telemetry-listener.key` from the Catalyst home. Both ports also refuse requests addressed to any name but this computer’s, so a tool in a container that exports to `host.docker.internal` is not recorded. On a Mac with more than one login account (hidden accounts do not count), setup therefore turns off prompts, tool details and tool content in Claude Code’s telemetry, does not connect Codex telemetry, which always carries tool arguments and output, and refuses the Relay. Muse Code telemetry carries no content and is unchanged. Hooks record and check as before. If an account is added after setup, the telemetry service turns the same content off when it next starts, and within an hour while it runs. Sessions that are open keep their settings until they restart, and the Relay stays on until you run `openbox relay disable`. `openbox doctor` warns about both. Token counts, model names and other metadata still go to that port. Claude Code is the exception from the next setup on: Catalyst gives it a certificate authority and a second port (8791) that answers with a certificate only your account holds the key for. Claude Code checks it first, and sends nothing to another program on that port. This was measured with Claude Code 2.1.358. Sessions that were open before keep the first port until they restart. Codex and Muse Code have no such setting and keep the first port. If Claude Code’s settings already name certificate authorities of your own, Catalyst leaves them and keeps the first port.
- Muse’s gated hooks install a deny-only `onFailure` handler for crashes, timeouts and invalid answers. Missing or rejected hooks, a missing failure handler or oversized events can still leave a gap. Its session-log reconciliation can record this gap after the fact. Recorded fixtures and manual observations do not establish current live parity.

## 4. Enforcement posture

### Personal mode

Catalyst checks active rules, goal alignment, protected paths and runtime security before dispatch. A first denial holds the action. For eligible findings Catalyst offers a correction first. A clear rule set to **Ask** asks you on the first try instead, unless **Let my agent decide** is on. Repeating the same action starts the usual review, or runs with a warning when only a [rule from the chat](operations.md#rules-from-the-chat) without a critical effect held it. Claude Code also accepts numbered replies in a background session’s main chat. This exception does not extend to print or SDK runs. Depending on the finding and the **Let my agent decide** setting, the acting agent or developer may authorize a matching retry. Reviewable security findings include an outbound personal-data transfer and a blocking bundled ATR match from a complete scan. The agent cannot release protected-path denials or explicit exact rule blocks. With that setting off, releasing an exact block requires separate system confirmation. Ordinary **Ask Me** rules are eligible for agent review only when it is on. Native permissions still apply. [Agent decisions for Catalyst denials](operations.md#agent-decisions-for-catalyst-denials)

Claude Code and Codex receive the decision context where supported. Muse
receives an ALLOW reason on its next context-capable hook when the tool event
has no context field. An allowed action gets no text when no check has anything
to say about it. The local record still shows the decision. Browser-only relay findings are recorded locally when no
coding harness hook is available.

### Organization mode

After local checks permit dispatch, each gated prompt or tool call needs an Organization verdict. A failed delivery denies that call. Only HALT latches future calls in the run. The adapter can tighten a native decision and cannot override a provider denial. Permission checks only refuse where the provider supports that response. [Gated-call sequence](architecture.md#a-gated-tool-call-step-by-step) · [Native response contracts](../internal/adapters/)

| Provider | Developer notice on a gated call |
|---|---|
| Claude Code | Pre-tool warnings and refusals in the transcript. A native ask shows its own question. |
| Codex | Pre-tool and refused permission-request notices in the terminal or app hook details. A halt appears as a block. |
| Muse Code | The adapter omits the pre-tool developer notice because acceptance of that response field remains unverified. [Measured context surfaces](../internal/adapters/muse/testdata/probe-1.4.15/README.md) |

Claude Code and Codex can additionally report [organization-authored rule facts](../internal/orgconstraints/). This path is separate from the shared platform gate.

## 4a. Local constraint coverage

Catalyst runs applicable exact rules locally. Jev evaluates eligible semantic rules and goal alignment on-device, including with content capture off. Private activities withhold the action body. A verified read can skip a change-only rule or goal check. Read restrictions still apply. Unknown paths, missing evidence and inconclusive judgments do not count as passes.

| Judged check | Decisive violation | Jev is inconclusive | Check could not run |
|---|---|---|---|
| Repository or personal rule set to `warn` or `allow` | Warn | Recorded only | Warn |
| Repository or personal asking rule (`acknowledge`) | Hold | Warn | Warn if `on_timeout` is `allow`, otherwise hold |
| Repository or personal rule written as `block` or `approve` | Hold | Hold | Warn if `on_timeout` is `allow`, otherwise hold |
| Session rule | Hold | Recorded only | Warn |
| Goal conflict | Hold under a blocking alignment policy, otherwise warn | Recorded only | Warn |

An exact rule set to `warn` never holds a match: the action proceeds with a warning that names the rule. An exact `block` or asking rule holds a match. An exact check that cannot evaluate the action holds it whatever the rule's action, because it cannot rule the action out. The exception is a shell command whose file changes cannot be read, described next.

### Script edits checked after they run

A command such as a Python script or a `sed` with a computed file name does not show which files it changes. When the rule only asks about files, Catalyst lets the command run and then checks what changed:

- If a file breaks the rule, the agent is told which one and to undo or fix it.
- `git commit` and `git push` are refused until the files follow the rule, or while they cannot be checked.
- If Catalyst cannot see every changed file in time, for example on a busy computer, the agent is told that the check is still open. The files are then checked at the next commit or push.
- A `warn` rule never holds the commit.

The security checks still run before the command. This applies to repository, personal and session rules, not to organization rules. Catalyst still holds the command itself when it could not check the result: content capture is off or the action is private, the command keeps running in the background, it also commits, pushes, uploads, publishes or deploys, the rule reads something other than files, or it covers files that Git ignores. A script that commits or uploads without saying so in the command is not seen beforehand; a commit made that way is still checked at the next `git commit` or `git push`. The wait belongs to one session. Design record

### Rules that read earlier actions

An exact rule can read the session's earlier actions, for example "run the tests before committing". An action counts once the agent reports that it ran. A refused action never counts.

| Agent | Action that ran | Action that failed | Refused action |
|---|---|---|---|
| Claude Code | Counted on `PostToolUse` | Counts against a rule, never for it (`PostToolUseFailure`) | Not counted |
| Codex | Counted on `PostToolUse`, also when a command still runs in the background | Counts against a rule, never for it (exit code in the Codex session log, read before the next action) | Not counted |
| Muse Code | Counted on `PostToolUse` | Counts against a rule, never for it (`PostToolUseFailure`) | Not counted |

A test run that failed does not satisfy "run the tests before committing", and it still counts for "after X, never Y". A failed command does satisfy a rule about file edits, so that failing tests do not stop the edit that repairs them. On Codex the exit code comes from the last 4 MiB of the session log. Without that log, as in an ephemeral session, a failed run counts as a success. A command that hides its own failure, such as `go test || true`, counts as a success everywhere. A missing action is never read as proof that it did not happen. The check then cannot be evaluated: Catalyst holds the action, and an organization rule follows its own unavailable policy. This happens when the evidence is gone past the last 200 actions, 256 KiB of text or 24 hours, after a session is resumed, and for text that was not kept. In a long session, a rule of the form "after X, never Y" can hold every Y. Codex sessions excluded from recording keep no text, so such a rule usually cannot be decided there. [Fields and limits](../internal/constraints/checkinput/README.md#earlier-calls) · [What is stored](data-and-privacy.md#earlier-actions-for-rules)

A probation rule records what it would have done without holding the action. Workflow reminders supply context. A background Jev review is advisory. For a live Catalyst security check, an uncertain ATR or Proof finding can request one synchronous Jev decision. A risk result holds under Enforce and warns under Monitor. A safe result clears only the uncertainty. Off skips that check. A timeout, unavailable worker, full queue or inconclusive score records a gap. With a locked check or Lockdown the gap also holds under Enforce or warns under Monitor. Without either, an outage or timeout adds no notice. An inconclusive score warns the agent and lets the action run, except for a match on MCP shell syntax alone, which stays quiet. The answer window is at most eight seconds. A lane without a review channel retains its native enforcement behavior. A deterministic protection or organization policy can still deny the same call. [Rule outcomes](../internal/adapters/common/hookflow/catalyst-action.go) · [Review and retry](operations.md#agent-decisions-for-catalyst-denials)

### What the Proof readers see

The readers classify one tool call from its own arguments. Claude Code, Codex and Muse calls use the same readers.

| Tool call | What is read |
|---|---|
| Native shell, including PowerShell and argument lists | The decoded command line |
| File and patch tools | The operation and its target path. The text of an edit is never read as a command |
| MCP tool with a command line | The command line, as for a native shell |
| MCP tool with separate arguments, such as `kubectl` or a cloud API | The named arguments of the operations the readers know |
| Message to another agent, a prompt or a result | Not read here. The ATR rules still scan it |
| Any other tool, or arguments that do not decode | Not evaluated. The ATR rules still scan it |

The home folder comes from the managed runtime. `$HOME` in a POSIX shell command, or a variable set from it, resolves to that folder. The working directory comes from the provider and only resolves relative names. It never makes a target safe. A live check follows links, so a sample folder that links to a credential file is still a credential read. The hosts do not supply an authenticated identity for a database or a cloud account, or a verified list of active agent files. Checks that need them do not run.

Claude Code's `Monitor` tool runs a command and reports its output. Catalyst reads, checks and records such a call as a `Bash` command that runs in the background. A `Monitor` call that opens a WebSocket runs no command and is not read as one. For a command in the background, Claude Code reports only that it started. A rule that needs an earlier command, such as a test run, counts it from then on.

Deleting the home folder or one of its main personal folders, such as Documents, is a finding. On macOS and Linux, Personal mode [stops it](operations.md#clear-harms) when the command spells out the folder. So is writing a macOS login item. Deleting a folder deeper inside or removing a login item is not. Self-protection denies a change to the Catalyst data folder from a POSIX shell, a file tool or the native PowerShell tool. It also refuses the same `openbox` commands in PowerShell as in a POSIX shell, and changes to a repository rule file under the same conditions. In PowerShell it also reads a literal encoded command, a script file up to 256 KiB, a list or table that the command splats, and a change to `OPENBOX_MODE`. It cannot read encoded text or a splatted table that is only known when the command runs, a relative script path after a change of folder, or a script file that does not exist yet.

For rule checks, a native `PowerShell` or `pwsh` call keeps its tool name and has kind
`command`. Exact rules receive the command and the paths of recognized changes.
For `Set-Content`, `Out-File`, `Remove-Item` and output redirection, a resolved path
does not establish the contents of the change. Session protection also checks
possible targets and holds a possible write when its destination is unknown.
The chat rule check uses decoded program arguments to recognize effects such as
publishing and discarding work. Arguments known only at runtime can leave an
effect unconfirmed.

The [Windows hook replay](../cmd/openbox/powershell-rules_windows_test.go) uses
Claude Code's native tool format and compares it with the Codex `exec_command` and
Muse `bash` test inputs. It exercises the compiled hook with simulated requests.
CI runs it on Windows x64 and ARM64. Live agent payloads and the installed app still need verification.

An upload of a certificate file is a finding when the file also holds a private key, whatever its name says. A key in a sample folder of the project, such as `testdata`, is not one, because projects keep throwaway keys for their tests. A real key that is copied there is missed at the upload. Reading it from its own folder is still checked.

A text rule can match a command that does nothing dangerous. For a [short list of closed forms](../internal/safety/proof/assemble/review.go), the readers prove what the whole call does and clear the named matches. Examples are a command that only prints text, a syntax check of a sudo policy and an SSH login. The match stays in the local record. Any other match on the same call still decides, and an organization that blocks the rule keeps its block.

A command that sends a real-format secret to another computer is both a threat and a secret in a tool call. The stricter setting of those two checks applies. `Threat in tool call` must be on. Placeholders, loopback destinations and secrets that stay on the computer are not part of this.

[Optional packs](operations.md#optional-production-packs) add rules for cloud accounts, databases, infrastructure stacks and Kubernetes clusters. No preset turns one on.

### Connected operations

A tool name alone cannot verify a connected operation. The configured launch, the stored server identity and the stored tool definition must agree. For Muse, Catalyst can resolve an enabled local launch in the user settings. A competing project declaration, a remote launch or a missing tool record leaves the operation unverified. This check does not start a server or establish that the host sent a pre-action event.

For a verified `run_command` operation, Catalyst checks a single `command` string using the configured absolute working directory. It keeps the native operation and checks the shell effects, including protected destinations. Extra arguments, missing working directories and unsupported tool contracts cannot establish a safe command. A text rule can still match quoted words even if the file analysis finds no write.

### Linked worktree cleanup

Claude Code, Codex and Muse Code share the same shell checks. For a cleanup
that copies a backup, changes directory and removes a linked Git worktree,
Catalyst can resolve simple path assignments and quoted references without
running the script. The directory change must be guarded by `set -e`.

Catalyst verifies Git's registration, the shared Git directory and, for
`git branch -d`, the branch checked out in the worktree being removed.
It checks the backup destination against protected paths and applies the
worktree's rules. A second clone with the same remote is a separate repository.
If Catalyst cannot verify the cleanup location or repository, it holds the
action. Force removal and arbitrary shell programs receive no special allowance.

### Standalone: the repository rule file

In standalone mode the hook denies an agent's change to the private repository
rule store or the legacy rule files (`internal/constraints/selfack.go`,
`SelfTamperViolation`). It reads the
change with the same parser as the table above: Edit, MultiEdit, Write,
NotebookEdit, the MCP filesystem write tools, Codex `apply_patch` and the
recognised Bash forms. The personal `~/.openbox/rules.yaml`, the safety
directory (except its signed allow and pending files) and the standalone store
are guarded in both modes by the
self-acknowledgement guard, which also refuses `openbox safety` except the
read-only `openbox safety show`. Organization mode uses platform-authored policy.

**Known limit.** File attribution depends on the tool input and the shell operations Catalyst recognizes. Self-protection also checks possible targets in ambiguous commands. The repository rule store is plaintext and shares the developer account's filesystem permissions. Inspect the effective rules with `openbox rules show --local` and check installation health with `openbox doctor`. [Self-protection coverage](../internal/constraints/selfack_test.go)

## 5. Evidence: what is proven, and by what

Claims in this document are graded on an evidence ladder, from weakest to
strongest:

| Class | What it means |
|---|---|
| E0 | Prose, or field observation. No test. |
| E1 | A unit fixture: an in-process value or a locally read file, never a real request. |
| E2 | Exercised end to end against a fake control plane, graded on the actual artifact the claim is about (captured outbound body, rendered decision, or on-disk state). |
| E3 | Needs a live stack. Nothing in this repository can reach it. |

A round trip that only inspects a local struct afterward is still E1, not E2
— the ladder grades what is checked, not what ran.

The adapter, mapping, and enforcement claims above are backed at E1 or E2 by
the adapters' own test suites (`internal/adapters/claude-code/`,
`internal/adapters/codex/`, `internal/adapters/muse/`) and by the governance
evals, runnable directly:

```
go test -run TestGovernanceEval -v ./cmd/openbox/
```

The governance evals run the real hook binary against an in-process fake
control plane and grade what it captured. Each grader is named here so a
reader can find the check behind a claim; `cmd/openbox/evidencetable_test.go`
fails if a citation stops resolving or a registered grader goes unnamed.

| Claim | Class | Evidence |
|---|---|---|
| A hook event reaches the wire from the real binary | E2 | `cmd/openbox/main_test.go` · `TestHookEndToEndSmoke` |
| A call that ran is reported as exactly two rows sharing one `activity_id` | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`pairing`) |
| Nothing is lost between the hook's stdin and the wire | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`completeness`) |
| A call's label is the tool that was invoked, on both halves | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`activity-type`) |
| One call, one row of each kind | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`delivery-once`) |
| A lifecycle signal carries its payload in `signal_args` | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`signal-args`) |
| Content leaves only when capture is on, and only in a content field | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalContentGateBothDirections` (`content-gate`) |
| A new secret in a file change is rewritten before it reaches either the disk or the wire | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalRedactionRunsBeforeAttachment` (`redaction`) |
| A secret that the changed file already holds stays as it is, in a Write, an Edit and a Codex patch. Moving it to another file counts as new | E1 | `internal/adapters/claude-code/sessionhistory_runhook_test.go` · `TestHeldSecretsPersonal_Claude`; `internal/adapters/codex/sessionhistory_runhook_test.go` · `TestHeldSecretsPersonal_Codex`; `internal/adapters/muse/sessionhistory_runhook_test.go` · `TestHeldSecretsPersonal_Muse` |
| A session's first core row is `WorkflowStarted` | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`start-first`) |
| Every delivery-failure class is exactly one attempt | E2 | `cmd/openbox/governanceeval_scenarios_test.go` · `TestGovernanceEvalOneAttemptPerFailureClass` (`one-attempt`) |
| An unaccepted event denies only its own call, never latches the rest of the run | E2 | `cmd/openbox/governanceeval_scenarios_test.go` · `TestGovernanceEvalCoreDownAtSessionStartDeniesAndRecovers` |
| Once a REAL HALT verdict latches a run, every later gated call of it also denies | E2 | `cmd/openbox/governanceeval_graders_test.go` · `TestGovernanceEvalGraders` (`halted-after-failure`) |
| A HALT refuses the rest of the run without asking again | E2 | `cmd/openbox/governanceeval_verdicts_test.go` · `TestGovernanceEvalHaltLatchesTheRestOfTheRun` |
| An approval unanswered denies, rejected denies, granted proceeds | E2 | `cmd/openbox/governanceeval_verdicts_test.go` · `TestGovernanceEvalApproval` |
| Every grader can actually fail | E2 | `cmd/openbox/governanceeval_scenarios_test.go` · `TestGovernanceEvalMutations` |
| A Muse gated event answers with a closed, schema-valid shape and never `allow` | E1 | `internal/adapters/muse/outputcontract_golden_test.go` · `TestContractGoldens` |
| Every Muse gated event, against every verdict, answers inside its closed key set, and only a real HALT latches | E2 | `internal/adapters/muse/enforce_conformance_test.go` · `TestEveryGatedEventAgainstEveryVerdict` |
| A secret in a Muse write body is rewritten as `updatedInput` alone, never paired with an allow | E2 | `internal/adapters/muse/enforce_conformance_test.go` · `TestSecretInAWriteBodyIsRewrittenAsUpdatedInputAlone` |
| A Muse prompt, tool call, permission request and model call deny when core is unreachable | E2 | `internal/adapters/muse/hookrun_test.go` · `TestGatedEventsDenyWhenCoreIsUnreachable` |
| A denied Muse model call leaves the gate's started row only | E2 | `internal/adapters/muse/hookrun_test.go` · `TestModelCallDenyBlocksAndLeavesTheStartedRowOnly` |
| An allowed Muse model call is one `:llmgate:` pair carrying no usage or turn | E2 | `internal/adapters/muse/hookrun_test.go` · `TestModelCallAllowThenFinishedIsOnePair` |
| A real HALT latches the Muse run, and later gated calls of it, model calls included, deny with no round trip | E2 | `internal/adapters/muse/hookrun_test.go` · `TestHaltLatchesTheRunAndDeniesLaterCallsWithoutTheNetwork` |
| A Muse gate event validates against the current (1.12) contract and pairs | E1 | `internal/adapters/muse/conformance_test.go` · `TestModelCallGateEventsValidateAndPair` |
| The contract rejects usage, a turn or a producer id on a gate | E1 | `internal/conformance/modelcallgate_test.go` · `TestModelCallGateRejectsWhatItMayNotCarry` |
| A gate's request body is gated content, redacted before it is attached | E1 | `internal/adapters/muse/llmgate_test.go` · `TestModelCallRequestBodyIsGatedAndRedacted` |
| The request body reaches the wire as `activity_input.content` under capture and is absent with capture off, with no `spans[]` | E2 | `internal/adapters/muse/llmgate_test.go` · `TestModelCallRequestReachesTheWireAsContent` |
| A Muse hook that crashes exits non-zero, so the `onFailure` successor runs | E2 | `cmd/openbox/musefault_test.go` · `TestMuseGatedCrashExitsNonZero` |
| An Organization-mode gated Claude Code or Codex hook that crashes or cannot read its payload denies and exits 2. A fault on an ungated event exits 0 | E2 | `cmd/openbox/hookfault_test.go` · `TestOrganizationHookFaultOnClaudeCodeAndCodexBlocks`; `internal/adapters/{claude-code,codex}/hookfault_conformance_test.go` · `TestHookFaultConformanceRefusesGatedCalls` |
| On macOS and Linux, a gated Codex hook whose engine is missing or killed exits 2 with a message | E2 | `internal/adapters/codex/managed_test.go` · `TestGatedCommandStopsWhenTheEngineCannotRun` |
| Personal pre-action hooks deny a matching repository rule and give a reason for an unrelated allowed action. Muse delivers allow context on a subsequent hook. Post-tool warnings are redacted. Organization BLOCK denies in each provider | E2 | `cmd/openbox/personal_warning_org_block_acceptance_test.go` · `TestPersonalWarningsAndOrganizationBlocksRealBinary` |
| Personal Claude Code and Codex hook faults record a local coverage gap and allow the action silently | E2 | `cmd/openbox/hookfault_test.go` · `TestPersonalHookFaultOnClaudeCodeAndCodexAllowsSilently` |
| The Muse fail-closed successor denies every gated event and writes nothing | E2 | `cmd/openbox/failclosed_test.go` · `TestMuseFailClosedDeniesGatedEventsAndTouchesNothing` |
| `init --provider muse` refuses a Muse older than 1.4.0 and writes nothing | E1 | `cmd/openbox/initmuse_test.go` · `TestInitMuseRefusesAnOldMuseAndWritesNothing` |
| Muse install then uninstall restores the developer's settings | E1 | `cmd/openbox/initmuse_test.go` · `TestInitMuseThenUninstallRestoresTheDevelopersSettings` |
| Two Muse `init` runs leave no stray posture key | E1 | `cmd/openbox/initmuse_test.go` · `TestInitMuseWritesNoStrayPostureKeyOnEitherRun` |
| A tool action that never reached the gate becomes a local `evidence.gap` finding, with no journal content logged | E1 | `internal/adapters/muse/reconcilehook_test.go` · `TestStopReconcilesTheSessionJournalAgainstGatedCalls` |
| Muse's usage and trace context stay in the local trace, never on a wire event | E2 | `internal/adapters/muse/hookrun_test.go` · `TestUsageAndTraceparentStayLocal` |
| The receiver serves Muse's export paths and decodes a gzip protobuf export from them | E2 | `internal/telemetry/pathalias_test.go` · `TestReceiverServesMusePathsOverHTTP` |
| Only Muse's two paths are rewritten, and the caller's request is left as received | E1 | `internal/telemetry/pathalias_test.go` · `TestPathAliasRewritesOnlyMusePaths` |
| A record is routed by its tool's session attribute, and one carrying more than one tool's is refused | E1 | `cmd/openbox/telemetryroute_test.go` · `TestTelemetryRoutingTable` |
| A Muse `model_call` becomes one `llm_completion` pair in the `:otel:` namespace with response id, model, provider and usage | E1 | `internal/cli/telemetryemit/musemapper_test.go` · `TestMuseModelCallBecomesOneLLMCompletionPair` |
| Every other Muse event is skipped | E1 | `internal/cli/telemetryemit/musemapper_test.go` · `TestMuseEveryOtherEventIsSkipped` |
| A Muse subagent's call is recorded in the session that spawned it | E1 | `internal/cli/telemetryemit/musemapper_test.go` · `TestMuseSubagentCallFollowsTheRecordedFold` |
| The Muse mapper itself binds no content attribute, at either capture posture | E2 | `internal/cli/telemetryemit/musemapper_test.go` · `TestMuseContentNeverReachesTheWire` |
| Enriched bodies reach the wire only through the enrichment seam, and follow the capture gate | E2 | `internal/cli/telemetryemit/sentinel_test.go` · `TestEnrichedBodiesReachTheWireOnlyThroughTheSeam` |
| An enriched pair carries its bodies on the right halves and never blocks the receiver | E1 | `internal/cli/telemetryemit/enrich_test.go` · `TestEnrichedPairCarriesBodiesAndNeverBlocksEmit` |
| A content miss ships the row without it and files a content-free finding | E1 | `internal/cli/telemetryemit/enrich_test.go` · `TestMissesAreTracedWithoutContentAndTheRowStillShips` |
| Codex's lane record is `codex.sse_event` `response.completed`, read from the live-shaped export | E1 | `internal/cli/telemetryemit/codexmapper_test.go` · `TestCodexSSECompletedBecomesOnePairWithTokens` |
| A Codex model call's request id is minted: stable across a restart, distinct per call | E1 | `internal/cli/telemetryemit/codexmapper_test.go` · `TestCodexMintedRequestIDIsStableAndDistinctPerCall` |
| A Muse model-call row joins the stashed request and the journal's reply | E1 | `cmd/openbox/telemetrymusecontent_test.go` · `TestMuseEnricherJoinsTheStashedRequestAndTheJournalReply` |
| A response that never reaches the journal is `log_absent` at the deadline, not a hang | E1 | `cmd/openbox/telemetrymusecontent_test.go` · `TestMuseEnricherNeverFoundIsLogAbsentAtTheDeadline` |
| A journal that no longer looks like the observed format yields no content and stops early | E1 | `cmd/openbox/telemetrymusecontent_test.go` · `TestMuseEnricherDriftIsUnverifiedAndStopsEarly` |
| The enriched Muse pair ships through the real mapper with its bodies | E2 | `cmd/openbox/telemetrymusecontent_test.go` · `TestMuseEmitterWithContentShipsBodiesThroughTheRealMapper` |
| Muse's `Stop` reports the reply and thinking under capture | E2 | `internal/adapters/muse/turn_test.go` · `TestStopEgressesTheReplyAndThinkingUnderCapture` |
| With capture off Muse's `Stop` reports the pair with no text | E2 | `internal/adapters/muse/turn_test.go` · `TestStopWithCaptureOffEmitsThePairWithoutAnyText` |
| An unreadable journal leaves the reply and a content-free `muse.content` finding, never a guess | E1 | `internal/adapters/muse/turn_test.go` · `TestStopOverAnUnverifiedJournalEmitsOutputOnlyAndTraces` |
| The stashed request body is `0600` and survives `SessionEnd` until its TTL | E1 | `internal/adapters/muse/requeststash_test.go` · `TestRequestStashFileIs0600`; `internal/adapters/muse/turn_test.go` · `TestRequestStashSurvivesSessionEndAndExpiresByTTL` |
| Muse's compaction and notification hooks are signals that ride an open run and never open one | E2 | `internal/adapters/muse/runlifecycle_test.go` · `TestLifecycleSignalsRideAnOpenRunAndNeverOpenOne` |
| Every activity class Claude Code produces is produced for Muse and Codex or is a named N/A, graded on fakecore wire bytes | E2 | `cmd/openbox/activitymatrix_test.go` · `TestActivityMatrix` |
| With capture off no fixture string and no content key reaches any provider's wire | E2 | `cmd/openbox/activitymatrix_test.go` · `TestActivityMatrixCaptureOffSentinel` |
| Codex tool input and output are attached only under capture, and redacted first | E1 | `internal/adapters/codex/toolcontent_test.go` · `TestToolContent_CaptureOnToolOutput`; `internal/adapters/codex/toolcontent_test.go` · `TestToolContent_RedactedBeforeAttach` |
| With capture off Codex attaches no tool content | E1 | `internal/adapters/codex/toolcontent_test.go` · `TestToolContent_CaptureOffAttachesNothing` |
| A Muse commit in a tool shell emits one `CommitCreated` in the session its tool-use id was indexed under; a hand commit and an unindexed id emit none | E2 | `cmd/openbox/commitmuse_test.go` · `TestMuseCommitInAToolShellEmitsOneCommitCreatedInTheIndexedSession`; `cmd/openbox/commitmuse_test.go` · `TestMuseHandCommitEmitsNoCommitCreated` |
| `doctor` warns when the Muse telemetry unit lacks `--muse-sessions`, with the plist shape an older install left | E1 | `cmd/openbox/doctormuse_content_test.go` · `TestDoctorMuseContentSourceWarnsWhenTheUnitLacksTheSessionsFlag` |
| `doctor` reports Muse's journal format as unverified after a drift finding or on an untested Muse | E1 | `cmd/openbox/doctormuse_content_test.go` · `TestDoctorMuseContentFormatIsUnverifiedAfterADriftFinding`; `cmd/openbox/doctormuse_content_test.go` · `TestDoctorMuseContentFormatIsUnverifiedOnAnUntestedMuse` |
| `doctor` counts content misses by reason over the last week and ignores older ones | E1 | `cmd/openbox/doctormuse_content_test.go` · `TestDoctorMuseContentRateCountsMissesByReason`; `cmd/openbox/doctormuse_content_test.go` · `TestDoctorMuseContentRateIgnoresRecordsOlderThanTheWindow` |
| `doctor` reports Codex's rollout format as unverified after a drift finding | E1 | `cmd/openbox/doctormuse_content_test.go` · `TestDoctorCodexContentUnverifiedAfterADriftFinding` |
| `doctor` warns when the Codex telemetry unit lacks `--codex-sessions` | E1 | `cmd/openbox/doctormuse_content_test.go` · `TestDoctorCodexContentSourceWarnsWhenTheUnitLacksTheSessionsFlag` |
| A Codex call is joined to its rollout by token counts and time, and the request is split from the response | E1 | `internal/adapters/codex/rolloutcontent_test.go` · `TestReadCallContent_JoinsByUsageAndSplitsInputFromOutput` |
| A call whose counts match no rollout record is `no_join`, never a guess | E1 | `internal/adapters/codex/rolloutcontent_test.go` · `TestReadCallContent_TokenMismatchIsNoJoinNeverAGuess` |
| A rollout that no longer looks like the observed format yields no content | E1 | `internal/adapters/codex/rolloutcontent_test.go` · `TestReadCallContent_DriftIsUnverifiedWithNoContent` |
| The rollout reader binds only an allowlist of fields, never opaque blobs or metadata | E1 | `internal/adapters/codex/rolloutcontent_test.go` · `TestRolloutContentAllowlistIsExhaustive` |
| Codex bodies are redacted before they are attached and stay valid JSON | E1 | `internal/adapters/codex/rolloutcontent_test.go` · `TestBodiesRedactBeforeAttachAndStayValidJSON` |
| The Codex telemetry emitter ships the rollout's bodies on the pair, and metadata only with capture off | E2 | `cmd/openbox/telemetrycodexcontent_test.go` · `TestCodexTelemetryEmitterEnrichesFromTheRollout`; `cmd/openbox/telemetrycodexcontent_test.go` · `TestCodexTelemetryEmitterWithCaptureOffShipsMetadataOnly` |
| The telemetry unit carries `--codex-sessions` only for a Codex install, and a later install keeps it | E1 | `cmd/openbox/telemetrycodexcontent_test.go` · `TestTheTelemetryUnitCarriesCodexSessionsOnlyForACodexInstall` |
| A model call still enriching when the daemon stops is delivered, not dropped | E2 | `cmd/openbox/telemetrycodexcontent_test.go` · `TestTelemetryCommandDeliversInFlightEnrichmentOnShutdown` |
| A scrubbed Muse 1.4.1 export yields one pair per model call through decode, routing and mapping | E1 | `cmd/openbox/telemetrymuse_test.go` · `TestMuseFixtureThroughTheChainYieldsOnePairPerModelCall` |
| The real telemetry command records a Muse export at core under Muse's own identity, with the election derived from `--muse-settings` | E2 | `cmd/openbox/telemetrymuse_test.go` · `TestTelemetryCommandRecordsMuseModelCalls` |
| Muse's telemetry election is routed only when its settings export to this receiver on loopback | E1 | `internal/cli/activation/museelection_test.go` · `TestResolveMuseElection` |
| Muse's telemetry pointer is written only after the daemon is proven listening | E1 | `cmd/openbox/initmuselane_test.go` · `TestMuseTelemetryIsWrittenOnlyAfterTheDaemonIsProvenUp` |
| A Muse install that fails after the unit is written removes the unit and leaves settings untouched | E1 | `cmd/openbox/initmuselane_test.go` · `TestAMuseInstallThatFailsAfterTheUnitIsWrittenRemovesTheUnitAndTouchesNoSettings` |
| A second Muse `init` changes neither settings, the restore record nor the unit | E1 | `cmd/openbox/initmuselane_test.go` · `TestInitMuseInstallsTheTelemetryLaneAndASecondInitChangesNothing` |
| Muse's `telemetry` key is merged by path with every foreign byte kept, and restored byte-exact | E1 | `internal/adapters/muse/telemetrykeys_test.go` · `TestWriteTelemetryKeepsEveryForeignByte` |
| A `telemetry` value the developer changed is neither overwritten nor restored over | E1 | `internal/adapters/muse/telemetrykeys_test.go` · `TestADeveloperEditAfterInitIsNeitherOverwrittenNorRestoredOver` |
| Uninstall restores Muse's prior `telemetry` value, deletes it if there was none, and reports drift | E1 | `cmd/openbox/initmuselane_test.go` · `TestUninstallRestoresMusesTelemetryExactly` |
| `doctor` says whether Muse's telemetry lane records, and why not when it does not | E1 | `cmd/openbox/doctormuse_test.go` · `TestDoctorMuseSaysWhyModelCallsAreNotRecorded` |
| `doctor` says why the relay is not Muse's producer, and says so once it is | E1 | `cmd/openbox/doctormuse_test.go` · `TestDoctorMuseSaysWhyTheRelayIsNotItsProducer`, `TestDoctorMuseSaysTheRelayRecordsOnceItHasSeenMuse` |
| A relayed Muse call is attributed by `x-tbh-thread-id` plus Muse's user-agent, never another tool's | E1 | `internal/cli/sessionkey/attribute_test.go` · `TestAttributeProxy`; `internal/cli/gatewayemit/muse_test.go` · `TestMuseAttributionTable` |
| A Muse call is recorded by exactly one of the relay and telemetry in every election state | E1 | `cmd/openbox/transportmuse_test.go` · `TestAMuseCallIsRecordedByExactlyOneDaemonInEveryElectionState` |
| A call on a host several providers reach is attributed by carrier, else skipped | E1 | `internal/cli/sessionkey/attribute_test.go` · `TestAttributeProxy` |
| A relayed shared-host call with no carrier is skipped, not recorded | E1 | `cmd/openbox/transportmultiprovider_test.go` · `TestRelaySkipsASharedHostCallWithNoCarrier` |
| Codex's proxy election needs a committed PAC record listing Codex plus relay evidence | E1 | `internal/cli/activation/codexelection_test.go` · `TestResolveCodexElectionTable` |
| The relay's Codex evidence is written only under a committed record | E1 | `internal/cli/activation/codexelection_test.go` · `TestMarkCodexProxyObservedWritesOnlyUnderACommittedRecord` |
| `doctor` names the Codex lane that is producing, and warns when the elected relay is not listening | E1 | `cmd/openbox/doctorcodex_test.go` · `TestDoctorSaysTheRelayIsElectedOnceItHasSeenCodex` |
| A Meta Model API key is redacted by shape | E1 | `internal/decision/secrets_test.go` · `TestRedact_MetaAPIKey` |
| The compiled hooks answer simulated requests on Windows x64 and ARM64 | E1 | `cmd/openbox/powershell-rules_windows_test.go`, run in CI on both |
| The installed app and live agent sessions behave on Windows as they do on macOS and Linux | **E0** | Not tested. |
| Muse's payload, answer and `onFailure` shapes match a real Muse | **E3** | Checked by hand on Muse 1.4.1: payloads captured (the fixtures are scrubbed copies), the four refusal shapes block, and a crash, unknown JSON shape or timeout runs the deny-only successor. CI cannot install Muse, so no automated test runs a real one; CI holds the recorded goldens (E1). |
| Muse's export, its paths and the `telemetry` key behave as recorded | **E3** | Measured by hand on Muse 1.4.1 with real Meta calls (the fixture is a scrubbed copy of that export). CI cannot install Muse; the recorded fixture is E1. |
| Codex's export reaches the daemon as `codex.sse_event` `response.completed`, and its bodies join from the rollout | **E3** | Not yet measured live. The record's keys were captured from Codex 0.156.1 and the rollout shape from two small live rollouts (the fixtures are shaped like them); the `response.completed` value, the join rate on real traffic and the export-to-rollout clock skew are pending. |
| Muse's reply, thinking and model-call bodies join as the tests assume; how often a half misses | **E3** | Not yet measured live. The journal's shape was read off real 1.4.2 captures (the fixtures), and `MUSE_TOOL_USE_ID` reaching a tool's shell was confirmed by hand on 1.4.2; join rates and a live commit are pending. |
| The control plane accepts, stores and keeps apart what the client sends | **E3** | Needs a live platform. |

What nothing here proves: that the control plane accepts the wire, stores a
row, keeps two rows apart, or that a socket binds and TLS terminates against
a real listener. Each of those is E3, owned entirely by the closed side.
