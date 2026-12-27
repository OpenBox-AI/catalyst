package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Pending-extraction bounds: at most this many redacted prompts and bytes
// wait for the helper, so a long outage never grows the file or the request
// without bound. Overflow is never silent: the oldest prompts that no longer
// fit are dropped and the session records a history gap, which session show
// and the re-told context name until the developer reviews the goal.
const (
	MaxPendingPrompts = 8
	MaxPendingBytes   = 32 << 10
)

// GapPendingLimit is the HistoryGap reason for an overflowed pending bound.
const GapPendingLimit = "pending_context_limit"

// WaitAppliedBound is the longest WaitApplied waits for a pending extraction
// before its caller proceeds against the last applied constraints.
const WaitAppliedBound = 3 * time.Second

// Bounds on what one extraction result may add. The helper already caps its
// lists; these hold even for a helper that does not. MaxGoalRunes and
// MaxConstraintRunes are also the longest goal and constraint the developer
// may type: the CLI refuses longer ones instead of cutting them.
const (
	maxNewPerResult    = 64
	MaxConstraintRunes = 4096
	MaxGoalRunes       = 4096
	maxListItems       = 64
)

// errStale is ApplyExtraction's "not current" answer inside Update: nothing
// is written.
var errStale = errors.New("constraints: extraction is not for the current revision")

// QueuePrompt records one (already redacted) prompt for extraction: the
// prompt revision moves on and the prompt joins the pending list. It returns
// the revision the extraction child must be started for. The run the prompt
// opens is StartRun's.
func QueuePrompt(scope Scope, prompt string) (int, error) {
	s, err := Update(scope, func(s *State) error {
		queuePrompt(s, prompt)
		return nil
	})
	if err != nil {
		return 0, err
	}
	traceQueuedPrompt(s)
	return s.PromptRevision, nil
}

func queuePrompt(s *State, prompt string) {
	s.PromptRevision++
	if s.FirstPrompt == "" && s.PromptRevision == 1 {
		s.FirstPrompt = truncateBytes(strings.TrimSpace(prompt), MaxFirstPromptBytes)
	}
	s.Selection = lms.ResolveChecker(context.Background(), s.Tool)
	p := s.PendingExtraction
	if p == nil {
		p = &Pending{}
	}
	var dropped bool
	ids := p.promptIDs()
	p.Prompts, dropped = capPrompts(append(p.Prompts, prompt))
	p.EarlierIDs = ids[len(ids)-(len(p.Prompts)-1):]
	if dropped {
		s.HistoryGap = GapPendingLimit
	}
	p.DefaultModel = lms.ResolveDefault(context.Background())
	p.ToRevision = s.PromptRevision
	// The new prompt's extraction has not failed: an error of an earlier
	// one would make drift check against the earlier goal meanwhile.
	p.LastError = ""
	p.Retries, p.RetryAfter = 0, time.Time{}
	p.QueuedAt = nowFn().UTC().Round(0)
	// The id names the newest prompt; the caller that knows it sets it, so
	// an earlier prompt's id never stands in for this one.
	p.PromptID = ""
	s.PendingExtraction = p
}

func traceQueuedPrompt(s State) {
	lmstrace.Emit(trace.Record{Provider: s.Tool, SessionID: s.SessionID, Stage: "lms.goal.queued", Outcome: "pending",
		Summary: fmt.Sprintf("revision=%d prompts=%d", s.PromptRevision, len(s.PendingExtraction.Prompts)),
		Detail:  map[string]any{"revision": s.PromptRevision, "prompts": s.PendingExtraction.Prompts}})
}

// capPrompts drops the oldest prompts until both bounds hold and reports
// whether anything was lost. The newest prompt always stays; one prompt
// larger than the byte bound alone keeps its first MaxPendingBytes (cut on
// a rune boundary), which also counts as a loss.
func capPrompts(ps []string) ([]string, bool) {
	dropped := false
	if last := ps[len(ps)-1]; len(last) > MaxPendingBytes {
		ps[len(ps)-1] = truncateBytes(last, MaxPendingBytes)
		dropped = true
	}
	total := 0
	for _, p := range ps {
		total += len(p)
	}
	for len(ps) > 1 && (len(ps) > MaxPendingPrompts || total > MaxPendingBytes) {
		total -= len(ps[0])
		ps = ps[1:]
		dropped = true
	}
	return append([]string(nil), ps...), dropped
}

// truncateBytes cuts s to at most n bytes without splitting a rune.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Extractor is the one helper call extraction needs; *lms.Client is one.
type Extractor interface {
	Extract(ctx context.Context, sess lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error)
}

// LMSSession is the identity a helper request about s carries: its scope,
// with the checkout as a key, and the revisions the request is asked at.
func LMSSession(s State) lms.Session {
	return lms.Session{
		Selection: s.Selection, Provider: s.Tool, AgentID: s.AgentID, CheckoutKey: lms.CheckoutKey(s.ProjectRoot), SessionID: s.SessionID,
		PromptRevision: s.PromptRevision, GoalRevision: s.EffectiveGoal().Revision,
	}
}

// TurnSelection pins model-backed work on a saved revision that predates
// inference settings, or a session created by a manual goal or rule.
func TurnSelection(ctx context.Context, scope Scope, s State) lms.Selection {
	if s.Selection != (lms.Selection{}) {
		return s.Selection
	}
	selected := lms.ResolveChecker(ctx, scope.Provider)
	current, err := UpdateCtx(ctx, scope, func(st *State) error {
		if st.PromptRevision == s.PromptRevision && st.Selection == (lms.Selection{}) {
			st.Selection = selected
		}
		return nil
	})
	if err == nil && current.PromptRevision == s.PromptRevision {
		return current.Selection
	}
	return selected
}

// RunExtraction is the detached child's whole job for one revision. If a
// newer prompt already owns the pending work it returns at once (that
// prompt's child will run). Otherwise it sends the current goal and every
// pending prompt and applies the answer only if the revision is still
// current. A failure keeps the pending prompts, records the reason, and is
// returned; the next prompt retries with everything accumulated.
func RunExtraction(ctx context.Context, x Extractor, scope Scope, rev int) error {
	tool, sid := scope.Provider, scope.SessionID
	s, err := Load(scope)
	if err != nil {
		return err
	}
	if s.PendingExtraction == nil || s.PendingExtraction.ToRevision != rev || s.PromptRevision != rev {
		lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: goalResultStage, Outcome: "skipped",
			Summary: fmt.Sprintf("revision=%d no longer owns pending extraction", rev)})
		return nil
	}
	payload := lms.ExtractPayload{
		Schema:   lms.SchemaSessionGoal,
		Revision: rev,
		Prompts:  append([]string(nil), s.PendingExtraction.Prompts...),
	}
	payload.CurrentGoal = s.Extracted.modelContext()
	payload.AcceptedMemory = s.Accepted.modelContext()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, lms.ExtractionLimit)
		defer cancel()
	}
	sess := LMSSession(s)
	sess.Selection = s.PendingExtraction.DefaultModel
	if sess.Selection == (lms.Selection{}) {
		sess.Selection = lms.ResolveDefault(ctx)
	}
	sess.PromptRevision = rev
	res, err := x.Extract(ctx, sess, payload)
	// The answer read every pending prompt. When one of them was not the
	// developer's, only what the others say may count, so they are read again.
	if dropDelivered(ctx, x, scope) {
		return RunExtraction(ctx, x, scope, rev)
	}
	if err != nil {
		recordError(scope, rev, errorCode(err))
		lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: goalResultStage, Outcome: "error",
			Summary: fmt.Sprintf("revision=%d %s", rev, errorCode(err)), Err: err.Error()})
		return err
	}
	asked := s.Extracted.Goal
	if !applyExtraction(scope, rev, res, &asked) {
		if cur, _ := Load(scope); cur.PromptRevision == rev && cur.PendingExtraction != nil {
			recordError(scope, rev, lms.CodeUnparseable)
			return fmt.Errorf("constraints: extraction result for revision %d rejected (op %q, revision %d)", rev, res.Op, res.Revision)
		}
	}
	return nil
}

// errorCode is the short reason kept in last_error: the helper's code, the
// unavailability code, or "error".
func errorCode(err error) string {
	var le *lms.Error
	if errors.As(err, &le) && le.Code != "" {
		return le.Code
	}
	if u, ok := lms.AsUnavailable(err); ok {
		return u.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return lms.CodeTimeout
	}
	return "error"
}

// recordError notes why the extraction for rev failed, if rev still owns
// the pending work.
// CodeExtractionNotStarted is the extraction error when the detached
// extraction child could not be started.
const CodeExtractionNotStarted = "extraction_not_started"

// RecordExtractionNotStarted records that the extraction for rev never
// started, so nothing waits for it and the developer is told on the next
// prompt; that prompt's child sends this prompt along again.
func RecordExtractionNotStarted(scope Scope, rev int) {
	recordError(scope, rev, CodeExtractionNotStarted)
}

func recordError(scope Scope, rev int, code string) {
	_, err := Update(scope, func(s *State) error {
		if s.PendingExtraction == nil || s.PendingExtraction.ToRevision != rev {
			return errStale
		}
		s.PendingExtraction.LastError = code
		if n := s.PendingExtraction.Retries; n < len(extractionRetryDelays) {
			s.PendingExtraction.RetryAfter = nowFn().UTC().Add(extractionRetryDelays[n])
		}
		recordIntentExtraction(s, rev, IntentUnavailable)
		return nil
	})
	if err != nil && !errors.Is(err, errStale) {
		logf("record extraction error: %v", err)
	}
}

// ApplyExtraction applies r under the session lock if, and only if, rev is
// still the session's prompt revision and r answers rev. preserve changes
// nothing; refine updates the goal text and appends new constraints; replace
// sets a new goal and appends; complete marks the goal complete. The goal is
// the latest statement of intent, so a goal the developer set is refined or
// replaced like any other. released[] marks extracted constraints released
// and never one the developer added (Source == cli). Goal.Revision moves on
// any change, and the pending extraction is cleared.
func ApplyExtraction(scope Scope, rev int, r lms.ExtractResult) bool {
	return applyExtraction(scope, rev, r, nil)
}

// applyExtraction is ApplyExtraction for a request built against the goal
// asked (nil: not known). A goal the developer set or released after that
// request was built is a later statement than the prompts it read: it stays,
// and only the prompts' constraint changes apply.
func applyExtraction(scope Scope, rev int, r lms.ExtractResult, asked *Goal) (applied bool) {
	tool, sid := scope.Provider, scope.SessionID
	var before, after any
	var goalAfter, prompt, promptID string
	var goalChanged bool
	var dropped int
	reason := "invalid_result"
	defer func() {
		outcome := "rejected"
		if applied {
			outcome = "applied"
		}
		summary := fmt.Sprintf("revision=%d op=%s %s", rev, r.Op, reason)
		lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: goalResultStage, Outcome: outcome,
			Summary: summary,
			Detail: map[string]any{"revision": rev, "result": r, "before": before, "after": after, "reason": reason,
				"dropped_shapeless": dropped}})
		if applied && goalChanged {
			traceGoalChange(scope, rev, r.Op, reason, goalAfter, prompt, promptID)
		}
	}()
	if r.Revision != rev || !knownGoalOp(r.Op) || !extractionFits(r) {
		logf("extraction for revision %d rejected: op %q, revision %d", rev, r.Op, r.Revision)
		return false
	}
	_, err := Update(scope, func(s *State) error {
		if s.PromptRevision != rev || s.PendingExtraction == nil || s.PendingExtraction.ToRevision != rev {
			reason = "stale_revision"
			return errStale
		}
		prev := s.Extracted.Goal.Revision
		if lmstrace.Enabled() {
			before = goalTraceState(*s)
		}
		if !mergedExtractionFits(*s, r) {
			return fmt.Errorf("extraction would exceed stored list bounds")
		}
		reason = "current_revision"
		if asked != nil && s.Extracted.Goal.Source != SourceExtracted && goalFingerprint(s.Extracted.Goal) != goalFingerprint(*asked) {
			reason = "developer_goal_kept"
			r = rulesOnly(r)
		}
		s.ExtractionUncertainties = mergeList(nil, r.Uncertainties)
		proposed, n := dropShapeless(r.NewConstraints)
		split, m := dropShapeless(SplitRestrictions(proposed))
		rules, unclear := standaloneRules(split)
		dropped = n + m + len(split) - len(rules)
		r.NewConstraints = StatedRestrictions(s.PendingExtraction.Prompts, rules)
		s.ExtractionUncertainties = mergeList(s.ExtractionUncertainties, StatedRestrictions(s.PendingExtraction.Prompts, unclear))
		goalBefore := goalShown(s.Extracted.Goal)
		applyOp(s, r)
		OnGoalOp(s, r.Op, prev)
		goalAfter = s.Extracted.Goal.Text
		// The first prompt is tied to a goal only when this extraction read it:
		// the pending prompts are the newest ones, so they reach back to prompt
		// revision 1 exactly when there are as many as the revision. A first
		// prompt that yielded no goal is never tied to a later prompt's goal.
		readsFirstPrompt := len(s.PendingExtraction.Prompts) == rev
		if s.FirstGoal == "" && readsFirstPrompt && s.FirstPrompt != "" && s.Extracted.Goal.Text != "" && s.Extracted.Goal.Source == SourceExtracted {
			s.FirstGoal = goalFingerprint(s.Extracted.Goal)
		}
		goalChanged = goalShown(s.Extracted.Goal) != goalBefore
		if ps := s.PendingExtraction.Prompts; len(ps) > 0 {
			prompt = ps[len(ps)-1]
		}
		promptID = s.PendingExtraction.PromptID
		s.PendingExtraction = nil
		recordIntentExtraction(s, rev, IntentApplied)
		if lmstrace.Enabled() {
			after = goalTraceState(*s)
		}
		return nil
	})
	switch {
	case err == nil:
		return true
	case errors.Is(err, errStale):
		return false
	default:
		reason = "state_write_failed"
		logf("apply extraction: %v", err)
		return false
	}
}

// Extraction trace stages: goalResultStage is every result's diagnostic
// record (the opt-in model journal); goalChangeStage is the timeline row of
// a result that changed the goal (the local trace, always on).
const (
	goalResultStage = "lms.goal.result"
	goalChangeStage = "lms.goal.apply"
)

// goalShown is what a goal row reports a change of: the goal's text and the
// area it covers. A change to the constraints alone is not a goal change.
func goalShown(g Goal) string { return fmt.Sprintf("%q|%q", g.Text, g.AreaPaths) }

// traceGoalChange puts a goal change on the session's timeline: the
// revision, op and why, and the goal the session now has, in the summary
// only while content capture keeps text; the goal and the newest prompt the
// change came from are in the detail, kept by size only while it does not.
// The activity record names that prompt's native turn id, when known, as
// its turn correlation and prompt_id label: an id, never content.
func traceGoalChange(scope Scope, rev int, op, reason, goal, prompt, promptID string) {
	summary := fmt.Sprintf("revision=%d op=%s %s", rev, op, reason)
	if goal != "" && trace.ContentKept() {
		summary += " goal=" + quotedWithin(goal, maxSummaryGoalBytes)
	}
	lmstrace.Timeline(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, Stage: goalChangeStage, Outcome: "applied", Summary: summary,
		Detail: map[string]any{"revision": rev, "op": op, "reason": reason, "goal": trace.Body(goal), "prompt": trace.Body(prompt)}})
	if scope.Validate() != nil {
		return
	}
	capture, err := devconfig.ResolveContentCaptureFor(scope.Provider)
	content := map[string]trace.ContentField{
		"goal":   trace.CaptureField(goal, true, capture && err == nil),
		"prompt": trace.CaptureField(prompt, true, capture && err == nil),
	}
	r := trace.ActivityRecord("goal", "inference", time.Time{})
	r.Provider, r.SessionID, r.SessionRef = scope.Provider, scope.SessionID, "sref1_"+scope.Key()
	r.Stage, r.Outcome = "activity.goal", "applied"
	if promptID != "" && len(promptID) <= 512 && !strings.ContainsAny(promptID, "\x00\r\n") {
		r.Correlation = &trace.Correlation{TurnID: promptID}
		r.Activity.Labels = map[string]string{trace.LabelPromptID: promptID}
	}
	r.Activity.Content = map[string]trace.ContentAvailability{}
	for name, field := range content {
		r.Activity.Content[name] = field.Availability()
	}
	r.Detail = map[string]any{"revision": rev, "operation": op, "content": content}
	trace.Emit(r)
}

// quotedWithin is s as a JSON string of at most n bytes: s is cut, on a
// rune boundary, until its quoted form fits, so escaping never pushes it
// past n.
func quotedWithin(s string, n int) string {
	for {
		q, err := json.Marshal(s)
		if err != nil {
			return `""`
		}
		if len(q) <= n || s == "" {
			return string(q)
		}
		// Each byte cut from s shortens its quoted form by at least one;
		// heavy escaping can need more than that, so cut at least half.
		s = truncateBytes(s, max(len(s)-(len(q)-n), len(s)/2))
	}
}

// maxSummaryGoalBytes bounds the quoted goal a goal row's summary carries,
// so it fits whole in the summary bound (lmstrace.MaxSummaryBytes).
const maxSummaryGoalBytes = 300

// bareCueWords are the restriction words alone; as a whole rule they say
// nothing about what is restricted. The list is closed on purpose: no
// substring or polarity reading.
var bareCueWords = []string{"do not", "don't", "never", "only", "must not", "without", "avoid", "no"}

// shapeless reports a proposed rule with no content: empty once cleaned,
// or, trimmed of punctuation and lowercased, exactly one bare cue word.
func shapeless(text string) bool {
	t := strings.TrimFunc(cleanText(text, MaxConstraintRunes), func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
	t = strings.ToLower(strings.ReplaceAll(t, "\u2019", "'"))
	return t == "" || slices.Contains(bareCueWords, t)
}

// dropShapeless is proposed without its shapeless rules, and how many went.
func dropShapeless(proposed []string) ([]string, int) {
	var out []string
	for _, c := range proposed {
		if !shapeless(c) {
			out = append(out, c)
		}
	}
	return out, len(proposed) - len(out)
}

// rulesOnly is r without its goal: a refine that only adds and releases
// constraints. A completion adds none (applyOp), so it only releases.
func rulesOnly(r lms.ExtractResult) lms.ExtractResult {
	if r.Op == lms.GoalComplete {
		r.NewConstraints = nil
	}
	r.Op, r.Goal, r.NonGoals, r.Requirements, r.AreaPaths = lms.GoalRefine, "", nil, nil, nil
	return r
}

// Bounds are checked before any state is changed. Never enforce a truncated list.
func extractionFits(r lms.ExtractResult) bool {
	if len(r.Goal) > 4096 {
		return false
	}
	for _, list := range [][]string{r.NewConstraints, r.Released, r.NonGoals, r.Requirements, r.AreaPaths, r.Uncertainties} {
		if len(list) > maxListItems {
			return false
		}
		for _, item := range list {
			if len(item) > 4096 {
				return false
			}
		}
	}
	return true
}

func mergedExtractionFits(s State, r lms.ExtractResult) bool {
	if r.Op != lms.GoalRefine {
		return true
	}
	for _, pair := range [][2][]string{{s.Extracted.Goal.NonGoals, r.NonGoals}, {s.Extracted.Goal.Requirements, r.Requirements}, {s.Extracted.Goal.AreaPaths, r.AreaPaths}} {
		seen := map[string]bool{}
		for _, items := range pair {
			for _, item := range items {
				seen[strings.ToLower(strings.TrimSpace(item))] = true
			}
		}
		if len(seen) > maxListItems {
			return false
		}
	}
	return true
}

func goalTraceState(s State) any {
	// Deep-copy while holding the state lock, before mutation of its slices.
	return lmstrace.SafeDetail(map[string]any{"accepted": s.Accepted, "extracted": s.Extracted, "prompt_revision": s.PromptRevision})
}

func knownGoalOp(op string) bool {
	switch op {
	case lms.GoalPreserve, lms.GoalRefine, lms.GoalReplace, lms.GoalComplete:
		return true
	}
	return false
}

func applyOp(s *State, r lms.ExtractResult) {
	if r.Op == lms.GoalPreserve {
		return
	}
	before, goalBefore := fingerprint(s.Extracted), goalFingerprint(s.Extracted.Goal)
	next := s.MemoryRevision() + 1
	goal := cleanText(r.Goal, MaxGoalRunes)
	// A released goal comes back only with a prompt that states a task.
	released := s.Extracted.Goal.Status == GoalReleased
	switch r.Op {
	case lms.GoalRefine:
		if goal == "" && (released || s.Extracted.Goal.Text != "" && len(r.NonGoals)+len(r.Requirements)+len(r.AreaPaths) == 0) {
			break // rule-only update of an existing goal, including a completed one
		}
		if goal != "" {
			s.Extracted.Goal.Text = goal
			s.Extracted.Goal.Source = SourceExtracted
		}
		s.Extracted.Goal.Status = GoalActive
		s.Extracted.Goal.NonGoals = mergeList(s.Extracted.Goal.NonGoals, r.NonGoals)
		s.Extracted.Goal.Requirements = mergeList(s.Extracted.Goal.Requirements, r.Requirements)
		s.Extracted.Goal.AreaPaths = mergeList(s.Extracted.Goal.AreaPaths, r.AreaPaths)
	case lms.GoalReplace:
		if goal == "" && released {
			break
		}
		if goal != "" {
			s.Extracted.Goal.Text = goal
			s.Extracted.Goal.Source = SourceExtracted
		}
		s.Extracted.Goal.Status = GoalActive
		s.Extracted.Goal.NonGoals = mergeList(nil, r.NonGoals)
		s.Extracted.Goal.Requirements = mergeList(nil, r.Requirements)
		s.Extracted.Goal.AreaPaths = mergeList(nil, r.AreaPaths)
	case lms.GoalComplete:
		if !released {
			s.Extracted.Goal.Status = GoalComplete
		}
	}
	if r.Op != lms.GoalComplete {
		added := 0
		for _, text := range r.NewConstraints {
			if added == maxNewPerResult {
				break
			}
			text = cleanText(text, MaxConstraintRunes)
			if text == "" || hasActive(*s, text) {
				continue
			}
			c := AddConstraint(s, text, SourceExtracted)
			c.Revision = next
			s.Extracted.Constraints[len(s.Extracted.Constraints)-1] = c
			added++
		}
	}
	for _, id := range r.Released {
		for i := range s.Extracted.Constraints {
			c := &s.Extracted.Constraints[i]
			if c.ID == id {
				c.Released = true
			}
		}
	}
	if fingerprint(s.Extracted) != before {
		s.Extracted.Goal.Revision = next
	}
	if goalFingerprint(s.Extracted.Goal) != goalBefore {
		s.Extracted.Goal.UpdatedAt = nowFn().UTC().Round(0)
	}
}

// FirstMessageForGoal is the developer's first prompt while the session's
// goal is still the one it produced, and "" once the goal was narrowed,
// replaced or set by the developer: the first request is then stale, and a
// step that served it must not read as serving the goal.
func (s State) FirstMessageForGoal() string {
	g := s.EffectiveGoal()
	if s.FirstPrompt == "" || s.FirstGoal == "" || g.Source != SourceExtracted || goalFingerprint(g) != s.FirstGoal {
		return ""
	}
	return s.FirstPrompt
}

// goalFingerprint is what "the goal changed" compares: everything but its
// revision and time.
func goalFingerprint(g Goal) string {
	return fmt.Sprintf("%q|%q|%q|%q|%q|%q", g.Text, g.Source, g.Status, g.NonGoals, g.Requirements, g.AreaPaths)
}

// fingerprint is what "the goal or its constraints changed" compares.
func fingerprint(s Memory) string {
	var b strings.Builder
	b.WriteString(goalFingerprint(s.Goal))
	for _, c := range s.Constraints {
		fmt.Fprintf(&b, "|%s=%q,%s,%t", c.ID, c.Text, c.Source, c.Released)
	}
	return b.String()
}

func active(s State) []Constraint {
	var out []Constraint
	for _, c := range s.AllConstraints() {
		if !c.Released {
			out = append(out, c)
		}
	}
	return out
}

func hasActive(s State, text string) bool {
	for _, c := range s.AllConstraints() {
		if !c.Released && strings.EqualFold(c.Text, text) {
			return true
		}
	}
	return false
}

// mergeList appends the cleaned, non-duplicate items of add to base, bounded.
func mergeList(base, add []string) []string {
	out := append([]string(nil), base...)
	for _, item := range add {
		item = cleanText(item, MaxConstraintRunes)
		if item == "" || len(out) >= maxListItems {
			continue
		}
		dup := false
		for _, have := range out {
			if strings.EqualFold(have, item) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cleanText trims, replaces control, format (bidi overrides and isolates,
// invisible marks) and line or paragraph separator characters with spaces (a
// newline would forge a line in the re-injected block; a bidi override would
// make it read differently than it is stored), neutralises text that imitates
// OpenBox's own markers, and caps the length. Zero-width joiners stay: emoji
// and several scripts need them.
func cleanText(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\u200c' || r == '\u200d':
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Zl, r), unicode.Is(unicode.Zp, r):
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(truncateRunes(neutraliseMarkers(s), maxRunes))
}

// neutraliseMarkers keeps the words of anything that imitates OpenBox's own
// markers but never their form: a bracketed status word loses its brackets,
// a constraint id its hyphen.
func neutraliseMarkers(s string) string {
	s = markerLike.ReplaceAllString(s, "$1")
	return idLike.ReplaceAllString(s, "C\u2011$1")
}

// Quoted is developer-supplied goal or constraint text as OpenBox shows it
// beside its own markers: neutralised, then in double quotes with any quote
// or backslash inside escaped, so where the text ends is never in doubt and
// OpenBox's markers always sit outside it.
func Quoted(s string) string { return strconv.Quote(neutraliseMarkers(s)) }

// Blank reports text that holds nothing once cleaned: only spaces, control
// or invisible format characters.
func Blank(s string) bool { return cleanText(s, 1) == "" }

// markerLike is a status word in square or round brackets, as the
// re-injected block and `openbox session show` mark the goal and each
// constraint; idLike is a constraint id. Stored text keeps their words but
// never their form.
var (
	markerLike = regexp.MustCompile(`(?i)[\[(]\s*(accepted|extracted|complete|not checked yet|proposed|added by you|added|released|set by you|from your prompts)\s*[\])]`)
	idLike     = regexp.MustCompile(`\bC-(\d+)\b`)
)

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// WaitApplied waits, at most WaitAppliedBound (or the context's deadline, if
// sooner), until the session has no pending extraction at or before rev. It
// reports false on timeout, and at once when the extraction for rev has
// already failed (the helper is down: waiting would only add latency). The
// caller then proceeds against the last applied constraints.
func WaitApplied(ctx context.Context, scope Scope, rev int) bool {
	return WaitAppliedFor(ctx, scope, rev, WaitAppliedBound)
}

// WaitAppliedFor waits for the exact revision within the caller's remaining
// time budget. A failed extraction returns promptly: waiting would only add
// latency, and the caller decides how to proceed without it.
func WaitAppliedFor(ctx context.Context, scope Scope, rev int, budget time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		s, err := Load(scope)
		if err != nil {
			return false
		}
		if s.PromptRevision >= rev && s.PendingExtraction == nil {
			return true
		}
		if extractionFailed(s) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}

// extractionFailed reports that the pending extraction for the current
// prompt already failed (the helper is down), or ran past its time limit
// without a result (its process was killed): nothing lands until a retry
// (ClaimExtractionRetry) or the next prompt's extraction succeeds.
func extractionFailed(s State) bool {
	p := s.PendingExtraction
	return p != nil && p.ToRevision == s.PromptRevision &&
		(p.LastError != "" || !p.QueuedAt.IsZero() && nowFn().Sub(p.QueuedAt) > lms.ExtractionLimit+extractionGrace)
}

// extractionGrace is the time a detached extraction may take to start and to
// record its result, beside its own limit.
const extractionGrace = 5 * time.Second

// ExtractionFailed reports that the latest prompt's extraction failed, as
// opposed to one still in flight.
func ExtractionFailed(s State) bool { return extractionFailed(s) }

// extractionRetryDelays is how long after each failure the next automatic
// retry may start; its length is the number of retries.
var extractionRetryDelays = [...]time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// MaxExtractionRetries is how many times a failed extraction is retried
// automatically before only the next prompt retries it.
const MaxExtractionRetries = len(extractionRetryDelays)

// ClaimExtractionRetry starts the next automatic retry of a failed
// extraction when one is due: at most MaxExtractionRetries, each after a
// growing delay. It reports the revision the extraction child must run for.
// The claim holds off another retry for the extraction limit, so two
// hooks never start two children; the child's own failure records when the
// next one is due.
func ClaimExtractionRetry(scope Scope) (int, bool) {
	rev := 0
	_, err := Update(scope, func(s *State) error {
		p := s.PendingExtraction
		now := nowFn().UTC()
		if !extractionFailed(*s) || p.Retries >= MaxExtractionRetries || now.Before(p.RetryAfter) {
			return errStale
		}
		p.Retries++
		p.RetryAfter = now.Add(lms.ExtractionLimit)
		rev = p.ToRevision
		return nil
	})
	if err != nil {
		if !errors.Is(err, errStale) {
			logf("claim an extraction retry: %v", err)
		}
		return 0, false
	}
	return rev, true
}

// maxUnreadRestrictions bounds the stand-in rules taken from unread prompts:
// each is one more judged check on every action.
const maxUnreadRestrictions = 8

// SelectedPlanPreamble opens the quoted plan data a prompt that selects a
// repository plan carries after the developer's own words.
const SelectedPlanPreamble = "The developer selected a repository plan."

// UnreadRestrictions are the restrictions the developer's pending prompts
// state, found without the extraction helper: each sentence carrying a
// restriction cue (restrictionSentences), split into one rule per
// restriction, without those that say nothing alone. They stand in for the prompts' session rules while the
// extraction cannot read them. Quoted plan data is not the developer's
// instruction and is left out. The newest restrictions are kept when there
// are more than the bound.
func UnreadRestrictions(prompts []string) []string {
	var cued []string
	for _, prompt := range prompts {
		words, _, _ := strings.Cut(prompt, "\n\n"+SelectedPlanPreamble)
		cued = append(cued, restrictionSentences(words)...)
	}
	split, _ := dropShapeless(SplitRestrictions(cued))
	out, _ := standaloneRules(split)
	if len(out) > maxUnreadRestrictions {
		out = out[len(out)-maxUnreadRestrictions:]
	}
	return out
}

// SetGoal makes the goal the developer typed the session goal: their words,
// with none of the areas or lists the model inferred, at the next revision.
// It is one more statement of intent: the next prompt's extraction gets it as
// the current goal and may refine or replace it.
func SetGoal(s *State, text string) {
	g := Goal{Text: cleanText(text, MaxGoalRunes), Source: SourceCLI, Status: GoalActive}
	if goalFingerprint(g) != goalFingerprint(s.Extracted.Goal) {
		setDeveloperGoal(s, g, lms.GoalReplace)
		s.Drift.Deferred = nil
	}
	// The developer stated the goal: whatever earlier prompts were lost to
	// the pending bound no longer stands between them and the state.
	s.HistoryGap = ""
}

// ReleaseGoal leaves the session without a goal until a later prompt states
// a task. Constraints are not touched.
func ReleaseGoal(s *State) error {
	if s.Extracted.Goal.Text == "" {
		return errors.New("there is no goal to release")
	}
	setDeveloperGoal(s, Goal{Source: SourceCLI, Status: GoalReleased}, lms.GoalReplace)
	s.Drift.Deferred = nil
	return nil
}

// setDeveloperGoal makes g, stated by the developer, the session goal at the
// next revision, and applies op's effect on drift.
func setDeveloperGoal(s *State, g Goal, op string) {
	prev := s.Extracted.Goal.Revision
	g.Revision = s.MemoryRevision() + 1
	g.UpdatedAt = nowFn().UTC().Round(0)
	s.Extracted.Goal = g
	OnGoalOp(s, op, prev)
}

// AddConstraint appends a constraint with the next id (ids are never
// reused, released ones included) and a fresh UID, at the current goal
// revision.
func AddConstraint(s *State, text, source string) Constraint {
	c := Constraint{
		UID:      NewUID(),
		ID:       "C-" + strconv.Itoa(maxIDNumber(*s)+1),
		Text:     cleanText(text, MaxConstraintRunes),
		Source:   source,
		Revision: s.MemoryRevision(),
	}
	if source == SourceExtracted {
		s.Extracted.Constraints = append(s.Extracted.Constraints, c)
	} else {
		s.Accepted.Constraints = append(s.Accepted.Constraints, c)
	}
	return c
}

// ReleaseConstraint marks constraint id released; it stays in the list so
// its id is never reused.
func ReleaseConstraint(s *State, id string) (Constraint, error) {
	m, i := s.constraint(id)
	if m == nil {
		return Constraint{}, fmt.Errorf("no constraint %s in this session", id)
	}
	if !m.Constraints[i].Released {
		m.Goal.Revision = s.MemoryRevision() + 1
	}
	m.Constraints[i].Released = true
	return m.Constraints[i], nil
}

func maxIDNumber(s State) int {
	n := 0
	for _, c := range s.AllConstraints() {
		if v, err := strconv.Atoi(strings.TrimPrefix(c.ID, "C-")); err == nil && v > n {
			n = v
		}
	}
	return n
}
