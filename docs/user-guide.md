# OpenBox Shift-Left user guide

Start here to protect a coding tool, inspect its first session, and decide what
to do when OpenBox holds an action. Screenshots use sample data. Match the
guide to your installed release.

## Set up and verify your first session

1. [Install Desktop](getting-started.md#desktop-setup). Choose your agents, then select **Just Me** for
   Personal mode or **My Organization** for your organization’s policy and reporting.
2. Download any missing tools and **Connect** each selected agent. Choose a default model, review your preferences, and
   select **Protect My Agents**. Complete any model and administrator confirmations.

   ![Agents setup with coding tools available to download](images/user-guide/setup-agents.webp)

3. Open **Protection → Agents → Verify Protection**. Select **Start Bundled
   Session**, or use **Use Existing App** and open the test folder in a new
   session. For Muse Code, accept the workspace trust prompt. Wait for
   **Protection verified**. If verification fails, open **Diagnostics**.
4. Start a fresh session in a project. Ask your coding agent to “Read the README
   and tell me how to run the tests.” In OpenBox, select **Overview → Recent
   Sessions** or **Sessions** to find that work.

![Overview with recent sessions, protection status and a Show Decisions button](images/user-guide/overview.webp)

Each page shows a short tour the first time you open it; click what a step highlights to go on, or **Skip Tour**. **? → Tour This Page** takes it again.

## Review work and answer decisions

1. Open a session. **Goal & Rules** shows its objective and constraints.
   **Timeline** shows individual actions. Expand an action to compare the
   decision with the execution result. **Called Edit** only means the agent
   invoked the editor. Check the result to see whether the file changed.
2. For a held action, read **Decision** to see who answered and **Retry** to
   see whether the agent actually tried again. Use **Raw Trace** for the
   underlying record. Shell actions can also list observed worktree changes
   and gaps in that evidence.

   ![Timeline with a failed edit, a stopped turn and a blocked action](images/user-guide/timeline.webp)

3. Answer where the question appears. In **Decisions → Waiting**, review the
   session and reason before acting. In agent chat, answer a numbered question
   with the number shown, for example `Action 1: Allow once` or `Action 1: No`.
   Organization requests may need a platform approver. A hard block may also
   require system confirmation. [Who can release a hold](operations.md#agent-decisions-for-catalyst-denials)

   ![Decisions with waiting requests and a separate History tab](images/user-guide/decisions.jpg)

4. To see whether the same issue recurs, open **Activity**. Select **Goal
   Checks**, **Findings**, or **Rule Activity** and filter by time or agent.

![Activity with goal checks grouped by session, a date range and an agent filter](images/user-guide/activity.webp)

To review a proposed completion, look in **Decisions → Waiting** for “Review
outstanding rules before handoff.” Each entry explains what Catalyst could
verify and what to do next. Repeated checks can appear together. Open
**Handoff technical details** to copy the review reference when available. If Catalyst couldn’t verify the rules or checkout,
choose **Retry verification** to check the current work again. If all rules
have evidence, the row clears. If rules remain open after a complete check,
you can review them and authorize that handoff once. **Return for correction**
removes the request from Waiting after confirmation and keeps the outstanding
rules open. An acknowledgment records receipt only. A native client may
already have displayed the reply while this decision is still pending.
See [reviewing a proposed completion](operations.md#reviewing-a-proposed-completion).

## Coordinate sessions in one repository

1. Open **Sessions → Live Now** when sessions share a repository, including
   linked worktrees. Compare branches, goals, and recent edits. Separate copies of
   the same path can be edited independently. A possible merge conflict is
   advisory. Muse receives that warning on its next prompt or session start.
   OpenBox can stop an edit or ask for approval when another live session
   recently edited the same physical file, even through a different path.
   Goals, to-do items and claims alone do not stop edits.
2. To continue in a different tool, use the source session’s row menu. Select
   another session or **Hand Off to the Next Session**. The destination keeps a
   goal you explicitly set there and gains the source’s standing restrictions.
   A handoff to the next session expires after one hour.
3. Local peers stay on the machine. Before sharing with teammates, review the
   [team presence audience and shared fields](operations.md#teammates-in-the-same-repository-team-presence).
   Sharing is optional and can include the first line of your goal.

From your own terminal, list sessions eligible for coordination:

```sh
openbox session peers --json
```

## Manage resources, scratch files, and account access

| To… | Do this |
|---|---|
| Free memory on macOS or Linux | Open **Resources → Who Holds What**. Review decisions in **Dry Run** before enabling **Auto-stop**. Choose **Keep** for a resource you need. Check **Recently Stopped → Restore** if a resource needs restarting. [Resource service](operations.md#the-resource-lane) |
| Recover scratch files | Open **Storage** on macOS or Linux. Find the session and choose **Restore** for the item or session. Its original path must be free. **Empty Trash** permanently deletes eligible items. [Scratch cleanup](operations.md#scratch-folders-and-the-trash) |
| Grant temporary account access on macOS | In **Vault → Add Account…**, add your own account. Review its purpose and scope under **Requests Waiting** before approving. Revoke a live grant in **Access You Gave**. Issued AWS credentials may work until expiry. Change a disclosed login password to invalidate it. [Credential limits](credentials-and-secrets.md#the-vault-keeps-your-accounts-secrets-in-the-keychain-macos) |
| Use a team account | [Enroll the Mac](operations.md#the-team-vault-macos), then look under **Vault → Team Vault**. The organization manages these accounts on the dashboard. Sensitive accounts also need an organization approver. |

## Create rules and tune protection

1. For one session, open **Sessions → Goal & Rules** and choose **Edit Goal**,
   **Add Rule**, or **Protect Files**. Release the goal when the work changes.
2. For a saved Personal-mode rule, open **Rules**, choose the repository, then
   **Add Rule**. Enter the expectation in plain language. Choose **This
   Repository** or **Only Me** and specify any relevant paths. Use your
   organization’s policy workflow for a team-wide rule.
3. Review the examples and replay against recorded history before **Confirm**.
   A rule in **Probation** records what it would have stopped. Review the
   evidence before **Arm Rule**. [Rules in probation](operations.md#rules-in-probation)

![Add Rule with the rule text and scope controls](images/user-guide/rules.webp)

### Choose when a saved rule applies

In the judged rule’s editor, choose **Reminder** and select **Every prompt**
or **Before the first file change in a turn**. Choose **Enforcement** to check
applicable actions. **Only on file changes** narrows those checks. Select
**Save Mode** and complete any system confirmation.

![Rule editor with reminder and enforcement options](images/user-guide/rule-mode.webp)

### Adjust protection settings

Open **Settings → Safety Checks** to choose strictness. Select an agent’s
settings for **Goal & Session Rules** or reporting. In **General**, review
**Autonomous judging**, enabled on new profiles. Turn it off to answer eligible
holds yourself in chat. Select **Save** and **Apply Now** if offered.
[Changes that need your confirmation](operations.md#changes-that-lower-protection)

## Review usage, costs, and delivery lineage

1. In **FinOps**, select a date range and group by task, project, or tool.
   Check coverage and unpriced usage before comparing estimated costs.
2. Open a task or **Sessions → Work Receipts** to review linked commits,
   re-reading, and rework.
3. For missing commit attribution, check **Rules → Commit Stamping** in the
   repository. [Trace a deployment back to a session](lineage.md#try-it)

![FinOps with cost estimates and the task list](images/user-guide/finops.webp)

## Manage privacy, evidence, and backups

1. Review [data destinations](data-and-privacy.md). In Organization mode,
   **Settings → your coding tool → Sent to OpenBox** controls reporting.
   Turning content capture off limits recorded content. Local checks still
   inspect eligible actions. Redaction can miss secrets.
2. In **Settings → Privacy**, choose retention, manage preserved evidence, or
   change analytics consent. For an important Timeline action, choose
   **Preserve evidence** where offered and review the completeness and budget.
3. Before migrating devices, open **Settings → General → Export Backup** and
   save the passphrase-protected archive. On the destination, choose **Restore
   Backup**, review history replacement and personal rule changes, then confirm.
   Reconnect tools if prompted. [What a backup includes](local-data-and-privacy.md#move-or-restore-a-desktop-backup)

![Restore Backup review before confirmation](images/user-guide/restore-backup.webp)

## Maintain or remove OpenBox

| Task | Start here |
|---|---|
| Add, reconnect, update, or repair a tool | **Protection → Agents**. Verify a fresh session afterward. For failures, open **Diagnostics**. [Update and recovery](getting-started.md#desktop-setup) |
| Check the machine’s agent configuration | **Protection → Scan** on supported builds. Repair the reported issue and **Rescan to verify**. |
| Pause or change mode | **Settings → General**. Eligible Personal setups can pause protection. Closing the window leaves protection unchanged. [Pause and resume](operations.md#pause-and-resume-desktop-protection) |
| Uninstall | Export any backup first. Use **Settings → General → Uninstall OpenBox**, or the registered Windows uninstaller to remove the app. [Removal and retained data](operations.md#uninstall) |

## Use the CLI instead

After desktop setup, run these in a terminal in your project. The first checks
protection. The second reads the session for that directory.

```sh
"$HOME/.local/bin/openbox" status --summary --json
"$HOME/.local/bin/openbox" session show --json
```

From your own terminal with `openbox` on your PATH, review today’s activity
and the rules applied to this project:

```sh
openbox today --json
openbox rules show --local --json
```

See [PowerShell and agent workflows](getting-started.md#using-openbox-through-an-agent)
or [CLI-only installation](getting-started.md#cli-setup).
