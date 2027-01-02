# Developer-runtime event contract

This is the reference for the normalized event every coding-tool adapter
(Claude Code, Codex, Muse Code, …) emits. It is the shape adapters map their native
hook payloads onto (SPI `emit`), before the client re-expresses it onto
the organization wire format and sends it to `/api/v3/governance/evaluate`.
Read this if you are writing a new adapter or consuming these events
downstream. See [Architecture](architecture.md) for how the adapter, client,
and core fit together.

```mermaid
flowchart LR
  N["native hook payload<br/>(Claude Code, Codex, Muse Code)"] -- "adapter mapper" --> D["dev event<br/>api/dev-event.schema.json<br/>(checked by internal/conformance)"]
  D -- "internal/client<br/>buildPayload" --> W["core wire event<br/>Workflow* / Activity* /<br/>SignalReceived"]
  W -- "POST" --> E["/api/v3/governance/evaluate"]
```

The schema is the field list. This doc explains what the contract is for and
why it works the way it does; it does not repeat the schema's fields.

## Where things live

| What | Where |
|---|---|
| The contract itself (JSON Schema, draft 2020-12) | [`api/dev-event.schema.json`](../api/dev-event.schema.json) |
| How a dev event maps onto the data plane's wire model | [`mapping.md`](mapping.md) |
| How each provider's native hooks map onto the lifecycle event types | [`coverage.md`](coverage.md) |
| The Go harness that validates events against the schema | [`internal/conformance/`](../internal/conformance/) |

## Lifecycle events

`event_type` (see the schema's `event_type` enum) is adapter-facing: an
adapter emits one of these types, and the client re-maps it onto a small set
of wire types that the data plane already understands. Review receiver compatibility before adding a lifecycle type.

| Event type(s) | Fires when | Wire shape |
|---|---|---|
| `SessionStarted` / `SessionEnded` | a session opens / closes | one `WorkflowStarted` and one `WorkflowCompleted`, paired |
| `ToolCall` / `ToolResult` | before / after a tool runs | one `ActivityStarted` and one `ActivityCompleted`, paired by `activity_id` |
| `TurnStarted` / `TurnCompleted` | before / after a model turn | same pairing, with `activity_type: llm_completion` |
| `ModelCallRequested` / `ModelCallFinished` | before a model call is sent / after it finishes (1.10) | same pairing, with `activity_type: model_call_gate` — see [Model-call gate](#model-call-gate-110-request-body-added-in-111) |
| `PromptSubmitted`, `CommitCreated`, `Deploy`, `SubagentStarted`, `PermissionDenied`, `APIError`, `SafetyFinding` (1.12), and every other lifecycle signal (config changes, notifications, compaction, model switches, elicitations, …) | a one-off lifecycle moment | a single `SignalReceived` row — unpaired |

Every activity that ran gets exactly its two rows; a `SignalReceived` never
pairs with anything else. A tool blocked before it ran (for example a
`PreToolUse` hook that errored) produces only the started half.

One native Claude Code hook, `WorktreeCreate`, is deliberately not in the
enum: its own stdout is the created worktree path, so instrumenting it would
break `claude --worktree`.

No event carries a `spans[]` array. Captured request/response bodies for a
tool call or model turn ride `activity_input` / `activity_output` instead.
The schema's `span` object still exists for adapters to fill in locators,
counts, and (for a model call) bodies — the client reads it into
`activity_input`/`activity_output` rather than serializing it as a wire span.
An adapter author populates `span`; nothing downstream expects a literal span
on the wire.

A gated tool call sent without its command, arguments or file text carries
`activity_input.content_withheld: true`. This happens when content capture is
off, or when the safety check found a secret or personal data. A policy that
reads content must treat the mark as "cannot evaluate", not as "no match".

## Model-call gate (1.10; request body added in 1.11)

Use `model_call_gate` when a provider can check a pending model request. Both halves share the request-and-attempt ID in the `:llmgate:` namespace. The start may include a bounded redacted request under content capture. The finish carries status and other structural metadata only. Neither half carries tokens, cost or a turn index. A denied or interrupted call may have no finish.

Core must evaluate the start through policy and exclude it from usage. For compatibility changes, read the schema's [version history](../api/dev-event.schema.json) and coordinate new closed metadata fields with the receiving Core version. [Wire examples and gate tests](../internal/client/modelcallgate_test.go)

## Invariants

| INV | Statement |
|---|---|
| **INV-1** | Never attach a credential value to an event, local decision request, log or argv. Use a locator or one-way fingerprint. User-supplied content can still contain missed secrets. |
| **INV-2** | Content is gated behind one switch, `content_capture`. With it off, no content-bearing field reaches the wire — this includes content-bearing keys inside `metadata` and `signal_args`. Only structural identifiers (paths, tool names, ids) always flow. Local secret detection is keyword-driven: an unlabelled high-entropy value below its floor is invisible to it. |
| **INV-3** | Every gated call is enforced: the verdict from `/evaluate` is acted on, tighten-only. It can add a deny, block, or halt, but it never turns a provider's own deny into an allow. There is no observe-only mode for a gated call. The adapter must return a refusal on a gated failure. Native enforcement still depends on the provider invoking and honoring the hook. See [provider limits](coverage.md#3-bounded-non-goals). |

A safety check in Monitor records a finding and never changes a verdict; a safety Enforce deny is local and tighten-only, so INV-3 holds.

`internal/conformance` enforces INV-2 directly: a sample carrying a
content-gated field with capture disabled fails validation. `metadata` and
`signal_args` are filtered by the same function, so they cannot disagree
about which keys are content.

## Privacy

Structural fields remain available with `content_capture` off. The client strips content-gated fields from the wire, including copies projected into metadata and signal arguments. Captured bodies have size limits, and configured secret detection can miss values. Check [what an enforced call sends](data-and-privacy.md#what-an-enforced-call-sends) before interpreting capture as a privacy guarantee.

## Verdict vocabulary

In priority order the contract defines HALT, BLOCK, REQUIRE_APPROVAL, CONSTRAIN and ALLOW. [Wire parsing](mapping.md#4-verdict-parsing-the-response) also accepts legacy actions. A delivery failure denies only the affected call. Only HALT latches a run.

## Validate

```bash
go build ./internal/conformance/... && go vet ./internal/conformance/... && go test -count=1 ./internal/conformance/...
```

The harness is offline and dependency-free, so this runs anywhere with a Go
toolchain and no network access.

## Consuming the contract

1. Map the native hook to the [provider lifecycle](coverage.md#1-lifecycle-coverage-matrix).
2. Check the event against the schema, then compare its translated payload with the [wire examples](../internal/client/testdata/golden/).
3. Verify the receiving contract for new metadata or policy behavior. A valid adapter event alone proves neither delivery nor enforcement.
