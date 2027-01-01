// Package trace is the local, full-fidelity record of everything a shift-left
// process does on a developer machine -- proc lifecycle, hook I/O, capture
// outcomes, delivery attempts, elections, auth -- including request and
// response bodies. It is deliberately local-only: nothing here egresses, and
// it is kept under the 0600/0700 boundary documented in
// credentials-and-secrets.md. It still never keeps a secret: every string is
// passed through the redactor the process installs (SetRedactor), and while
// content capture is off a body is kept by its size only (scrub.go).
//
// The package has zero repo imports (stdlib + github.com/gofrs/flock only) so
// any guarded subtree (internal/decision, internal/gateway,
// internal/telemetry) can be instrumented without creating an import cycle;
// callers inject a Writer or use the package-level default rather than this
// package reaching into them.
package trace

import "time"

// EnvDir is the environment variable a daemon reads to find its trace
// directory. A daemon has no $HOME, so the unit that starts it must carry
// this rather than let the daemon re-derive a path.
const EnvDir = "OPENBOX_TRACE_DIR"

// MaxBodyBytes is the per-body-field cap, chosen to match MaxRedactBody so a
// trace record never stores more of a body than the egress path already
// reasons about.
const MaxBodyBytes = 512 << 10

// Stage names. These are the vocabulary other packages emit against; treat them
// as a contract -- adding a stage is fine, renaming one is not, because a
// reader (openbox trace) and a reconciler (--against-core) match on the
// string.
const (
	StageProcStart      = "proc.start"
	StageProcExit       = "proc.exit"
	StageHookIn         = "hook.in"
	StageHookOut        = "hook.out"
	StageDecision       = "decision.local"
	StageCapture        = "capture.outcome"
	StageElection       = "election"
	StageSpoolAppend    = "spool.append"
	StageSpoolDiscard   = "spool.discard"
	StageSpoolRetire    = "spool.retire"
	StageDeliverAttempt = "deliver.attempt"
	StageDeliverResult  = "deliver.result"
	StagePoolDrop       = "pool.drop"
	StageQueueAbandon   = "queue.abandon"
	StageLatchSet       = "latch.set"
	StageDeliveryFailed = "delivery.failed"
	StageStripeWait     = "stripe.wait"
	StageUnit           = "unit"
	StageActivation     = "activation"
	StageAuth           = "auth"
	StageDoctor         = "doctor.finding"
	StageUninstall      = "uninstall.step"
	StageRelay          = "relay"
	StageTelemetry      = "telemetry"
	StageLog            = "log"
	StageGateVerdict    = "gate.verdict"
	// StageSnapshot is one attempt to save a work tree before a local
	// destructive command, and StageSnapshotRestore a restore of one.
	StageSnapshot        = "snapshot.taken"
	StageSnapshotRestore = "snapshot.restore"
	// StagePerCall is one call's per-call constraint evaluation: the
	// constraints considered, how each was checked and what came of it.
	StagePerCall = "constraints.per_call"
	// StageGoalJudgement is one post-call goal and judged-rule judgement:
	// queued at the call's PostToolUse, then done or failed in the runner.
	StageGoalJudgement = "goal.judgement"
	// StageEvidenceGap is a tool action a tool's own session log shows with no
	// gate record; StageEvidenceReconcile is the outcome of one such pass.
	StageEvidenceGap       = "evidence.gap"
	StageEvidenceReconcile = "evidence.reconcile"
	// StageCheckLabel is the developer's answer to a local check's question
	// (a drift question, the reuse question, a safety block), with the label
	// it implies for that check: what `openbox checks report` counts. It
	// carries the answer's form and a content-free shape of the action,
	// never the reply's words.
	StageCheckLabel = "check.label"
	// StageApproval is one sign or check of an approval record (an allow
	// grant, an acknowledgement, a drift answer): the record kind, the
	// outcome (ok, unsigned, bad_signature, expired, unavailable) and how
	// long it took. A record that does not check is noted here and nowhere
	// else; it simply grants nothing.
	StageApproval = "approval.signature"
	// StageCheckMode is a check's mode moved by the developer's own answers:
	// a demotion to monitor, a lift back, or the withdrawal of an earlier
	// release's promotion, with the counts behind it. Content-free.
	StageCheckMode = "check.mode"
)

// ProcCloud is the Proc of a record that a linked cloud machine sent.
const ProcCloud = "cloud"

// Record is one trace line. Emit always overwrites TS/PID/Proc regardless of
// what the caller set, so a record's provenance (when, which process) can
// never be forged by a caller that forgot to fill them in.
//
// Every identifier field is omitempty: most stages only know a handful of
// them (a proc.start knows no session yet; a hook.in knows session/run but no
// activity), and omitting the rest keeps a line legible instead of padded
// with "".
type Record struct {
	TS   time.Time `json:"ts"`
	PID  int       `json:"pid"`
	Proc string    `json:"proc"`

	Provider         string            `json:"provider,omitempty"`
	SessionID        string            `json:"session_id,omitempty"`
	SessionRef       string            `json:"session_ref,omitempty"`
	HookInvocationID string            `json:"hook_invocation_id,omitempty"`
	OccurredAt       time.Time         `json:"occurred_at,omitzero"`
	Correlation      *Correlation      `json:"correlation,omitempty"`
	Activity         *ActivityEvidence `json:"activity,omitempty"`
	RunID            string            `json:"run_id,omitempty"`
	ActivityID       string            `json:"activity_id,omitempty"`
	EventID          string            `json:"event_id,omitempty"`
	EventType        string            `json:"event_type,omitempty"`
	Lane             string            `json:"lane,omitempty"`
	RequestID        string            `json:"request_id,omitempty"`
	Summary          string            `json:"summary,omitempty"`

	Stage   string `json:"stage"`
	Outcome string `json:"outcome,omitempty"`

	DurMS    float64 `json:"dur_ms,omitempty"`
	ErrClass string  `json:"err_class,omitempty"`
	Err      string  `json:"err,omitempty"`
	Attempt  int     `json:"attempt,omitempty"`

	Detail map[string]any `json:"detail,omitempty"`
}
