package constraints

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// MaxBatchItems bounds the items one model call carries, the goal
// included: eight overflowed the model's context. A judgement with more is
// split into several calls (JudgeInBatches), never capped.
const MaxBatchItems = 6

// unsureVerdicts is every item of req unsure, with code.
func unsureVerdicts(req BatchRequest, code string) BatchVerdicts {
	out := BatchVerdicts{Items: []ItemVerdict{}, Code: code}
	for _, it := range req.Items {
		out.Items = append(out.Items, ItemVerdict{ID: it.ID, Result: TextUnsure})
	}
	if req.goalChecked() {
		out.Goal = &ItemVerdict{ID: GoalItemID, Result: TextUnsure}
	}
	return out
}

// GoalItemID is the batch item that checks the call against the goal.
const GoalItemID = "goal"

// MaxCachedVerdicts bounds the verdict cache a session keeps.
const MaxCachedVerdicts = 64

// maxBatchActionBytes caps the action summary put to the judge.
const maxBatchActionBytes = 6 << 10

// MaxReasoningBytes caps the agent's own words put to the judge with a call:
// the last of what it wrote before the call, as that is what the call
// follows from.
const MaxReasoningBytes = 2000

// MaxFirstPromptBytes caps the developer's first prompt put to the judge.
const MaxFirstPromptBytes = 2000

// MaxPlanTasks and MaxPlanTaskBytes bound the agent's task list put to the
// judge and shown to the developer.
const (
	MaxPlanTasks     = 12
	MaxPlanTaskBytes = 200
)

// BatchItem is one judged constraint put to the model: its id and its
// criterion (the rule's text or a corrected wording).
type BatchItem struct {
	ID        string
	Criterion string
}

// BatchRequest is one call's judgement: the action summary (tool, target,
// redacted and capped diff or command), the judged constraints that apply,
// the goal (checked on changing calls only), and the action's fingerprint
// the answer is cached under.
type BatchRequest struct {
	Action string
	// Reasoning is what the agent wrote just before the call, redacted and
	// capped (MaxReasoningBytes), and Plan is the agent's own task list. The
	// judge reads both as the agent's words, to see what the call is for;
	// they are dropped from the prompt when it is over its budget, and from
	// the stored judgement once its verdict is delivered.
	Reasoning string
	Plan      []string
	// FirstMessage is the developer's first prompt of the session (redacted,
	// capped at MaxFirstPromptBytes): shown to the judge as a block of its
	// own, never merged into the goal.
	FirstMessage string
	Items        []BatchItem
	Goal         string
	Changing     bool
	Fingerprint  string
}

// ItemVerdict is one item's answer: ok, breaks or unsure, with one
// sentence of reason.
type ItemVerdict struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
	// Observation and Thought are the goal verdict's account of what the
	// action does and how that bears on the goal.
	Observation string `json:"observation,omitempty"`
	Thought     string `json:"thought,omitempty"`
}

// BatchVerdicts are a batch's answers: per constraint, the goal's (nil when
// no goal was checked), and a reason code when the model gave none.
type BatchVerdicts struct {
	Items []ItemVerdict `json:"items"`
	Goal  *ItemVerdict  `json:"goal,omitempty"`
	Code  string        `json:"code,omitempty"`
}

// CachedVerdict is one cached batch answer.
type CachedVerdict struct {
	Key    string        `json:"key"`
	At     time.Time     `json:"at"`
	Answer BatchVerdicts `json:"answer"`
}

func (r BatchRequest) goalChecked() bool { return r.Changing && strings.TrimSpace(r.Goal) != "" }

// JudgeBatch makes one model call for the judged constraints of req and the
// goal, asking for a short verdict per item, within ctx's deadline (the
// post-call runner's PostJudgeBudget). With nothing to judge it makes no
// call. It never errors: no helper, a timeout or a missing item is unsure
// with a code.
func JudgeBatch(ctx context.Context, cl *lms.Client, s State, req BatchRequest) BatchVerdicts {
	items := make([]lms.JudgeItem, 0, len(req.Items)+1)
	for _, it := range req.Items {
		items = append(items, lms.JudgeItem{ID: it.ID, Criterion: it.Criterion})
	}
	if req.goalChecked() {
		items = append(items, lms.JudgeItem{ID: GoalItemID, Criterion: lms.GoalCriterionPrefix + strings.TrimSpace(req.Goal)})
	}
	out := BatchVerdicts{Items: []ItemVerdict{}}
	if len(items) == 0 {
		return out
	}
	unsure := func(code string) BatchVerdicts { return unsureVerdicts(req, code) }
	if cl == nil {
		return unsure(JudgedNoHelper)
	}
	action := req.Action
	if len(action) > maxBatchActionBytes {
		action = strings.ToValidUTF8(action[:maxBatchActionBytes], "")
	}
	res, err := cl.Do(ctx, LMSSession(s), lms.OpJudge, lms.JudgePayload{Family: lms.FamilyBatch, Hunk: action, Items: items,
		Reasoning: req.reasoning(), Plan: req.plan(), FirstMessage: req.firstMessage()})
	if err != nil {
		return unsure(judgeErrorCode(err))
	}
	var jr lms.JudgeResult
	if err := res.Decode(&jr); err != nil {
		return unsure(JudgedUnparseable)
	}
	answer := map[string]lms.JudgeItemResult{}
	for _, r := range jr.Items {
		answer[r.ID] = r
	}
	verdict := func(id string) ItemVerdict {
		r, ok := answer[id]
		if !ok {
			return ItemVerdict{ID: id, Result: TextUnsure}
		}
		switch r.Verdict {
		case "FAIL":
			return ItemVerdict{ID: id, Result: TextBreaks, Reason: r.Reason}
		case "PASS":
			return ItemVerdict{ID: id, Result: TextOK, Reason: r.Reason}
		}
		return ItemVerdict{ID: id, Result: TextUnsure, Reason: r.Reason}
	}
	for _, it := range req.Items {
		out.Items = append(out.Items, verdict(it.ID))
	}
	if req.goalChecked() {
		g := verdict(GoalItemID)
		g.Observation, g.Thought = jr.Observation, jr.Thought
		out.Goal = &g
	}
	return out
}

// reasoning and plan are what the judge is shown of the agent's own words;
// only a goal check uses them.
func (r BatchRequest) reasoning() string {
	if !r.goalChecked() {
		return ""
	}
	return r.Reasoning
}

func (r BatchRequest) firstMessage() string {
	if !r.goalChecked() {
		return ""
	}
	return r.FirstMessage
}

func (r BatchRequest) plan() []string {
	if !r.goalChecked() {
		return nil
	}
	return r.Plan
}

// verdictKey is the cache key: the action's fingerprint and the hash of the
// constraint set (each item's id and criterion, the goal and whether the
// call changes anything).
func verdictKey(tool string, selection lms.Selection, req BatchRequest) string {
	parts := make([]string, 0, len(req.Items))
	for _, it := range req.Items {
		parts = append(parts, it.ID+"\x00"+it.Criterion)
	}
	slices.Sort(parts)
	h := sha256.New()
	h.Write([]byte(selection.Identity()))
	h.Write([]byte{0})
	h.Write([]byte(lms.RuleJudgeIdentity(tool)))
	h.Write([]byte{0})
	h.Write([]byte(req.Fingerprint))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(parts, "\x01")))
	h.Write([]byte{0})
	if req.goalChecked() {
		h.Write([]byte(req.Goal))
		// What the judge was shown of the agent's words: the same action
		// with an explanation is judged again, not answered from the cache.
		h.Write([]byte{0})
		h.Write([]byte(req.reasoning()))
		h.Write([]byte{0})
		h.Write([]byte(strings.Join(req.plan(), "\x01")))
		h.Write([]byte{0})
		h.Write([]byte(req.firstMessage()))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CachedVerdicts returns the cached answer for the same action and the same
// constraint set.
func CachedVerdicts(s State, req BatchRequest) (BatchVerdicts, bool) {
	if req.Fingerprint == "" {
		return BatchVerdicts{}, false
	}
	key := verdictKey(s.Tool, s.Selection, req)
	for _, c := range s.Verdicts {
		if c.Key == key {
			return c.Answer, true
		}
	}
	return BatchVerdicts{}, false
}

// StoreVerdicts caches an answer the model gave. A batch that got no answer
// (no helper, a timeout) is not cached, so the next call may get one.
func StoreVerdicts(s *State, req BatchRequest, v BatchVerdicts, now time.Time) {
	if req.Fingerprint == "" || v.Code != "" {
		return
	}
	key := verdictKey(s.Tool, s.Selection, req)
	s.Verdicts = slices.DeleteFunc(s.Verdicts, func(c CachedVerdict) bool { return c.Key == key })
	s.Verdicts = append(s.Verdicts, CachedVerdict{Key: key, At: now, Answer: v})
	if n := len(s.Verdicts); n > MaxCachedVerdicts {
		s.Verdicts = slices.Clone(s.Verdicts[n-MaxCachedVerdicts:])
	}
}
