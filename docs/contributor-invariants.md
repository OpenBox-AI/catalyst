# Contributor invariants

These constraints preserve deliberate safety and compatibility decisions.
[Contributing](contributing.md) owns setup and verification. Read the relevant
source and its tests before modifying an area below. Source pointers locate the
contract; they do not authorize changing its intent.

## Governance and configuration

- Reuse Catalyst's existing governance pipeline rather than creating a parallel
  backend. Organization-mode platform policy is decided through `/evaluate`;
  apply `ApplyFailurePolicy` only after evaluation so a synthetic denial cannot
  suppress the request. Preserve the separate Personal-mode local verdict path
  in [`gatelocal.go`](../internal/adapters/common/hookflow/gatelocal.go).
- Keep deprecated posture keys parseable for diagnostics but inert. Do not
  restore enforcement switches through a refactor. The owners are
  [`devconfig`](../internal/adapters/common/devconfig/devconfig.go) and
  [`failurepolicy.go`](../internal/adapters/common/hookflow/failurepolicy.go).
- Keep one store per field: `.env` contains secrets, and `dev.json` contains
  coordinates such as `agent_id`. A coordinate fallback to `.env` reintroduces
  stale values that can silently undo a corrected installation.
- Preserve absent, explicit true, and explicit false as distinct states for
  posture updates. A true flag default is not evidence of a user's choice.
  Test reads, writes, and a second `init` invocation; do not write an unspecified
  default back as consent.
- A provider addition must audit the deliberate provider switches in
  `cmd/openbox/` as well as the registry. Follow
  [Adding a coding tool](contributing.md#adding-a-coding-tool); registry-driven
  identity does not mean every lane or installer supports every tool.
- Confirm lasting safety changes in the binary, including every counted wrong
  mark and demotion. The measured layer only lowers a check; it never raises
  one above its preset or the developer's choice. A shell-text
  guard alone cannot establish who authorized the change. Resolve the target
  home before prompting and stop if its identity is uncertain. Use the shared
  program-name and home-identity helpers.
- Sign measured changes for the home where they were approved. An unavailable
  key can leave feedback labelled but uncounted. Do not count or label twice.
  Missing evidence returns a check to its preset. A demotion requires a valid,
  unexpired signature and enough supporting evidence.
- Bind each demotion to its live protected-store generation. When support ends
  or its 30-day expiry arrives, retire that generation even if the file was
  deleted or damaged. An old file must not restore a spent demotion. If the
  store cannot advance, report the pending lift through doctor and retry.
  A failed settings raise must leave the file unchanged.
- Respect platform limits. macOS uses Keychain generations and nonces and
  requires a trusted installed engine. Diagnose a conflicting item by account;
  never advise deleting all items for its service. Keychain restoration and
  replay before a lift is observed remain limits. Windows serializes changes
  in the approval service. Linux uses a same-user file and cannot protect
  against restoring the file and its counters together.
  [Measured-mode rules](../internal/safety/earned/earned.go) ·
  [Loss and recovery tests](../internal/safety/settings/earned_loss_test.go) ·
  [Generation tests](../internal/safety/earned/earned_generation_test.go)
- Record Muse telemetry settings before overwriting them and restore the recorded
  values, never inferred defaults. See
  [`telemetrykeys.go`](../internal/adapters/muse/telemetrykeys.go).

## Privacy, content, and evidence

- Preserve the human's privacy choices. Keep current capture defaults and data
  destinations at [Data and privacy](data-and-privacy.md); distinguish local
  records, Organization-mode delivery, and configured model inference. Do not
  turn a statement about one destination into a no-egress promise. Preserve
  on-device scoring of eligible actions with capture off and withhold private
  action bodies from the scorer. Hook explanations enter the coding agent’s
  conversation. Verify capture-off claims against both the platform request
  and the queued event, as in the
  [capture-off integration test](../cmd/openbox/catalystcaptureoff_test.go).
- Traces are plaintext under the developer's account boundary. So are the
  local store, credentials and workload keys, except in a macOS release
  install. File permissions and macOS
  backup exclusions do not protect them from a process running as that user.
  Attestation establishes config origin, not resistance to that process.
- Keep redaction before attaching content for egress or writing trace strings.
  Preserve capture-off body handling through `trace.BodyWithCapture`; do not
  keep the body when only its size is permitted. Pattern-based detection can
  miss secrets. [Credentials and secrets](credentials-and-secrets.md) owns the
  limitations, and [Data and privacy](data-and-privacy.md) owns retention and
  backup disclosures.
- The governed tool can rewrite secret-shaped fixture literals on disk. Check
  edits for `${OPENBOX_REDACTED_*}` placeholders and derive synthetic secret
  fixtures at runtime rather than embedding real credentials.
- Keep size limits attached to the boundary they protect: `MaxCommandLen` is a
  local decision bound, not an egress bound. Preserve `MaxRedactBody`, `capBody`,
  and the larger thinking limit at their respective owners. Test byte limits
  with multibyte content; rune counts do not prove byte caps.
- Every content-bearing metadata key must be included in the capture gate and
  egress cap. Review `contentMetadataKeys` in
  [`payload.go`](../internal/client/payload.go) whenever an adapter adds one.

## Event and delivery contracts

The owners are [the event contract](dev-event-contract.md),
[`internal/client`](../internal/client), and
[`hookflow`](../internal/adapters/common/hookflow).

- Do not add `spans[]` to developer events or route a model turn through the
  `hook_trigger` approval-bypass path. Model completions are activities;
  alignment consumes their activity input.
- Preserve the meaning of `signal_args`: for `prompt_submitted` it is the goal;
  for other signals it is their payload. Keep thinking under its own
  `activity_output` key.
- A completed activity has its Started and Completed rows; workflow events
  have one row each, and signals are unpaired. A tool blocked before execution,
  or an unaccepted Completed delivery, legitimately leaves a Started row only.
  Never fabricate completion. Check pairs per `activity_id`, not global parity.
- A delivery failure denies its own gated call, never latches the run. Only a
  real platform HALT verdict writes the run's HALT latch. Continue ignoring
  legacy delivery-failure latches so they cannot strand an upgraded session.
- A gated hook that crashes, or cannot read its payload (malformed, empty, or
  cut at the 32 MiB read bound), blocks the call on every provider. It writes
  the deny in the event's own contract, logs the reason to stderr, and exits
  with the engine's `FaultExitCode` (`provider.FaultExiter`): 2 on Claude Code
  and Codex, which read exit 2 as a block with stderr as the reason (Codex does
  not block on a blank stderr), and 2 on Muse, whose `onFailure` successor
  backs it. An adapter reports the fault by panicking, with `hookflow.Fault`
  once it has already answered, and `openbox hook` turns the panic into the
  exit code. Never recover a gated-event panic into exit 0. A fault on an
  event that gates nothing is logged and exits 0 with no answer.
- Preserve one drainer per session, append-order draining, and nonblocking
  appenders. `WorkflowStarted` must reach the platform before any other event
  in that run; ordering beyond that is best-effort. After startup acceptance,
  do not make a gate wait on an occupied drain stripe.
- Keep retries bounded by the attempt budget. Preserve the transient retry and
  separate one-time 401 token invalidation/refresh retry. A gate's failed live
  escalation requeues its own event; an exhausted background delivery records
  a content-free failure and discards it without a latch. An event not started
  within the budget stays queued. Consult the delivery tests before changing
  these cases rather than treating all failures alike.
- A timed-out send may still complete remotely. Preserve stable idempotency
  keys and do not promise exactly-once rows when a resend races that completion.

## Local store, retirement, and backup

The local database is the store of record, not a disposable index. See
[`internal/readindex`](../internal/readindex),
[`internal/finops`](../internal/finops), and the
[desktop read contract](../desktop/README.md).

- Hooks append journals and must not open the local store or import
  `internal/readindex`; preserve the dependency guard. Hook-side FinOps capture
  uses its ledger checkpoint reference; work requiring the store is deferred
  to the worker. The store transaction owns FinOps authority.
- Readers use the store without falling back to journals. Preserve ingest
  freshness checks and partial-pass handling: journal retirement and desktop
  rebuild require the findings/enforcement ingestion pass to be complete.
- Retire only fully ingested journals that no writer can still select, after
  the required idle/day boundary. Never retire the undated legacy logs, undated
  traces, per-session findings delivery queues, or alignment shards merely
  because they are old. A reused retired filename is a new generation, not
  permission to reset stored rows. A staged transfer seals the imported
  generations before destination writers can reuse journal names. Session-state
  files remain authoritative for live state. The store mirrors those files and
  keeps validated imported envelopes as read-only historical records under their
  original identity. Only a verified destination file with the exact same scope
  can take precedence in history views.
- Do not rename day-dated enforcement/advisory segments under concurrent
  appenders. Their owner is
  [`segments.go`](../internal/adapters/common/hookflow/segments.go).
- Retention removes whole UTC days and preserves the configured window. Keep
  separate detail and aggregate retention; size pressure warns rather than
  deleting days early, and settings are never pruned. Use the shared retention
  owners instead of duplicating time windows in the UI.
- Read stored rows through their codec (`decodeStored`), not directly as text.
  Preserve the desktop's versioned views and raise `read_contract` when a change
  breaks them.
- Back up with `VACUUM INTO` before schema migration. Refuse a version without
  an upgrade path, newer or older, leaving the file untouched: its source
  journals may already be gone. Preserve an unreadable legacy index separately
  and report it rather than silently replacing it.
- `uninstall --keep-data` must stop lanes, finish its forced ingest and FinOps
  fold, and stop before further deletion if either fails. Retain the existing
  backup-retention and macOS Time Machine exclusion behavior; exclusions are
  not encryption or isolation from the developer account.

## Lanes, installation, and transport

The owners are [`internal/transport`](../internal/transport),
[`internal/cli/activation`](../internal/cli/activation), and
[`cmd/openbox`](../cmd/openbox).

- Keep gateway, telemetry, and proxy activity namespaces disjoint. Lane election
  prevents duplicate production; do not change shipped event-id hashes by
  inserting the lane name. An unset lane or missing election callback is a
  wiring defect. Derive election per record from the actual routing state;
  electing a producer that does not exist loses events.
- Pass the settings path into a daemon's unit. Do not re-derive it from the
  daemon's home environment.
- Install in order: write the unit, start it, prove it listens, then route the
  tool to it. Reverse the order during uninstall. Any failure after writing a
  unit must remove it; removal must not depend on passing the credential gate.
- On macOS, trust the CA and read it back before writing the system PAC. Record
  every prior value with a pending marker before the first privileged write,
  so an interrupted run can reconcile safely. Preserve user opt-in and the
  rollback path.
- Install Catalyst's hooks only in each tool's administrator-owned managed
  file. [`managedpaths.go`](../internal/adapters/common/devconfig/managedpaths.go)
  is the one owner of those locations and never takes them from the
  environment, which an elevated process can inherit from the developer. Do
  not add a user-level fallback; the one exception is a tool with no
  administrator-owned hooks location on a system (`MuseNoMacLane`), and only
  that tool keeps the scanner's hook guard. On macOS its user-level hooks must
  still run the administrator-owned engine (`providers.AdminEngineOnly`).
- A hook run by the administrator-owned engine takes its home, identity and
  state folders from the account, through `PinManagedEnvironment` in
  [`managedenvironment.go`](../internal/adapters/common/devconfig/managedenvironment.go).
  Add a new variable that moves enforcement state or weakens a check to its
  list. Leave `HOME` as it came: the checks expand `~` the way the command's
  shell will.
- Treat an admin plan as a request to check, never as trusted input: the
  governed agent can write any file in the developer's home. The elevated
  `admin-apply` takes only the tool, the engine binary (checked on disk) and
  Muse's home from a hooks plan, derives every entry with the adapter's own
  code, refuses a managed file that is a link and a file or folder that is
  not administrator-owned, merges without rewriting another owner's bytes, refuses
  a file that does not parse, writes atomically and reads back. User-level
  entries are removed only by the developer's `admin-finalize`, after that
  readback. On Windows, elevation also requires the release signer pin and a
  binary under Program Files
  ([`elevation_signature.go`](../cmd/openbox/elevation_signature.go)).
- Whoever raises an admin plan passes `admin-apply` its SHA-256 and purpose,
  taken before the password prompt, and `admin-apply` checks both on the bytes
  it reads. The desktop app reads the plan itself and accepts only the purpose
  its own caller asked for; the installed CLI is a file the agent can replace,
  so nothing it prints about a plan is evidence. It also passes its version,
  so an older signed CLI does not act as root.
- The macOS check update service takes
  requests from any local program, so a request may cause only an upgrade to a
  newer signed release. Decide on root's own copy of the whole app, never on a
  field of the request or a file the developer can write. Repairs, recovery and
  equal or older versions stay with the administrator prompt.
- Root runs only a copy in a folder nobody else can write, checked there: by
  code signature in a macOS release, and by the hash of the CLI that started
  the step from a terminal. Name `sudo` and every tool root runs by a fixed
  path. Linux has no code signatures, so there the installed engine must be
  that same CLI; this does not prove who published it, which `install.sh`
  checks at download.
- Never write `allowManagedHooksOnly`, `allow_managed_hooks_only` or Muse's
  `extensions.hooks.allowed_sources: ["managed"]`: the developer's own hooks
  keep running beside Catalyst's. Keep `--managed` on every managed hook
  command, so a leftover user-level entry stands down instead of checking a
  call twice.
- Clear proxy environment variables in the transport constructor before
  `net/http` caches them. Close the one-shot listener from `ConnState` to avoid
  a blocked second `Accept` and leaked resources.
- Preserve ASCII-only host folding and HTTP/1.1 ALPN. The per-provider host
  allowlist defines interception scope, not an unconstrained CA certificate.
  Respect legacy CA constraints by blind-tunnelling incompatible hosts;
  preserve the explicit, idempotent CA reissue path before unit reinstallation.
- Keep session carrier headers available to the HALT resolver. Codex's thread
  identity comes from `x-client-request-id`, not its prompt-cache `session-id`.
  Key a latch to the current run, so clearing or resuming a session starts
  unlatched even if its carrier header is unchanged.

## Test boundaries and compatibility traps

- Keep transcript `message.content` as `json.RawMessage`: user lines can hold a
  string while assistant lines hold an array. Narrowing it can silently lose
  token counts.
- Preserve the service-installation and occupied-port seams (`installUnitFn`,
  `portOccupied`). The service library does not use `HOME` as an isolation
  boundary; a test must not install a real daemon or dial the developer's lane.
  Likewise preserve `devconfig.SetManagedRootForTest` and the `elevateFn`
  seam: a test must not write `/Library`, `/etc` or Program Files, or raise an
  administrator prompt.
- Preserve godotenv's last-wins parsing contract, and treat parse errors as
  sensitive because they may echo the offending line.
- Inspect both platform implementations when changing `atomicWriteFile`;
  `renameio` is excluded on Windows.
- Use `internal/client/memhttptest` where binding a host port is unavailable.
  A bind panic can terminate the test binary; distinguish tests that produced a
  verdict from tests merely declared. Wire assertions and receiving-type
  assertions prove different parts of the contract.
