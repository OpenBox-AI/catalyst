# Capabilities

Use this page to choose a mode, find the right desktop view, and understand
what Catalyst can establish about an agent’s actions. For the first-session
walkthrough, follow the [user guide](user-guide.md).

## Workspace desktop trial

The trial groups recorded sessions by project under **Workspace**. Open **More actions**
for **Timeline**, **Goal & rules** or **Changes made**. [Start a conversation](user-guide.md#try-a-workspace-conversation)
only when your build and agent support it. Claude Code exposes supported slash
commands. Codex exposes project and personal skills and `/compact`. For an
update to one existing file inside the project, review the diff and choose
**Allow once** or **Decline**. Workspace declines file requests involving a
move, creation, deletion, multiple files, an oversized preview or ongoing
access. Agent approval does not override a Catalyst decision. The
[native checks](../desktop/src-tauri/src/workspace/qualification.rs) allow
new conversations in the macOS and Windows apps, on arm64 and x64, with a
verified agent installation. Claude Code needs a Claude Team plan. On Windows,
choose a folder on a local drive.
Muse Code 1.5.0 requires a verified Meta subscription and offers commands advertised by the agent. Existing terminal sessions
can still be reviewed. A missing Catalyst record establishes no execution result.

## Two ways to run

| Choose | What happens |
|---|---|
| **Personal** (Just Me) | No organization account required. Local safety checks, repository and personal rules, session goals, history, and FinOps are available. Governance records stay on the device. |
| **Organization** (My Organization) | Each coding tool is registered with your organization. Eligible events, policy checks and approval requests go to its hosted or self-hosted organization platform. Your organization can lock settings. |

In either mode, configured model providers can receive eligible redacted
context for goal extraction, rule compilation, or task naming. Jev evaluates
eligible contextual rules, goal alignment, and pre-action security on the
device. [See data destinations before choosing capture settings](data-and-privacy.md).

## The desktop app, section by section

| To answer this question | Open |
|---|---|
| Is protection working? | **Overview** for recent work and warnings. **Agents** for connection status and **Open diagnostics** for repairs. |
| Who needs to answer? | **Decisions → Waiting** for app decisions. Review **Answered** after answering. Chat questions and organization approvals have their own [approval routes](#approvals). |
| What did this session do? | **Workspace → More actions → Timeline** for actions, **Goal & rules** for intent. Use **Live now** to [coordinate sessions or hand off work](user-guide.md#coordinate-sessions-in-one-repository). |
| Which checks keep triggering? | **Activity → Goal checks**, **Findings**, or **Rule activity**. Narrow by agent and time before reviewing individual actions. |
| What did a task cost? | **Costs** for usage and estimates, then **Details** beside the task. |
| Where do I change expectations? | **Rules** for repository and personal rules or **Workspace → More actions → Goal & rules** for one session. **Settings** covers model selection, reporting, safety checks, and retention. |
| Why was a command stopped? | **Settings → Resources** lists commands that started too many processes or used up memory or disk space. [Runaway protection](operations.md#runaway-protection) |
| What can I recover or revoke? | **Settings → Resources** for memory and unused processes, **Storage** for session scratch files, and **Vault** for account grants. [Supported platforms and controls](user-guide.md#manage-resources-scratch-files-and-account-access) |
| How do I learn a page? | Choose **Help → Tour this page**. **Help → Show the welcome tour** replays the introduction. No tour starts by itself. Onboarding tours |

## What governs each action

### Policy enforcement (cloud)

The organization platform evaluates eligible prompts and tool calls. It can
allow, block, request approval, or halt. When an evaluation fails, Catalyst
denies that attempt. Local checks can also hold an action. A halt’s effect
depends on the [provider and hook](coverage.md).

### Approvals

1. Check the session, action, and reason. Answer an in-app decision under
   **Decisions**. A numbered chat question belongs in the coding conversation.
2. You answer held actions. **Let my agent decide**, where available in **Settings → General** and
   off by default, lets the acting agent review eligible holds and authorize an
   exact retry instead.
3. Some hard blocks also require system confirmation. Organization requests
   assigned to an approver must be decided on the platform. See [Catalyst
   decisions](operations.md#agent-decisions-for-catalyst-denials) before retrying.

For some actions, Catalyst suggests a correction before asking for approval.
The attempted action stays blocked. Review the [retry and chat rules](operations.md#guided-answers-to-held-actions)
and check **Timeline** for the result. A Claude Code background session accepts
numbered answers in its main chat.

### Rules you write

Use a saved **Reminder** to give guidance on a prompt or before a turn’s first
file change. Use **Enforcement** to check applicable actions. Probation lets
you review what a rule would have stopped before arming it. Read the
[rule walkthrough](user-guide.md#create-rules-and-tune-protection).

Session details distinguish rule delivery, acknowledgment and evidence status.
An explicit completion proposal can leave a developer decision pending in
Catalyst after a coding tool returns control. See [reviewing a proposed
completion](operations.md#reviewing-a-proposed-completion).

### Goal and constraint memory

A session remembers its goal and standing restrictions. Open **Workspace → More actions →
Goal & rules** to review, correct, or release them. [Session memory and
commands](operations.md#goal-and-constraint-memory)

### Protected files for one session

Select **Protect files** in **Goal & rules** and review the stated scope.
Coverage depends on the coding tool, the action, and the available path
evidence. [Protection limits](operations.md#protect-files-for-one-session)

### The safety check

Open **Settings → Safety checks** to review the preset and each check’s
effective mode. In **Activity → Findings**, look at when a finding was made.
A finding observed in output is evidence collected after execution.
[Safety modes, reviews, and recovery](operations.md#safety-check)

### Changes that lower protection need you

Use your own terminal or Desktop for changes that weaken protection.
Complete the requested system confirmation. Editing a local file does not
sign a protected change. [Confirmation requirements](operations.md#changes-that-lower-protection)

### Local secret redaction

Catalyst applies pattern-based redaction before eligible content is reported.
Some secrets can still pass through. Review [redaction coverage and exceptions](credentials-and-secrets.md)
and per-tool [capture controls](data-and-privacy.md).

## What is recorded

### Session timeline

Open a Timeline action to see its initial decision, available check evidence,
and execution result. A held action may subsequently be released. Only an
observed matching retry establishes what happened next. Missing detail,
partial shell evidence, or a missing retry leaves an open question.
[Read a Timeline turn](user-guide.md#review-work-and-answer-decisions)

### Model calls

The telemetry and optional relay routes differ by provider. An absent record
can mean incomplete capture. Use the [model-call guide](operations.md#model-call-lanes)
and [provider coverage](coverage.md) to interpret the evidence.

### FinOps

Compare usage and estimated costs in **Costs**. Check for
unpriced usage and missing coverage before treating an estimate as complete.
[Rates and local storage](local-data-and-privacy.md#local-finops)

### Commit lineage

Where attribution is available, a Git trailer links a commit to its authoring
session. Organization deployment events can connect that commit to a deploy.
[Follow a deployment to its session](lineage.md#try-it)

### System scan

On a supported Mac, **Agents → Run Security Check** checks agent configurations and
shows the files and tools affected. Review the omitted scope, repair the
cause, and **Retry Security Check**. [Scan scope](operations.md#scan-this-mac)

### Local data and retention

**Settings → Privacy** controls detailed local retention, analytics consent,
and evidence preservation. Capture is on by default. Turning it off limits
what is saved and reported while local checks still inspect eligible content.
[Retention and deletion](local-data-and-privacy.md#local-data-retention)

## How the tools differ

| Tool | What matters during review |
|---|---|
| **Claude Code** | A platform halt can stop the session. Its hooks can carry tool output. The optional macOS relay can record model request and reply content. |
| **Codex** | An unresolved approval blocks the call. A prompt halt can stop the session, while a tool-call halt refuses one call. Tool output is absent from hook payloads. |
| **Muse Code** | Approvals and halts appear as refusals. On macOS and Linux, hooks remain in user settings; on macOS they run the administrator-owned engine. A hook payload over 256 KiB can escape gating entirely. |

Use the [provider coverage reference](coverage.md) for event-level differences
and evidence gaps. Build coverage alone does not verify a native workflow.

## Limits

- Local Catalyst state is generally plaintext and accessible to processes
  running as you. The macOS Vault uses Keychain for personal account secrets.
  [What each granted command receives](credentials-and-secrets.md#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos)
- Fleet-wide enforcement requires [managed settings](../deployments/managed/README.md)
  and device or network controls. Gaps in hooks or model-call routes can
  leave missing evidence. No activity in the log does not prove an idle tool.
- Claude cloud threads can use your rules, Decisions and history
  [through a link you set up](operations.md#claude-cloud-threads). Goals, judged
  rules and undo do not work there yet.
- Desktop targets macOS and Windows. Windows needs a signed all-users
  installation. Linux uses the CLI. Vault and the optional browser relay
  are macOS features. Check [setup and platform limits](getting-started.md).
