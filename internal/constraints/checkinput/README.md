# Check input, version 1

Every exact check is one CEL expression evaluated over this input, built once per tool call by
`checkinput.Build`. The expression is true when the call **breaks** the rule. The input is built and
evaluated on the developer's Mac; nothing in it is sent anywhere.

| Field | Type | Meaning |
|---|---|---|
| `input_version` | int | `1` |
| `action.tool` | string | the harness's tool name (`Edit`, `Write`, `MultiEdit`, `Bash`, `Read`, `apply_patch`, `mcp__…`) |
| `action.kind` | string | `change` (writes files), `command` (shell), `read`, `search` (`Grep`, `Glob`, `LS`) or `fetch` (`WebFetch`, `WebSearch`) |
| `action.changes[]` | list | one entry per file the call changes, in the order the tool input names them |
| `action.changes[].path` | string | repo-relative with `/` inside the repository; absolute outside it; `""` when unknown |
| `action.changes[].old_path` | string | the previous path of a rename, same form; `""` otherwise |
| `action.changes[].op` | string | `edit`, `write`, `delete` or `rename` |
| `action.changes[].added` / `removed` | list of string | lines added and removed (at most 2000 lines of 4 KiB each) |
| `action.changes[].coverage` | string | `full` (path and body known), `path_only`, `unavailable` (not even the path) |
| `action.command` | string | the shell command of a `Bash` call (at most 8 KiB) |
| `action.target` | string | the first changed path, the command, the URL or query, the search pattern, or the file read |
| `session.history[]` | list | the session's earlier calls, newest last, at most 200: `{tool, kind, target}` |
| `session.ticket_key` | string | the ticket the branch or prompts reference (`ABC-123`), or `""` |
| `session.tickets_read` | list of string | tickets a successful read of was observed |
| `session.first_change` | bool | this call is the session's first change |
| `session.read_unprovable` | bool | this host cannot observe a read's outcome, so a read can never be proven |
| `session.goal` | string | the session goal (its latest statement, from a prompt or set by the developer), or `""` |
| `repo.root` | string | the canonical checkout root |

Exact checks see only this input and the helpers in `internal/constraints/celcheck`. A change of shape is a
new `input_version`; a lock entry records the version its expression was written for.
