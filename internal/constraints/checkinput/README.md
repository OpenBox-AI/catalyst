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

## Commands

`command_matches(regex)` tests the whole command line and then each command in it. The rule breaks when either
does.

- **What a command is.** One that is chained (`&&`, `;`, a pipe), in a subshell, a loop or a `$(…)`, started by
  `sudo`, `env`, `xargs`, `find -exec` or an assignment, or inside `sh -c`. So `^npm install` also matches
  `cd app && npm install`. Text that only mentions a command, as in `echo "npm install"`, is not one.
- **How it is spelled.** As written, and in a normal form: one blank between words, the program in lower case
  without its folder, with and without what starts it, and without the options before a subcommand (`git -C app push` is also
  `git push`).
- **One command at a time.** The whole expression is judged for each command that starts with what a
  `command_matches` without a negation matches.
- **Exceptions.** One such as `!command_matches("node_modules")` holds for the command that meets it. Another
  command under the rule does not lend it: `rm -rf node_modules && rm -rf src` breaks. Any other part of the line
  that meets it excuses the line, as in `cd web && npm install`, and also in `rm -rf src; echo node_modules`.
- **Here-documents.** The text of a command's own here-document (`psql <<EOF`) counts as part of that command, for
  rules and for exceptions. `^` never matches at its start, one pattern cannot span the command and the text, and
  an expansion in it is not read. One that comes through a pipe (`cat <<EOF | psql`), or from a group, a shell or a
  program around the command (`ssh host psql <<EOF`), is text of the line only. So an exception
  in it does not excuse its command when another command under the rule meets the same exception.
- **Only in the whole line.** A check that computes both the patterns it is about and those of its exceptions
  (`"^" + p`), two patterns that must match different commands (`^curl` and `^sh`), and a check
  whose patterns are all negated (`!command_matches("^(ls|cat)\\b")`), which `ls && rm x` passes.
- **Write patterns with `^`.** One without it also matches text that only mentions the command, because the whole
  line is tested too, against the calls of earlier lines only.
- **Not read.** A line with a syntax error and the PowerShell tool's commands are tested as a whole, and so is a
  script that is only known when it runs (`bash -c "cd $DIR && npm install"`, `bash deploy.sh`), a here-string
  or a `trap`.
  `action.command` is always the whole line, cut at 8 KiB. Commands are read up to 128 KiB.
- **Limits.** At most 1,000 commands of a line are judged on their own (50 for a check of earlier calls), and
  256 KiB of earlier lines is read. Where more could change the answer, the check is an error.

## Earlier calls

- **What counts.** A call counts once the agent reports that it ran. A refused call never counts.
- **Failed calls.** An expression cannot read whether a call failed. A check is evaluated with the failed calls
  and without them, and it breaks when either answer does: a failed call never satisfies a rule and still counts
  against one. A failed command does satisfy a rule about a file change. For Codex the outcome comes
  from its session log; without that log a failure counts as a success.
- **From when.** The session keeps its calls from the first allowed call that a rule reading the history was
  active for. A call before that is not in the list.
- **Gaps.** A check that needs a missing call is an error, never an answer. `exists` with a match in the
  calls that are left is still true. A gap is a call that left at a limit (200 calls, 256 KiB of text, 24
  hours), one that could not be recorded, or one from before the session ended and was resumed.
- **Withheld targets.** `tool` and `kind` are known and reading `target` is an error for a private call, a
  text with a secret, a target over 8 KiB, or a call made with content capture off.
- **No result yet.** A call that was allowed and has not reported a result is not in the list. If it would
  change the answer, the check is an error.
- **Command lines.** For a check that uses the history only in `history_has` and in `session.history.exists(…)`
  without a negation, a command line also counts as each command in it: `cd app && go test ./...` is a run of
  `go test ./...`. The commands before one in its own line count as earlier too, whether or not they succeed.
- **Doubt never holds an action.** A command surely ran in a sequence of `&&`, `;`, pipes and groups, before
  anything that could keep it from running: `exit`, `set`, `eval` and the like, `||`, a branch, a loop, a
  function, `&`, a script (`sh -c`) or `xargs`. After `&&` it did when the left side only prepares it, such as
  `cd app`, or for a later command of the same chain (`npm ci && go test ./... && git commit`). Any other command
  may have run, and a check breaks only where it breaks both with and without it: after
  `test -d app && go test ./...`, a rule that asks for a test run is met, and a rule against one is not broken.
- **Counts.** Any other use of the history sees one entry for a line, and one for each command before another in its
  own line.
- `history_has(kind, glob)` matches the target as a path: `*` stops at `/`. Match a command with
  `session.history.exists(h, h.kind == "command" && h.target.matches("^go test\\b"))`.

Exact checks see only this input and the helpers in `internal/constraints/celcheck`. A change of shape is a
new `input_version`; a lock entry records the version its expression was written for.
