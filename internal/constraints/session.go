// Package constraints is the per-coding-session goal and constraint memory:
// what one logical session remembers and how it is checked. Persistence is
// internal/sessionstate's (one file per provider, agent, canonical checkout
// and host session); later phases extend the same state, only with fields.
// It never imports hookflow (hookflow imports it).
package constraints

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// Constraint sources.
const (
	SourceExtracted = "extracted"
	SourceCLI       = "cli"
)

// Goal statuses. A released goal has no text: the developer let the session
// go without a goal until a later prompt states a task.
const (
	GoalActive   = "active"
	GoalComplete = "complete"
	GoalReleased = "released"
)

// CloudThread is what the cloud link knows about a session on a cloud machine.
type CloudThread struct {
	Repo string    `json:"repo,omitempty"`
	At   time.Time `json:"at"`
}

// State is everything the hook remembers about one coding session.
type State struct {
	// WorkspaceInteraction records only a Catalyst send bound to this exact scope.
	// It is a display hint, never authority for a decision or approval.
	WorkspaceInteraction string          `json:"workspace_interaction,omitempty"`
	TransferReview       *TransferReview `json:"transfer_review,omitempty"`
	// CloudThread marks a session that runs on a cloud machine and is recorded
	// here through the developer's cloud link (internal/cloudlink). Its
	// questions live in that link's store, not in Asks.
	CloudThread   *CloudThread           `json:"cloud_thread,omitempty"`
	FollowThrough FollowThroughState     `json:"follow_through,omitzero"`
	PersonalWarn  []PersonalWarnDecision `json:"personal_warn,omitempty"`
	// CatalystChat is the Catalyst holds asked in the coding-agent chat and
	// the developer's answers (catalyst_chat.go). An older engine ignores
	// it, and one that saves the state drops it, which only asks again.
	CatalystChat CatalystChat `json:"catalyst_chat,omitzero"`
	// Corrections counts the stopped attempts that had a correction
	// (guided-correction.go). An older engine drops it, which only offers a
	// correction again.
	Corrections GuidedCorrections `json:"corrections,omitzero"`
	// Actions is the short list of the types of action that ran
	// (action-history.go). An older engine drops it, and it starts again.
	Actions ActionHistory `json:"actions,omitzero"`
	// Calls is the earlier calls that rules may read (call-history.go). An
	// older engine drops it, and it starts again.
	Calls CallHistory `json:"calls,omitzero"`
	// LateChecks are the exact file rules that wait for the files an action
	// left (late-rule-check.go). An older engine drops them, and holds such an
	// action instead.
	LateChecks []LateRuleCheck  `json:"late_checks,omitempty"`
	Protection *ProtectionState `json:"protection,omitempty"`
	Selection  lms.Selection    `json:"inference,omitzero"`
	// The provider correlator and a local nonce bind a grant to this live turn.
	DesktopTurn      string `json:"desktop_turn,omitempty"`
	DesktopTurnNonce string `json:"desktop_turn_nonce,omitempty"`
	// SessionID, Tool, AgentID and ProjectRoot (the canonical checkout)
	// come from the session's scope, which the store verifies on every
	// read; they are never stored in the state itself.
	SessionID   string    `json:"-"`
	Tool        string    `json:"-"`
	AgentID     string    `json:"-"`
	ProjectRoot string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	// UpdatedAt is the store's last write, filled by List only.
	UpdatedAt time.Time `json:"-"`
	// Recovery is set when this session's stored state was lost.
	Recovery *Recovery `json:"recovery,omitempty"`
	// HistoryGap names why some prompts never reached extraction (the
	// pending bound overflowed); the goal and constraints may miss what
	// they said. Cleared by an explicit goal set or recover.
	HistoryGap string `json:"history_gap,omitempty"`
	// PromptRevision counts prompts; an extraction applies only while it is
	// still the revision the extraction was asked for.
	PromptRevision int    `json:"prompt_revision"`
	Accepted       Memory `json:"accepted"`
	Extracted      Memory `json:"extracted"`
	// PendingExtraction holds the redacted prompts not yet extracted.
	PendingExtraction *Pending       `json:"pending_extraction,omitempty"`
	IntentCapture     *IntentCapture `json:"intent_capture,omitempty"`
	// Model-declared uncertainties are review information, never active constraints.
	ExtractionUncertainties []string `json:"extraction_uncertainties,omitempty"`
	// AgentPlan is the agent's own task list, as its planning tool last wrote
	// it (redacted, at most MaxPlanTasks items of MaxPlanTaskBytes). The goal
	// judge reads it beside the goal to see what a call is for, and the
	// desktop shows it under the goal. It is the agent's words: it never
	// widens the goal.
	AgentPlan []string `json:"agent_plan,omitempty"`
	// AgentPlanDone is the items of AgentPlan the agent marked finished
	// (completed or cancelled). Multiplayer's room matches only the open
	// ones; the goal judge and the desktop still read the whole list.
	AgentPlanDone []string `json:"agent_plan_done,omitempty"`
	// FirstPrompt is the developer's first prompt of the session (already
	// redacted, at most MaxFirstPromptBytes). The goal judge reads it as a
	// block of its own beside the goal, so a goal worded narrowly is judged
	// against what was first asked; it never replaces or widens the goal.
	FirstPrompt string `json:"first_prompt,omitempty"`
	// FirstGoal is the fingerprint of the goal the first extraction that read
	// that first prompt produced (a first prompt that yielded no goal is never
	// tied to a later prompt's goal): the first prompt is sent to the judge only
	// while the goal still is that goal (FirstMessageForGoal).
	FirstGoal string `json:"first_goal,omitempty"`
	// InjectedRevision is the Goal.Revision last re-told to the agent.
	InjectedRevision int  `json:"injected_revision"`
	InjectionPending bool `json:"injection_pending,omitempty"`
	// RetoldRuleFingerprint is RuleReminderFingerprint of the workflow
	// reminders last re-told to the agent; "" before any were. A prompt
	// that finds another set re-tells them. An older engine ignores the
	// field, and one that saves the state drops it, which only re-tells the
	// reminders once more.
	RetoldRuleFingerprint string `json:"retold_rule_fingerprint,omitempty"`
	// SealedAt and SealedReason are set at SessionEnd; AdoptedBy names the
	// session that took this state over after a /clear, CarriedFrom the one
	// this state was taken from.
	SealedAt            time.Time `json:"sealed_at,omitzero"`
	SealedReason        string    `json:"sealed_reason,omitempty"`
	AdoptedBy           string    `json:"adopted_by,omitempty"`
	CarriedFrom         string    `json:"carried_from,omitempty"`
	ContinueRequestedAt time.Time `json:"continue_requested_at,omitzero"`

	// The developer's answers to local denials (ack.go): Latches pass a
	// constraint's violations for the rest of the session, Suppressions
	// pass one match the developer called wrong, Overrides let one exact
	// call through a check that could not run, for the session. Pending holds the
	// open findings of the last denial per display id, which an ack
	// applies to. OnTimeout is what an unavailable check does: acknowledge
	// (deny until acknowledged; the default when empty) or allow.
	Latches      []Latch                   `json:"latches,omitempty"`
	Suppressions []Suppression             `json:"suppressions,omitempty"`
	Overrides    []Override                `json:"overrides,omitempty"`
	Pending      map[string]PendingFinding `json:"pending,omitempty"`
	OnTimeout    string                    `json:"on_timeout,omitempty"`

	// Drift is the local drift state (drift.go): the task segment, the
	// files touched in it, the developer's scoped confirmations, the open
	// question, and paths whose goal-dependent check waits for a pending
	// extraction. Interruptions counts every question put to the developer
	// (interruptions.go); Judged is the judged reuse check's evidence,
	// open finding and advisory notes (judged.go).
	TerminalToolAttempts  []string                    `json:"terminal_tool_attempts,omitempty"`
	ToolAttemptHistoryGap bool                        `json:"tool_attempt_history_gap,omitempty"`
	ToolAttempts          map[string]ToolAttempt      `json:"tool_attempts,omitempty"`
	Drift                 Drift                       `json:"drift,omitzero"`
	Interruptions         Interruptions               `json:"interruptions,omitzero"`
	AlignmentPolicy       *AlignmentPolicyObservation `json:"alignment_policy,omitempty"`
	AlignmentWarnings     []string                    `json:"alignment_warnings,omitempty"`
	AlignmentRetries      []AlignmentRetry            `json:"alignment_retries,omitempty"`
	Judged                *JudgedState                `json:"judged,omitempty"`
	// Run is what happened since the developer's last prompt; StartRun
	// starts a new one.
	Run Run `json:"run,omitzero"`
	// Asks are the questions put to the developer instead of a decision
	// (ask.go): a judged rule the model believes is broken, the goal, or a
	// rule that could not be checked, with each answer.
	Asks AskState `json:"asks,omitzero"`
	// Verdicts caches the on-device judge's answers per action and
	// constraint set (batch.go).
	Verdicts []CachedVerdict `json:"verdicts,omitempty"`
	// PostJudgements are the goal and judged-rule judgements of changing
	// calls, made after each call ran (postjudge.go); PostJudgeRunner is
	// when the session's detached runner last claimed one (zero: none runs).
	PostJudgements  []PostJudgement `json:"post_judgements,omitempty"`
	PostJudgeRunner time.Time       `json:"post_judge_runner,omitzero"`
	// Shown is every ask and notice a rule revision has had this session
	// that is made once and then remembered (WasShown).
	Shown []ShownOnce `json:"shown,omitempty"`
	// ActionSalt is this session's secret key for the action digest the
	// Catalyst trace record carries (SessionActionDigest): 32 random bytes,
	// hex, made on first use and never derived from anything a trace record
	// holds. An older engine ignores it, and one that saves the state drops
	// it, which only starts a new key.
	ActionSalt string `json:"action_salt,omitempty"`
}

// ShownOnce is one ask or notice one revision of one rule has had.
type ShownOnce struct {
	Kind     string    `json:"kind"`
	Rule     string    `json:"rule"`
	Revision string    `json:"revision"`
	At       time.Time `json:"at"`
}

// Kinds of once-per-revision ask and notice.
const (
	// ShownNotChecked: the agent was told the rule is not checked yet (its
	// check not compiled).
	ShownNotChecked = "not_checked"
	// ShownUnknown: the developer was asked about a call the rule's check
	// could not read.
	ShownUnknown = "unknown"
	// ShownRuleWarned: a provider that takes no note on a call that goes on
	// was held once to be told this exact call breaks a warn rule (the
	// revision carries the call's fingerprint), so the same call made again
	// goes on.
	ShownRuleWarned = "rule_warned"
)

// maxShown bounds Shown; the oldest entries go first, so a rule revision
// that old may be shown once more.
const maxShown = 256

// WasShown reports whether this revision of rule already had an ask or
// notice of kind this session.
func WasShown(s State, kind, rule, revision string) bool {
	return slices.ContainsFunc(s.Shown, func(e ShownOnce) bool {
		return e.Kind == kind && e.Rule == rule && e.Revision == revision
	})
}

// MarkShown records that this revision of rule had an ask or notice of kind.
func MarkShown(s *State, kind, rule, revision string, at time.Time) {
	if WasShown(*s, kind, rule, revision) {
		return
	}
	s.Shown = append(s.Shown, ShownOnce{Kind: kind, Rule: rule, Revision: revision, At: at})
	if n := len(s.Shown) - maxShown; n > 0 {
		s.Shown = slices.Delete(s.Shown, 0, n)
	}
}

// AlignmentRetry correlates a locally approved attempt with its post-tool
// event without retaining the tool input or relying on a changed preimage.
type AlignmentRetry struct {
	Attempt string       `json:"attempt"`
	Receipt DriftReceipt `json:"receipt"`
}

// AlignmentPolicyObservation is a sample from the running hook, separate
// from the configuration seen by a different process such as Desktop.
type AlignmentPolicyObservation struct {
	Mode       string    `json:"mode"`
	Source     string    `json:"source"`
	ObservedAt time.Time `json:"observed_at"`
	Commit     string    `json:"commit,omitempty"`
}

// Goal is the session's current goal. Source says who stated it last: the
// selected model reading the prompts (extracted) or the developer (cli).
// UpdatedAt is when its text, status or lists last changed.
type Goal struct {
	Text         string   `json:"text,omitempty"`
	Source       string   `json:"source,omitempty"`
	Status       string   `json:"status,omitempty"`
	NonGoals     []string `json:"non_goals,omitempty"`
	Requirements []string `json:"requirements,omitempty"`
	AreaPaths    []string `json:"area_paths,omitempty"`
	// CheckoutAreaPaths are the checkout-relative forms of the areas a
	// drift reply added (AreaPaths holds them absolute).
	CheckoutAreaPaths []string  `json:"checkout_area_paths,omitempty"`
	Revision          int       `json:"revision"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`
}

// Run is the agent's work since the developer's last prompt.
type Run struct {
	// Bounded task signal while goal extraction is pending. No prompt text.
	ReadinessScope string `json:"readiness_scope,omitempty"`
	ScopeRevision  int    `json:"scope_revision,omitempty"`
	// RemindersTold holds first-change receipts: rule UIDs, or hashes scoped to a native turn.
	RemindersTold []string `json:"reminders_told,omitempty"`
	// PromptContextLost prevents a delayed prompt write from restoring a
	// first-change receipt after the provider has discarded that context.
	PromptContextLost bool `json:"prompt_context_lost,omitempty"`
	// Flagged are the changes that may not fit the goal or constraints,
	// oldest first, for the review at the end of the run: a drift signal
	// the agent was reminded of (or, in notify mode, told about), a judged
	// break the developer allowed, and a change made while a constraint was
	// not checked yet.
	Flagged []FlaggedChange `json:"flagged,omitempty"`
	// ReviewSent is set when the agent was asked, at its Stop, to review the
	// flagged changes; ReviewFiles are their files (never ""). While the
	// review runs, drift on those files neither reminds nor asks: the agent
	// is undoing its own changes. ReviewChanged are the files the agent
	// changed during the review; ReviewDone is set at the Stop that ends it.
	ReviewSent    bool     `json:"review_sent,omitempty"`
	ReviewFiles   []string `json:"review_files,omitempty"`
	ReviewChanged []string `json:"review_changed,omitempty"`
	ReviewDone    bool     `json:"review_done,omitempty"`
	// ReviewReason is the hash (TextHash) of the review text the agent was
	// sent. An agent that turns a Stop block's reason into a prompt sends
	// that exact text back; it is the review going on, not a new prompt.
	ReviewReason string `json:"review_reason,omitempty"`
	// StartedAt is when the developer's prompt started this run; a question
	// asked before it belongs to an earlier run.
	StartedAt time.Time `json:"started_at,omitzero"`
}

// DriftQuestionInRun reports a drift question still open that was asked
// during the current run (a state without a run start counts any).
// The legacy single-question mirror counts too: an open question of any
// shape means the agent stopped for the developer.
func (s State) DriftQuestionInRun() bool {
	inRun := func(q DriftPending) bool { return !q.At.Before(s.Run.StartedAt) }
	if q := s.Drift.PendingQuestion; q != nil && inRun(*q) {
		return true
	}
	return slices.ContainsFunc(PendingDriftQuestions(s), inRun)
}

// OpenAskInRun reports a question put to the developer (Q-n) during the
// current run that has no answer yet; a goal question whose goal has since
// changed is no longer open (AskOpen).
func (s State) OpenAskInRun() bool {
	return slices.ContainsFunc(s.Asks.Records, func(r AskRecord) bool {
		return AskOpen(s, r) && !r.AskedAt.Before(s.Run.StartedAt)
	})
}

// FlaggedFiles are the files of the run's flagged changes, once each, in
// order; a change without a file is not one.
func (r Run) FlaggedFiles() []string {
	var out []string
	for _, f := range r.Flagged {
		if f.Path != "" && !slices.Contains(out, f.Path) {
			out = append(out, f.Path)
		}
	}
	return out
}

// Kinds of flagged change beside the drift signals.
const (
	// FlagJudgedAllowed: a judged check found a possible break and the
	// developer let the call through.
	FlagJudgedAllowed = "judged_allowed"
	// FlagNotChecked: the change was made while a session constraint was
	// not checked yet (its check not compiled).
	FlagNotChecked = "not_checked"
	// FlagObservedViolation names a completed worktree change that broke a rule.
	FlagObservedViolation = "observed_violation"
)

// RuleFlagged reports whether the run already flagged a change of kind for
// rule (a constraint or authored rule uid).
func RuleFlagged(s State, kind, rule string) bool {
	return slices.ContainsFunc(s.Run.Flagged, func(f FlaggedChange) bool { return f.Kind == kind && f.Rule == rule })
}

// FlagChange adds one flagged change to the run, unless the run already has
// one for the same file, kind and rule. Another call's provisional flag does
// not count: it may still be dropped (SettlePending).
func FlagChange(s *State, fc FlaggedChange) {
	fc.normalizeMembers()
	if slices.ContainsFunc(s.Run.Flagged, func(f FlaggedChange) bool {
		return f.Path == fc.Path && f.Kind == fc.Kind && f.Rule == fc.Rule && (f.Pending == "" || f.Pending == fc.Pending)
	}) {
		return
	}
	s.Run.Flagged = append(s.Run.Flagged, fc)
	capFlagged(s)
}

// SettlePending ends what one call recorded provisionally under token (its
// drift reminders, flagged changes and held pass): keep makes them final,
// otherwise they are removed, as if the call had recorded nothing.
func SettlePending(s *State, token string, keep bool) {
	if token == "" {
		return
	}
	d := &s.Drift
	if keep {
		for i := range d.Reminded {
			if d.Reminded[i].Pending == token {
				d.Reminded[i].Pending = ""
			}
		}
		for i := range d.Confirmations {
			if d.Confirmations[i].Pending == token {
				d.Confirmations[i].Pending = ""
			}
		}
		for i := range s.Run.Flagged {
			if s.Run.Flagged[i].Pending == token {
				s.Run.Flagged[i].Pending = ""
			}
		}
		return
	}
	d.Reminded = slices.DeleteFunc(d.Reminded, func(m DriftReminder) bool { return m.Pending == token })
	d.Confirmations = slices.DeleteFunc(d.Confirmations, func(c DriftConfirmation) bool { return c.Pending == token })
	s.Run.Flagged = slices.DeleteFunc(s.Run.Flagged, func(f FlaggedChange) bool { return f.Pending == token })
	if len(d.Reminded) == 0 {
		d.Reminded = nil
	}
	if len(d.Confirmations) == 0 {
		d.Confirmations = nil
	}
	if len(s.Run.Flagged) == 0 {
		s.Run.Flagged = nil
	}
}

// TextHash identifies a text OpenBox sent without keeping it.
func TextHash(text string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(h[:])
}

// IsReviewText reports a prompt that is exactly the Stop message this run sent
// (ReviewReason).
func IsReviewText(s State, prompt string) bool {
	return s.Run.ReviewReason != "" && TextHash(prompt) == s.Run.ReviewReason
}

// StartRun starts the run a developer's prompt opens: the last run's
// flagged changes, review state and held passes go. A prompt that is
// exactly the review text this run sent (ReviewReason) is the review going
// on, not a new prompt: nothing changes, and it reports true.
func StartRun(s *State, prompt string) (reviewContinues bool) {
	if IsReviewText(*s, prompt) {
		return true
	}
	s.ContinueRequestedAt = time.Time{}
	s.Run = Run{StartedAt: nowFn().UTC().Round(0)}
	dropHeld(s)
	return false
}

// maxReviewChanged bounds the files a review records as changed.
const maxReviewChanged = 100

// RecordReviewChanges notes, while the review runs, the files a call that
// ran changed. Outside a review it does nothing.
func RecordReviewChanges(s *State, changes []FileChange) {
	if !s.Run.ReviewSent || s.Run.ReviewDone {
		return
	}
	for _, fc := range changes {
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		if p == "" {
			continue
		}
		shown := ShownPath(p, s.ProjectRoot)
		if len(s.Run.ReviewChanged) < maxReviewChanged && !slices.Contains(s.Run.ReviewChanged, shown) {
			s.Run.ReviewChanged = append(s.Run.ReviewChanged, shown)
		}
	}
}

func (f *FlaggedChange) normalizeMembers() {
	if len(f.ToolUseIDs) == 0 && f.ToolUseID != "" {
		f.ToolUseIDs = []string{f.ToolUseID}
	}
}

func (f *FlaggedChange) UnmarshalJSON(data []byte) error {
	type wire FlaggedChange
	var v wire
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*f = FlaggedChange(v)
	f.normalizeMembers()
	return nil
}

// FlaggedChange is one change that may not fit the goal or constraints.
// Path is the file as shown to the developer ("" when the change could not
// be read), Kind the drift signal, SignalUnavailable, FlagJudgedAllowed or
// FlagNotChecked, Reason why, in words. Rule is the uid of the constraint or
// rule a judged_allowed or not_checked flag is about.
type FlaggedChange struct {
	ToolUseIDs []string  `json:"tool_use_ids,omitempty"`
	Path       string    `json:"path,omitempty"`
	Kind       string    `json:"kind"`
	Rule       string    `json:"rule,omitempty"`
	Reason     string    `json:"reason"`
	ToolUseID  string    `json:"tool_use_id,omitempty"`
	At         time.Time `json:"at"`
	// Pending is set while the call that flagged it has no final answer
	// yet (SettlePending).
	Pending string `json:"pending,omitempty"`
}

// Constraint is one numbered rule. ID ("C-n") is never reused within a
// session; UID survives adoption across a /clear.
type Constraint struct {
	UID      string `json:"uid"`
	ID       string `json:"id"`
	Text     string `json:"text"`
	Source   string `json:"source"`
	Revision int    `json:"revision"`
	Released bool   `json:"released,omitempty"`
	// Check is what the constraint is enforced as; nil until it is compiled.
	Check *Check `json:"check,omitempty"`
}

// Pending is extraction work not yet applied: the prompts (redacted, oldest
// first) to send, the PromptRevision they bring the state to, and why the
// last attempt failed, if it did. PromptID is the provider's native turn id
// of the newest prompt, when it had one: correlation only, so the goal the
// extraction applies can name the turn it came from, and so a prompt the
// developer did not write can be left out (PromptOrigins). EarlierIDs are the
// ids of the prompts before it, in order, "" for one that had none. They go
// with the pending extraction and are never kept anywhere else in the state.
type Pending struct {
	DefaultModel lms.Selection `json:"default_model,omitzero"`
	Prompts      []string      `json:"prompts"`
	ToRevision   int           `json:"to_revision"`
	LastError    string        `json:"last_error,omitempty"`
	PromptID     string        `json:"prompt_id,omitempty"`
	EarlierIDs   []string      `json:"earlier_prompt_ids,omitempty"`
	// Retries counts the automatic retries started after the extraction for
	// ToRevision failed, and RetryAfter is when the next one may start. An
	// older engine ignores both.
	Retries    int       `json:"retries,omitempty"`
	RetryAfter time.Time `json:"retry_after,omitzero"`
	// QueuedAt is when the newest prompt was queued. An extraction that was
	// killed records no failure, so this time bounds the wait for it.
	QueuedAt time.Time `json:"queued_at,omitzero"`
}

// NewUID returns a 128-bit random hex id.
func NewUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails on supported platforms
	return hex.EncodeToString(b[:])
}

var logger atomic.Pointer[log.Logger]

func init() { logger.Store(log.New(os.Stderr, "openbox constraints: ", 0)) }

// SetLogger directs the package's own log lines (a corrupt state file, a GC
// fault). A hook sets its run logger once.
func SetLogger(l *log.Logger) {
	if l != nil {
		logger.Store(l)
	}
}

func logf(format string, args ...any) { logger.Load().Printf(format, args...) }

// Scope is one logical session; sessionstate owns its persistence.
type Scope = sessionstate.Scope

// Recovery marks a session whose stored state could not be read. The
// unusable file was set aside (QuarantinedAs) and nothing in it was used:
// no constraint, grant or suppression came back. Local enforcement denies
// covered mutations until the developer restores or explicitly discards
// what was lost (openbox session recover).
type Recovery struct {
	QuarantinedAs string    `json:"quarantined_as,omitempty"`
	Reason        string    `json:"reason"`
	At            time.Time `json:"at"`
}

// SessionsDir is <IdentityDirFor(tool)>/sessions, the store's directory.
func SessionsDir(tool string) (string, error) {
	st, err := sessionstate.StoreFor(tool)
	if err != nil {
		return "", err
	}
	return st.Dir, nil
}

// Load reads a session's state without locking. A missing file is an empty
// state. A file that is not this scope's is reported as a Recovery state
// with nothing in it, never as an error: a hook must still answer, and the
// gate then asks the developer to correct the loss.
func Load(scope Scope) (State, error) {
	st, err := sessionstate.StoreFor(scope.Provider)
	if err != nil {
		return State{}, err
	}
	raw, err := st.Load(scope)
	switch {
	case errors.Is(err, sessionstate.ErrUnusable):
		logf("session state for %s is unusable: %v", scope.SessionID, err)
		s := fill(State{}, scope)
		s.Recovery = &Recovery{Reason: "unreadable", At: nowFn().UTC()}
		return s, nil
	case err != nil:
		return State{}, err
	case raw == nil:
		return fill(State{}, scope), nil
	}
	if err := validateProtectionRaw(raw); err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(raw, &s); err != nil {
		if hasProtectionRaw(raw) {
			return State{}, ErrProtectionUnsupported
		}
		s = State{Recovery: &Recovery{Reason: "undecodable", At: nowFn().UTC()}}
	}
	s.expireTransferReview()
	s.expireActions()
	s.Calls.expire()
	return fill(s, scope), nil
}

// fill sets the fields that come from the scope rather than the file.
func fill(s State, scope Scope) State {
	s.Tool, s.AgentID, s.ProjectRoot, s.SessionID = scope.Provider, scope.AgentID, scope.Checkout, scope.SessionID
	return s
}

// Update runs fn on the session's state under its lock and writes the
// result atomically (0600) only if it changed. A new state has its scope
// fields and CreatedAt set before fn sees it. When fn returns an error
// nothing is written and the state as read is returned with it.
func Update(scope Scope, fn func(*State) error) (State, error) {
	return UpdateCtx(context.Background(), scope, fn)
}

// UpdateCtx is Update whose wait for the lock also ends at ctx's deadline,
// for a caller that must answer within a hook budget.
func UpdateCtx(ctx context.Context, scope Scope, fn func(*State) error) (State, error) {
	st, err := sessionstate.StoreFor(scope.Provider)
	if err != nil {
		return State{}, err
	}
	var original, result, auditState State
	var previousProtection map[string]string
	_, err = st.Update(ctx, scope, func(cur json.RawMessage, quarantined string) (json.RawMessage, error) {
		var s State
		if cur != nil {
			if err := validateProtectionRaw(cur); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(cur, &s); err != nil {
				if hasProtectionRaw(cur) {
					return nil, ErrProtectionUnsupported
				}
				s, quarantined = State{}, "undecodable"
			}
		}
		if quarantined != "" {
			logf("session state for %s was unusable; kept as %s", scope.SessionID, quarantined)
			s.Recovery = &Recovery{QuarantinedAs: quarantined, Reason: "unreadable", At: nowFn().UTC()}
		}
		if s.CreatedAt.IsZero() {
			s.CreatedAt = nowFn().UTC().Round(0)
		}
		s = fill(s, scope)
		original = s
		previousProtection = protectionStatuses(s)
		// Snapshot the bytes before fn runs: s shares its slices and
		// pointers with original, so only bytes show what fn changed.
		before, err := storedState(scope, &s)
		if err != nil {
			return nil, err
		}
		// Capture expiry after the snapshot so the next successful update persists it.
		s.expireTransferReview()
		s.expireActions()
		s.Calls.expire()
		if err := fn(&s); err != nil {
			return nil, err
		}
		if s.Protection != nil {
			audit := *s.Protection
			audit.Presets = append([]ProtectionPreset(nil), audit.Presets...)
			auditState.Protection = &audit
		}
		if err := protectionStateBudget(&s); err != nil {
			return nil, err
		}
		// A confirmation can reach its deadline while the update runs.
		s.expireTransferReview()
		// fn may not move the state to another session.
		result = fill(s, scope)
		after, err := storedState(scope, &result)
		if err != nil {
			return nil, err
		}
		if quarantined == "" && bytes.Equal(before, after) {
			return nil, nil // unchanged, including a new state fn left empty
		}
		return after, nil
	})
	if err != nil {
		return original, err
	}
	traceProtectionChanges(scope, previousProtection, auditState)
	return result, nil
}

// An unrecorded session keeps only authored-rule questions, their answers,
// the counters used to bound them, and the authored rules' judgements
// between a call and its verdict's delivery (a delivered one keeps no call
// content: MarkPostJudgementDelivered). The gate can use temporary results
// such as a model selection or verdict without saving routine activity.
func storedState(scope Scope, s *State) ([]byte, error) {
	if scope.RuleDecisionsOnly {
		// Recording exclusions retain unresolved developer questions, never
		// a history of routine actions or previously completed handoffs.
		review := s.FollowThrough
		review.Dismissals = nil
		review.Retired = nil
		if review.Pending == "" && review.PendingRepair == "" {
			review = FollowThroughState{}
		}
		return json.Marshal(struct {
			FollowThrough   FollowThroughState     `json:"follow_through,omitzero"`
			PersonalWarn    []PersonalWarnDecision `json:"personal_warn,omitempty"`
			Asks            AskState               `json:"asks,omitzero"`
			Interruptions   Interruptions          `json:"interruptions,omitzero"`
			PostJudgements  []PostJudgement        `json:"post_judgements,omitempty"`
			PostJudgeRunner time.Time              `json:"post_judge_runner,omitzero"`
		}{review, s.PersonalWarn, s.Asks, s.Interruptions, s.PostJudgements, s.PostJudgeRunner})
	}
	return json.Marshal(s)
}

// Remove deletes one session's stored state.
func Remove(scope Scope) error {
	st, err := sessionstate.StoreFor(scope.Provider)
	if err != nil {
		return err
	}
	return st.Remove(scope)
}

// List returns every usable stored session of one tool, newest first.
func List(tool string) ([]State, error) {
	st, err := sessionstate.StoreFor(tool)
	if err != nil {
		return nil, err
	}
	entries, skipped, err := st.List()
	if err != nil {
		return nil, err
	}
	if skipped > 0 {
		logf("%d unusable session state file(s) skipped", skipped)
	}
	out := make([]State, 0, len(entries))
	for _, e := range entries {
		if s, ok := StateFromEntry(e); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// StateFromEntry is the State List returns for one store entry; ok is false
// when the entry's state does not decode.
func StateFromEntry(e sessionstate.Entry) (State, bool) {
	var s State
	if validateProtectionRaw(e.State) != nil || json.Unmarshal(e.State, &s) != nil {
		return State{}, false
	}
	s = fill(s, e.Scope)
	s.UpdatedAt = e.UpdatedAt
	return s, true
}

// GC collects one bounded pass of the tool's week-old session states. A
// state still holding pending extraction input is kept: that is unfinished
// work, not an abandoned session. Faults are logged, never returned.
func GC(tool string, now time.Time) {
	st, err := sessionstate.StoreFor(tool)
	if err != nil {
		logf("session GC skipped: %v", err)
		return
	}
	keep := func(e sessionstate.Entry) bool {
		var s State
		return validateProtectionRaw(e.State) != nil || json.Unmarshal(e.State, &s) != nil || s.PendingExtraction != nil || hasUnsettledToolAttempts(s) || len(s.Drift.CarriedReservations) > 0 || ActiveProtectionCount(s) > 0
	}
	if err := st.GC(now, keep); err != nil {
		logf("session GC: %v", err)
	}
}
