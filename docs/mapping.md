# Mapping: normalized dev event → organization wire payload

Use this reference to integrate a provider or inspect a captured Organization request. Start with the [normalized schema and changelog](../api/dev-event.schema.json). The [payload builder](../internal/client/payload.go) and [byte-exact examples](../internal/client/testdata/golden/) own the wire shape.

## 1. Envelope field mapping (every event)

The client sends `source: developer-runtime`. `workflow_id` identifies the agent's workflow. The first `run_id` uses the session ID. A continued run has its own ID and names its predecessor. The event ID is an idempotency key. Tool and turn pairs share an activity ID. A signal names its class independently.

[Run continuity](coverage.md#1a-clear-and---resume-are-different-and-only-one-continues-a-run) · [Wire envelope](../internal/client/payload.go)

## 2. Per-type mapping (dev event → base wire event)

| Observation | Core event family |
|---|---|
| Session opens or ends | `WorkflowStarted` / `WorkflowCompleted` |
| Tool starts or reports its result | `ActivityStarted` / `ActivityCompleted` |
| Turn or observed model call | Activity pair, `llm_completion` |
| Pre-send model check and finish | Activity pair, `model_call_gate` |
| Developer prompt, commit, deployment, finding or lifecycle notice | One `SignalReceived` |

[Native hook profiles](coverage.md#1-lifecycle-coverage-matrix) · [Complete mapping](../internal/client/payload.go)

### Muse Code hooks

Muse maps native hooks through its [mapper](../internal/adapters/muse/mapper.go). Its synchronous pre-send model hook can refuse a request. Its asynchronous post-tool hook can report an outcome but cannot show the agent a decision. A subagent joins its parent only when a journal link establishes the relationship. [Muse evidence and outstanding gaps](../internal/adapters/muse/README.md)

### Correlation metadata keys

Use provider-supplied IDs where present. An absent prompt, thread or subagent ID remains unknown. Reserve Core-owned verdict and audit keys for Core. On signals, the same capture filter applies to metadata and projected signal arguments. [Signal projection tests](../internal/client/signalargs_projection_test.go)

### Operation vs invocation identity

A tool call has two identities:

| Field | Means | Feeds | Stable across a retry? |
|---|---|---|---|
| `span.invocation_id` | this attempt | a local pairing key only | no |
| `span.operation_id` | what is being done | `activity_id` | yes — this is what an approval is filed against |

`activity_id` must survive a retry, or an approved request can never be
consumed. A shell call hashes its command (`OperationForCommand`); an MCP call
hashes its canonicalized arguments (`OperationForArgs`); any other class falls
back to the invocation id and can never hold an approval
(`internal/client/operation.go`).

### Model turns

Hook turns and model-call lanes use separate activity-ID namespaces. The elected usage producer avoids double counting. Muse supplies a response ID on telemetry. Codex telemetry derives an ID from the observed record. If a shared relay host has ambiguous provider carriers, Catalyst skips attribution. [Model-call coverage](coverage.md#1b-model-call-coverage-matrix) · [Relay attribution](../internal/cli/sessionkey/proxy.go)

### Model-call gate

A `model_call_gate` carries no usage and does not count as a turn. Both halves share the provider request-and-attempt ID in the `:llmgate:` namespace. Capture can attach a redacted pending request to the start. The finish contains structural metadata only. A denied request can have a start with no finish. [Gate payload and tests](../internal/client/modelcallgate.go)

### Signal payload: `signal_args`

Lifecycle signals project structural fields and eligible captured content into `signal_args`. A developer prompt can supply goal text. An inferred machine prompt, including an agent message, supplies no goal arguments and cannot answer a developer approval. [Prompt attribution](../internal/promptorigin/)

The brief that opens a Claude Code side session has no tag, so the prompt hook records it like a developer prompt. Before its goal and rules are applied locally, Catalyst reads who wrote it from Claude Code's transcript, and leaves it out when that was the app or another agent. [Delivered prompts](../internal/adapters/claude-code/delivered-prompt.go)

### Unpaired activity halves

A tool call interrupted mid-flight (for example, an Esc during an
auto-approved shell command) can leave an `ActivityStarted` with no matching
`ActivityCompleted`. Count pairs per `activity_id` and tolerate a
started-only row; never synthesize the missing half.

---

## 3. Field homes: where every `DevEvent.Span` field goes

The adapter populates a local `span`. The client maps locators and captured inputs to `activity_input`, and counts, results and captured outputs to `activity_output`. No literal `span` or `spans[]` is sent. Request and response headers stay off the wire. See the [golden payloads](../internal/client/testdata/golden/) for each stage and tool kind.

### The request window is a selection, not a truncation

For a relayed model request, the [gateway](../internal/gateway/) keeps recent messages within the content budget and records omitted paths. A streamed Anthropic reply is assembled into a message. Treat the stored content as bounded evidence. An absent field cannot establish what the original request contained.

## 4. Verdict (parsing the response)

The [parser](../internal/client/verdict.go) prefers `verdict` and accepts legacy `action`. The canonical values are `allow`, `constrain`, `require_approval`, `block` and `halt`. An unknown value alone yields no blocking verdict. Delivery errors follow the [gated-call failure policy](architecture.md#delivery-rules). Additional scores and advisory findings cannot grant permission.

## 5. Client transport notes

The [workload client](../internal/client/workloadauth/) exchanges an assertion for a short-lived token. Evaluation uses compact JSON over HTTPS, the API key and workload token, and the event's idempotency key when supplied. The client does not sign each JSON body.

Run the payload and contract checks from the repository root:

```sh
go test -count=1 ./internal/client ./internal/conformance/...
```
