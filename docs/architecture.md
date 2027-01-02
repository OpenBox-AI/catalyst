# Architecture

The Go CLI runs a shared governance engine. Each coding tool has its own
**adapter** for native events, installation and responses. Packaged installations
also include platform helpers and the Jev scorer.

Catalyst has two interfaces over the same local engine: the **desktop app** is
the primary workflow for people (setup, review and settings), and the
**`openbox` CLI** is the alternative for agents, automation and terminal
users. Both interfaces read the local store; local history is available in
Personal mode and does not depend on an organization.

`openbox` does not have its own hosted backend. In Organization mode it
onboards the developer's machine onto the pipeline the organization platform runs
for production agents: each installed tool registers as an agent
(`kind=developer`), each coding session is a child record of that agent, and
events go to the same `/api/v3/governance/evaluate` endpoint with the same auth
and platform storage. In Personal mode, governance records stay local.
Model-assisted features and personal Vault grants can still contact their
respective providers.

## Key terms

| Term | Meaning |
|---|---|
| **Platform** | The organization service that the `openbox` CLI contacts. Two parts: **core** (data plane: receives events, evaluates policy) and **backend** (control plane: agents, policies, approvals, dashboard). |
| **Provider** / **tool** | A supported coding tool: `claude-code`, `codex` or `muse` (Muse Code). |
| **Adapter** | The per-tool code that reads the tool's native hook payload, maps it to the common event, and writes the tool's expected hook response. |
| **Engine** | The tool-independent code every adapter runs on (`hookflow`): queueing, delivery, enforcement, approvals, halts. |
| **Agent** | The identity one tool install has on the platform. One per tool per machine. |
| **Session** / **run** | One coding session. A run is one uninterrupted stretch of it; `--resume` continues a session in a new run. |
| **Gated event** | An event that waits for a decision before the action runs. Examples include tool calls, prompts and Muse’s pre-send model checks. [Provider coverage](coverage.md#1-lifecycle-coverage-matrix) |
| **Verdict** | The platform's answer for a gated event: allow, block, require approval, or halt. |
| **Catalyst review** | The local pre-action review that combines native security with active goal, session, repository and personal checks before a gated action reaches the provider. |
| **Jev** | The on-device scorer for contextual rules, goal alignment, uncertain security findings and background rule review. Each rule’s configured action determines whether an inconclusive check holds the call, gives a warning or only records the result ([outcomes](coverage.md#4a-local-constraint-coverage)). |
| **Halt latch** | A small local file written after a HALT verdict. It refuses the rest of that run locally, without asking the platform again. |
| **Lane** | A local background service. The model-call lanes are `transport` (HTTPS proxy) and `telemetry` (OTLP receiver). The resource lane manages local resources and Vault grants. |
| **Content capture** | The per-tool `content_capture` setting controls body capture for local history and platform reporting. Eligible Catalyst scoring remains on-device with either setting. |

## System context (C4 level 1)

Who and what `openbox` interacts with. The diagrams follow the
[C4 model](https://c4model.com): dark blue is a person, blue is `openbox`
itself, grey is outside this repo.

```mermaid
flowchart LR
  dev(["Developer"]):::person
  admin(["Organization administrator"]):::person
  tool["Claude Code / Codex / Muse Code"]:::external
  ob["Catalyst desktop and CLI"]:::system
  model["Configured model provider"]:::external
  platform["organization platform"]:::external
  vault["Approved Vault destination"]:::external
  ci["CI pipeline"]:::external
  dev -->|uses| ob
  dev -->|works with| tool
  tool -->|native hooks| ob
  tool -->|model calls| model
  ob -->|model-assisted features| model
  ob -->|Organization governance and team features| platform
  ob -->|Vault grants| vault
  ci -->|deployment events| platform
  admin -->|policy and approvals| platform
  classDef person fill:#08427b,stroke:#052e56,color:#fff
  classDef system fill:#1168bd,stroke:#0b4884,color:#fff
  classDef container fill:#438dd5,stroke:#2e6295,color:#fff
  classDef component fill:#85bbf0,stroke:#5d82a8,color:#000
  classDef store fill:#438dd5,stroke:#2e6295,color:#fff
  classDef external fill:#595959,stroke:#444,color:#fff
```

## Containers (C4 level 2)

The governance path separates the processes that can hold an action from the
processes that maintain local history. The resource lane has a separate path
for team features, shown below.

```mermaid
flowchart LR
  tool["Coding tool"]:::external
  subgraph machine["Developer machine"]
    hook["Native hook adapter<br/>and shared engine"]:::container
    capture["Model-call lanes"]:::container
    git["Git hooks"]:::container
    spool[("Ordered event queue")]:::container
    journals[("Local journals")]:::container
    localstore[("History store")]:::container
    desktop["Desktop app"]:::container
    cli["CLI"]:::container
  end
  core["Organization service"]:::external
  tool -->|hook calls| hook
  tool -->|relay or telemetry| capture
  hook -->|gated evaluation| core
  hook & capture & git --> spool
  spool -->|ordered delivery| core
  capture & hook --> journals
  journals -->|ingest| localstore
  desktop -->|versioned views| localstore
  desktop -->|commands and fallback reads| cli
  cli -->|reads| localstore
  classDef container fill:#438dd5,stroke:#2e6295,color:#fff
  classDef external fill:#595959,stroke:#444,color:#fff
```

The connections to Core apply in Organization mode. Workload authentication
is described under [Identity and auth](#identity-and-auth).

Each native hook runs as a short-lived process. The managed engine runs the
bundled Jev scorer on-device for eligible pre-action checks. Goal extraction
uses the configured Default model through an isolated coding-tool CLI.
Model-call capture runs in the telemetry and transport services (plus the legacy
gateway where present). The resident scanner handles background safety checks.
A read command can ingest journals on demand when the services are idle.
[Model destinations](data-and-privacy.md#goal-and-constraint-inference) ·
[Local store freshness](#local-store-freshness)

### Coordination and Vault

Agent Sync groups live
sessions by repository across linked worktrees. The hooks maintain a local
registry, so sessions can see their peers even without a resource lane.
Peer notes are context for the coding agent and cannot authorize an action.

```mermaid
flowchart LR
  hook["Coding tool hook"] -->|records local activity| peers[("Local session registry")]
  peers -->|local peer context| hook
  peers -->|live sessions| lane["Resource lane<br/>(macOS and Linux)"]
  lane -->|caches teammates| cache[("Team presence cache")]
  cache -->|peer context| hook
  lane <-->|opted-in team presence| backend["Organization backend"]
  lane <-->|signed Team Vault grant requests and fetches| backend
  lane -->|personal grants and API proxy| upstream["Credential provider or approved API"]
  class hook,peers,lane,cache local
  class backend,upstream external
  classDef local fill:#1168bd,stroke:#0b4884,color:#fff
  classDef external fill:#595959,stroke:#444,color:#fff
```

[Team presence](../cmd/openbox/teampresence.go) requires Organization mode and
machine opt-in. The lane shares a bounded session summary with the configured
audience. Hooks read the local cache so a teammate lookup never stalls a tool
call.

The resource lane also manages memory leases
and purges eligible storage trash.
Personal Vault uses the developer's macOS Keychain.
[Team Vault](../internal/teamvault/) borrows organization accounts through the
backend with an enrolled machine key. Approving a Vault grant requires the
macOS app. A platform login alone cannot authorize a credential fetch.

## Components of the engine (C4 level 3)

What happens inside one `openbox hook` process.

```mermaid
flowchart LR
  tool["<b>Claude Code / Codex / Muse Code</b>"]:::external
  subgraph bin["openbox hook process"]
    adapter["<b>Adapter</b><br/>internal/adapters/&lt;tool&gt;<br/>native payload ⇄ common event"]:::component
    engine["<b>Engine</b><br/>internal/adapters/common/hookflow<br/>queue, delivery, enforcement,<br/>approvals, halts"]:::component
    catalyst["<b>Catalyst review</b><br/>goal, active-rule and local<br/>security checks with local Jev"]:::component
    redact["<b>Secret redaction</b><br/>internal/decision"]:::component
    cfg["<b>Settings</b><br/>internal/adapters/common/devconfig"]:::component
    client["<b>Core client</b><br/>internal/client<br/>auth, wire payload, verdicts"]:::component
  end
  core["<b>Organization service</b>"]:::external
  tool -- "hook event" --> adapter
  adapter -- "common event" --> engine
  engine --> catalyst
  engine --> redact
  engine --> cfg
  engine --> client
  client -- "HTTPS (Organization mode)" --> core
  adapter -- "allow / deny response" --> tool
  classDef person fill:#08427b,stroke:#052e56,color:#fff
  classDef system fill:#1168bd,stroke:#0b4884,color:#fff
  classDef container fill:#438dd5,stroke:#2e6295,color:#fff
  classDef component fill:#85bbf0,stroke:#5d82a8,color:#000
  classDef store fill:#438dd5,stroke:#2e6295,color:#fff
  classDef external fill:#595959,stroke:#444,color:#fff
```

## A gated tool call, step by step

```mermaid
sequenceDiagram
  participant T as Coding tool
  participant H as Catalyst hook
  participant C as Organization service
  T->>H: PreToolUse
  H->>H: Apply local security, rule and goal checks
  alt Final local block
    H-->>T: Deny
  else Eligible local hold
    H-->>T: Hold and identify the required reviewer
    Note over T,H: Approval authorizes one matching retry.<br/>The retry re-enters the hook for current checks.
  else Local checks pass in Personal mode
    H-->>T: Proceed
  else Local checks pass in Organization mode
    H->>C: Evaluate the tool call
    alt Approval required
      C-->>H: Approval reference
      H->>C: Poll for the decision within the hold budget
    else Platform verdict
      C-->>H: Allow, block or halt
    end
    H-->>T: Proceed if allowed, otherwise deny
    Note over H,C: A halt also latches the run.<br/>A delivery failure denies this call only.
  end
  opt Tool reports execution
    T->>H: PostToolUse with the result
  end
```

Every warning and refusal written back carries a short developer notice in
`systemMessage`, next to the text meant for the agent. The engine owns it, and
each adapter opts in with `NoticeBudget` once its tool is known to show the
field. [Provider coverage § 4](coverage.md#4-enforcement-posture) says where each
tool shows it. A new adapter decides its support on evidence, not by default:
a tool that rejects the field would discard the whole answer.

Claude Code, Codex and Muse Code share the [Catalyst evaluation](../internal/adapters/common/hookflow/catalyst-action.go).
The hook applies the security checks, active rules and session goal before
dispatch. Jev scores eligible evidence on-device with content capture on or
off. The goal check skips verified inspection, including recognized read-only
shell commands. An unfamiliar tool or a delegated prompt still needs evaluation.
Private action bodies stay out of the scorer. Personal rules are evaluated locally.

### How a security decision is made

A decision describes the checks that ran. It cannot establish that a provider delivered or executed the action.

1. The hook, browser relay, MCP guard, CLI diagnostic, proxy inspector or resident scanner selects a checkpoint and snapshots its policy. Proxy inspection stays off the forwarding path.
2. The checks produce [findings](../internal/safety/decision/finding.go). The [Proof readers](../internal/safety/proof/assemble/scan.go) classify the current tool call and its targets. [What they read](coverage.md#what-the-proof-readers-see) depends on the tool. They do not join separate calls.
3. [Evaluate](../internal/safety/decision/evaluate.go) takes the first matching [row](../internal/safety/decision/rows.yaml) for each finding and selects its mode column. [Generated Proof rows](../internal/safety/decision/rows_proof.yaml) share the same table. The strongest action wins. Table order breaks ties.
4. If an uncertain finding wins a Catalyst tool check, [the resolver](../internal/safety/decision/askjev.go) asks Jev once and evaluates the same inputs with the answer. An independent stronger finding still applies. [Mode and outage behavior](coverage.md#4a-local-constraint-coverage) determines whether review is required.
5. The lane applies the decision through its native channel. A releasable hold binds to the exact action. The local decision journal records the policy, finding classifications, observation digests and deciding row separately from the Core outbox.
6. After the decision, an existing warm spare Jev stream can review eligible confident outcomes. Live work has priority. A disagreement is available in [Rule Review](operations.md#review-local-security-decisions) and cannot change the original action.

The local expression compiler uses CEL and generated protobuf facts. Hostname classification uses the bundled public suffix list. [Dependency checks](../internal/depguard/guards_test.go) restrict these imports to the corresponding Proof packages.

Packaged hooks share one local Jev inference worker
per user and scorer revision. Initial setup downloads one model based on available
memory. Hooks reuse that model across requests and upgrades. The worker exits
after 60 seconds without a request. The next request reloads the file from disk.

**Let my agent decide** (`local_constraints.autonomous_judging`) selects the
reviewer for eligible rule, goal, privacy and bundled ATR holds. The acting
agent reviews with the switch on. With it off, which is the default, the
developer answers in the main coding-agent chat, including a Claude Code background session. Releasing an eligible
hard block also requires a system confirmation outside chat. Organization ATR
policy, unreadable session state and an action the developer already declined
stay blocked. A [rule from the chat](operations.md#rules-from-the-chat) corrects the agent once and
asks only for a critical effect. The hook rechecks the exact retry against current findings and
policy before the normal provider gate. A review decision, authorization and
observed execution are distinct events.

The first refusal for a finding gives the agent a fixed correction from a
table and asks nobody. The same action again starts the review above. A short
list of action types in the session state records silently when several steps
together look harmful. Neither can clear a finding or release an action.

[Routing](operations.md#guided-answers-to-held-actions) ·
[Local records](data-and-privacy.md) ·
[Review and retry behavior](operations.md#agent-decisions-for-catalyst-denials)

### Why Core remains the platform decider

Catalyst can block locally before an action or content leaves the machine. When local checks permit an Organization action, Core remains authoritative for remote policy. A local approval never overrides Core or the coding tool's own permissions.

### Delivery rules

1. Send `WorkflowStarted` first. Session events share an ordered queue. When the queue is busy, a gate may evaluate its own event ahead of older records.
2. Retry a transient delivery failure once. A 401 can refresh the token once. A failed delivery denies only the affected call.
3. Latch only a platform HALT. The next run begins with a fresh check.

[Wire client](../internal/client/) · [Evidence and delivery tests](coverage.md#5-evidence-what-is-proven-and-by-what)

### Identity and auth

Organization setup registers each installed coding tool as a developer agent. The [workload client](../internal/client/workloadauth/) exchanges a signed assertion for a short-lived token. Failure to authenticate denies the affected gated call. The separate team features use the developer's login. See [credential locations and limits](credentials-and-secrets.md).

### Model-call lanes

| Lane | What it can observe |
|---|---|
| Telemetry | Provider-reported model calls and usage over OTLP. Captured bodies can be joined from supported local provider records. |
| Transport | Calls routed through the optional macOS system PAC. Only [allowlisted destinations](../internal/transport/hosttable.go) are decrypted. Tools that ignore the system proxy remain outside this lane. |
| Legacy gateway | Base-URL relay retained on older installations. New setups use the supported lanes above. |

Catalyst elects one usage producer per provider to avoid double counting. A Muse pre-send gate is a policy decision, separate from the usage record. Turning on the relay changes machine-wide proxy settings and trust, so it requires consent. Install and verify the listener before pointing traffic at it. Restore routing before stopping it. [Coverage by provider](coverage.md#1b-model-call-coverage-matrix)

### Developer session timeline

The timeline separates the policy verdict, its delivery, developer authorization and observed execution. A denied attempt and a later successful retry are different events. Missing evidence stays unknown. The [projection](../internal/readindex/timeline_query.go) groups events for one session. Its [decision summary](../internal/timeline/decision-summary.go) counts questions, corrections and stopped actions from the same records, and leaves out a number that was not recorded. The desktop reads its [versioned contract](../api/timeline.v1.schema.json).

### Local store

Hooks append local journals. Only readers and background services open the SQLite history store. This keeps database locks off the hook path and gives the desktop and CLI the same history. The [read index](../internal/readindex/) owns ingestion, retention and queries. The desktop store decision defines the read-only views and fallback.

### Local store freshness

The model-call lanes [ingest journals in the background](../cmd/openbox/daemonsweep.go). A history read can ingest when the heartbeat is stale. Desktop uses cached reads and refreshes stale results in the background. A partial history page can carry a snapshot cursor. If retention or replacement invalidates it, start a fresh query.

To bring local history up to date explicitly:

```sh
openbox index refresh
```

[Read modes](../internal/readindex/ingest.go) · [Journal retirement](../internal/readindex/retire.go) · [Retention and deletion](local-data-and-privacy.md)

### History search

The CLI and desktop use the [history query schema](../api/history-query.v1.schema.json). Search by session for a timeline, or across sessions with `openbox search --json --query-stdin`. The [search implementation](../internal/readindex/search.go) owns filters, ordering and pagination. Search indexes only the retained evidence. Disabling capture limits what text can match.

## Layout

| Directory | Purpose |
| --- | --- |
| `cmd/` | CLI and Git integration |
| `rune-desktop/` | The desktop app, which [compile-app.sh](../desktop/scripts/compile-app.sh) builds |
| `desktop/` | Shared app sources, the earlier React interface, native helpers and packaging |
| `internal/` | Go engine, adapters, local storage and checks |
| `api/` | Versioned schemas |
| `deployments/`, `init/` | Managed settings and service examples |
| `scripts/`, `tools/` | Build, test and maintenance utilities |
| `third_party/`, `LICENSES/` | Bundled data, attribution and license exceptions |
| `docs/` | User and contributor guides |

### Inside `internal/`

| To change | Start with |
|---|---|
| Native hook payloads, responses or installation | [Provider interfaces](../internal/provider/) and [adapters](../internal/adapters/). Shared behavior belongs in [hookflow](../internal/adapters/common/hookflow/) so providers cannot drift on enforcement. |
| Rules, goal memory or local safety | [Constraints](../internal/constraints/), [session state](../internal/sessionstate/), [Jev and model selection](../internal/lms/) and [safety](../internal/safety/) |
| Policy delivery or event shape | [Core client](../internal/client/), [organization constraints](../internal/orgconstraints/) and [conformance](../internal/conformance/) |
| History or cost | [Trace](../internal/trace/), [read index](../internal/readindex/) and [FinOps](../internal/finops/) |
| Coordination, leases or grants | [Agent Sync](../internal/multiplayer/), [resources](../internal/resources/), [storage](../internal/storage/) and [Team Vault](../internal/teamvault/) |

[Dependency guards](../internal/depguard/) enforce package boundaries. Hooks must work without the desktop app.

## One-shot system scan

`openbox scan` performs a finite, direct-engine, report-only scan.
`openbox scanner` runs the resident runtime monitor and feeds findings to Review.
`openbox atr scan` is a one-file, one-checkpoint engineering diagnostic.

Desktop invokes `openbox scan --json` through the read-only Tauri command
allowlist. Provider adapters supply fixed artifact paths and typed parsers.
The shared scanner applies its file and time limits, evaluates artifacts with
one bundled ATR engine, then emits one bounded versioned document after the
progress events. Desktop holds the report in the Scan screen's memory.

## Known limits

- Local history and workload credentials are plaintext except in a macOS release install, which encrypts the history database and the credentials. Records that wait to be added to the database, per-session findings and the signing key files stay plaintext there too. Personal Vault keeps account secrets in the macOS Keychain. A credential handed to a command can be read by processes running as that developer. [Credential limits](credentials-and-secrets.md)
- Administrator-owned hooks resist ordinary user edits. Muse has no administrator-owned hooks file on macOS and Linux. On macOS its hooks stay in your Muse settings but run the administrator-owned engine, and the scanner puts them back if they are removed. Muse can allow a call if its runtime fails to invoke or interpret a hook. [Native enforcement limits](coverage.md#4-enforcement-posture)
- The resource lane fails open. A session ending without a close hook can leave scratch files behind. Storage cleanup
- A rule against pushing or publishing is checked by reading the command and the scripts it runs. A compiled program, or one that builds its command from pieces of text, is not read. Branch protection on the repository is the control that holds there. [Rules from the chat](operations.md#rules-from-the-chat)
- Missing events do not prove inactivity. Relay bypass, incomplete captures and native provider gaps limit what policy and history can see. [Evidence ladder](coverage.md#5-evidence-what-is-proven-and-by-what)

## How it is verified

The governance evals (`go test -run TestGovernanceEval -v ./cmd/openbox/`) run
the real hook binary against an in-process fake platform and check what the
binary sent, what it showed the coding agent, and what it left on disk. They
say nothing about what the platform does with the data.
[Provider coverage § Evidence](coverage.md#5-evidence-what-is-proven-and-by-what)
lists each claim and the test that proves it.
