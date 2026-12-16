package constraints

import (
	"context"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The goal judge and the judged rules run after a changing call, never
// before it. PreToolUse stages the judgement the call would get (what the
// judge sees of the call, the judged rules that apply, the goal); the call's
// PostToolUse queues it and starts one detached runner for the session,
// which judges the queued calls one at a time under PostJudgeBudget and
// writes each verdict here. The next PreToolUse delivers a finished verdict:
// a warning in notify mode, a held changing call in block mode. No call
// waits for the model.

// Post-call judgement states.
const (
	// PostJudgeStaged is a judgement PreToolUse built for a call that has
	// not run (or whose PostToolUse never came).
	PostJudgeStaged = "staged"
	// PostJudgeQueued is waiting for the runner.
	PostJudgeQueued = "queued"
	// PostJudgeRunning is being judged.
	PostJudgeRunning = "running"
	// PostJudgeDone has the model's verdicts.
	PostJudgeDone = "done"
	// PostJudgeFailed got no verdict (Code says why): a silent note.
	PostJudgeFailed = "failed"
)

// PostJudgeBudget bounds one background judgement: the most the helper
// protocol accepts (budget_ms 120000).
const PostJudgeBudget = 120 * time.Second

// postJudgeRunnerTTL is how long a runner may go without claiming a
// judgement before a new PostToolUse presumes it gone and starts another.
const postJudgeRunnerTTL = PostJudgeBudget + 30*time.Second

// MaxPostJudgements bounds the judgements a session keeps.
const MaxPostJudgements = 32

// JudgedStale is the code of a judgement dropped because the goal or a
// rule it was asked about changed before it ran.
const JudgedStale = "stale"

// JudgedItem is one judged rule a post-call judgement asks about, as the
// delivery names it.
type JudgedItem struct {
	ModeRevision  string `json:"mode_revision,omitempty"`
	RuleSet       string `json:"rule_set,omitempty"`
	OwnerCheckout string `json:"owner_checkout,omitempty"`
	UID           string `json:"uid"`
	Revision      string `json:"revision,omitempty"`
	Label         string `json:"label"`
	Text          string `json:"text"`
	Source        string `json:"source,omitempty"`
}

// PostJudgement is one changing call's judgement after it ran.
type PostJudgement struct {
	WindowMembers []string `json:"window_members,omitempty"`
	// ID is the call's tool-use id, or its attempt fingerprint when the
	// provider gives none.
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Tool        string `json:"tool"`
	// Trigger is what the call changed, as the developer is shown it: its
	// first file, its remote action, or its command's first line.
	Trigger string `json:"trigger"`
	// Remote is set when the call's change is an external action (Trigger
	// names it); Inferred when only the tool's name says it changes
	// anything, which check.Act lets note at most.
	Remote       bool         `json:"remote,omitempty"`
	Inferred     bool         `json:"inferred,omitempty"`
	Request      BatchRequest `json:"request"`
	Rules        []JudgedItem `json:"rules,omitempty"`
	Reuse        *PostReuse   `json:"reuse,omitempty"`
	ReuseFinding *Finding     `json:"reuse_finding,omitempty"`
	GoalRevision int          `json:"goal_revision"`
	// ObserveGoal binds a shell call classified as read-only to the goal
	// revision in case its worktree window reveals writes.
	ObserveGoal     bool   `json:"observe_goal,omitempty"`
	WindowUncertain bool   `json:"window_uncertain,omitempty"`
	Status          string `json:"status"`
	// Code is why a failed judgement has no verdict.
	Code     string        `json:"code,omitempty"`
	Verdicts BatchVerdicts `json:"verdicts,omitzero"`
	// Delivered is set once the verdict reached the agent (or, for a
	// verdict with nothing to say, once it was recorded).
	Delivered bool      `json:"delivered,omitempty"`
	At        time.Time `json:"at"`
	Finished  time.Time `json:"finished,omitzero"`
}

// GoalBreaks reports whether the model said the call does not serve the goal.
func (j PostJudgement) GoalBreaks() bool {
	return j.Verdicts.Goal != nil && j.Verdicts.Goal.Result == TextBreaks
}

// Rule returns the judged rule with uid.
func (j PostJudgement) Rule(uid string) (JudgedItem, bool) {
	i := slices.IndexFunc(j.Rules, func(r JudgedItem) bool { return r.UID == uid })
	if i < 0 {
		return JudgedItem{}, false
	}
	return j.Rules[i], true
}

// StagedPostJudgementTTL bounds how long a call's staged judgement waits for
// the call's PostToolUse: longer than any tool call runs.
const StagedPostJudgementTTL = time.Hour

// JudgedQueueFull is the code of a call whose judgement was not staged:
// the staging cap was full of judgements still on their way.
const JudgedQueueFull = "queue_full"

// StagePostJudgement records the judgement a call gets once it runs,
// replacing an earlier staging of the same call, and reports whether it
// did. Past MaxPostJudgements only delivered verdicts are evicted, oldest
// first. A staged, queued, running or held (not yet delivered) judgement is
// never evicted: when the cap is full of them the new call is not staged,
// and the caller records its check as not run (JudgedQueueFull), so every
// verdict already on its way survives.
func StagePostJudgement(s *State, j PostJudgement) (staged bool) {
	// A call staged and never run (no PostToolUse queued it) keeps its
	// content no longer than StagedPostJudgementTTL.
	s.PostJudgements = slices.DeleteFunc(s.PostJudgements, func(o PostJudgement) bool {
		return o.ID == j.ID || o.Status == PostJudgeStaged && !o.At.IsZero() && j.At.Sub(o.At) > StagedPostJudgementTTL
	})
	for len(s.PostJudgements) >= MaxPostJudgements {
		i := slices.IndexFunc(s.PostJudgements, func(o PostJudgement) bool { return o.Delivered })
		if i < 0 {
			return false
		}
		s.PostJudgements = slices.Delete(s.PostJudgements, i, i+1)
	}
	j.Status = PostJudgeStaged
	s.PostJudgements = append(s.PostJudgements, j)
	return true
}

// DropStagedPostJudgement removes the staged judgement id of a call that was
// refused: it never runs, so it is never judged.
func DropStagedPostJudgement(s *State, id string) {
	s.PostJudgements = slices.DeleteFunc(s.PostJudgements, func(o PostJudgement) bool {
		return o.ID == id && o.Status == PostJudgeStaged
	})
}

// QueuePostJudgement queues the staged judgement of the call that just ran
// (by tool-use id, or by fingerprint when id is empty). It reports whether
// one was staged for the call (a read, or a call refused or not staged, has
// none) and whether a runner must be started: none is claiming judgements
// for the session.
func QueuePostJudgement(s *State, id, fingerprint string, now time.Time) (queued, start bool) {
	for i := range s.PostJudgements {
		j := &s.PostJudgements[i]
		if j.Status != PostJudgeStaged || !(id != "" && j.ID == id || id == "" && j.Fingerprint == fingerprint) {
			continue
		}
		j.Status, j.At = PostJudgeQueued, now
		if s.PostJudgeRunner.IsZero() || now.Sub(s.PostJudgeRunner) > postJudgeRunnerTTL {
			// A runner gone silent left what it held running: it is
			// queued again for the one started now.
			for k := range s.PostJudgements {
				if s.PostJudgements[k].Status == PostJudgeRunning {
					s.PostJudgements[k].Status = PostJudgeQueued
				}
			}
			s.PostJudgeRunner = now
			return true, true
		}
		return true, false
	}
	return false, false
}

// ClaimPostJudgement hands the runner the oldest queued judgement, marking
// it running. A queued judgement asked about a goal revision that is no
// longer current is dropped as stale first. It reports false, and releases
// the runner, when nothing is left.
func ClaimPostJudgement(s *State, now time.Time) (PostJudgement, bool) {
	for i := range s.PostJudgements {
		j := &s.PostJudgements[i]
		if j.Status != PostJudgeQueued {
			continue
		}
		if j.Request.goalChecked() && j.GoalRevision != s.EffectiveGoal().Revision {
			j.Status, j.Code, j.Finished = PostJudgeFailed, JudgedStale, now
			continue
		}
		j.Status = PostJudgeRunning
		s.PostJudgeRunner = now
		return *j, true
	}
	s.PostJudgeRunner = time.Time{}
	return PostJudgement{}, false
}

// FinishPostJudgement records the runner's answer for a judgement: done
// when the model answered, failed (with the code) when it did not. A model
// answer is cached for the same action and constraint set (StoreVerdicts).
func FinishPostJudgement(s *State, id string, v BatchVerdicts, now time.Time) {
	i := slices.IndexFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == id && j.Status == PostJudgeRunning })
	if i < 0 {
		return
	}
	j := &s.PostJudgements[i]
	j.Verdicts, j.Finished = v, now
	switch {
	case j.Request.goalChecked() && j.GoalRevision != s.EffectiveGoal().Revision:
		j.Status, j.Code = PostJudgeFailed, JudgedStale
	case v.Code != "":
		j.Status, j.Code = PostJudgeFailed, v.Code
	default:
		j.Status = PostJudgeDone
		StoreVerdicts(s, j.Request, v, now)
	}
}

// UndeliveredPostJudgements are the finished judgements the agent has not
// been told about, oldest first.
func UndeliveredPostJudgements(s State) []PostJudgement {
	var out []PostJudgement
	for _, j := range s.PostJudgements {
		if !j.Delivered && (j.Status == PostJudgeDone || j.Status == PostJudgeFailed) {
			out = append(out, j)
		}
	}
	return out
}

// MarkPostJudgementDelivered records that a finished judgement was told,
// and drops what it held of the call's content (what the judge was shown,
// the agent's reasoning, the rules' text, the model's reasons): only its outcome stays.
func MarkPostJudgementDelivered(s *State, id string) {
	for i := range s.PostJudgements {
		j := &s.PostJudgements[i]
		if j.ID != id {
			continue
		}
		j.Delivered = true
		j.Reuse = nil
		j.Request.Action, j.Request.Goal = "", ""
		j.Request.Reasoning, j.Request.Plan, j.Request.FirstMessage = "", nil, ""
		for k := range j.Request.Items {
			j.Request.Items[k].Criterion = ""
		}
		for k := range j.Rules {
			j.Rules[k].Text = ""
		}
		for k := range j.Verdicts.Items {
			j.Verdicts.Items[k].Reason = ""
		}
		if j.Verdicts.Goal != nil {
			j.Verdicts.Goal.Reason = ""
			j.Verdicts.Goal.Observation, j.Verdicts.Goal.Thought = "", ""
		}
	}
}

// RunPostJudgements is the detached runner's whole job: it claims the
// session's queued judgements one at a time, judges each under
// PostJudgeBudget (a cached answer for the same action and constraint set
// is reused), and records the answer, until none is left. judge is
// JudgeBatch with the helper client; a seam for tests.
func RunPostJudgements(ctx context.Context, scope Scope, judge func(context.Context, State, BatchRequest) BatchVerdicts) error {
	for ctx.Err() == nil {
		// A session whose state is gone (removed with its home: Load gives
		// a fresh, empty state) ends the run before its lock is taken: the
		// child never writes into a session that is no longer there. An
		// unrecorded session stores no creation time, only its judgements
		// and the runner mark, so "gone" is a state holding none of them. A
		// session that exists goes on to the claim, which also clears the
		// runner mark when nothing is queued.
		if cur, err := Load(scope); err != nil || cur.CreatedAt.IsZero() && len(cur.PostJudgements) == 0 && cur.PostJudgeRunner.IsZero() {
			return err
		}
		var (
			job  PostJudgement
			snap State
			ok   bool
		)
		if _, err := Update(scope, func(s *State) error {
			job, ok = ClaimPostJudgement(s, time.Now().UTC())
			snap = *s
			return nil
		}); err != nil {
			return err
		}
		if !ok {
			return nil
		}
		v, cached := CachedVerdicts(snap, job.Request)
		if !cached && (job.Reuse == nil || len(job.Request.Items) != 0 || job.Request.goalChecked()) {
			jctx, cancel := context.WithTimeout(ctx, PostJudgeBudget)
			v = JudgeInBatches(jctx, snap, job.Request, judge)
			cancel()
		}
		var reuseFinding Finding
		var reuseEligibility Eligibility
		if job.Reuse != nil {
			reuseFinding, reuseEligibility = evaluatePostReuse(ctx, scope, snap, *job.Reuse)
		}
		var done PostJudgement
		if _, err := Update(scope, func(s *State) error {
			FinishPostJudgement(s, job.ID, v, time.Now().UTC())
			if i := slices.IndexFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == job.ID }); i >= 0 {
				if job.Reuse != nil && s.PostJudgements[i].Status == PostJudgeDone {
					attempt := Attempt{ID: job.ID, Fingerprint: job.Fingerprint}
					finding := RecordJudgedAdvisory(s, reuseFinding, reuseEligibility, attempt, time.Now().UTC())
					s.PostJudgements[i].Reuse = nil
					s.PostJudgements[i].ReuseFinding = &finding
				}
				done = s.PostJudgements[i]
			}
			return nil
		}); err != nil {
			return err
		}
		traceJudgement(scope, done)
	}
	return ctx.Err()
}

// traceJudgement records a finished post-call judgement for the timeline:
// its outcome (done or failed), the goal's result, how many rules broke, and
// the code of one that got no answer. Content-free.
func traceJudgement(scope Scope, j PostJudgement) {
	if j.ID == "" {
		return
	}
	goal, broke := "", 0
	type ruleResult struct {
		UID    string `json:"rule_uid"`
		Result string `json:"result"`
	}
	var rules []ruleResult
	if j.Verdicts.Goal != nil {
		goal = j.Verdicts.Goal.Result
	}
	for _, iv := range j.Verdicts.Items {
		rules = append(rules, ruleResult{UID: iv.ID, Result: iv.Result})
		if iv.Result == TextBreaks {
			broke++
		}
	}
	trace.Emit(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, Stage: trace.StageGoalJudgement, Outcome: j.Status,
		Detail: map[string]any{"tool_use_id": j.ID, "goal": goal, "rules_broken": broke, "rules": rules, "window_uncertain": j.WindowUncertain, "code": j.Code}})
}

// JudgeInBatches judges every item of req, MaxBatchItems at a time (the
// goal rides with the first batch), so no judged rule is left out. A batch
// that gets no answer leaves its items unsure with its code; the merged
// answer carries the first such code only when no batch was answered.
func JudgeInBatches(ctx context.Context, s State, req BatchRequest, judge func(context.Context, State, BatchRequest) BatchVerdicts) BatchVerdicts {
	out := BatchVerdicts{Items: []ItemVerdict{}}
	answered, code := false, ""
	first := true
	for start := 0; first || start < len(req.Items); first = false {
		limit := MaxBatchItems
		part := req
		if !first {
			part.Goal = ""
		} else if req.goalChecked() {
			limit--
		}
		end := min(len(req.Items), start+limit)
		part.Items = req.Items[start:end]
		start = end
		if len(part.Items) == 0 && !part.goalChecked() {
			continue
		}
		v := judge(ctx, s, part)
		if v.Code == "" {
			answered = true
		} else if code == "" {
			code = v.Code
		}
		out.Items = append(out.Items, v.Items...)
		if v.Goal != nil {
			out.Goal = v.Goal
		}
	}
	if !answered {
		out.Code = code
	}
	return out
}
