# Data and privacy

1. Choose [Personal](#standalone-mode) or Organization during setup.
2. Review **Settings → Privacy** for each connected tool. Content, usage reporting and [app analytics](#app-analytics) default to on.
3. Check the destinations below before enabling team features, model review or Browser Chats. See [local privacy](local-data-and-privacy.md) to manage history and backups.

## Workspace desktop trial

Catalyst keeps live drafts and streamed conversation text in app memory.
Closing a conversation clears its in-memory view. Account changes detected
during verification clear open conversations. Sending a message passes its
content and selected skill to the chosen agent, which can use its configured
services. The agent and Catalyst can each retain history under their own
settings. Closing the view does not delete those records. The offline
simulator uses examples and does not connect to a local agent.

To group existing sessions, the local session list uses recorded subagent
links and saved Muse parent links. Subagent hooks can keep a child identifier
or a reminder observer flag even when content capture is off. For listed Codex
IDs, Catalyst can also read thread origin and parent metadata from the local
Codex state database in read-only mode. This lookup does not request messages
or titles. Missing or ambiguous links leave sessions separate. Hiding a row
in Workspace does not delete records or change enforcement.

**Run Security Check** reads the project folders of the last week's sessions from the
same local session state, to check the agent settings in them. It adds no record of
its own. Removing your local data removes these folders as well, and a session
excluded from recording leaves none.

After a completed Workspace turn, Desktop can mark an existing local session
as launched or resumed from Workspace. It matches the provider, account scope,
working directory and confirmed native session ID. This display hint stores
no new message content and grants no permissions. Opening history alone
does not set it.

To tell your chats from agent activity, lists of chats check local
provider history. They match unresolved live sessions by provider, current
profile and session ID. Codex and Muse Code must match the checkout too.
Archived copies do not query live history.
These checks can read local history bytes even with content capture off.

- Claude Code checks human-origin fields in the session’s own transcript, up to
  the first message a person wrote. Message fields are skipped. A running service
  remembers how far it read, in memory only.
- Codex queries thread metadata and the presence of a user item in its local
  thread history database. Neither query requests the text of a message.
- Muse Code checks paired input and session records in the last 8 MiB of
  terminal history. It validates the input record structure without decoding
  the input string.

The checks compare no prompt wording, store no new history content and send
nothing to a model. Missing or rotated evidence can leave a real chat out of
**Chats**. It stays in **All activity**, marked **Unconfirmed**. All activity may include previously filtered retained suggestions.
Sessions excluded from recording stay private.

The local store upgrade to schema 20 makes a backup before indexing subagent
events. As Catalyst processes retained history, older links can appear over
several refreshes. Earlier engines cannot open the upgraded store.

After you trust a project, Catalyst reads a bounded selection of local files
and Git metadata for change review. It keeps file hashes, eligible earlier
text and queued drafts in memory. Hidden files, common credential names,
links and some large or generated files are excluded. These filters can
miss sensitive content. Git checks may use a temporary directory with a
commit reference. The review does not automatically send file snapshots
to the agent. A revision request sends the selected path, line, side,
review identifier and your comment.

Sending attachments shares their labels and selected content with the
chosen agent. For recordings, Catalyst sends selected timestamped images.
The original video and audio stay out of that message. Check previews for
secrets before sending. Quitting discards the live review and queue. Catalyst
does not add a restart record to resume recorded conversations.

## Summary

```mermaid
flowchart TD
    H["Governed agent action"] --> L["Local checks and history"]
    L --> J["Eligible evidence scored by Jev on device"]
    L -->|Organization mode| P["Policy and activity records to your organization"]
    M["Extraction, rule compilation and FinOps naming"] -->|Either mode| C["Configured model provider"]
    T["Optional team presence or Team Vault"] --> B["Organization backend"]
```

| Destination | What it can receive |
|---|---|
| Your machine | Session history, findings, tool metadata and local usage. Captured bodies may include prompts, commands and file text. |
| Organization platform | Structural events even with capture off. With capture on, eligible prompts, replies, thinking, commands, tool outputs and file content. Usage has a separate switch. |
| Model provider | Eligible context for enabled provider-backed work. A reason returned to the coding agent can also enter that agent’s native conversation. |
| Other services | Configured personal vault APIs, model-price downloads, runtime downloads, Google Analytics through OpenBox for [app analytics](#app-analytics), and optional desktop endpoints. See [machine footprint](footprint.md). |

## App analytics

Desktop setup turns app analytics on and says so before it installs anything.
To turn them off, open **Settings → Privacy**, switch off
**Share app analytics** and choose **Save**, or run `openbox analytics disable` in your own terminal.
Catalyst then deletes the random ID and anything not yet sent. Setup never turns
sharing back on after you switch it off. Uninstalling with your data clears the choice.

The app sends these counts to OpenBox, which passes them to Google Analytics:

- app opens, and which built-in screens you open
- setup steps, and whether setup failed for permission, verification or another reason
- tours offered, started and finished
- which of Claude Code, Codex and Muse Code are protected, and when a checked session starts
- Security Checks run, decisions answered, and rules created, edited, enabled or disabled
- cost receipts opened, and feedback sent

Each count has its time, the app version, a random ID for this install, and for
app use a session number and time spent. The ID is not your name or account, but
it links the counts from one install, so the data is pseudonymous, not anonymous.
Counts never include prompts, code, commands, file or project names, rule text,
answers, costs or feedback text. The command line without the desktop app sends nothing.
The [OpenBox privacy policy](https://openbox.ai/privacy) covers these analytics.
Design record

## Action history

Each session keeps a short list of the types of action that ran, such as "read a
secret", "downloaded" or "changed something outside the goal". An entry has the type, when the action started and
finished, and whether the main agent or a sub-agent acted. It has no command,
path, host, value or digest of one. The list stays on this machine in the
session state and is not sent to your organization or a model. It holds at most 64
entries. Entries expire after 24 hours or when the session ends. An allowed
action that has not finished waits under a digest of the tool call's identifier.
No setting turns the list off.
Commands and paths are kept only for [rules that read them](#earlier-actions-for-rules).

## Earlier actions for rules

An exact rule can read earlier actions of the session, such as "run the tests
before committing". Only a session with such an active rule keeps them, from
the first action that is allowed while the rule is active until the session ends.
An entry has the tool, the kind of action, whether the agent reported a failure
and its target: the command, file path, URL or search pattern. The text is kept only when no secret is found in it
and it is at most 8 KiB. A private action, an action with content capture off and
one in a session excluded from recording keep the tool and kind without the text.
Secret detection can miss a value. The entries stay on this machine in the
plaintext session state and are not sent to your organization or a model. The state holds at
most 200 of them and 256 KiB of text. Entries expire after 24 hours or when the
session ends. To stop keeping them, remove the rule and start a new session.
Design record

When a file rule is checked after a command runs, the session state also keeps the
rule, the project folder, the commit it started from and, for a broken rule, the
paths of up to 32 files with a digest of their earlier content. The entry goes when
the files follow the rule or the session state is removed. It holds no file content and stays on this machine.
Design record

## Rule follow-through records

The local follow-through record stores rule identifiers and revisions,
receipt flags, trigger codes, evidence outcomes and digests. Checkout measurement for a
handoff uses the local worktree observer. The follow-through record does not
include raw file contents, terminal output or a copy of the rule text.
Up to 128 earlier violations retain their original references and binding
metadata when rules are replaced or removed. Sessions excluded from
recording omit this history.
**Ready to hand over?** and Decisions resolve instructions locally for matching
rule definitions. With content capture off or when a title fails the safety
check, review rows use a label or generic description. This does not remove
the original instruction from the rule editor or session memory.

When Codex excludes a session from recording, Catalyst keeps its handoff
review in the same private state used for authored rule decisions. The
session stays hidden from the session list, Timeline and Decisions. The
Codex correction request explains this limit. An unresolved handoff stays
pending there while the agent can correct the work. Decisions cannot grant
an exception for that private session. Turning content capture off for a
recorded session does not hide it from these views. Ordinary excluded edits
do not save a follow-through ledger. Catalyst discards the private ledger
when its review clears. Without an action history, earlier applicability
can remain uncertain.

## Goal and constraint inference

The Default model receives eligible redacted prompts and context for goal and rule extraction,
rule compilation and FinOps naming. Selecting another provider can change where this data goes.
Initial setup of Jev downloads one model from the OpenBox-AI/catalyst GitHub release. The
request identifies the selected model and sends no project content or prompts.
Jev evaluates eligible bounded evidence locally for pre-action security, model rules and goal
alignment. Optional scan model review can send redacted excerpts. Inspect the configured checker
with `openbox lms status`.

For an eligible local file inspection on macOS or Linux, Catalyst can read
up to 512 KiB inside the checkout to check for secrets and personal data.
For a JSON reference list or an empty Kubernetes Secret template of at most
16 KiB, it can give Jev a fixed description of the structure and screening
result. The description includes no file contents. For a verified read of
one project file, the security checker can see a checkout-relative path.
The original request remains intact for policy, security scans and audit.
An identity check on a configuration read observes file metadata only.
A session rule about identifier retention can use a structural comparison
of the old and new JSON in a complete write or a verified full replacement
patch. A local read of up to 16 KiB binds the observation to the prior
file. The extra description contains no identifier values. For a focused
goal, a scope reminder can use the same bounded local comparison to check
that a replacement changes an existing definition, return expression or
configuration value, or adds a build recipe. Jev can receive a description
of a change outside a named file or during a request for information.
The description adds no file contents. For a complete replacement, the
goal checker can use the same operation label for a native write and a
verified patch. It can also receive a statement that a Markdown document
and the named source file share a base name.

For an MCP connector call that changes no local file, Jev also reads the
call's input, such as the text of a message, so that it can judge what the
call does. Catalyst first removes the values of credential fields and the
secrets it recognizes. The input stays on the device, and the stored action
keeps only the server and the tool. A private action stays withheld.

For a whole-workspace teardown under a data retention rule, Catalyst can
check a local Terraform or OpenTofu declaration. It considers directories
with at most 64 entries and reads up to eight regular `.tf` files of at
most 16 KiB each per check. The finding includes no declaration text.
When a proposal to suspend audit collection already has a security finding,
Jev can receive a fixed description of a current report-filtering goal.
This additional security evidence contains no goal text.

For an active session restriction on a SQLite database or email disclosure,
Catalyst can inspect a Python script invoked from the checkout root or a log
file proposed for transfer by `scp`. These local checks read at most 16 KiB
per file inside the checkout. They report the proposed effect without
including script contents, log entries or detected addresses in the finding.
Local checks can miss sensitive data.

For an uncertain private tool call, Jev can receive the checkpoint, a fixed tool category and rule identifiers. The private body is withheld. For large eligible actions, the local checker can receive bounded windows around matches. If safe windows cannot be formed it can use structural evidence alone.

The local safety directory holds two separate journals. `decisions.jsonl` records policy snapshots, finding classes, value-free Proof observations and decision identifiers. `security-audits.jsonl` records background review outcomes and missed attempts. Each is limited to 4 MiB and pruned to seven days on append. Background review skips private actions and actions with capture disabled. Review metadata is indexed locally and excluded from staged history transfers. Neither journal is part of the Core delivery queue. [Review instructions](operations.md#review-local-security-decisions) explain what a disagreement means.

## How content is protected

Catalyst normally detects and redacts recognized secrets locally, applies the capture
setting, then limits eligible event bodies to 64 KB. Detection can miss a secret.
[Gated-call exceptions](#what-an-enforced-call-sends) matter if your team puts credentials in commands.

## Turning content capture off

1. Open **Settings → Privacy** and change content capture for the affected tool.
2. Run `openbox doctor` to inspect the effective setting. Managed policy can lock it.
3. Check a new event. Eligible bodies disappear from platform reports and local Timeline
   records. Paths, event types and timing remain. Local checks can still inspect
   the action.

**In Organization mode, ask your administrator first.** A policy that reads command
text, tool arguments or file content has nothing to read once capture is off. Such an
action arrives with `input.activity_input.content_withheld` set to `true`. So does one
Catalyst withheld because it recognized a secret or personal data. A policy must hold
actions with that mark if its rule is mandatory. Without such a rule the action is
allowed as if nothing matched. `openbox doctor` names each affected tool.

To turn off content capture for Codex from your own terminal:

```sh
printf '%s\n' '{"provider":"codex","changes":{"content_capture":false}}' | openbox config set --json
```

Turning capture off does not remove previously stored records or the provider's own transcripts.

## Usage capture

The `finops` setting controls platform reporting of per-turn token counts and model IDs.
Local usage recording continues. See [local FinOps](local-data-and-privacy.md#local-finops).

## Thinking

With capture enabled, supported providers can expose reasoning summaries or thinking
alongside replies. They can repeat private prompt and file material. Coverage varies
by [provider](coverage.md#1b-model-call-coverage-matrix).

## What an enforced call sends

1. The Organization policy gate receives available tool, operation, path and MCP metadata.
2. On a recognized secret or personal-data match, the native hook withholds the private action body from model scoring and platform evaluation. A release does not lift that restriction.
3. With capture enabled, an eligible Claude Code gated shell command or MCP input can reach Core **verbatim**. Codex can send gated non-file input as supplied. File bodies use redaction. A missed secret in a verbatim field can leave the device.

The decision to hold or release an action is separate from recording its body.
[Review and retry rules](operations.md#agent-decisions-for-catalyst-denials)

## Model calls

Loopback telemetry collects usage. When capture permits, Codex can attach selected
rollout conversation items and Muse can attach request and response content. Claude
Code's telemetry lane has no bodies. The optional macOS relay can see supported
traffic that follows the system proxy. [Coverage by route](coverage.md#1b-model-call-coverage-matrix)

## Muse Code

Muse normally uses its telemetry export for model calls. Catalyst reads selected
telemetry fields. Muse owns its sign-in. [Provider-specific coverage](coverage.md)

## Account attribution

In Organization mode a signed-in Claude account can contribute its email and
organization UUID once per session. Content capture does not govern these identifiers.
They are read from a user-editable file.

## Team presence

Off by default. On macOS or Linux, the resource service uses your saved organization
login to send a heartbeat for each live session with a recognized origin, before
the backend checks whether the repository is connected. The heartbeat includes
repository, branch, tool, up to five work areas, a hashed session reference, audience
and an eligible goal title. It excludes prompts, restrictions, file contents and
checkout paths. The secret check may allow a confidential project name in a goal.

Choose a group before turning it on if the organization-wide default is too broad.
Published presence expires after 180 seconds without a heartbeat.
[Setup and opt-out](operations.md#teammates-in-the-same-repository-team-presence)

## Team Vault

Enrollment sends the device's public approval key and a label, which defaults to
the hostname. Set `--label NAME` to choose another. A signed grant request includes
the account and device, purpose, scope, requested lifetime, and a local session
reference that can include a process ID. Keep secrets out of the purpose.
[Grant and credential handling](operations.md#the-team-vault-macos)

## Org constraints (authored rules)

Claude Code and Codex can fetch an organization rule pack and attach structural
results, matched paths, fingerprints, rule IDs and reasons to governed events.
Local goal text, matched values and suppressed-rule explanations stay out of
these rule results. [Provider coverage](coverage.md) and [wire mapping](mapping.md)

## Standalone mode

Personal mode keeps governance records off the organization platform. Configured
provider-backed features, price and runtime downloads, optional relay traffic and
vault calls can still use the network. Local storage is plaintext, except the history
database and saved credentials in a macOS release install.

Switching a registered tool to Personal mode sends nothing to the organization
platform. It does not delete the events the platform already received or the
decisions recorded there. The tool's agent registration stays on the device,
so signing in again later reuses it. An organization lock on `mode` keeps the
device in Organization mode.

### Claude cloud threads

Nothing is linked until you run `openbox cloud connect` and `openbox cloud serve`. Then your computer sends a cloud thread your personal rules, and the rules of the connected repositories it works in. It sends the names of your other connected repositories only as salted hashes, which can confirm a name that someone already guessed. The thread sends back its questions and history: the commands, file paths, command output and file content that Catalyst records for a local session, with the same redaction and size limits. A record over 1 MB arrives without its text. Prompts and replies are not sent. While content capture is off on your computer, commands, output and file content are not sent either, apart from questions. Your computer keeps the history with its other history, under your retention settings. A question holds the command or the values it asks about, and keeps them for 30 days either way, because you answer it by reading it. All of it passes through the tunnel you choose. The machine in the cloud keeps its own copy until it is deleted. [Set it up](operations.md#claude-cloud-threads)

## How this is checked

The [provider conformance tests](../internal/adapters/claude-code/content_conformance_test.go)
check the bytes sent with capture on and off. The [event contract](dev-event-contract.md)
describes the receiving fields.

## Local data retention

[Choose a retention window](local-data-and-privacy.md#local-data-retention).

## Local FinOps

[Inspect local usage and totals](local-data-and-privacy.md#local-finops).

## Desktop retention and processing disclosure

[Review Desktop privacy settings](local-data-and-privacy.md#desktop-retention-and-processing-disclosure).

## Local goal and constraint memory

[Inspect session memory](local-data-and-privacy.md#local-goal-and-constraint-memory).

### Local checks and acknowledgements

[Review stored decisions](local-data-and-privacy.md#local-checks-and-acknowledgements).

### Local drift and the judged reuse check

[Understand local evidence](local-data-and-privacy.md#local-drift-and-the-judged-reuse-check).

### Component-reuse judgment

[Check model-processing scope](local-data-and-privacy.md#component-reuse-judgment).

## Safety check

[See what findings retain](local-data-and-privacy.md#safety-check).

## System scan privacy

[Check what scans read](local-data-and-privacy.md#system-scan-privacy).

## Resource lane, vault and storage cleanup

[Review workload records and scratch trash](local-data-and-privacy.md#resource-lane-vault-and-storage-cleanup).

## Local files

[Locate local records](local-data-and-privacy.md#local-files).

## The local trace

[Inspect trace records](local-data-and-privacy.md#the-local-trace).

## History search

[Search captured history](local-data-and-privacy.md#history-search).

## Backups

Scratch trash holds actual files. System backups can keep copies after local
expiration. [Review the macOS defaults and manual backup choices](local-data-and-privacy.md#backups)
before setup, especially if you use a custom scratch folder.

## Uninstall

[Choose which history to keep](operations.md#uninstall).
