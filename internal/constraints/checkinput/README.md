# Check input, version 1

Every exact check is one CEL expression evaluated over this input, built once per tool call by
`checkinput.Build`. The expression is true when the call **breaks** the rule. The input is built and
evaluated locally on the developer's computer.

| Field | Type | Meaning |
|---|---|---|
| `input_version` | int | `1` |
| `action.tool` | string | the harness's tool name (`Edit`, `Write`, `MultiEdit`, `Bash`, `Read`, `apply_patch`, `mcp__…`) |
| `action.kind` | string | `change` (writes files), `command` (shell), `read`, `search` (`Grep`, `Glob`, `LS`) or `fetch` (`WebFetch`, `WebSearch`) |
| `action.changes[]` | list | one entry per file the call changes, in the order the tool input names them |
| `action.changes[].path` | string | repo-relative with `/` inside the repository; absolute outside it; `""` when unknown |
| `action.changes[].old_path` | string | the previous path of a rename, same form; `""` otherwise |
| `action.changes[].op` | string | `edit`, `write`, `delete` or `rename` |
| `action.changes[].added` / `removed` | list of string | lines added and removed (at most 2000 lines of 4 KiB each); a whole-file write lists only the lines that differ from the file on disk |
| `action.changes[].coverage` | string | `full` (path and body known), `path_only`, `unavailable` (not even the path) |
| `action.command` | string | the command of a shell call, including native `PowerShell` and `pwsh` (at most 8 KiB) |
| `action.target` | string | the first changed path, the command, the URL or query, the search pattern, or the file read |
| `session.history[]` | list | the session's earlier calls that ran, newest last, at most 200: `{tool, kind, target}`. A change has one entry per file. See [Earlier calls](#earlier-calls) |
| `session.ticket_key` | string | the ticket the branch or prompts reference (`ABC-123`), or `""` |
| `session.tickets_read` | list of string | tickets a successful read of was observed |
| `session.first_change` | bool | this call is the session's first change |
| `session.read_unprovable` | bool | this host cannot observe a read's outcome, so a read can never be proven |
| `session.goal` | string | the session goal (its latest statement, from a prompt or set by the developer), or `""` |
| `repo.root` | string | the canonical checkout root |

## Earlier calls

- **What counts.** A call counts once the agent reports that it ran, also when it failed. A refused call
  never counts. The history does not say whether a command succeeded.
- **From when.** The session keeps its calls from the first allowed call that a rule reading the history was
  active for. A call before that is not in the list.
- **Gaps.** A check that needs a missing call is an error, never an answer. `exists` with a match in the
  calls that are left is still true. A gap is a call that left at a limit (200 calls, 256 KiB of text, 24
  hours), one that could not be recorded, or one from before the session ended and was resumed.
- **Withheld targets.** `tool` and `kind` are known and reading `target` is an error for a private call, a
  text with a secret, a target over 8 KiB, or a call made with content capture off.
- **No result yet.** A call that was allowed and has not reported a result is not in the list. If it would
  change the answer, the check is an error.
- `history_has(kind, glob)` matches the target as a path: `*` stops at `/`. Match a command with
  `session.history.exists(h, h.kind == "command" && h.target.matches("^go test\\b"))`.

Exact checks see only this input and the helpers in `internal/constraints/celcheck`. A change of shape is a
new `input_version`; a lock entry records the version its expression was written for.
