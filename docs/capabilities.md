# Capabilities

Use this page to choose a mode, find the right desktop view, and understand
what OpenBox can establish about an agent’s actions. For the first-session
walkthrough, follow the [user guide](user-guide.md).

## Two ways to run

| Choose | What happens |
|---|---|
| **Personal** (Just Me) | No OpenBox account required. Local safety checks, repository and personal rules, session goals, history, and FinOps are available. Governance records stay on the device. |
| **Organization** (My Organization) | Each coding tool is registered with your organization. Eligible events, policy checks and approval requests go to its hosted or self-hosted OpenBox platform. Your organization can lock settings. |

In either mode, configured model providers can receive eligible redacted
context for goal extraction, rule compilation, or task naming. Jev evaluates
eligible contextual rules, goal alignment, and pre-action security on the
device. [See data destinations before choosing capture settings](data-and-privacy.md).

## The desktop app, section by section

| To answer this question | Open |
|---|---|
| Is protection working? | **Overview** for recent work and warnings. **Protection → Agents** to verify a fresh session, **Diagnostics** to identify a repair. |
| Who needs to answer? | **Decisions → Waiting** for app decisions. Review **History** after answering. Chat questions and organization approvals have their own [approval routes](#approvals). |
| What did this session do? | **Sessions → Timeline** for actions, **Goal & Rules** for intent. Use **Live Now** to [coordinate sessions or hand off work](user-guide.md#coordinate-sessions-in-one-repository). |
| Which checks keep triggering? | **Activity → Goal Checks**, **Findings**, or **Rule Activity**. Narrow by agent and time before reviewing individual actions. |
| What did a task cost? | **FinOps** for usage and estimates or **Sessions → Work Receipts** for task-level evidence. |
| Where do I change expectations? | **Rules** for repository and personal rules or **Sessions → Goal & Rules** for one session. **Settings** covers model selection, reporting, safety checks, and retention. |
| What can I recover or revoke? | **Resources** for memory and unused processes, **Storage** for session scratch files, and **Vault** for account grants. [Supported platforms and controls](user-guide.md#manage-resources-scratch-files-and-account-access) |
| How do I learn a page? | Each page shows a short tour the first time you open it. **? → Tour This Page** takes it again, and **? → Show Onboarding** replays the walkthrough. Onboarding tours |

## What governs each action

### Policy enforcement (cloud)

The organization platform evaluates eligible prompts and tool calls. It can
allow, block, request approval, or halt. When an evaluation fails, OpenBox
denies that attempt. Local checks can also hold an action. A halt’s effect
depends on the [provider and hook](coverage.md).

### Approvals

1. Check the session, action, and reason. Answer an in-app decision under
   **Decisions**. A numbered chat question belongs in the coding conversation.
2. **Autonomous judging**, enabled on new profiles, lets the acting agent
   review eligible holds and authorize an exact retry. Turn it off in
   **Settings → General** to answer those yourself.
3. Some hard blocks also require system confirmation. Organization requests
   assigned to an approver must be decided on the platform. See [Catalyst
   decisions](operations.md#agent-decisions-for-catalyst-denials) before retrying.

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

A session remembers its goal and standing restrictions. Open **Sessions →
Goal & Rules** to review, correct, or release them. [Session memory and
commands](operations.md#goal-and-constraint-memory)

### Protected files for one session

Select **Protect Files** in **Goal & Rules** and review the stated scope.
Coverage depends on the coding tool, the action, and the available path
evidence. [Protection limits](operations.md#protect-files-for-one-session)

### The safety check

Open **Settings → Safety Checks** to review the preset and each check’s
effective mode. In **Activity → Findings**, look at when a finding was made.
A finding observed in output is evidence collected after execution.
[Safety modes, reviews, and recovery](operations.md#safety-check)

### Changes that lower protection need you

Use your own terminal or Desktop for changes that weaken protection.
Complete the requested system confirmation. Editing a local file does not
sign a protected change. [Confirmation requirements](operations.md#changes-that-lower-protection)

### Local secret redaction

OpenBox applies pattern-based redaction before eligible content is reported.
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

Compare usage, estimated costs, and work receipts in **FinOps**. Check for
unpriced usage and missing coverage before treating an estimate as complete.
[Rates and local storage](local-data-and-privacy.md#local-finops)

### Commit lineage

Where attribution is available, a Git trailer links a commit to its authoring
session. Organization deployment events can connect that commit to a deploy.
[Follow a deployment to its session](lineage.md#try-it)

### System scan

On a supported Mac, **Protection → Scan** checks agent configurations and
shows the files and tools affected. Review the omitted scope, repair the
cause, and **Rescan to verify**. [Scan scope](operations.md#scan-this-mac)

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
| **Muse Code** | Approvals and halts appear as refusals. On macOS and Linux, hooks remain in user settings. A hook payload over 256 KiB can escape gating entirely. |

Use the [provider coverage reference](coverage.md) for event-level differences
and evidence gaps. Build coverage alone does not verify a native workflow.

## Limits

- Local OpenBox state is generally plaintext and accessible to processes
  running as you. The macOS Vault uses Keychain for personal account secrets.
  [What each granted command receives](credentials-and-secrets.md#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos)
- Fleet-wide enforcement requires [managed settings](../deployments/managed/README.md)
  and device or network controls. Gaps in hooks or model-call routes can
  leave missing evidence. No activity in the log does not prove an idle tool.
- Desktop targets macOS and Windows. Windows needs a signed all-users
  installation. Linux uses the CLI. Vault and the optional browser relay
  are macOS features. Check [setup and platform limits](getting-started.md).
