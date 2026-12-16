# Muse 1.4.15 hook capability probe (stage A, credential-free)

Run on 2026-11-12 against Muse Code 1.4.15 (1.4.15-R8339.1) with
`muse exec --provider echo --json --max-model-steps N` (the echo provider needs
no credential) in a throwaway HOME and git workspace. Every hook was
registered in that HOME's `settings.json` to a recorder that logged its stdin
and printed a canned answer. Muse's verdict on each answer was read from the
session journal: `hook_run_terminal` (`status`, `error`, `effects`) and the
`context_block_updated` / `model_input_trace_recorded` records that show what
went into the model's request. No credential, no model and no real Muse
configuration was used.

Ids are scrubbed as in `../README.md` (`sess-0001` main session, `sess-0002` a
subagent's own session, `turn-0001`), paths are `/tmp/proj`, and the echo
provider's model label is `unknown`.

## Results

| Hook | `additionalContext` | Other | Fixture |
|---|---|---|---|
| SessionStart (`startup`, `resume`) | accepted, put in the request's run context | `systemMessage` accepted | `payloads/session-start-*.json` |
| UserPromptSubmit | accepted, a developer message after the prompt | `systemMessage` accepted | `payloads/user-prompt-submit.json` |
| SubagentStart | accepted, appended to the subagent's developer message | | `payloads/subagent-start-*.json` |
| Stop | | `decision: block` + `reason` continues the run; the reason becomes developer context; the next Stop has `stop_hook_active: true`; no reason cap under 16 KiB; Muse keeps honouring repeated blocks | `payloads/stop*.json` |
| Any | | an answer of 16384 bytes or more fails the hook (`output_too_large`) | |
| PreToolUse | not probed: echo makes no tool calls | | |
| PostCompact | not probed: echo has no context limit, so no compaction | | |

`answers.json` lists each canned answer with Muse's recorded result.

Observed on 1.4.15, unlike 1.4.1's note in `../README.md`: an `exec` run with
an existing `--session-id` fires SessionStart with `source: resume`
(`payloads/session-start-resume.json`). The TUI's `muse resume` was not
measured (the TUI did not finish restoring on a pty), so a resume that sends
no SessionStart is still handled.

Muse's reminder observers on 1.4.15 are `skill-reminder`, `goal-reminder` and
`verify-reminder` (`payloads/subagent-start-*-reminder.json`); each runs under
its own session id and fires SubagentStop, never Stop.

"Accepted" means Muse kept the text and put it in the request it built.
