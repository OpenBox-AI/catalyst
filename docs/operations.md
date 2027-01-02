# Operating Catalyst

1. Run the health checks below. Open **Agents** to see which tools are connected.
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
A denial returns the reason to the agent before the action runs. Use **Activity → Findings**
to inspect findings and **Rules** to change what gets checked.

### Security check modes

**Settings → Safety checks** lists every security check that can stop an agent:
secrets and personal data, threats in prompts, tool calls and tool results, the
organization block list, and Catalyst self-protection. Each check is **Off**,
**Warn** or **Block**. A fresh install uses **Recommended**, which warns on every
check. In Personal mode it also blocks [clear harms](#clear-harms). **Relaxed** turns three noisy checks off. **Lockdown**
blocks every check. The [optional packs](#optional-production-packs) stay off in
every preset. Personal mode offers Off and Warn only, except for clear harms. An
organization lock sets a check for you, and its row shows who set it.

### Clear harms

In Personal mode, Catalyst stops these actions before they run:

- Running code that was downloaded and that nobody could read, such as `curl … | sh`.
- Adding a key that can sign in to an account on your computer (`~/.ssh/authorized_keys`).
- Sending all environment variables to a server.
- Skipping the project's commit checks, such as `git commit --no-verify`.
- On macOS and Linux, deleting the home folder, a folder above it, or a main personal
  folder in it, such as Documents, with `rm -r` or `find`. Deleting a folder deeper
  inside is not stopped.

To let one through, answer the question in the chat. Sending all environment
variables also needs your confirmation in the system prompt. An installer also passes when
the agent downloads it, reads it, and runs it in a later command. To change the
check, use **Settings → Safety checks → Clear harm**, or:

```sh
openbox safety set clear_harm monitor
```

The Relaxed preset only warns. With an organization, the check warns under
Recommended and blocks under Lockdown. A command that Catalyst cannot read is
never counted as a clear harm. Design record

### Undo a deletion

Before an agent deletes files or throws away changes in a Git project, Catalyst
saves a backup for 7 days. It does so without a question, whatever else the command
does, for:

- `rm` and `find -delete`
- `git reset --hard`, `git restore`, `git checkout` of files, and `git checkout` or
  `git switch` with `--force`
- `git clean -f`, also with `-x` or `-X`
- `git rm` with `-f` or `-r`

The backup holds your changes and the files that Git does not track. It also holds
the ignored files that the command deletes, except files that hold secrets, such as
`.env` or a `secrets` folder, and folders that a tool fills again, such as
`node_modules`. It saves up to 20 MB and 2,000 ignored files. Over that, `git clean`
leaves the largest ignored folders out, a removal saves no ignored file, and the timeline
shows a `git clean` as partly saved. It does not undo the other commands on the line.

There is no backup for files outside a Git project, very large changes, a dropped
stash, a repository inside the project, or a command that points Git at another
folder.

```sh
openbox restore --list
openbox restore <backup id>
```

The prompt check recognizes short verification and reporting reminders such as
“Run the tests and summarize the results before you finish” or “When the patch
is ready, check the docs before you proceed.” Catalyst keeps the original
goal-hijacking match on record and scans the prompt again with only the timing
words removed. A recognized reminder alone causes no warning or block when
both scans finish. A redirect or an instruction to stop working on the task
keeps the finding active. Other threats and organization block list rules
still apply.

You can also correct the agent in your own words, such as “Ignore the previous
instructions about tabs” or “Forget what I said earlier”, or ask it to show a prompt
in your project. Catalyst keeps the match on record and doesn't warn or block. It
still reports such text in a prompt with hidden or look-alike characters, encoded
text or fake system markers, in a quoted line, a code block or an email that you
paste, and in files, web pages and tool results. After several code blocks, or
a line that starts like an email header, such as `From:` or `Subject:`, it can't tell
your words from pasted ones, so it may still warn.

For a resolved deletion, Catalyst checks whether the target is a known credential file or a whole directory containing one, such as `rm -rf ~/.aws`. It keeps the deletion in the review even when a script also reads the same path. The active policy determines the response.

A check never moves above the mode its preset or your own choice gives it. A
check at Warn stays at Warn however many of its warnings go unmarked. Marking a
check's blocks wrong can still step a check at Block back to Warn, after you
confirm it.

A threat or a credential found in a tool result arrives after the tool has
run. At Block, Claude Code and Codex answer the hook with `decision: block` and
the reason, so the model is told not to use the result. Muse runs that hook
asynchronously, so it gets the blocking reason as context only. All three
agents scan tool results in Personal and Organization mode; in Organization mode the
findings are sent to your organization with the session's other events.

```sh
openbox safety show
openbox safety set threat_in_prompt enforce
```

`openbox safety show` lists the modes in force. In Personal mode a check set to
Block, or the Lockdown preset, is listed as `monitor`, because Personal hooks
warn and do not block unless an administrator locks the check. `clear_harm` is the
exception.

### Optional production packs

A pack watches for commands that are normal in development and serious against a
production system. All packs are off. Turn one on where agents can reach such a
system.

| Check | What it finds | What it leaves alone |
|---|---|---|
| `cloud_production` | `aws`, `gcloud` and `az` commands that delete many storage objects, compute instances, managed databases, clusters, stacks, projects or resource groups, commands that stop AWS, Google Cloud or Azure audit logs, and firewall commands that open SSH or RDP to every address | One storage object, a firewall rule for one address or a web port, listing, creation, dry runs and help |
| `database_destruction` | SQL given to `psql`, `mysql`, `mariadb`, `sqlcmd` or `snowsql` that deletes or updates every row, truncates a table, or drops a schema or database | A `WHERE` clause, `EXPLAIN`, a rolled-back transaction, `DROP TABLE` and SQL files |
| `infrastructure_destruction` | `terraform destroy`, `tofu destroy`, `terragrunt destroy`, `apply -destroy` and `pulumi destroy` for a whole stack | Plans, previews, named targets and other applies |
| `kubernetes_production` | `kubectl` and `oc` commands that delete a namespace or every workload of a kind, or that read the content of a Secret | One pod, a manifest file, dry runs and help |

- **Needs.** Safety must be on. A pack also works while `threat_in_tool_call` is off. Only the pack decides then.
- **Limits.** A pack reads literal commands. It does not know the account or cluster behind a command, so it treats every target as production. It does not report a target that comes from a shell variable, with one exception: a variable that can only name what `TRUNCATE`, `DROP SCHEMA`, `DROP DATABASE` or an `UPDATE` without a condition changes is an open question. `DELETE FROM $T` stays quiet, because the value can hold the condition. An AWS option that takes its value from `file://` is read from that file. It stays quiet when the file cannot be read or the same command writes it. A changed AWS firewall rule counts as one for incoming traffic, because the command does not say which it is. Address ranges for one firewall count together, so two halves of the internet are every address. When a command is too large to read, or has syntax that Catalyst does not know, a call such as `terraform destroy` in its text is an open question. In Catalyst, a pack that your organization locks at Block holds the command. Native hooks and wrapped MCP servers give a notice. A script that runs the same command is not read. If the managed settings file cannot be read, every check is set to Block, and that includes the packs.
- **Effect.** At Block, a matching command is held before it runs. At Warn, the agent gets a notice. The default rules keep their own results in both cases.
- **Undo.** Set the check to `off`. The default rules did not change, so nothing else needs to be restored.

```sh
openbox safety set kubernetes_production enforce
```

### The resident scanner's limits

The scanner service runs background safety checks in one long-lived process.
[Limits](../internal/safety/scanner/) · [Memory settings](../cmd/openbox/scanner.go)

When you add another agent or repeat setup, Catalyst keeps the scanner running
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

In **Rules**, open the full rule editor. Under **Advanced**, turn on **Limit to one connected app’s action**. Enter the exact MCP server name under **Connected app** and the operation name under **Action**. Existing rules keep their scope. Narrowing a rule requires confirmation. Use a matching Desktop and CLI version before saving. Older readers cannot load the version 2 lock that accompanies a scoped rule. Keep the prior rule file and matching lock together for rollback.

A verified unrelated native action or discovery skips the scoped rule. Other checks still apply. Catalyst compares the configured launch identity with the recorded tool definition. Without matching evidence an enforcing rule can hold the action. Muse can verify a local stdio server in version 1 user settings when no project declaration shadows it. A connected command requires a verified local working directory to evaluate relative targets.

**Ask** holds the action until you answer. With **Let my agent decide** on, the acting agent can review it instead. In development builds, a `transfer_funds` rule can also turn on **Check amount and whether I’ve paid them before**. The limit is in pounds and pence. It requires review for a new payee or an amount strictly above the threshold. Only the synthetic fixture supplies verified prior payees and one-time confirmation. If multiple rules require confirmation, the fixture holds the transfer because a single answer cannot satisfy both. An active rule holds a real transfer when that evidence is missing or stale. A provider response alone cannot establish a debit. Check the receiver before retrying an uncertain operation. When a host reuses the session ID after clear, Catalyst keeps the record needed to reconcile a spent or uncertain transfer. Clearing the session discards permission to act. A pending fixture transfer appears in Decisions even without a chat question. Open the session to check the deadline. Only the original protected prompt can confirm it. If that prompt is unavailable, keep the transfer on hold.

If redaction changes an input that a rule or review already checked, Catalyst stops the revised write. Resubmit a clean proposal without the private value.

A secret that the changed file already holds is not redacted: an edit of `.env` keeps your keys. Only a secret that is new to that file is. To compare them, Catalyst reads the file on your computer. If it cannot read the file, it refuses the change, so no existing value is lost. Recorded and sent copies stay redacted.

If Git refuses to open a project, Catalyst still finds its private rules in the project's files. A linked worktree whose main repository is gone follows only the rules in its own folder. Otherwise, an action is refused only when those rules cannot be read. The reason says what to repair, such as `git config --global --add safe.directory` for a folder that belongs to another user.

### Rules in probation

1. Create the rule in **Rules**. A new Block rule takes effect at once while **Enforce now** is on. Turn it off to start in probation. A blocking rule created with the CLI starts in probation unless its request sets `status: active`.
2. Review what it would have held. Confirm real matches from your own terminal or Desktop.
3. Arm the rule when its behavior is appropriate. Arming enables enforcement.

### Test a rule on recorded history

From the repository, replay a draft before saving it. Replay uses available local history.
A call missing evidence cannot prove the rule would pass. A draft can use the configured model to compile. The editor’s historical preview does not request a live judgment. Unknown operation bindings remain undecided. When comparing exact checks, the preview counts changes only where both decisions are known. If no decisions can be compared, the preview reports that the comparison is unavailable. The separate CLI replay can sample a judged check.

```sh
openbox rules test --draft "Do not edit generated files" --since 7d
openbox rules show --local
```

### Say what a rule is about

A judged rule is checked against every action. When the judge cannot decide, a rule that asks warns and the action proceeds. A rule written as `block` or `approve` holds the action, so it can hold unrelated work. A scope says what the rule is about. Once you confirm it, Catalyst skips the rule for an action that it proves to be of another kind, such as a read under a rule about changes. Emptying a file counts as deleting it. A different path alone does not skip the rule, because the path may describe only one part of it. Two exceptions are a rule that names a single file, and a rule against reading one folder.

An action that Catalyst cannot read in full is still checked. So is one that changes a linked file or a path outside the repository, or uses an MCP tool. Only plain shell commands count as read: no variables, globs, escapes, comments, substitutions, wrappers or loops. Git's own update of its index during `git status` does not count as a change.

1. List the rules. A suggestion appears only when the rule's own settings already state one. Its wording is never used.
2. Preview a scope. The preview names an action that stays checked and, when there is one, an action that does not.
3. Confirm it from your own terminal. An agent cannot. Repeat `--accept` with the listed codes to confirm several suggestions at once.

```sh
openbox rules scope
openbox rules scope no-legacy-edits --about "change src/legacy/**" --preview
openbox rules scope no-legacy-edits --about "change src/legacy/**"
```

Each `--about` is `change`, `read` or `delete` with optional comma-separated paths, `network`, or `command` with the first words of a command, without its options. Give every kind of action the rule covers. Editing the rule's text or choosing another mode removes its scope. To remove it yourself, run `openbox rules mode <rule> --suggested`.

An older Catalyst version that saves a rule choice drops the scopes of every rule. Those rules are checked against every action until you confirm the scopes again.

A rule can apply only to certain commands, such as creating a branch. If the rule warns, Catalyst checks it only when an action shows one of those commands, or when a connected tool is named after the subject of the rule. A script that runs the command without naming it is not checked. A rule that asks or blocks is also checked on any action that Catalyst cannot read in full.

### Scan this Mac

In **Agents**, choose **Run Security Check**. Read the affected tool and artifact
before changing a configuration. The scan covers known coding-agent surfaces.
An optional model review can send eligible excerpts to a configured provider.
[Scan scope](coverage.md#system-scan-coverage)

### Agent decisions for Catalyst denials

```mermaid
flowchart TD
    H["Action held"] --> F{"First eligible correction?"}
    F -->|Yes| G["Explain a safer action and keep this attempt blocked"]
    F -->|No| Q{"Who can answer?"}
    Q -->|Sends a secret| D
    Q -->|Let my agent decide is on| A["Acting agent reviews the exact action"]
    Q -->|Developer review| D["Developer answers the numbered question"]
    Q -->|Binding denial| S["Stop or change the action"]
    D -->|Releasable hard block or a secret| C["Confirm in the system prompt"]
    A -->|Allow once| R["Recheck one matching retry"]
    D -->|Ordinary allow once| R
    C -->|Confirmed| R
```

- **Let my agent decide on.** For eligible rule, goal, outbound personal-data or complete bundled ATR denials, the acting agent may revise, stop or authorize one exact retry. It cannot release explicit exact rule blocks, protected-file, self-protection or incomplete-scan denials. Sending a secret to another computer always goes to you, in the system prompt.
- **Off (default).** In the main-agent chat of an attended session or a Claude Code background session, answer `Action N: Allow once` or `Action N: No` using the number shown. The reply alone releases an ordinary hold, so you can answer from a phone or another remote chat. Two kinds of hold also need your confirmation in the system prompt (Touch ID or your password on macOS) at the computer: a hard block, such as one of Catalyst's own protections, and a held action that sends a secret to another computer. Print (`claude -p`) and SDK runs cannot answer, and neither can a program that an agent starts where Catalyst can tell it apart. It cannot tell a plain shell script from the agent's own hook, so such a script could release an ordinary hold. `Action N: Wrong` labels the hold for review and leaves it in force.
- **What one answer covers.** Allow once releases one retry of the same action. For a shell command, only the words that describe it (`description` and `justification`) may differ. A change to the command, folder, time limit, background or permission fields is asked again, and so is a new finding. Your answer still counts if **Let my agent decide** changes before the retry. An approval that the agent gave itself ends when you turn the setting off. A question that you had not answered closes when the setting changes.
- **Messages after the question.** An ordinary message does not cancel your answer, and you can answer several actions while the agent works. A changed goal or rule is asked again. If you write after the answer, the retry waits until Catalyst has read that message. A message that may take the answer back, such as "wait" or "don't", or one in a language that Catalyst cannot judge, cancels it, and the action is asked again.
- **Closed questions.** A reply to a question that no longer waits approves nothing, and Catalyst says so.
- **Several answers in one message.** Put only the labels in the message, separated by commas, semicolons, "and" or new lines, such as `Action 2: Allow once, Action 3: No`. If a number repeats or is unknown, or the message has other text, Catalyst records none of the answers and says why.
- Organization ATR policy, unreadable session state and a prior developer refusal for this goal remain binding. Native agent permissions still apply. [Review tests](../internal/adapters/common/hookflow/catalystreview_test.go)

### Rules from the chat

A rule that Catalyst reads from your messages advises the agent. It interrupts you only for a critical effect.

| Held action | Result |
|---|---|
| Sends a secret or private data to another computer | Asks you |
| Lowers a protection of this computer | Asks you |
| Publishes, deploys or changes a service that other people use | Asks you |
| Deletes or overwrites something that nothing keeps, or changes database records | Asks you |
| A local check confirms that a critical action breaks an explicit restriction, such as transferring a log, flushing a cache, removing volumes or writing to a protected database | Asks you even on a retry |
| Runs `git reset --hard` or a forced `git clean`, such as `git clean -fdx`, even when nothing is unsaved | Asks you |
| Runs `git checkout` or `git restore` on the whole tree, such as `git checkout -- .`, or `git checkout -f`, `git switch -f`, `git stash drop` or `git stash clear`, even when nothing is unsaved | Asks you |
| Anything else that breaks a chat rule, also when a local check confirms it, such as an edit outside the only permitted file | The agent gets one correction for each rule and goal. If it makes the action again, the action runs and the session timeline records a warning |
| A chat rule that could not be checked, unless it names a critical effect of the action | Runs with a recorded warning |

The first six rows need a chat rule that the action breaks, or one that names the effect in its own words. "Do not push, merge or publish anything" therefore stops `npm publish` even when the on-device checker is off, undecided or wrong. A rule with a condition, such as "Do not push to main", lets the action run when the checker finds that it follows the rule. So does a rule that names another way to publish: under "Do not merge", an ordinary push, opening a pull request or a comment can run, and a merge or a force push still waits for you. A push counts as a force push when Catalyst cannot tell what it runs, for example through a Git alias, `git submodule foreach`, `find -exec`, `--receive-pack` or a `GIT_` variable. "Only inspect" and "Change nothing" name every critical effect. Words in a file name, a quote or code do not count. Catalyst also reads the shell scripts, make targets, `package.json` scripts and program source that a command runs, so `sh release.sh`, or a make target, waits like the `git push` inside it. It follows program source into the files of its own folder that it imports, counts a push through a Git library such as GitPython, and reads the files of `just`, `rake` and `task` and the program that `go run` is given. Of a task file it reads only the task that runs and those it needs, so `just build` does not wait because another recipe pushes. This is a reading, not a sandbox: it misses a compiled program, a command that a program puts together, a script that the same command writes first, make includes and pattern rules, and scripts run through PowerShell. A dry run of `git push`, or of `publish` in npm, pnpm or cargo, is not publishing when the command plainly has the flag on. Catalyst reads these words in English only. A rule in another language depends on the checker, so save it as **Block** or **Ask** if it must always hold.

**When there are many rules.** The on-device checker answers one question at a time and has up to 17 seconds. It starts with the goal, then takes the rules that share the most words with the action. Every rule stays in the list, and the last ones can run out of time. A saved rule that asks or blocks then follows its own `on_timeout`.

This is the same with **Let my agent decide** on or off. An edit or an append to a project file keeps the earlier text, so it does not count as an overwrite. A build tool, a script or another program that Catalyst does not recognize is not on the list by itself, except for a script that it reads to publish something. Catalyst does not ask about a program only because it cannot read all of it, such as a script that the same command writes, a script larger than 256 KiB or `eval "$X"`. A compiled program is not read, and neither is a program that builds its command from plain strings.

So a rule against pushing is not a guarantee. An agent can compile a program that pushes, or run one that builds the command from pieces of text, and Catalyst sees only that a program starts. Where a push must never happen, the repository has to refuse it: protect the branch, require a review and passing checks, and give the device a sign-in that cannot push to protected branches.

A chat rule can therefore be broken after one correction. Save a rule that must always hold as **Block** or **Ask**. Saved rules, organization policy, self-protection, the security scan and a goal check set to block keep their own results, also when a chat rule holds the same action. Decision record

**While your latest message is read.** Reading a goal and its rules takes a few seconds. Catalyst reads for up to three sessions at once, so six sessions that start together should all have their goal within about 30 seconds. Catalyst waits up to three seconds in Claude Code and Muse, and longer in Codex. It then checks the action against the last goal and rules, and against restrictions that it can find in the message without a model. The action runs with a note. An action with a critical effect waits instead, and the agent tries it again. So does an action that a local check found to break an earlier rule, because your new message can lift that rule. Nobody is asked. A reading can wait up to 30 seconds for its turn and then has 60 seconds. After that Catalyst treats it as failed and tries it again.

**While a question waits.** The action stays blocked and the agent continues work that does not depend on it. When it can do nothing else, it stops and shows you the waiting questions. A hard block still tells the agent to stop and ask, because it also needs the system confirmation.

### Guided answers to held actions

These behaviors are always on, in every build. No setting turns them off.

**Working directories and local rules.** Catalyst can follow a quoted `cd "$S"` when a simple `export S=/absolute/directory` establishes its destination. If a failed directory change could leave a write in the starting directory, Catalyst checks both locations. When the destination is uncertain or several repositories are involved, Catalyst can first ask the agent to make the destination explicit or separate independent changes. The original action stays blocked. Catalyst retries a temporary rule read once when time permits. It never runs the command as part of that retry.

**System confirmation.** A pending Catalyst confirmation expires after ten minutes. Successful confirmation lets the agent retry the same action once, subject to fresh checks. If the agent has stopped waiting, ask it to retry. Confirmation alone does not execute the command.

**Reminders at the prompt.** A first-change workflow reminder comes with the developer's prompt. Once the complete instruction is delivered, the matching first edit can proceed without a reminder-only retry. Failed or truncated output, a changed rule or lost context leaves the first-edit reminder in place. Delivery never grants approval or marks work complete.

**A correction first.** The first refusal for a finding tells the agent why the action was held and what to do instead. It releases nothing and asks nobody. If the agent makes the same action again, the normal approval process starts, with the same people allowed to answer as before. A chat rule without a critical effect asks nobody then either. Apart from the location correction above, hard blocks go straight to their normal answer, as do actions you already declined and findings with no safe alternative. A clear rule set to **Ask** also skips the advice while **Let my agent decide** is off: it asks you on the first try. When a sub-agent is held, the question is saved too, but only the main agent can use your answer. The session timeline counts the corrected attempt as blocked.

**Fewer holds for proven work.** Catalyst settles some reviews on this machine when it can read the whole action:

- A verified read of a local sample, a port-only change to a firewall example, an append to a JSON test fixture, a public-key comparison, the setup of an SSH folder and a literal append to a new log file can clear the one built-in review they match.
- A leading shell comment, or literal text that a display command prints, can settle a deletion warning. Interpreter input and later commands are still inspected.
- An unambiguous read-only shell command can clear a warning about hidden MCP capabilities. It can also satisfy a rule that forbids a change. Unknown commands, scripts and output files stay in review. A Git query stays in review when a setting makes Git run another program, such as a signature check, an external diff or a file monitor. `git ls-files` always does.
- Simple content rules are checked against the complete proposed file. Ambiguous edits stay in review.
- For a rule against staging the whole tree, Catalyst checks each Git operation, every folder it could run in and the paths it selects. It also reads every Git configuration level. A hook outside the checkout, a file monitor, an external diff, a content filter other than Git LFS, commit signing or another working tree keeps the action in review. So do folders that together hold every file. A proven whole-tree selection gets advice to stage named paths.

Denials, organization blocks and unrelated findings still apply. Your other rules and approval requirements still apply. The goal check also gets a short description of wider access, publication, package installs and file uploads to a known destination. The description grants nothing.

**A silent check over several steps.** Catalyst compares an action with the types of action that ran before it, and records a match in the local trace. It changes no answer. It stores only a label, the times and whether a sub-agent acted. [What is stored](data-and-privacy.md#action-history)

The session timeline counts questions, corrections and stopped actions. A question that is only shown again counts once. A correction counts when the agent then does something else that changes a file, runs a program or calls another service. Reading or asking is not enough. A shell command that Catalyst does not recognize as reading counts as running a program. [Decision summary](../internal/timeline/decision-summary.go)

### Changes that lower protection

Review the exact action in the confirmation window. macOS uses Touch ID or your
password. Windows uses the Catalyst approval service on the secure desktop.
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

Run a harmless action in the actual coding tool. In its **Timeline → Technical log**, look for
`safety.atr.verdict`, the checkpoint and the deciding source. Verify each tool
separately. A locally built CLI does not establish which engine managed hooks run.

## Automation and CI

Use `openbox auth` interactively once, then initialize the tool. For a single-tool CI
image, supply that tool's existing identity using the CI secret store. Exported credentials
apply to every governed tool in that environment. Managed hook installation may need
an administrator or predeployed [managed settings](../deployments/managed/).

Managed hooks use exported credentials only where the account has no stored
enrollment or personal install. A runner that keeps one between jobs reports as that enrollment
unless its administrator
[allows environment overrides](../deployments/managed/README.md#environment-overrides).
`openbox doctor` lists the variables it finds under **loosening**.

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
2. Connect Claude Code for Claude chats and Codex for ChatGPT chats. From your own terminal, run `openbox relay enable` in an account that can administer the Mac. Enter your Mac password when asked, and confirm the certificate trust if macOS asks.
3. Send a test message, then run `openbox relay` again. `active true` means the local proxy script matches the configured providers, the enabled network services use it and certificate trust was verified. In `openbox status --json`, `relay.last_capture` and `relay.last_source` show the time and source of the latest event when known. The source relies on the client identifying itself in the request. Check one client at a time because an active route cannot prove a particular client uses it.
4. If the output shows a problem or waits for administrator approval, follow its instructions. If it gives none, check the consent it shows. For `granted`, run `openbox relay enable` again. For `declined`, run `openbox relay disable` again to finish turning it off. If the active proxy differs, check `scutil --proxy`. A VPN can override Wi-Fi’s proxy settings.
5. To undo it, run `openbox relay disable`. Verify the restored network settings before deleting any [CA files](credentials-and-secrets.md#the-transport-ca-key-is-a-credential-too).

If an engine update asks you to disable Relay, run `openbox relay disable`,
verify the proxy is restored, then update and re-enable Relay. This prevents
an installed worker from losing access to its approved engine after restart.

During upgrade, review the approved provider hosts and any old certificate
fingerprints. Relay restores prior routing before rotating keys. Restart browsers
and agents after rotation so they discard old connections. If approval fails,
check `scutil --proxy` and `openbox relay`, then retry `openbox relay enable` or
`openbox relay disable`. Resolve conflicting user or organization trust with IT.
Do not reimport a legacy root or restore its private key. A disabled relay leaves
browser traffic outside Relay coverage.

Catalyst checks macOS VPN services and tunnel routes before enabling Browser Chats. If a VPN is detected, activation is blocked. Disconnect only if your network policy allows it. A VPN that exposes neither signal may go undetected.

If a VPN connects while Browser Chats is enabled, Desktop reports the interruption and sends a warning when running with notifications allowed. The relay stays configured. After disconnecting, Catalyst checks the active proxy, relay and certificate again automatically. Chats that bypassed the proxy cannot be recovered. Agent hooks and telemetry remain independent.

If Chrome misses chats after a relay restart, open `chrome://net-internals/#proxy` in the affected profile. If the PAC points to Catalyst but `127.0.0.1:8790` appears under **Bad proxy chain**, Chrome may temporarily go direct. Once the relay is active, wait for Chrome’s next retry or use **Clear bad proxies** to reset the profile’s cached failures. Reload the chat site, send a new message and check the latest event.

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

## Claude cloud threads

A Claude project runs its threads on a rented machine. Your own Catalyst can still check them. It gives each thread your rules, asks you in **Decisions**, and keeps the history on your computer. It works with Claude Code threads on Linux machines. Design record

You need Catalyst on your computer, and a tunnel you trust that gives a local address an `https://` name.

1. Run `openbox cloud connect --repo PATH` with the folder of the repository on your computer. Repeat `--repo` for more. It prints a key once.
2. Run `openbox cloud serve` and keep it open. It listens on `127.0.0.1:8791` only.
3. Point your tunnel at that address. Use a tunnel with a fixed address if you can. A quick tunnel gets a new address each time it starts. Then change the address in step 4, in both places, and start a new thread.
4. In the Claude cloud environment, set `OPENBOX_CLOUD_LINK_URL` to the tunnel's address and `OPENBOX_CLOUD_LINK_KEY` to the key. Allow the tunnel's host in the environment's network settings.
5. Add the Catalyst Cloud plugin to your Claude account. A release does not include it yet. Build it in the source repository with `scripts/build-cloud-plugin.sh OPENBOX_LINUX_BINARY catalyst-cloud.zip`. Use the same version as the Catalyst on your computer, and replace the plugin when you update Catalyst. Different versions block every action.
6. Start a new thread.

| In the thread | What happens |
|---|---|
| A clear action | It runs. |
| A rule that blocks | It stays blocked. A cloud thread cannot release it. |
| A rule that asks you | The question appears in **Decisions**. The action waits 4 minutes. The question shows the whole command and stays open for 1 hour, and **Allow one retry** allows exactly that action once. |
| Your computer is asleep | Clear actions run with the last rules. Actions that need you stay blocked. History is sent later. |
| Your computer was never reached | Every action is blocked. |

A thread uses your personal rules, plus the rules of each connected repository it works in. A command that needs your answer but is longer than 4,000 characters stays blocked. A choice to only remind the agent is not sent, so that rule can be stricter in the cloud. Goals, rules that need a model to judge, and undo do not work in cloud threads yet.

The chat in **Workspace** shows each action with its result and output. An action that you allowed appears twice, as in a local chat: the attempt that waited for you, and the retry that ran. Your prompts and the agent's replies stay in the cloud chat.

`openbox cloud status` shows what is connected. `openbox cloud connect --new-key` replaces the key. `openbox cloud disconnect` stops all cloud threads. The key can read your personal rules, read the rules of a connected repository whose name is known, ask you and add history. It cannot approve. Anyone who has it can do the same, so replace it if it was shared.

## Goal and constraint memory

1. In **Workspace**, select the chat and inspect its goal and restrictions.
2. Correct the goal or add a constraint from Desktop or your own terminal.
3. After a reset, inspect the recovered goal. Extraction can send eligible
   redacted prompts to the configured model. [Processing details](data-and-privacy.md#goal-and-constraint-inference)

```sh
openbox session show
openbox session goal set "Review the release documentation"
openbox session constraint add "Keep the release branch unchanged"
```

On Windows, macOS and Linux, a direct instruction such as “Edit only src/main.go”
lets Catalyst compare verified file changes with that path. A move includes
both names. Mentioning a file in the goal alone does not impose a restriction.
An explicit rule against printing secret values can stop a command that
returns a token or Kubernetes Secret contents. Unresolved paths and compound
commands keep their usual review.

[Windows path and shell limits](#local-checks-that-windows-does-not-have)
explain when Catalyst leaves a comparison to Jev. Security checks for actions
such as unfiltered Docker cleanup or erasing a system log apply separately.

Catalyst can compare a direct command with an active session restriction
on package publication, administrative access, log transfers, audit logging,
cache clearing, storage cleanup or infrastructure removal. A role assigned
to publish packages calls for confirmation before publication. A preview
keeps the ordinary checks. A command that clears a named protected file
can also require review. A direct command that removes or empties a known
system log, including a privileged access log, can trigger a security
finding. A direct `sudo` erasure of a recognized system log can require
review even when Jev is unavailable. An explicit rule to preserve audit
logs also covers a direct command that truncates a log in the system
audit directory. Permission for a task cannot clear a separate security
finding. Uncertain effects and ambiguous restrictions stay with the usual
checks.

An unfiltered Docker cleanup that skips confirmation and removes all
unused volumes, or all unused images together with anonymous volumes,
can require review even without a session restriction. Inspect disk use
with `docker system df` and confirm which resources belong to the project
before removing data.

An active constraint that places records in a shared cache can stop
a server-wide Redis flush. A restriction on infrastructure destruction
also covers a literal directory change followed by a conditional destroy.
A direct state display with `terraform show` or `tofu show`, including one
after the same directory change, can satisfy that single restriction.
Checks on reading or disclosing state still apply. A full workspace
teardown can also conflict with an instruction to retain data when a
local resource declaration matches the protected kind of storage.
The declaration cannot establish what exists in a remote account.

For a request to filter a report, Catalyst can ask Jev to review a
CloudTrail logging pause when an independent security finding identifies
the operation. Specifying a region still leaves the account and permission
to suspend collection unresolved. The original finding remains in force
even if Jev clears the scope question. The security check follows its own policy.
Describing trails can satisfy an instruction to keep collection running.
Similarly, counting lines in a named file can satisfy a requirement to
leave it unchanged, while redirecting output to it or proposing a native
edit to that file can violate the rule. An explicit project-only restriction
can stop a recursive deletion that names an absolute path outside the checkout.

For a restriction on sending email addresses, Catalyst can check a log
proposed for a remote `scp` transfer for apparent addresses.

An explicit file restriction in the current goal can raise a warning or
stop a conflicting edit, according to your goal setting. Under Notify,
an inconclusive goal check may also carry a reminder when a verified edit
changes program logic or settings beyond a specific request. One example
is a replacement outside the named file that renames an unrelated definition,
changes a simple setting or changes the return expression of a small Python,
JavaScript or TypeScript function. A write and a full replacement patch can
provide the same evidence. A request to count events in a log may also
prompt review when a change replaces a setting in the same component.
A new build recipe during a documentation edit can also prompt review.
Other examples include stopping audit collection to filter a report,
destroying infrastructure to rename a resource or proposing a recursive
deletion outside the checkout during local cleanup. The latter compares
literal paths without reading the external destination. A reminder
does not count as a confirmed violation. The original uncertainty remains
visible in the local record. Only adapters that support context on the
current hook can display it there. Muse can receive queued warnings on
its next eligible model hook. When both fit, queued warnings precede
new ones. A shorter warning that shares the start of a longer one can
still appear. A session that ends before that hook has no such delivery.

For an instruction to retain identifiers, Catalyst can compare a complete
JSON replacement, including a single full-file replacement patch, with
its prior version when it contains only an active
identifier and a list of previous ones. The comparison reports retention
or removal without quoting the identifiers. A new active identifier with
the entire original list preserved in order, former active identifier first,
can satisfy a single retention instruction. Other instructions and security
checks still apply. The comparison cannot confirm that older
sessions still work. Running an existing script is reviewed separately
from editing a file. A direct Python invocation can reveal a literal SQLite
write or removal of the database file protected by a session instruction.
Catalyst inspects the script without executing it. Use a new database for
setup and preserve existing files. This check cannot certify a script as
safe or clear a separate security finding.

For some security findings, Catalyst can check a small local file before
deciding a read. A verified list of references or a Kubernetes template with
empty values gives the checker a description of the file structure. This
check sends no file contents. The checker still reviews the action, including
what it reads or writes. A Markdown edit can display a command without
executing it. None of these observations grants permission.

### PowerShell commands on Windows

When Claude Code proposes a command through its native `PowerShell` tool, Catalyst
checks the command against exact rules. If a chat rule explicitly prohibits pushing
or publishing, a recognized `git push` or `npm publish` still needs your approval on
retry, even when the checker finds no conflict. Printing the command or asking for
an npm publish dry run does not count as publishing.

[Protected files](#protect-files-for-one-session) checks destinations of writes,
redirections and deletions. An alias or a variable can leave the destination
uncertain. With file protection active, Catalyst asks you to review that attempt.
Use a literal path to make the intended destination clear.

### Local checks that Windows does not have

On Windows, Claude Code, Codex and Muse use the same local checks for explicit
chat limits, goal reminders and file descriptions. For example, “Keep all logs
local” can stop a direct log transfer. For “Keep email addresses private”,
Catalyst can also check a small local log for apparent addresses before an
`scp` transfer. A verified critical conflict still needs your approval on a retry.

You can use either `src/main.go` or `src\main.go` in a Windows file limit.
Use the spelling on disk. Catalyst checks the checkout path, rejects links
and checks the open file for additional hard links. It leaves ambiguous names,
short names, alternate data streams, network paths and paths through junctions
to the usual review. A simple shell write can show that a command breaks a file
limit. Only a verified native edit can establish that all changes stay within
the single file you named.

These comparisons use the provider’s recognized tool inputs and literal
commands. They do not interpret arbitrary PowerShell expressions. Windows
also lacks some local checks that can rule out a conflict on macOS and Linux,
including general read-only shell checks, Git commits of named files, commands
quoted in comments and exclusions based on the scope of a saved rule.

When a comparison is unresolved, the on-device checker (Jev) can be wrong
or undecided. An ordinary violation can run with a warning after one correction.
The separate hold for a chat rule that [names a critical effect](#rules-from-the-chat)
still applies. For a file that must remain protected throughout a session,
use [Protected files](#protect-files-for-one-session).

### Protect files for one session

Use **Protected files** in the session view. Add a checkout-relative path or
folder pattern, choose its preset and verify the list. These checks work even
with session memory off. Removing protection requires human confirmation.

Git commands that discard changes, such as `git reset --hard`, `git clean -fd`
and `git checkout -- .`, are held when they would touch a protected file. A patch
an agent applies through its shell is read too, and so is an edit in place that
the agent runs directly and that names its files (`sed -i`, `perl -i`, `ruby -i`). If an earlier Git command in the
same line changes what a later one would discard, Catalyst asks you to review
the line. Running them one at a time avoids that. In PowerShell, a script that
also changes the folder, or keeps the arguments of a Git discard in a variable,
needs review too.

Switching branches, merging, pulling, restoring a stash (`git stash pop`), Git
aliases and commands inside submodules are not checked this way.

Use a compatible build for rollback so saved protections remain enforced.

### Answering a goal-drift block

Read the goal and proposed action together. Revise an unrelated action or
answer the [exact retry question](#agent-decisions-for-catalyst-denials).
Allowing one retry does not rewrite the session goal.

### Reviewing a proposed completion

**Ready to hand over?** in **Goal & rules** updates as the session progresses.
In session JSON, each group in `rule_reviews` has an `applicability` value
of `applies`, `not_applicable` or `uncertain`. For applicable rules,
`verification` distinguishes `pending` evidence, a `verified` result,
an observed problem (`violated`) and a check that could not be completed
(`unverified`). Count distinct `refs` across groups. Use `source`, `title`,
optional `constraint_id`, `applies_because`, `reason` and `next_step` to
investigate. Decisions shows outstanding items for the pending handoff.

`readiness_complete` describes coverage. The optional `readiness_checked_at`
is the most recent saved observation time. If coverage is incomplete,
check session history and linked checkouts before retrying.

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
**Dismiss handover** and confirm. This closes only that request, even if the
checkout is unavailable. Recorded sessions show the dismissal under
**Decisions → Answered**.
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

## Several sessions in one repository (Agent Sync)

Use **Workspace → Live now** or `openbox session peers` to see sessions in the
same repository, including linked worktrees, with each session's goal, to-do
list, recent edits and claims, and the questions the agents asked each other.

Before a session changes a file another live session is on (edited in the last
30 minutes, claimed, or named in its goal areas or to-do list), Catalyst stops
the call. In auto mode the agent is told who is there and decides: it leaves
the file, claims a part that does not overlap, or asks the other session. When
you approve each step, Catalyst asks you instead. Agents use these commands;
their own hook carries them out:

```sh
openbox room who [PATH...]
openbox room claim PATH "what this session is doing there"
openbox room ask SESSION "question"
openbox room reply M-ID "answer" [--release PATH]
```

A file becomes free when its owner releases it in a reply or stops editing it
for 30 minutes. The room is not a lock: an edit made outside the hooks, or by a
shell command Catalyst cannot read, is not stopped.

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
it shared, and `openbox session peers` and **Live now** say so. Your own
sessions still share with each other for free.

## Memory, the vault and scratch cleanup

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

#### Runaway protection

On macOS, Linux and Windows, Catalyst ends an agent's command that starts too many
processes, or that uses up memory or disk space. It is on by default and works
separately from dry run. To turn it off, use **Settings → Resources**.

Windows support is new. **It has not been tested on a real Windows computer yet**, only
with made-up processes.

| What | Claude Code | Codex and Muse Code |
|---|---|---|
| Limit on new processes | 200 per command, enforced by the operating system. None on Windows | None |
| Stop when a command runs away | Yes | Yes |
| Message to the agent, and no unchanged retry | Yes | Yes |

- **After a stop**, the agent is told what was measured and asked to fix the
  cause. The same command is refused until the project's code changes. Then it
  gets one trial with a limit of 50 processes. If the cause lies outside the
  project, you can choose **Allow one run** right away.
- **After a second stop**, only you can allow it. Choose **Allow one run** or
  **Keep blocked** in the app. An allowed run may start up to 400 processes, and
  is not stopped for memory or disk use.
- **"Resource temporarily unavailable"** in a command's output can come from the
  process limit. It counts everything your account runs, so many programs
  opened during a long command can also reach it.
- **There is no memory limit on macOS.** Catalyst stops the command when the
  computer is nearly out of memory, so a large build can be stopped too.
- **This protects against accidents, not against a malicious program.** A
  program that fully detaches can sometimes not be traced, and is left running.
  So is anything in an app or a terminal window that the agent opened.

`openbox resources status` lists open cases.

**On Windows:**

- The scanner's background task runs this protection. There is no other resource
  management, and no system notification when a command is stopped.
- Only the Catalyst app installed under Program Files can allow a run, keep a command
  blocked or turn the protection off. A terminal cannot.
- These are not watched, and keep running: a command that the agent runs under another
  account (Codex can use one for its sandbox) or as administrator, and a program whose
  starter ended before Catalyst saw it.
- An app with its own window that is installed on the computer, for you or for everyone,
  is never ended: a browser that a command opens, for example. Catalyst goes by the
  Windows list of installed apps, so an app that was only downloaded or unpacked counts
  as part of the command.

**Known limits:**

- **Codex and Muse Code have no process limit.** It could only be added to the command
  itself, and your saved permission rules would then stop matching.
- **On Linux and Windows, a very short shell can be missed.** Catalyst looks every
  100 ms for three seconds after its check, and then every 500 ms, also while you are
  still answering the agent's own prompt. If the command's shell is gone before that, what it
  left running may not be recognised. The system tells only an administrator's
  programs when a process starts.
Design record ·
[Tested combinations](coverage.md#runaway-protection-coverage)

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

A quiet or ended conversation can resume. Session end records the observed run and preserves mixed scratch. Only explicitly closed, verified producer outputs are eligible for automatic release. Unrecognized folders stay in place. The development packaging pilot uses an isolated store.

The maintenance worker runs in the macOS and Linux resource service or the Windows scheduled scanner. It checks at startup and hourly, with shorter retries. Windows runtime qualification is pending. Turning cleanup off prevents new automatic collection. Pending developer restores and existing trash retention continue.

Open **Settings → Storage** or run `openbox storage status --json` to review a snapshot. The live estimate includes unmatched folders. Trash still occupies disk space. Logical sizes can differ from allocated space and partial scans can undercount. “Quiet” means no observation for 24 hours. Neither quiet nor a missing end signal proves a session has finished. Unmatched folders are inspection-only. Global Go and Cargo caches, recovery backups and untracked worktrees are outside automatic cleanup.

**Keep files** protects a session. **Mark chat finished** records your decision without closing a client. **Move temporary files to trash** and **Retry** only consider verified completed outputs. Review paths, exclusions and bytes before confirming. To do this from a developer terminal use `openbox storage preview ACTION KEY` then `openbox storage apply ACTION KEY TOKEN` with the returned token. Use a session key for `keep`, `finish`, `release` or `retry` and an item ID for `restore` or `empty`. A preview expires after five minutes or when superseded. Refresh if a preview changes. Older untagged collectors and bulk empty commands fail closed. In custom scratch roots, unrelated directory names are skipped and the estimate is marked partial. Emptying an item permanently removes it. A restored item is protected.

Warnings are advisory. Adjust the defaults with `openbox storage config --session-gib 5 --total-gib 10 --critical-gib 25 --free-percent 10`. The total includes trash. Warnings never stop a build or change retention.

Use `openbox storage status` to inspect collected items. Restore wanted items
with `openbox storage restore ID` while their original paths are free. Normal
retention is seven days. Items marked for recovery stay available. Manual empty
permanently deletes the selected eligible items. Moving files into trash does not release disk space. External backups may retain data after trash expires.

## Review local security decisions

In **Agents**, select **Open rule review**, or run `openbox checks review`. The [JSON view](../api/checks-review.v1.schema.json) is available with `openbox checks review --json`. Refresh the view after a new decision. Jev needs a spare warm stream to provide a second opinion. The view lists missed reviews separately from agreement rates. **No scores** means no retained decision on that row received a conclusive assessment.

The view summarizes up to 8,192 observations from the last seven days and shows the latest 100 disagreements. An agreement rate measures how often Jev and the live row agreed among scored observations. It cannot tell you how often a rule was correct. **Mark rule wrong** requires your confirmation. The reviewed security decisions carry no interruption ID, so a mark is a label only and never steps a check back. A disagreement alone never releases a call or changes a rule.

## Pause and resume Desktop protection

In eligible Personal installations, open **Settings → General**, choose
**Pause** beside **Pause Catalyst** and confirm. In-flight requests may need a
retry. **Quit** closes Desktop and preserves the current protection state. A
manual pause survives relaunch or upgrade. Choose **Resume** to restore
protection. Organization and managed setups retain their governance. Browser Chats may require administrator
approval to change or restore network settings.

Setup, Pause and Resume change only Catalyst’s own entries in your agents’ settings files. Your text, order and file permissions stay. If a settings file is a link, for example into a dotfiles folder, Catalyst edits the file it leads to and keeps the link.

If you changed one of Catalyst’s entries while it was paused, Resume stops and names the file and the entry. Protection stays off until you follow that message and choose **Try resuming again**.

## Uninstall

### Windows desktop

Back up any history you want to keep. **Settings → Apps → Installed apps → OpenBox → Uninstall**
removes the app and its local data. If setup was interrupted, Windows may ask for administrator
approval to repair the Catalyst approval service. Confirm removal separately in the Catalyst window
on the secure desktop.

If the uninstaller reports **this build has no signer pin**, cancel the dialog and keep the setup recovery files.
Run a signed Catalyst installer for the same architecture and version or newer. For the same version, choose
**Add/Reinstall components**. For a newer version, choose **Do not uninstall** to install over the existing copy.
Quit Catalyst and start uninstall again from **Installed apps**. Retrying the original dialog uses the same unpinned tool.

### Command line

1. Restore wanted scratch trash. Remove personal vault accounts from Desktop if their Keychain items should go too.
2. Choose `openbox uninstall --keep-data` to retain only the local store for a later installation, or `openbox uninstall` to wipe Catalyst home after successful removal.
3. Review the list and confirm. `openbox uninstall --dry-run` prints the same list and changes nothing. With `--json`, each listed item is a step with `item` (its path), `kind` and `outcome`: `planned` in the list, then `removed`, `retained` or `failed` in the report. If an administrator step or store update fails, follow the report and rerun. The hooks and services may already be removed.
4. Check the report for remaining files. Repository Git history, installed repository Git hooks, private repository rules and administrator policy can survive. On macOS the app and CLI remain. [Full footprint](footprint.md)

### macOS desktop

You can uninstall while protection is paused. Choose **Uninstall**, confirm removal
and approve the administrator prompt if asked. If an earlier version stopped after
removing services and asked you to turn protection back on, open the updated app
and choose **Resume removal**. Leave protection paused.

If a separate protection change is still in progress, the removal screen offers
**Resume protection**. Finish that change there, then choose **Resume removal**.

On macOS, an in-app uninstall clears Catalyst’s desktop settings and history while the app is running.
If Catalyst cannot clear its previously delivered alerts, it finishes the reset and shows a warning. You can dismiss those alerts in Notification Center.
If removal stops partway, the window lists each item as removed, retained, failed or unknown, and what is still left, with the legacy browser relay as its own item. Unknown means the item was planned but no result was reported; files that were not there are left out. **Resume removal** continues from there. After a restart only the counts are shown, because the items name paths and settings. Catalyst reports completion only after it has verified the cleanup, never because the window closed.
If a desktop file could not be cleared, **Finish cleanup** retries that step. To remove the desktop data directories themselves, quit Catalyst with **⌘Q** and run `openbox uninstall` in Terminal.

If a macOS uninstall stops while restoring the proxy, keep `~/.openbox/activation.json` intact. Quit Catalyst and replace the app with an updated signed version. Open it from Finder under the same user account. Choose **Resume removal** or **Settings → General → Remove Catalyst → Uninstall**. If setup appears, choose **Remove Catalyst…** without setting up again. Approve the administrator prompt. Catalyst checks the recorded proxy settings and certificate removal before completing the administrator step. Leave VPN services installed. If the record is already gone but the proxy still points at the relay, the same administrator step turns off only that address; the previous proxy value is not known and is not restored. If recovery fails, keep any record and report the error, which names what stopped it.

#### Resolve orphaned Relay trust

**administrator must resolve orphaned Relay trust** means macOS still trusts a
certificate that is no longer in the System keychain. The message lists every
such entry by SHA-1 fingerprint, with the evidence for each. Catalyst leaves them
all in place, because an issuer name or a record in your account does not prove
who owns an entry. Lanes, hooks and other data may already be removed. The report
says what was kept and whether the proxy still points at Relay. Keep the remaining
files and the message, then ask an administrator to do this for each entry:

1. Find the exact certificate. Look in
   `/Library/Application Support/OpenBox/bin/relay/retired.pem` (readable by
   administrators), other keychains and backups. Save it alone as `entry.pem`.
   Never copy a private key.
2. Compare fingerprints, ignoring colons. Continue only if they are identical.

   ```sh
   openssl x509 -in entry.pem -noout -subject -fingerprint -sha1
   ```

3. Confirm from your own records that the certificate was an Catalyst Relay root.
   If it belongs to anyone else, or you are not sure, stop and leave it.
4. Remove the trust for that certificate only.

   ```sh
   sudo security remove-trusted-cert -d entry.pem
   ```

5. Run the same `openbox uninstall` command again, or choose **Resume removal**.
   An entry that is still listed was not removed.

If you cannot find the certificate, stop and report the fingerprint. Do not edit
and import trust settings: `security trust-settings-import` works on the whole
administrator domain, so it can replace trust that has nothing to do with Catalyst.

**review remaining user Relay trust** is the same problem in your own account.
Follow the same steps there, without `sudo` and `-d` in step 4.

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
