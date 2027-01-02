# OpenBox Catalyst user guide

Start with one coding agent. After setup, you’ll check a chat, review a paused
action and create a rule for your project.

The screenshots show the macOS web simulator with sample data. **Start over**
resets the simulation. Installation, system approvals and changes to files on
your Mac require the desktop app. Some controls depend on your build and
organization policy.

## Set up and verify your first session

1. [Install Catalyst](getting-started.md#desktop-setup). On **Choose your agents**,
   tick the agents you use. If an agent is missing, wait for the download, then
   choose **Sign in…** and finish in your browser.
2. Look for **Signed in · Ready**. Under **AI check**, choose a model and open
   **What is sent?** to review what it receives. The example uses Claude Code.
   Choose **Turn on Catalyst**.

   ![Choose your agents with Claude Code ready, a model selected and Turn on Catalyst enabled](images/user-guide/setup-agents.webp)

3. On **Allow background checks?**, open **What changes on this Mac?**.
   Choose **Continue** and complete the administrator prompt. Checks continue
   when you close the window. **Decline** cancels this step. App analytics
   start on. You can [turn them off](#manage-privacy-evidence-and-backups) after setup.
   On a Mac, this approval also covers [later updates to the checks](getting-started.md#after-an-update).

   ![Allow background checks for Claude Code with Decline and Continue](images/user-guide/background-checks.webp)

4. Open **Agents**. Look for **Checks on** beside the agent you selected.
   Choose **Set up** to connect another agent. Read any limits shown under
   its name. In this example Catalyst can check Codex actions but cannot see
   what they returned.

   ![Agents showing Claude Code and Codex with checks on, Muse Code off and Run Security Check](images/user-guide/protection.webp)

5. Start a fresh chat in your coding tool. Ask it to read the README and explain
   how to run the tests. In **Overview → Recent chats**, choose **Open** beside
   the chat. Check the agent and project. If it’s missing, choose **Show all**
   or open **Agents → Open diagnostics**.

![Overview showing Recent chats, Latest block, Agents and Review now](images/user-guide/overview.webp)

For a walkthrough of the current page, choose **Help → Tour this page**.

## Try a Workspace conversation

In **Workspace**, choose **New chat**. Check the project and agent below the
message box before sending. A live agent can run commands and change files.
Starting a chat requires a [supported agent](capabilities.md#workspace-desktop-trial).
You can still inspect a recorded conversation when it’s read-only.

In the simulator, select Claude Code, type `Update README` and send it.
Claude Code asks whether to change the install command to `npm ci`. Choose
**Allow once** or **Decline**. This is the agent’s own permission question.
Catalyst still checks the action. The simulation leaves your files unchanged.

![Claude Code asking to update README.md, with Decline and Allow once in Workspace](images/user-guide/workspace-governance.webp)

## Review work and answer decisions

1. In **Workspace**, search by chat name or filter by agent, **Waiting**,
   **On track** or **Done**. Expand a project and open a chat. The example uses
   **Invoice export to CSV** in **billing-api**. The list opens on **Chats**:
   sessions you wrote in, their subagents and anything that waits for your
   answer. If a chat is missing, choose **All activity** in the same menu. It
   adds sessions that an agent or a program started, and those without a record
   of who wrote in them. Restored chats are there too, and Claude Code chats
   whose transcript is gone. The Claude Code command line deletes transcripts
   after 30 days unless you change its `cleanupPeriodDays` setting.
2. Open **More actions** (the three dots at the top right) and choose **Goal &
   rules**. Compare the main goal with the rules. Choose **Open the full goal
   and rules** to edit the goal, add a rule or protect files for this chat.

   ![Invoice export to CSV with the Goal & rules panel, two rules and one protected file](images/user-guide/goal-and-rules.webp)

3. Select **Timeline** in the **Checks** panel. Read both the decision and
   the result. Here the shell command worked, the edit failed and Catalyst
   stopped a write before it ran. Choose **Open the full timeline** to inspect
   the sequence. A missing result leaves execution uncertain.

   ![Timeline showing an allowed Bash command, a failed edit and a stopped write](images/user-guide/timeline.webp)

4. For actions waiting on you, select **Review now** on Overview or open
   **Decisions → Waiting**. The first action is already open. Expand another
   row to see its reason, or filter by agent.
   Check the target and folder, then choose **Open chat** for context,
   **Allow one retry** for that attempt or **Keep blocked**. A retry leaves
   the rule unchanged. Look under **Answered** to review your choice.

   ![Decisions with the first waiting action open, showing its reason, Open chat, Allow one retry and Keep blocked](images/user-guide/decisions.jpg)

5. Open **Activity** to compare **Goal checks**, **Findings** and **Rule activity**.
   In **Goal checks**, choose **Today** or **Last 7 days** and filter by agent.
   Select **View** beside a goal check or finding to investigate.
   **Rule activity** covers the last 7 or 30 days.

![Activity showing Goal checks, period and agent filters, and View beside each result](images/user-guide/activity.webp)

### Answer a numbered question in chat

If the question appears in your coding agent’s chat, use its number, for example
`Action 1: Allow once` or `Action 1: No`. `Action 1: Wrong` flags a decision
for review and keeps the action blocked. A Claude Code background session
can accept replies in its main chat. An agent that starts or messages a
background session can answer ordinary holds there. Print and SDK runs
cannot answer. Some hard blocks require system confirmation, and so does any
held action that sends a secret to another computer. Organization approvals may
need a separate approver. [Who can release a hold](operations.md#agent-decisions-for-catalyst-denials)

### When the agent changes course

A reminder can arrive with your prompt before the first edit. If Catalyst
suggests a correction, the agent can try a safer approach, such as staging
named files instead of an entire checkout. The original attempt stays blocked.
Repeating it can trigger a question. Check **Timeline** for the retry result.

### Check readiness before handoff

When a proposed completion needs review, check **Decisions → Waiting**.
Read the missing evidence and retry verification if Catalyst could not check
the project. A reply in the coding tool can appear before this review is complete.
[Review a proposed completion](operations.md#reviewing-a-proposed-completion)

## Coordinate sessions in one repository

Choose **Workspace → Live now**. Compare the project, branch, goal and
files each chat is editing. Select **Open conversation** to inspect a chat.
The example shows two agents working on invoice changes in different branches.

![Live now showing Claude Code and Codex working in billing-api with separate file lists](images/user-guide/live-now.webp)

Catalyst can stop an edit to a file another agent recently changed. A possible
merge conflict between separate checkouts is advisory. From your terminal,
run `openbox session peers --json` to list eligible sessions.
[Coordinate work and hand off a session](operations.md#several-sessions-in-one-repository-agent-sync) ·
[What teammates can see](operations.md#teammates-in-the-same-repository-team-presence)

## Manage resources, scratch files, and account access

Open **Settings** and choose the relevant tab.

| Tab | What to do |
|---|---|
| **Resources** | Under **What’s using memory**, inspect the process before choosing **Free up** or **Stop**. Check for **Restore** if you need to restart it. If a command ran away twice, choose **Allow one run** or **Keep blocked**. [Resource service](operations.md#the-resource-lane) · [Runaway protection](operations.md#runaway-protection) |
| **Storage** | Under **Trash**, select **Restore…** and review the original path. It must be free. **Remove permanently…** deletes the item after confirmation. [Scratch cleanup](operations.md#scratch-folders-and-the-trash) |
| **Vault** | On macOS, check the requesting chat, account, permissions and expiry. Under **Live access**, choose **Revoke** to end a grant. Issued AWS credentials may last until expiry. [Credential limits](credentials-and-secrets.md#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos) · [Team accounts](operations.md#the-team-vault-macos) |

## Create rules and tune protection

1. Open **Rules**, select a project and choose **Add rule**.
2. Enter an instruction such as `Ask before deleting files`. Choose **This
   project** or **All projects**. For this example, select **Ask**.
3. Review **When it matches**. **Warn** lets the agent continue, **Ask**
   pauses for a decision and **Block** stops the action. Choose **Save rule**
   or **Open in full editor…** for more options.

![Add rule with Ask before deleting files, This project and Ask selected](images/user-guide/rules.webp)

### Choose when a saved rule applies

Under **Your rules**, select the rule text. Use **Only for these files** to
limit it to particular files or folders. The example shows a personal rule
that needs judgment, so **What happens** offers **Ask** and **Warn**.
Choose **Edit rule** to apply your changes or **Cancel** to leave it unchanged.

![Edit rule showing the optional file field, Only me, Ask and Warn](images/user-guide/rule-mode.webp)

A rule that asks can warn and let work continue when the judge is unsure.
A judged rule explicitly written as `block` or `approve` still holds that action.
[Compare rule outcomes and timeouts](coverage.md#4a-local-constraint-coverage) ·
[Try a blocking rule in probation](operations.md#rules-in-probation)

### Adjust protection settings

Use **Rules → Built-in checks → Change…** to review how Catalyst responds.
Under **Settings → Safety checks**, inspect individual checks. Select an agent
in **Settings** to review **Goal and chat rules**. If your installation offers
**Let my agent decide** under **General**, enabling it lets the acting agent
authorize an eligible retry. It is off by default. [Rules from the chat](operations.md#rules-from-the-chat)
advise the agent and ask you only about critical effects.
[Changes that need your confirmation](operations.md#changes-that-lower-protection)

## Review usage, costs, and delivery lineage

Open **Costs** and choose **Today**, **This week**, **This month** or **Custom…**.
Group by **Project**, **Agent**, **Work type** or **Model**. In **Tasks**, choose
**Details** for one task. Compare estimates with your provider’s bill. Some
tokens may still be unassigned, and a subscription can cover the usage shown.
A note says **Some usage is missing** if Catalyst couldn’t read all of a chat’s
file. When you continue a chat in another folder, each call counts for the
folder it was made in.

![Costs for This week grouped by project, with estimated cost, commits, tasks and unassigned usage](images/user-guide/finops.webp)

To check commit attribution, open **Rules → Link commits to chats**.
[Trace a deployment back to a session](lineage.md#try-it)

## Manage privacy, evidence, and backups

Open **Settings → Privacy**. Review **What is sent?** and [data destinations](data-and-privacy.md).
Turning off **Save chat content** affects future records across agents. It
leaves older records and each agent’s own history intact. Local checks still
inspect eligible actions. Redaction can miss secrets.

**Share app analytics** starts on. To stop sharing, switch it off and choose
**Save**. See [what is counted](data-and-privacy.md#app-analytics). Under
**History**, choose **Keep detailed records for** to set retention. Local
history is unencrypted.

![Privacy showing Save chat content on, Share app analytics on and one week of detailed history](images/user-guide/privacy.webp)

Where **Backup and restore** is available in **Settings → General**, use
**Export backup** before moving devices. Store the passphrase separately.
On the destination, select **Restore backup → Choose backup…**, enter your
passphrase and choose **Review backup**.

![Restore backup dialog with Cancel and Choose backup](images/user-guide/restore-backup.webp)

Review the history, rules and settings that will be replaced before choosing
**Restore data**. **Cancel** leaves the current data unchanged. Reconnect
agents if prompted. [What a backup includes](local-data-and-privacy.md#move-or-restore-a-desktop-backup)

## Maintain or remove Catalyst

- After an app update on Windows, open **Agents → Catalyst background service**
  and choose **Update checks** if offered. A Mac asks only when it can’t
  update the checks by itself. [After an update](getting-started.md#after-an-update)
- **Agents** shows connection status. Choose **Set up** for a disconnected
  agent or **Settings** for a connected one. For errors, use **Open diagnostics**.
- Choose **Run Security Check** to inspect agent settings, instructions and
  connected tools, also in the projects your agents worked in during the last
  week. **Partly checked** means something in that area couldn’t
  be read. The full report also lists what the check does not cover.
  **Mark reviewed** records that you saw a finding. After
  fixing the cause, select **Retry Security Check**.
- To remove the app, back up any history you want to keep. In the desktop app,
  choose **Settings → General → Remove Catalyst → Uninstall**. Windows also
  has a registered uninstaller. [Removal and retained data](operations.md#uninstall)

If macOS removal stops at the browser proxy, keep `~/.openbox/activation.json`
if present. Reopen the updated signed app from Finder and resume removal.
If neither the activation file nor a protected recovery record is available,
Catalyst can disable an exact relay proxy match but cannot restore an unknown
previous value. [Recover an interrupted uninstall](operations.md#macos-desktop)

## Use the CLI instead

After desktop setup on macOS, run these commands in your project to check
protection and inspect the current session.

```sh
"$HOME/.local/bin/openbox" status --summary --json
"$HOME/.local/bin/openbox" session show --json
```

With `openbox` on your PATH, run `openbox today --json` for today’s activity
and `openbox rules show --local --json` for project rules.
[PowerShell and agent workflows](getting-started.md#using-catalyst-through-an-agent) ·
[CLI setup](getting-started.md#cli-setup)
