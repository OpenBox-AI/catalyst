# Local data and privacy

Start in **Settings → Privacy** to choose how much local history to keep.
Use **Sessions** for individual events and **FinOps** for usage totals.
See [data destinations](data-and-privacy.md) for what can leave the machine.

## Local data retention

1. Choose the detail window under **Settings → Privacy → Local data**. The default is seven UTC calendar days including today. Valid choices range from 1 to 3,650 days.
2. Check the consequences before shortening it. Trace, findings, detailed usage and intervention records age out. Daily summaries can remain for 400 days, or longer if the chosen window is longer.
3. To keep an independent copy before changing retention, [export a backup](#move-or-restore-a-desktop-backup). Settings and rules survive routine pruning.

## Local FinOps

Local usage recording continues when platform usage reporting is off. The
machine keeps detailed model and token records within the retention window.
Older totals can still appear by project, model or work item after session
detail expires. Default-model naming can send eligible redacted inputs.
[Model processing](data-and-privacy.md#goal-and-constraint-inference)

## Desktop retention and processing disclosure

Review retention, content capture and analytics consent separately in **Settings → Privacy**.
Changing one does not erase existing platform records, native agent transcripts
or a previous backup.

## Move or restore a Desktop backup

```mermaid
flowchart LR
    E["Export with a passphrase"] --> V["Unlock and review on destination"]
    V --> P["Confirm replacement and pause if requested"]
    P --> R["Restore history and portable setup"]
    R --> C["Check connections and resume protection"]
```

1. On macOS or Windows, choose **Settings → General → Export Backup**. Store the passphrase separately. The snapshot includes committed history. Pending journal activity can be missing.
2. On the destination, open **Settings → General → Restore Backup**, even before onboarding. Unlock the archive and review retention, personal rules and the history it will replace.
3. Confirm **Pause OpenBox** if offered. Removing or weakening a rule can require system approval. Cancel to leave current data unchanged. Choose **Replace Data** or **Restore Data** to proceed.
4. Inspect **Sessions**, reconnect coding tools if requested and resume paused protection. New or changed blocking personal rules return in probation. Re-arm deliberately. A failed or interrupted replacement rolls back the previous files. No extra backup ZIP is created.

Move working trees, native transcripts and provider sign-ins separately.

## Local goal and constraint memory

The current goal, restrictions and acknowledgements live on this machine. Inspect
them from the session view or with `openbox session show`. Extraction can use your
configured provider. New Codex sessions started in a verified linked Git checkout
under `$CODEX_HOME/worktrees` (by default `~/.codex/worktrees`) or one of its
subdirectories follow your normal history, goal extraction and model-call capture
settings. Other Codex home directories and background suggestion sessions in
those worktrees stay private. Safety checks still apply. Changing directories
does not change an existing session’s recording decision.

### Local checks and acknowledgements

A goal can change as the conversation changes. Human-supplied constraints and
accepted extracted constraints use the session's recorded scope. Review the
specific action before granting an exception. [How approvals are signed](operations.md#approvals-are-signed)

### Shell commands in Timeline

With content capture on, OpenBox can save a local copy of a shell command
even when a safety check blocks it or keeps it out of model and platform
requests. OpenBox redacts recognized secrets and personal data before saving
the command. Detection can miss sensitive values. Treat local history as
sensitive. [Content capture settings](data-and-privacy.md#turning-content-capture-off)

When OpenBox cannot safely save the command, Timeline and Full Detail show
the available reason. A tool result can still have output without an input.
Older events may have no recorded explanation. OpenBox does not reconstruct
missing commands from output or provider transcripts.

### Shell worktree evidence

For supported shell actions, OpenBox can compare bounded worktree snapshots
before and after the call. With capture off, paths, metadata and digests can
remain. With capture on, eligible text may be retained for the diff. A change
observed during a window with overlapping processes does not identify its author.

### Local drift and the judged reuse check

Jev can evaluate eligible action evidence on the device even when capture is
off. The reason returned to the agent can enter that agent's conversation.
[Answering a goal-drift block](operations.md#answering-a-goal-drift-block)

### Component-reuse judgment

The optional reuse check can send bounded, redacted rule and component evidence
to the configured checker. A missing answer leaves the judgment unavailable.
[Inference destinations](data-and-privacy.md#goal-and-constraint-inference)

## Safety check

Findings can record tool and path, rule, category, outcome and a fingerprint.
Treat these records as sensitive even without matched secret values. Inspect
the [safety and review controls](operations.md#safety-check) before marking a
finding wrong or lowering protection.

## System scan privacy

A normal scan reads supported agent configurations, instructions, skills and
tool definitions locally. It excludes provider credential stores and transcripts.
**Scan with Model Review** can send eligible redacted finding excerpts to the
configured checker. [Scope by provider](coverage.md#system-scan-coverage)

## Resource lane, vault and storage cleanup

Workload records may include command lines and restart environments. Secret-looking
environment names are filtered, but unusual variable names and command arguments
can still disclose secrets. Scratch trash contains the actual files moved there.
Inspect it before emptying it or uninstalling.

```sh
openbox resources status
openbox storage status
```

Personal vault secrets use the macOS Keychain. Team presence and Team Vault have
their own [network and credential boundaries](data-and-privacy.md#team-presence).

## Local files

| Look here | What it contains |
|---|---|
| OpenBox home, normally `~/.openbox/` | Settings, plaintext credentials, session memory, safety findings, rule snapshots and downloaded agent runtimes |
| `store/openbox.db` under OpenBox home | Local history, search index and FinOps data |
| `resources/`, `storage/`, `multiplayer/` | Workload and grant metadata, scratch trash, local peer records, the Multiplayer room (claims, and agent questions and replies kept 2 hours), and cached team presence |
| OS runtime directory | Trace and delivery queue. Default roots are `~/Library/Application Support/openbox/` on macOS, `~/.config/openbox/` on Linux and `%AppData%\openbox\` on Windows. |
| Git common directory | Private repository rules shared by linked worktrees |

OpenBox does not encrypt its local history. A process running as you can read
it. Inspect the effective directories with `openbox doctor` before moving or
backing up files. [Machine footprint](footprint.md)

## The local trace

```sh
openbox trace --list
```

Choose a session ID and inspect it with `openbox trace SESSION_ID`. Add
`--bodies` only if necessary. Captured prompts, command text, file bodies
and model traffic may contain private data even after redaction. Review and
sanitize individual excerpts before sharing them.

## History search

Use the search field in **Sessions**, or send a [query](../api/history-query.v1.schema.json) on stdin.

```sh
printf '%s\n' '{"text":"README","limit":10}' | openbox search --json --query-stdin
```

Search covers
local indexed metadata and eligible captured excerpts. Turning capture off
limits new searchable text. Indexed entries age out with the underlying records.

## Backups

On macOS, setup excludes the default local store and trace folder from Time
Machine. A custom trace location is left alone. Use `openbox doctor` to see
the actual exclusions. On Linux or Windows, configure your backup software
yourself. Existing backups may contain older records.

## Uninstall

Restore wanted scratch items first. Choose `openbox uninstall --keep-data` to
retain only the local store, or `openbox uninstall` for full local removal. Neither
removes provider transcripts or previously exported archives. Personal vault
Keychain items also survive. [Removal and recovery steps](operations.md#uninstall)
