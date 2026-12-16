# Operating OpenBox

1. Run the health checks below. Open **Protection** to see which tools are connected.
2. For a held action, identify [who can answer](#agent-decisions-for-catalyst-denials).
3. For a missing service or a failed change, use [Troubleshooting](#troubleshooting).

```sh
openbox doctor
openbox safety show --json
openbox session show
```

## Safety check

Catalyst checks eligible actions locally against security rules, applicable session
and repository rules, and the session goal. A warning lets the action proceed.
A denial returns the reason to the agent before the action runs. Use **Protection**
to inspect findings and **Rules** to change what gets checked.

### Security check modes

**Settings → Safety Checks** lists every security check that can stop an agent:
secrets and personal data, threats in prompts, tool calls and tool results, the
organization block list, and OpenBox self-protection. Each check is **Off**,
**Warn** or **Block**. A fresh install uses **Recommended**, which warns on every
check and blocks nothing. **Relaxed** turns three noisy checks off. **Lockdown**
blocks every check. Personal mode offers Off and Warn only. An organization lock
sets a check for you, and its row shows who set it.

A check never moves above the mode its preset or your own choice gives it. A
check at Warn stays at Warn however many of its warnings go unmarked. Marking a
check's blocks wrong can still step a check at Block back to Warn, after you
confirm it.

A threat or a credential found in a tool result arrives after the tool has
run. At Block, Claude Code and Codex answer the hook with `decision: block` and
the reason, so the model is told not to use the result. Muse runs that hook
asynchronously, so it gets the blocking reason as context only. All three
agents scan tool results in Personal and in Cloud mode; in Cloud mode the
findings are sent to OpenBox with the session's other events.

```sh
openbox safety show
openbox safety set threat_in_prompt enforce
```

### The resident scanner's limits

The scanner service runs background safety checks in one long-lived process.
[Limits](../internal/safety/scanner/) · [Memory settings](../cmd/openbox/scanner.go)

When you add another agent or repeat setup, OpenBox keeps the scanner running
if its service definition, executable, socket owner, binary version and rule
corpus match. Run `openbox scanner status` before and after setup to check
that `uptime_s` continues increasing. Setup replaces a stale scanner.

Setup allows up to 60 seconds for a newly started scanner to answer while it
compiles its rules. If the supervisor reports an exit, check the reason and
log path in the setup message. The same startup limit and service reuse checks
apply to Resources on macOS and Linux, without the scanner version checks.

| Limit | Value | When it is reached |
|---|---|---|
| One request line | 8 MiB | The request is refused |
| One block's text or inbox file | 4 MiB | The request is refused |
| Queue | 64 requests or 32 MiB of text | The oldest request is dropped (`openbox.scanner.dropped`) |
| Backtracking-regex time per request | 2 s | The scan fails (`openbox.scanner.budget`) |
| Go heap growth (`GOGC`) | 50 | — |
| Soft memory limit (`GOMEMLIMIT`) | 256 MiB | The GC runs harder; nothing is refused |
| Idle release | 30 s after the queue empties | Freed memory returns to the OS once |

`GOGC` or `GOMEMLIMIT` in the service's environment overrides the values above.
The `scanner: compiled` log line shows what applied (`-1` means the environment's value).

### Limit a rule to a connected operation

In **Rules**, choose **Limit to one MCP operation** and enter the exact server and operation names. Existing rules keep their scope. Narrowing a rule requires confirmation. Use a matching Desktop and CLI version before saving. Older readers cannot load the version 2 lock that accompanies a scoped rule. Keep the prior rule file and matching lock together for rollback.

A verified unrelated native action or discovery skips the scoped rule. Other checks still apply. Catalyst compares the configured launch identity with the recorded tool definition. Without matching evidence an enforcing rule can hold the action. Muse can verify a local stdio server in version 1 user settings when no project declaration shadows it. A connected command requires a verified local working directory to evaluate relative targets.

**Ask** retains agent review eligibility in autonomous mode. The optional **Check amount and prior payee** condition for `transfer_funds` uses whole GBP pence. It requires review for a new payee or an amount strictly above the threshold. Only the synthetic fixture supplies verified prior payees and one-time confirmation. If multiple rules require confirmation, the fixture holds the transfer because a single answer cannot satisfy both. An active rule holds a real transfer when that evidence is missing or stale. A provider response alone cannot establish a debit. Check the receiver before retrying an uncertain operation. When a host reuses the session ID after clear, Catalyst keeps the record needed to reconcile a spent or uncertain transfer. Clearing the session discards permission to act. A pending fixture transfer appears in Decisions even without a chat question. Open the session to check the deadline. Only the original protected prompt can confirm it. If that prompt is unavailable, keep the transfer on hold.

If redaction changes an input that a rule or review already checked, Catalyst stops the revised write. Resubmit a clean proposal without the private value.

### Rules in probation

1. Create the rule in **Rules**. A new rule that would block or require approval normally starts in probation.
2. Review what it would have held. Confirm real matches from your own terminal or Desktop.
3. Arm the rule when its behavior is appropriate. Arming enables enforcement.

### Test a rule on recorded history

From the repository, replay a draft before saving it. Replay uses available local history.
A call missing evidence cannot prove the rule would pass. A draft can use the configured model to compile. The editor’s historical preview does not request a live judgment. Unknown operation bindings remain undecided. When comparing exact checks, the preview counts changes only where both decisions are known. If no decisions can be compared, the preview reports that the comparison is unavailable. The separate CLI replay can sample a judged check.

```sh
openbox rules test --draft "Do not edit generated files" --since 7d
openbox rules show --local
```

### Scan this Mac

In **Protection → Scan**, choose **Scan This Mac**. Read the affected tool and artifact
before changing a configuration. The scan covers known coding-agent surfaces.
**Scan with Model Review** can send eligible excerpts to a configured provider.
[Scan scope](coverage.md#system-scan-coverage)

### Agent decisions for Catalyst denials

```mermaid
flowchart TD
    H["Action held"] --> Q{"Who can answer?"}
    Q -->|Eligible autonomous review| A["Acting agent reviews the exact action"]
    Q -->|Attended review| D["Developer answers the numbered question"]
    Q -->|Binding denial| S["Stop or change the action"]
    D -->|Releasable hard block| C["Confirm in the system prompt"]
    A -->|Allow once| R["Recheck one matching retry"]
    D -->|Ordinary allow once| R
    C -->|Confirmed| R
```

- **Autonomous judging on.** For eligible rule, goal, outbound personal-data or complete bundled ATR denials, the acting agent may revise, stop or authorize one exact retry. It cannot release explicit exact rule blocks, protected-file, self-protection or incomplete-scan denials.
- **Off.** In the attended main-agent chat, answer `Action N: Allow once` or `Action N: No` using the number shown. A releasable hard block also needs system confirmation. `Action N: Wrong` labels the hold for review and leaves it in force.
- Organization ATR policy, unreadable session state and a prior developer refusal for this goal remain binding. Native agent permissions still apply. [Review tests](../internal/adapters/common/hookflow/catalystreview_test.go)

### Changes that lower protection

Review the exact action in the confirmation window. macOS uses Touch ID or your
password. Windows uses the OpenBox approval service on the secure desktop.
Linux has no equivalent system prompt. Some CLI changes there rely on the
agent-session refusal and, for initialization or uninstall, terminal confirmation.
Hard-block releases that require a verifiable system confirmation stay denied. Cancel to keep the existing setting.

### Approvals are signed

A signed grant counts only within its recorded scope. Some protection settings
also need a valid seal. Other operations guard the command that changes a
user-owned file. Local files remain accessible to processes running as you.
If `doctor` reports `approvals.key_unavailable`, repair setup before retrying.
[Signature implementation](../internal/approvalsig/approvalsig.go)

## Settings

Use **Settings** or inspect the CLI from your own terminal. An organization may
lock settings through [managed configuration](../deployments/managed/).
Capture and usage are separate choices. Check the [privacy guide](data-and-privacy.md)
before disabling either or changing the default model.

```sh
openbox config schema --json
openbox lms status
```

### Test a Claude Code safety finding

Run a harmless action in the actual coding tool. In its **Raw Trace**, look for
`safety.atr.verdict`, the checkpoint and the deciding source. Verify each tool
separately. A locally built CLI does not establish which engine managed hooks run.

## Automation and CI

Use `openbox auth` interactively once, then initialize the tool. For a single-tool CI
image, supply that tool's existing identity using the CI secret store. Exported credentials
apply to every governed tool in that environment. Managed hook installation may need
an administrator or predeployed [managed settings](../deployments/managed/).

```sh
openbox init --provider claude-code
openbox status --json
```

## Where files live

Use the [machine footprint](footprint.md) for services and installed files,
[local records](local-data-and-privacy.md#local-files) for history, and
[credential locations](credentials-and-secrets.md#where-credentials-live) for sign-in.

## Model-call lanes

Telemetry sends supported tool usage to a local receiver. The optional macOS
relay observes eligible traffic that follows the system proxy. Coverage
depends on the tool and route. See [model-call coverage](coverage.md#1b-model-call-coverage-matrix).

### The relay is optional (macOS)

1. Run `openbox relay` to inspect the current state.
2. To capture eligible browser chats, enable **Settings → Browser Chats** or run `openbox relay enable`. Review the administrator prompt for the proxy and trusted certificate.
3. To undo it, run `openbox relay disable`. Verify the restored network settings before deleting any [CA files](credentials-and-secrets.md#the-transport-ca-key-is-a-credential-too).

## Enforcement in practice

Organization policy can allow the action, block one action, hold for approval,
or halt the session. Check the recorded verdict before retrying. A halted
session needs a new session. Provider hooks differ in what they can enforce.
[Provider coverage](coverage.md)

## Approvals

An Organization approval is separate from a local Catalyst hold. The platform waits
for an authorized approver. Your own request cannot be approved from the requesting
machine. If the wait expires, the action is denied and includes an approval ID.
Use that ID to follow up before retrying.

## Goal and constraint memory

1. In **Sessions**, select the session and inspect its goal and restrictions.
2. Correct the goal or add a constraint from Desktop or your own terminal.
3. After a reset, inspect the recovered goal. Extraction can send eligible
   redacted prompts to the configured model. [Processing details](data-and-privacy.md#goal-and-constraint-inference)

```sh
openbox session show
openbox session goal set "Review the release documentation"
openbox session constraint add "Keep the release branch unchanged"
```

### Protect files for one session

Use **Protected files** in the session view. Add a checkout-relative path or
folder pattern, choose its preset and verify the list. These checks work even
with session memory off. Removing protection requires human confirmation.
Use a compatible build for rollback so saved protections remain enforced.

### Answering a goal-drift block

Read the goal and proposed action together. Revise an unrelated action or
answer the [exact retry question](#agent-decisions-for-catalyst-denials).
Allowing one retry does not rewrite the session goal.

### Reviewing a proposed completion

Use `openbox session show --json` to inspect the session reference and tracked
rules. `openbox session ack-rule <session-ref> <rule-ref>` records receipt of
that rule version. It cannot release a hold or establish that work passed.
Saved observations describe what was seen at the time. Handoff and explicit
task transfer require a fresh direct measurement. If it cannot be made, the
rule stays open.

Catalyst recognizes a completion such as “I finished the guide.” on the first or last line.
For an ambiguous summary or another language, the agent can end its message with
`[Catalyst handoff]`. Reserve the marker for a final proposal. Questions and requests
for approval, clarification or feedback leave the repair opportunity open,
even when the agent appends the marker. A reminder in the initial context
does not by itself require a decision. Catalyst checks the task, the actions
it observed and the rule's scope. Explicit completion duties still apply to
read-only work. Missing evidence means Catalyst could not verify a step.
A violation means a check observed a problem. The
developer can also run `openbox session review-handoff <session-ref>`. When
rules remain unresolved, the first request asks for correction. On a second
request, inspect **Decisions** or the session details for the pending question.
Only the developer can return the work or authorize that handoff once. Approval completes the pending Catalyst decision in the CLI or Desktop. A new proposal starts a new review. Catalyst cannot restart a provider client or confirm whether it displayed the previous reply.
A session can touch several linked Git worktrees. Keep those worktrees registered
and available through review. Catalyst checks each tracked owner separately and
binds the review to the combined result. Removing a worktree or replacing it
with an unrelated clone leaves the handoff unverified. A fresh scan streams up
to 256 MiB per checkout within a shared four-second deadline. If it cannot
finish, the hook and CLI report the reason and keep the handoff open.
A checkout or rule change can invalidate the question. Incomplete checkout
visibility or unavailable native confirmation can prevent authorization.
An ordinary provider reply is never proof that Catalyst verified the work.

If the rules or checkout changed, open **Decisions → Waiting** and choose
**Review again** to check the current work. Review the new result before
authorizing anything. If the old request is no longer needed, choose
**Dismiss handoff** and confirm. This closes only that request, even if the
checkout is unavailable. Recorded sessions show the dismissal in **History**.
Neither action authorizes work or waives a rule. Both actions check that the
displayed request is still pending, including requests created before an upgrade.
The equivalent commands are `openbox session recheck-handoff <session-ref> <binding>`
and `openbox session dismiss-handoff <session-ref> <binding>`.

For an unverified handoff, **Retry verification** requests a fresh measurement.
Desktop runs `openbox session review-handoff --json <session-ref>` only for a
still-unverified request. The result includes the updated session. A stale
retry cannot reopen a returned request. **Return for correction** requires
developer confirmation even when the checkout cannot be measured. It removes
the pending request and leaves unresolved rules open.

## Several sessions in one repository (Multiplayer)

Use **Sessions → Live Now** or `openbox session peers` to see sessions in the
same repository, including linked worktrees, with each session's goal, to-do
list, recent edits and claims, and the questions the agents asked each other.

Before a session changes a file another live session is on (edited in the last
30 minutes, claimed, or named in its goal areas or to-do list), OpenBox stops
the call. In auto mode the agent is told who is there and decides: it leaves
the file, claims a part that does not overlap, or asks the other session. When
you approve each step, OpenBox asks you instead. Agents use these commands;
their own hook carries them out:

```sh
openbox room who [PATH...]
openbox room claim PATH "what this session is doing there"
openbox room ask SESSION "question"
openbox room reply M-ID "answer" [--release PATH]
```

A file becomes free when its owner releases it in a reply or stops editing it
for 30 minutes. The room is not a lock: an edit made outside the hooks, or by a
shell command OpenBox cannot read, is not stopped.

To copy one session's goal and standing restrictions into another, run
`openbox session handoff --from <id> --to <id>` in a terminal. Existing
developer-set goals are preserved.

### Teammates in the same repository (team presence)

Choose an audience before enabling this optional Organization feature. The
default is the entire organization. Replace `GROUP_ID` with your group's UUID.
The second command runs only after the audience is accepted.

```sh
printf '%s\n' '{"changes":{"team_presence_audience":"group:GROUP_ID"}}' | openbox config set --json &&
  printf '%s\n' '{"changes":{"team_presence":true}}' | openbox config set --json
openbox session peers
```

To stop sharing:

```sh
printf '%s\n' '{"changes":{"team_presence":false}}' | openbox config set --json
```
[What the backend receives](data-and-privacy.md#team-presence)

Team presence needs the **Team plan**. On another plan the lane withdraws what
it shared, and `openbox session peers` and **Live Now** say so. Your own
sessions still share with each other for free.

## Memory, the vault and scratch cleanup (macOS and Linux)

The resource service manages leases, vault requests and trash retention. Windows
has no resource service. If a hook cannot reach it, the agent continues without
a lease. Other governance checks still apply.

### The resource lane

```sh
openbox resources status
openbox resources review
openbox resources receipt --days 7
```

Start with dry run and review proposed stops. Automatic stops can become eligible
as you mark the lane's decisions. Pin anything it should leave alone. Use **Resources**
to resume paused work or restore an eligible stopped workload. Do not enable all
auto-stop levels simply to diagnose memory pressure.

On a configured, active installation, Desktop startup on macOS or Linux can install
a missing resource service. It preserves existing services, disabled registrations
and foreground servers, and skips paused protection and pending recovery. Check
`openbox doctor` and `~/.openbox/resources.log` if it stays unavailable.

### The vault (macOS)

Add an account in **Vault**. The agent requests it for a stated purpose. Inspect
the account, scope and duration, then approve in Desktop. Revoking ends local
access. Already issued AWS sessions and disclosed passwords can remain usable.
[What reaches the command](credentials-and-secrets.md#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos)

### The Team Vault (macOS)

For a configured organization platform, enroll the Mac from your own terminal
and sign in again. List available accounts before requesting a `team.NAME`.
Sensitive grants also wait for an organization approver. The Team Vault needs
the **Team plan**; on another plan the lane offers no `team.` accounts and
`openbox vault status` says so.

```sh
openbox vault team enroll
openbox vault team accounts
openbox vault team grants
```

### Scratch folders and the trash

Use `openbox storage status` to inspect collected items. Restore wanted items
with `openbox storage restore ID` while their original paths are free. Normal
retention is seven days. Items marked for recovery stay available. Manual empty
permanently deletes the selected eligible items.

## Pause and resume Desktop protection

In eligible Personal installations, select **Settings → General → Pause OpenBox**
and confirm. In-flight requests may need a retry. **Quit** closes Desktop and
preserves the current protection state. A manual pause survives relaunch or
upgrade. Choose **Resume OpenBox** to restore protection. Organization and
managed setups retain their governance. Browser Chats may require administrator
approval to change or restore network settings.

## Uninstall

1. Restore wanted scratch trash. Remove personal vault accounts from Desktop if their Keychain items should go too.
2. Choose `openbox uninstall --keep-data` to retain only the local store for a later installation, or `openbox uninstall` to wipe OpenBox home after successful removal.
3. Review the list and confirm. If an administrator step or store update fails, follow the report and rerun. The hooks and services may already be removed.
4. Check the report for remaining files. Repository Git history, installed repository Git hooks, private repository rules and administrator policy can survive. On macOS the app and CLI remain. [Full footprint](footprint.md)

On macOS, an in-app uninstall clears OpenBox’s desktop settings and history while the app is running.
If OpenBox cannot clear its previously delivered alerts, it finishes the reset and shows a warning. You can dismiss those alerts in Notification Center.
If a desktop file could not be cleared, **Finish Cleanup** retries that step. To remove the desktop data directories themselves, quit OpenBox with **⌘Q** and run `openbox uninstall` in Terminal.

## Troubleshooting

| Symptom | Next step |
|---|---|
| Hooks are missing or marked for migration | Re-run setup for the affected tool, then start a new session. |
| Managed engine and Desktop disagree | Complete the offered authorized upgrade. Check the engine actually used by the hooks. |
| Session or service is missing | Run the commands below, then inspect the affected provider and lane. |
| Sign-in expired or a Developer role was removed | Restore the required role, then run `openbox auth` before initializing again. |
| Desktop refuses changes from an agent session | Quit and open the app from Finder, the Dock or the Windows Start menu. |

```sh
openbox doctor
openbox trace --list
```

Use trace bodies only when needed. They may contain sensitive content. See
[local trace handling](local-data-and-privacy.md#the-local-trace).
