package constraints

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Local drift: deterministic signals, evaluated on every mutating tool
// call, that the agent has wandered from the session goal. The first time a
// signal fires under a goal the agent is reminded of the goal and the call
// goes on (RemindDrift); the same signal again asks the developer one
// question. No model is called without a signal. Drift is active whenever a
// goal is present and not complete, whether or not any constraint exists.

// Drift signal kinds. outside_area and file_count depend on the goal (its
// area paths and its task segment); dependency_manifest and test_removed do
// not.
const (
	SignalOutsideArea        = "outside_area"
	SignalFileCount          = "file_count"
	SignalDependencyManifest = "dependency_manifest"
	SignalTestRemoved        = "test_removed"
)

// SignalUnavailable keys a change drift could not check (an unavailable
// result) in reminders and flagged changes; it is not a DriftSignal kind.
const SignalUnavailable = "unavailable"

// SignalGoalJudge is the on-device judge saying a change may not serve the
// session goal. It is not one of EvaluateDrift's path and line signals, but
// it follows the same rule: per directory, like outside_area, its first flag
// under a goal reminds the agent and the same flag again asks.
const SignalGoalJudge = "goal_judge"

// dirKeyed reports whether a signal kind is reminded per directory.
func dirKeyed(kind string) bool { return kind == SignalOutsideArea || kind == SignalGoalJudge }

// SignalReason says, in words, why a signal of kind flags a change.
func SignalReason(sg DriftSignal, area []string) string {
	switch sg.Kind {
	case SignalOutsideArea:
		if len(area) > 0 {
			shown := area[:min(len(area), 3)]
			more := ""
			if len(area) > len(shown) {
				more = fmt.Sprintf(" and %d more", len(area)-len(shown))
			}
			return "is outside the area the goal covers: " + strings.Join(shown, ", ") + more
		}
		return "is outside the area the goal covers"
	case SignalFileCount:
		return "takes this task past the number of files it usually changes"
	case SignalDependencyManifest:
		return "changes a dependency manifest"
	case SignalTestRemoved:
		return "removes or skips a test"
	case SignalUnavailable:
		return "could not be checked against the goal"
	case SignalGoalJudge:
		return "may not serve the session goal, the configured model says"
	case FlagJudgedAllowed:
		return "may break a constraint; the developer let it through"
	case FlagObservedViolation:
		return "breaks a constraint or rule"
	case FlagNotChecked:
		return "was made while a constraint was not checked yet"
	}
	return "looks off the goal"
}

// UnavailableReason says in plain words why a change could not be checked
// against the goal, from a drift result's reason code.
func UnavailableReason(code string) string {
	switch code {
	case ReasonUnsupportedMutation:
		return "OpenBox could not tell which files it writes (a path built at run time, or a program that picks its own files)"
	case "file_budget_unavailable":
		return "OpenBox could not count the files the task has changed"
	case "":
		return "OpenBox could not read it"
	}
	return "OpenBox could not read it (" + code + ")"
}

// ReasonUnsupportedMutation is a drift result's reason code when a change
// has no usable path or content (the capability matrix's unavailable).
const ReasonUnsupportedMutation = "unsupported_mutation"

// DefaultMaxFiles is the threshold for trace-only breadth evidence when the
// developer has not configured a file budget.
const DefaultMaxFiles = 8

// DriftQuestionDeadline bounds the helper's drift op on the hook path.
const DriftQuestionDeadline = 1000 * time.Millisecond

// maxSegmentFiles bounds the files a segment remembers (the state file
// stays small); a segment that large has long since asked file_count.
const maxSegmentFiles = 500

const ReasonFileBudgetUnavailable = "file_budget_unavailable"

// maxReminders and maxFlagged bound the reminders a goal keeps and the
// flagged changes a run keeps; past them the oldest go first.
const (
	maxReminders = 200
	maxFlagged   = 100
)

// DriftConfigName is the per-tool drift settings file,
// <IdentityDirFor(tool)>/drift.json.
const DriftConfigName = "drift.json"

// Drift confirmation scopes. once: the next attempt of the denied action.
// exception: the signal kind (and, for outside_area, its directory) until
// the goal revision changes. task: the signal for the task segment the
// developer just started. held: OpenBox's own pass for the identical retry
// of a call it held once to show the agent a drift reminder (an agent that
// cannot be told anything on a call that goes on); it ends with the run.
const (
	ScopeOnce      = "once"
	ScopeException = "exception"
	ScopeTask      = "task"
	ScopeHeld      = "held"
)

// Drift ack forms.
const (
	DriftAckOnce      = "once"
	DriftAckException = "exception"
	DriftAckTask      = "task"
	DriftAckWrong     = "wrong"
	DriftAckDecline   = "decline"
)

// Drift is the session's drift state.
type Drift struct {
	// Segment numbers the task segment; replace and `ack drift task`
	// start a new one. FilesInSegment are the canonical paths touched in it.
	Segment        int      `json:"segment,omitempty"`
	FilesInSegment []string `json:"files_in_segment,omitempty"`
	CoverageExact  bool     `json:"coverage_exact,omitempty"`
	CoverageGap    bool     `json:"coverage_gap,omitempty"`
	// CarriedReservations are exposures from the predecessor session.
	// Its authoritative attempts keep their original scope and identity.
	CarriedReservations []string            `json:"carried_reservations,omitempty"`
	Confirmations       []DriftConfirmation `json:"confirmations,omitempty"`
	// PendingQuestion mirrors the newest open question for legacy readers.
	PendingQuestion  *DriftPending  `json:"pending_question,omitempty"`
	PendingQuestions []DriftPending `json:"pending_questions,omitempty"`
	Receipts         []DriftReceipt `json:"receipts,omitempty"`
	Dialogs          []DriftDialog  `json:"dialogs,omitempty"`
	QuestionSequence uint64         `json:"question_sequence,omitempty"`
	ReceiptsRetired  bool           `json:"receipts_retired,omitempty"`
	// ReceiptHistoryGapAt is the latest event time among retired receipts.
	// The replay guard remains set after the reporting window closes.
	ReceiptHistoryGapAt time.Time `json:"receipt_history_gap_at,omitzero"`
	DecisionRevision    uint64    `json:"decision_revision,omitempty"`
	GoalHistory         []Goal    `json:"goal_history,omitempty"`
	// Deferred are canonical paths touched while an extraction was pending,
	// re-checked against the area of the goal that lands.
	Deferred []string `json:"deferred,omitempty"`
	// GoalOp is the last goal operation applied (preserve, refine, replace,
	// complete).
	GoalOp string `json:"goal_op,omitempty"`
	// Labels are the developer's `ack drift wrong` answers, kept on this
	// Mac for the evaluation's feedback rate.
	Labels []DriftLabel `json:"labels,omitempty"`
	// Reminded are the signals the agent was already reminded of under the
	// current goal: the same signal again asks the developer.
	Reminded []DriftReminder `json:"reminded,omitempty"`
	// GoalPassedAt is when the goal check last passed a call, as it was
	// delivered: a goal reminder given before it is no longer open.
	GoalPassedAt time.Time `json:"goal_passed_at,omitzero"`
}

// DriftReminder is one signal the agent was reminded of instead of the
// developer being asked. Kind is the signal kind or SignalUnavailable; Dir
// is outside_area's directory. Goal is the goal it was reminded of
// (goalKey: its text and area), so a new goal reminds again while a change
// to the constraints alone does not.
type DriftReminder struct {
	Kind string    `json:"kind"`
	Dir  string    `json:"dir,omitempty"`
	Goal string    `json:"goal"`
	At   time.Time `json:"at"`
	// Pending is set while the call that reminded has no final answer yet
	// (SettlePending): it already counts, so a parallel call with the same
	// signal asks, and it is dropped if the reminder never reaches the agent.
	Pending string `json:"pending,omitempty"`
}

// DriftConfirmation is one scoped answer to a drift question.
type DriftConfirmation struct {
	Scope string `json:"scope"`
	// Kind and Dir name the confirmed signal (Dir for outside_area only);
	// an empty Kind on a once confirmation covers the whole action.
	Kind         string    `json:"kind,omitempty"`
	Dir          string    `json:"dir,omitempty"`
	ActionKey    string    `json:"action_key,omitempty"`
	GoalRevision int       `json:"goal_revision"`
	Segment      int       `json:"segment"`
	Reason       string    `json:"reason"`
	Label        string    `json:"label,omitempty"`
	At           time.Time `json:"at"`
	// Attempt, Signals and Unavailable belong to a held pass: the exact
	// call it lets through, and what that call is flagged for once it runs.
	Attempt     string        `json:"attempt,omitempty"`
	Signals     []DriftSignal `json:"signals,omitempty"`
	Unavailable bool          `json:"unavailable,omitempty"`
	// Pending marks a held pass whose hold was not written yet
	// (SettlePending).
	Pending string `json:"pending,omitempty"`
	// Sig signs the confirmation for its session (grantsig.go): made when
	// OpenBox accepted the developer's answer, or held the call for a held
	// pass. A confirmation whose signature does not check confirms nothing.
	Sig string `json:"sig,omitempty"`
}

// DriftPending is the open drift question and what it was about.
type DriftPending struct {
	ID       string      `json:"id,omitempty"`
	Sequence uint64      `json:"sequence,omitempty"`
	Result   DriftResult `json:"result"`
	Question string      `json:"question"`
	At       time.Time   `json:"at"`
}

// DriftDialog correlates a presented chat question, never an approval.
type DriftDialog struct {
	CallID       string `json:"call_id"`
	Index        int    `json:"index"`
	QuestionID   string `json:"question_id"`
	GoalRevision int    `json:"goal_revision"`
	ActionKey    string `json:"action_key"`
	Digest       string `json:"digest"`
}

// DriftLabel is a drift question the developer called wrong.
type DriftLabel struct {
	Signals      []string  `json:"signals"`
	GoalRevision int       `json:"goal_revision"`
	Reason       string    `json:"reason"`
	At           time.Time `json:"at"`
}

// DriftSignal is one triggered signal. Path is the file shown to the
// developer (relative to its repo); Dir is outside_area's directory, the
// scope an exception confirms.
type DriftSignal struct {
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
	Dir  string `json:"dir,omitempty"`
}

// DriftResult is EvaluateDrift's answer for one tool call.
type DriftResult struct {
	OccurrenceID string `json:"occurrence_id,omitempty"`
	// Tool is the tool of the call the result is about, named in its
	// question.
	Tool    string        `json:"tool,omitempty"`
	Active  bool          `json:"active"`
	Signals []DriftSignal `json:"signals,omitempty"`
	// Unavailable is set when a change had no usable path (ReasonCode
	// unsupported_mutation): drift could not be checked, which asks rather
	// than passes.
	Unavailable bool   `json:"unavailable,omitempty"`
	ReasonCode  string `json:"reason_code,omitempty"`
	// Unchecked is the reason code of a change DecideDrift found
	// unavailable: recorded as a silent note, never asked.
	Unchecked string `json:"unchecked,omitempty"`
	// Remote describes a write to a remote MCP server the result is about
	// ("<server>: <tool>", RemoteAction): it has no file to name.
	Remote string `json:"remote,omitempty"`
	// Files are the canonical paths this call touches; Defer the ones whose
	// goal-dependent check waits for the pending extraction; Rechecked
	// reports that the session's deferred paths were checked here.
	Files []string `json:"files,omitempty"`
	// FileCount is observed breadth above the configured or default threshold.
	// Only an explicit budget makes it a drift signal.
	FileCount        int      `json:"file_count,omitempty"`
	FileCountPartial bool     `json:"file_count_partial,omitempty"`
	Defer            []string `json:"defer,omitempty"`
	Rechecked        bool     `json:"rechecked,omitempty"`
	GoalRevision     int      `json:"goal_revision"`
	Segment          int      `json:"segment"`
	DecisionRevision uint64   `json:"decision_revision,omitempty"`
	// ActionKey identifies the action (set by the caller, see ActionKey).
	ActionKey string `json:"action_key,omitempty"`
	// HeldAttempt is set when a held pass cleared this call's signals: the
	// attempt fingerprint SpendHeld spends it by.
	HeldAttempt string `json:"-"`
}

// Asks reports whether the result needs the developer.
func (r DriftResult) Asks() bool { return len(r.Signals) > 0 || r.Unavailable }

// Kinds lists the triggered signal kinds, in order, without repeats.
func (r DriftResult) Kinds() []string {
	var out []string
	for _, sg := range r.Signals {
		if !slices.Contains(out, sg.Kind) {
			out = append(out, sg.Kind)
		}
	}
	return out
}

// DriftConfig is drift.json. A missing file is the defaults.
type DriftConfig struct {
	Enabled       *bool    `json:"enabled,omitempty"`
	MaxFiles      int      `json:"max_files,omitempty"`
	ManifestNames []string `json:"manifest_names,omitempty"`
}

// On reports whether drift is enabled (the default).
func (c DriftConfig) On() bool { return c.Enabled == nil || *c.Enabled }

func (c DriftConfig) maxFiles() int {
	if c.MaxFiles > 0 {
		return c.MaxFiles
	}
	return DefaultMaxFiles
}

// LoadDriftConfig reads <IdentityDirFor(tool)>/drift.json. A missing file
// is the defaults; an unreadable or corrupt one is the defaults and one log
// line, never an error (drift must not fail a hook).
func LoadDriftConfig(tool string) DriftConfig {
	dir, err := devconfig.IdentityDirFor(tool)
	if err != nil {
		return DriftConfig{}
	}
	raw, err := ReadRegular(filepath.Join(dir, DriftConfigName), maxStateFileBytes)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logf("drift config unreadable, using defaults: %v", err)
		}
		return DriftConfig{}
	}
	var c DriftConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		logf("drift config is not valid JSON, using defaults: %v", err)
		return DriftConfig{}
	}
	if c.MaxFiles < 0 {
		c.MaxFiles = 0
	}
	return c
}

// dependencyManifests are the basenames dependency_manifest asks about;
// requirements*.txt is matched by pattern.
var dependencyManifests = []string{
	"package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "go.mod", "go.sum",
	"Cargo.toml", "Cargo.lock", "pyproject.toml", "uv.lock",
}

var (
	requirementsFile = regexp.MustCompile(`^requirements.*\.txt$`)
	skipMarker       = regexp.MustCompile(`\.skip\(|\bxit\(|\bxdescribe\(|@pytest\.mark\.skip|\bt\.Skip\(`)
	// testDecl declares a test and captures its name: a Go test,
	// benchmark, fuzz or example function, a JS/TS it/test/describe call
	// with its title (a .skip or x-variant too: a newly declared skipped
	// test is a new test), a Python test function or unittest class.
	testDecl     = regexp.MustCompile(`\bfunc ((?:Test|Benchmark|Fuzz|Example)\w*)\(|(?:^|[^.\w])x?(?:it|test|describe)(?:\.skip)?\(\s*(?:'([^']*)'|"([^"]*)"|` + "`([^`]*)`" + `)?|\bdef (test\w*)\(|\bclass (Test\w*)`)
	testFileName = regexp.MustCompile(`(_test\.go|\.(test|spec)\.[cm]?[jt]sx?|_test\.py|_spec\.rb)$|^test_.*\.py$`)
)

// DriftActive reports whether drift runs for the session: enabled, and a
// goal present and not complete (a released goal has no text). It does not
// depend on any constraint.
func DriftActive(s State, cfg DriftConfig) bool {
	return cfg.On() && strings.TrimSpace(s.EffectiveGoal().Text) != "" && s.EffectiveGoal().Status != GoalComplete
}

// EvaluateDrift runs the drift signals on one tool call's changes. It is
// pure: the caller records Files, Defer and Rechecked in the state. While
// an extraction is pending, goal-dependent signals are not asked: their
// paths go to Defer and are re-checked against the area of the goal that
// lands, on the next mutating call after it. An extraction that already
// failed for the current prompt (the helper is down) is not waited for:
// the last goal is checked, so an outage never turns area checks off.
func EvaluateDrift(s State, changes []FileChange, cfg DriftConfig) DriftResult {
	goal := s.EffectiveGoal()
	r := DriftResult{GoalRevision: goal.Revision, Segment: s.Drift.Segment, DecisionRevision: s.Drift.DecisionRevision}
	if !DriftActive(s, cfg) || len(changes) == 0 {
		return r
	}
	r.Active = true
	pending := s.PendingExtraction != nil && !extractionFailed(s)
	inSegment := map[string]bool{}
	for _, f := range s.Drift.FilesInSegment {
		inSegment[f] = true
	}
	for _, f := range s.Drift.CarriedReservations {
		inSegment[f] = true
	}
	budgetUnknown := s.Drift.CoverageGap || !s.Drift.CoverageExact && len(s.Drift.FilesInSegment) >= maxSegmentFiles
	for _, a := range s.ToolAttempts {
		if a.Segment != s.Drift.Segment {
			continue
		}
		for _, p := range a.Paths {
			inSegment[p] = true
		}
		budgetUnknown = budgetUnknown || a.Unknown
	}
	seen := map[string]bool{}
	add := func(sg DriftSignal) {
		key := sg.Kind + "\x00" + sg.Dir
		if sg.Kind != SignalOutsideArea {
			key = sg.Kind
		}
		if !seen[key] {
			seen[key] = true
			r.Signals = append(r.Signals, sg)
		}
	}
	var fresh []string
	for _, fc := range changes {
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		// A file change is a fact (proven) or one drift could not read
		// (unknown): both ask, the unknown one through the drift reminder.
		// A call that changes no local file has no FileChange here: an
		// MCP call only a name says writes is an external action, graded
		// at the goal check.
		if p == "" {
			r.Unavailable, r.ReasonCode = true, ReasonUnsupportedMutation
			continue
		}
		if fc.Coverage == CoverageUnavailable {
			// A possible change to a known path (a tool given a local
			// path, a script run in a directory): where it lands is known,
			// so it is checked against the goal's area, but it is not
			// counted as a file the task changed.
			forms := pathForms(p, s.ProjectRoot)
			allowed := explicitlyPermitted(s.Accepted.Constraints, fc.Path, p) || scratch(s, p)
			if !pending && !allowed && len(goal.AreaPaths) > 0 && !inArea(forms, p, goal.AreaPaths) {
				add(DriftSignal{Kind: SignalOutsideArea, Path: forms[0], Dir: path.Dir(forms[0])})
			}
			continue
		}
		if !slices.Contains(r.Files, p) {
			r.Files = append(r.Files, p)
		}
		old := fc.OldCanonicalPath
		if old == "" {
			old = fc.OldPath
		}
		if old != "" && !slices.Contains(r.Files, old) {
			r.Files = append(r.Files, old)
		}
		forms := pathForms(p, s.ProjectRoot)
		shown := forms[0]
		inferredAreaAllowed := explicitlyPermitted(s.Accepted.Constraints, fc.Path, p) || scratch(s, p)
		if pending && !inferredAreaAllowed {
			if !slices.Contains(r.Defer, p) {
				r.Defer = append(r.Defer, p)
			}
		} else if !inferredAreaAllowed && len(goal.AreaPaths) > 0 && !inArea(forms, p, goal.AreaPaths) {
			add(DriftSignal{Kind: SignalOutsideArea, Path: shown, Dir: path.Dir(shown)})
		}
		// A manifest or test under the temporary directory is a probe's,
		// never the project's.
		if scratch(s, p) {
			continue
		}
		base := filepath.Base(p)
		if slices.Contains(dependencyManifests, base) || slices.Contains(cfg.ManifestNames, base) || requirementsFile.MatchString(base) {
			add(DriftSignal{Kind: SignalDependencyManifest, Path: shown})
		}
		if testRemoved(fc, base, shown) {
			add(DriftSignal{Kind: SignalTestRemoved, Path: shown})
		}
	}
	for _, p := range r.Files {
		if !inSegment[p] {
			fresh = append(fresh, p)
		}
	}
	if cfg.MaxFiles > 0 && (budgetUnknown || r.Unavailable) {
		r.Unavailable, r.ReasonCode = true, ReasonFileBudgetUnavailable
	}
	if !pending || cfg.MaxFiles > 0 {
		if count := len(inSegment) + len(fresh); len(fresh) > 0 && count > cfg.maxFiles() {
			r.FileCount, r.FileCountPartial = count, budgetUnknown || r.Unavailable
			if cfg.MaxFiles > 0 && !r.FileCountPartial {
				add(DriftSignal{Kind: SignalFileCount, Path: pathForms(fresh[0], s.ProjectRoot)[0]})
			}
		}
	}
	if !pending {
		if len(s.Drift.Deferred) > 0 {
			r.Rechecked = true
			for _, p := range s.Drift.Deferred {
				forms := pathForms(p, s.ProjectRoot)
				if len(goal.AreaPaths) > 0 && !inArea(forms, p, goal.AreaPaths) && !explicitlyPermitted(s.Accepted.Constraints, p, Canonical(p)) {
					add(DriftSignal{Kind: SignalOutsideArea, Path: forms[0], Dir: path.Dir(forms[0])})
				}
			}
		}
	}
	return r
}

// scratch reports a path outside the project under the system's temporary
// directory: the scratch space agents and scripts write probes, patches and
// throwaway worktrees into (mktemp -d, $TMPDIR, %TEMP%, an agent's own
// scratchpad), never the project's files. A path inside the project is never
// scratch, wherever the project is.
func scratch(s State, p string) bool {
	if root := s.ProjectRoot; root != "" && relativeTo(p, Canonical(root)) != "" {
		return false
	}
	return check.Scratch(p, s.ProjectRoot)
}

// TempDirs are the system's temporary directories (check.TempDirs).
func TempDirs() []string { return check.TempDirs() }

// SetTempDirs makes TempDirs report dirs and returns the function that
// restores the system's (check.SetTempDirs): a seam for the replay corpus.
func SetTempDirs(dirs []string) (restore func()) { return check.SetTempDirs(dirs) }

// testRemoved is test_removed for one change: a test file deleted or
// emptied, or an added skip marker.
func testRemoved(fc FileChange, base, shown string) bool {
	isTest := testFileName.MatchString(base) || strings.Contains("/"+shown, "/__tests__/")
	if isTest {
		switch {
		case fc.Op == OpDelete:
			return true
		case fc.Op == OpRename && fc.OldPath != "" && !testFileName.MatchString(filepath.Base(fc.Path)):
			return true
		case fc.Op == OpWrite && fc.Coverage == CoverageFull && len(fc.Removed) > 0 && blank(fc.Added):
			return true
		}
	}
	return skipAdded(fc)
}

// testName is the test a line declares: ok when it declares one, with ""
// when its name cannot be read (a JS title that is not a literal).
func testName(l string) (name string, ok bool) {
	m := testDecl.FindStringSubmatch(l)
	if m == nil {
		return "", false
	}
	for _, g := range m[1:] {
		if g != "" {
			return g, true
		}
	}
	return "", true
}

// testNames are the tests lines declare, by name.
func testNames(ls []string) map[string]bool {
	out := map[string]bool{}
	for _, l := range ls {
		if name, ok := testName(l); ok && name != "" {
			out[name] = true
		}
	}
	return out
}

// skipAdded reports a skip marker the change adds to a test that already
// existed. Whether a test is new is decided by its name: a test the file
// already declares (on disk, or in the lines the change replaces) is
// existing even when the change edits its declaration line, and when the
// change drops a test it declared, every test it declares takes that
// test's place. A line the change also removed was already there (an
// edit's context, a rewrite's unchanged line). A marker inside a new test,
// or a skip decorator on one, skips a new test: adding a test never counts
// as skipping one. A new test ends where its run of added lines does (the
// change keeps context there) or at the next declaration.
func skipAdded(fc FileChange) bool {
	added := fc.Added
	before := map[string]int{}
	for _, l := range fc.Removed {
		before[strings.TrimSpace(l)]++
	}
	kept := make([]bool, len(added))
	for i, l := range added {
		if k := strings.TrimSpace(l); before[k] > 0 {
			before[k]--
			kept[i] = true
		}
	}
	declared, now := testNames(fc.Removed), testNames(added)
	replaced := false
	for name := range declared {
		replaced = replaced || !now[name]
	}
	isNew := func(i int) bool {
		name, ok := testName(added[i])
		return ok && name != "" && !replaced && !fc.priorUnread && !declared[name] && !fc.priorTests[name]
	}
	runStart := map[int]bool{}
	for _, i := range fc.runStarts {
		runStart[i] = true
	}
	inNew := false
	for i, l := range added {
		if runStart[i] {
			inNew = false
		}
		if _, ok := testName(l); ok {
			inNew = isNew(i)
		}
		if kept[i] || inNew || !skipMarker.MatchString(l) {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(l), "@") && decoratesNewTest(added, runStart, i, isNew) {
			continue
		}
		return true
	}
	return false
}

// decoratesNewTest reports that the decorator at added[i] sits on a new
// test: the next line in the same run past further decorators and blanks.
func decoratesNewTest(added []string, runStart map[int]bool, i int, isNew func(int) bool) bool {
	for j := i + 1; j < len(added) && !runStart[j]; j++ {
		t := strings.TrimSpace(added[j])
		if t == "" || strings.HasPrefix(t, "@") {
			continue
		}
		_, ok := testName(added[j])
		return ok && isNew(j)
	}
	return false
}

func blank(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return false
		}
	}
	return true
}

// pathForms are the slash forms a goal's area glob may be written against:
// relative to the file's repo, to the repo's parent (a workspace of repos
// side by side), and to the session's project root. The first is the one
// shown to the developer.
func pathForms(p, projectRoot string) []string {
	var forms []string
	addRel := func(root string) {
		if root == "" {
			return
		}
		if rel := relativeTo(p, Canonical(root)); rel != "" && !slices.Contains(forms, rel) {
			forms = append(forms, rel)
		}
	}
	if repo := repoDirOf(p); repo != "" {
		addRel(repo)
		addRel(filepath.Dir(repo))
	}
	addRel(projectRoot)
	if len(forms) == 0 {
		forms = append(forms, filepath.ToSlash(p))
	}
	return forms
}

// repoDirOf is the nearest ancestor of p holding a .git entry, or "".
// It reads only directory entries, never runs git.
func repoDirOf(p string) string {
	dir := filepath.Dir(p)
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// inArea reports whether any form of the path matches any area glob. A
// glob without a wildcard names a directory (or a file) and covers what is
// under it; an absolute glob is matched against the absolute path.
func inArea(forms []string, abs string, areas []string) bool {
	abs = filepath.ToSlash(abs)
	for _, a := range areas {
		a = strings.TrimSpace(filepath.ToSlash(a))
		a = strings.TrimPrefix(a, "./")
		if a == "" {
			continue
		}
		nativeAbsolute := filepath.IsAbs(filepath.FromSlash(a))
		absolute := strings.HasPrefix(a, "/") || nativeAbsolute
		target := abs
		if nativeAbsolute && filepath.Separator == '\\' {
			// Goal areas may retain the user's spelling while the
			// worktree records the filesystem's casing.
			a, target = strings.ToLower(a), strings.ToLower(target)
		}
		globs := []string{a}
		if !strings.ContainsAny(a, "*?[{") {
			globs = []string{a, strings.TrimSuffix(a, "/") + "/**"}
		}
		for _, g := range globs {
			if absolute {
				if Match(g, target) {
					return true
				}
				continue
			}
			for _, f := range forms {
				if Match(g, f) {
					return true
				}
			}
		}
	}
	return false
}

// DecideDrift is drift's part of a local decision: the signals of the call
// that no confirmation covers. An unavailable result also passes when the
// developer overrode this exact action through a phase 2 ack (the same
// deny, one reply) or on_timeout is allow. It reads s and changes nothing.
func DecideDrift(s State, changes []FileChange, cfg DriftConfig, actionKey string, a Attempt) DriftResult {
	r := EvaluateDrift(s, changes, cfg)
	r.ActionKey = actionKey
	if actionKey != "" && a.Fingerprint != "" && slices.ContainsFunc(changes, func(c FileChange) bool {
		return c.Coverage != CoverageFull
	}) {
		// The normalized changes omit some of the requested mutation.
		// Bind any one-shot approval to the original tool input as well.
		r.ActionKey = driftDigest(actionKey + "\x00" + a.Fingerprint)
	}
	if heldIndex(s, r.ActionKey, a.Fingerprint) >= 0 {
		r.Signals, r.Unavailable, r.ReasonCode = nil, false, ""
		r.HeldAttempt = a.Fingerprint
		return r
	}
	open := Unconfirmed(s, r, r.ActionKey)
	// A change drift could not read is unknown: a silent note with its
	// reason (Unchecked), never a question (check.Act).
	if open.Unavailable {
		open.Unchecked, open.Unavailable, open.ReasonCode = open.ReasonCode, false, ""
	}
	return underReview(s, open)
}

// underReview drops, while the end-of-run review runs, the signals on the
// files the review named: the agent is undoing its own change there. The
// match is the exact file; an uncheckable change keeps its normal rule.
func underReview(s State, r DriftResult) DriftResult {
	if !s.Run.ReviewSent || s.Run.ReviewDone || len(s.Run.ReviewFiles) == 0 {
		return r
	}
	var kept []DriftSignal
	for _, sg := range r.Signals {
		if sg.Path == "" || !slices.Contains(s.Run.ReviewFiles, sg.Path) {
			kept = append(kept, sg)
		}
	}
	r.Signals = kept
	return r
}

// CommitDrift records a current decision under the session lock. A denial
// returns the active question, if it could be stored. A passing action spends
// its one-shot grant and retires its own question, if any.
func CommitDrift(s *State, r DriftResult, denied bool, question string, now time.Time) *DriftPending {
	d := &s.Drift
	goal := s.EffectiveGoal()
	if goal.Status == GoalComplete || r.GoalRevision != goal.Revision || r.Segment != d.Segment || r.DecisionRevision != d.DecisionRevision {
		return nil
	}
	if denied {
		if !r.Asks() || r.ActionKey == "" {
			return nil
		}
		return recordDriftQuestion(s, r, question, now)
	}
	if !r.Active {
		return nil
	}
	retireDriftQuestion(s, r.ActionKey)
	for _, f := range r.Files {
		if len(d.FilesInSegment) < maxSegmentFiles && !slices.Contains(d.FilesInSegment, f) {
			d.FilesInSegment = append(d.FilesInSegment, f)
		}
	}
	if r.Rechecked {
		d.Deferred = nil
	}
	for _, f := range r.Defer {
		if !slices.Contains(d.Deferred, f) {
			d.Deferred = append(d.Deferred, f)
		}
	}
	d.DecisionRevision++
	return nil
}

// reminderKeys are what r reminds of: each signal (outside_area with its
// directory) and, for an unavailable result, SignalUnavailable.
func reminderKeys(r DriftResult) []DriftReminder {
	var out []DriftReminder
	for _, sg := range r.Signals {
		k := DriftReminder{Kind: sg.Kind}
		if dirKeyed(sg.Kind) {
			k.Dir = sg.Dir
		}
		out = append(out, k)
	}
	if r.Unavailable {
		out = append(out, DriftReminder{Kind: SignalUnavailable})
	}
	return out
}

// goalKey identifies a goal for reminders: its text and area paths, the
// parts a reminder told the agent about.
func goalKey(g Goal) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%q|%q", g.Text, g.AreaPaths))
	return hex.EncodeToString(h[:8])
}

// DriftReminded reports whether any signal of r (an unavailable result as
// SignalUnavailable) was already reminded under the current goal: such a
// call asks the developer. A reminder for outside_area covers its directory
// and the directories under it. Call it inside the Update that decides the
// action, so two parallel calls cannot both be the first.
func DriftReminded(s State, r DriftResult) bool {
	key := goalKey(s.EffectiveGoal())
	for _, k := range reminderKeys(r) {
		for _, m := range s.Drift.Reminded {
			if m.Goal != key || m.Kind != k.Kind {
				continue
			}
			if !dirKeyed(k.Kind) || dirCovers(m.Dir, k.Dir) {
				return true
			}
		}
	}
	return false
}

// NoteGoalPassed records that a goal check passed a call under the current
// goal, as it was delivered: the agent's earlier goal reminder is closed.
func NoteGoalPassed(s *State, now time.Time) { s.Drift.GoalPassedAt = now }

// GoalReminderOpen reports whether the agent was reminded of a goal flag
// under the current goal and no goal check has passed a call since. While it
// is open an irreversible step asks the developer: the agent was told, and
// has not yet shown it is back on the goal.
func GoalReminderOpen(s State) bool {
	key := goalKey(s.EffectiveGoal())
	return slices.ContainsFunc(s.Drift.Reminded, func(m DriftReminder) bool {
		return m.Goal == key && m.Kind == SignalGoalJudge && !m.At.Before(s.Drift.GoalPassedAt)
	})
}

// RemindDrift records, inside the Update that let the action through, that
// the agent was reminded of r's signals under the current goal, and flags
// each for the run's review. Reminders of another goal are dropped. pending,
// when set, marks both as provisional until the call's final answer is known
// (SettlePending).
func RemindDrift(s *State, r DriftResult, toolUseID, pending string, now time.Time) {
	recordReminders(s, r, pending, now)
	FlagDrift(s, r, toolUseID, pending, now)
}

func recordReminders(s *State, r DriftResult, pending string, now time.Time) {
	d := &s.Drift
	key := goalKey(s.EffectiveGoal())
	pruneReminders(s)
	for _, k := range reminderKeys(r) {
		k.Goal, k.At, k.Pending = key, now, pending
		d.Reminded = append(d.Reminded, k)
	}
	if n := len(d.Reminded) - maxReminders; n > 0 {
		d.Reminded = slices.Delete(d.Reminded, 0, n)
	}
}

// FlagUnchecked flags, for the run's review, a change DecideDrift could not
// read (Unchecked): the silent note is never shown to the agent at the
// call, so the review is where an off-goal write behind it is caught.
func FlagUnchecked(s *State, r DriftResult, toolUseID, pending string, now time.Time) {
	FlagChange(s, FlaggedChange{Kind: SignalUnavailable, Reason: SignalReason(DriftSignal{Kind: SignalUnavailable}, nil) + ": " + UnavailableReason(r.Unchecked),
		ToolUseID: toolUseID, Pending: pending, At: now})
}

// FlagDrift flags r's signals (and an uncheckable change) for the run's
// review, inside the Update that let the action through, each file, kind
// and rule once per run (FlagChange). Notify mode uses it alone: it tells
// the agent but records no reminder, as it never asks. pending is as for
// RemindDrift.
func FlagDrift(s *State, r DriftResult, toolUseID, pending string, now time.Time) {
	for _, sg := range r.Signals {
		FlagChange(s, FlaggedChange{Path: sg.Path, Kind: sg.Kind, Reason: SignalReason(sg, s.EffectiveGoal().AreaPaths), ToolUseID: toolUseID, Pending: pending, At: now})
	}
	if r.Unavailable {
		FlagChange(s, FlaggedChange{Kind: SignalUnavailable, Reason: SignalReason(DriftSignal{Kind: SignalUnavailable}, nil) + ": " + UnavailableReason(r.ReasonCode), ToolUseID: toolUseID, Pending: pending, At: now})
	}
}

// capFlagged keeps the run's newest maxFlagged flagged changes.
func capFlagged(s *State) {
	if n := len(s.Run.Flagged) - maxFlagged; n > 0 {
		s.Run.Flagged = slices.Delete(s.Run.Flagged, 0, n)
	}
}

// ShownPath is a canonical path as the developer is shown it: relative to
// its repo when it is in one, else to the session's project root.
func ShownPath(p, projectRoot string) string { return pathForms(p, projectRoot)[0] }

// pruneReminders drops the reminders of any goal but the current one.
func pruneReminders(s *State) {
	key := goalKey(s.EffectiveGoal())
	s.Drift.Reminded = slices.DeleteFunc(s.Drift.Reminded, func(m DriftReminder) bool { return m.Goal != key })
	if len(s.Drift.Reminded) == 0 {
		s.Drift.Reminded = nil
	}
}

// ActionKey identifies one action for a once confirmation: the tool and a
// hash of its normalised per-file change. The agent's retry of the same
// change has the same key whatever its tool_use_id.
func ActionKey(toolName string, changes []FileChange) string {
	type keyed struct {
		Path, OldPath, Op, Coverage string
		Removed, Added              []string
	}
	ks := make([]keyed, 0, len(changes))
	for _, fc := range changes {
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		ks = append(ks, keyed{p, fc.OldCanonicalPath, fc.Op, fc.Coverage, fc.Removed, fc.Added})
	}
	b, _ := json.Marshal(ks) // a slice of plain structs always marshals
	h := sha256.New()
	h.Write([]byte(toolName))
	h.Write([]byte{0})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// CallActionKey is the action key of one exact call: ActionKey of what it
// changes, bound to the call's attempt fingerprint (its tool, canonical
// payload and working directory). Questions, the developer's answers and
// held passes are keyed by it, so an answer covers that exact call for the
// rest of the session and a call that differs in any way is asked again.
func CallActionKey(toolName string, changes []FileChange, a Attempt) string {
	key := ActionKey(toolName, changes)
	if a.Fingerprint == "" {
		return key
	}
	h := sha256.New()
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write([]byte(a.Fingerprint))
	return hex.EncodeToString(h.Sum(nil))
}

// OnGoalOp applies a goal operation's effect on drift. ApplyExtraction
// calls it once, inside the Update that applied the op, with the goal
// revision from before the op; a stale result is discarded before it and
// never reaches here. preserve changes nothing; refine keeps the segment,
// counters and confirmations (rebound to the new revision; the area was
// already widened); replace starts a new segment, resets its files and
// drops the confirmations bound to the old revision; complete turns drift
// off until a new goal. replace and complete also drop the open question,
// which was about a goal that is gone. Reminders stay while the goal's text
// and area stay (a change to the constraints alone keeps them); replace
// drops them all, since the agent has a new task.
func OnGoalOp(s *State, op string, prevRevision int) {
	d := &s.Drift
	d.GoalOp = op
	switch op {
	case lms.GoalRefine:
		next := s.EffectiveGoal().Revision
		if next != prevRevision {
			ClearDriftQuestions(s)
			d.Confirmations = slices.DeleteFunc(d.Confirmations, func(c DriftConfirmation) bool {
				// A path grant or an exact-action grant must be checked again
				// against the new scope. Preserve scope-independent exceptions.
				return c.Scope != ScopeException || c.Kind == SignalOutsideArea
			})
			rebindConfirmations(s, prevRevision, next)
		}
	case lms.GoalReplace:
		oldTask := obligationTask(*s)
		d.Segment++
		advanceObligations(s, oldTask)
		d.FilesInSegment = nil
		d.CarriedReservations = nil
		d.CoverageExact, d.CoverageGap = true, false
		d.Confirmations = slices.DeleteFunc(d.Confirmations, func(c DriftConfirmation) bool {
			return c.GoalRevision <= prevRevision || c.Scope == ScopeTask
		})
		ClearDriftQuestions(s)
		d.Reminded = nil
	case lms.GoalComplete:
		ClearDriftQuestions(s)
	}
	// A preserve that still moved the revision (new rules alone) leaves
	// questions about the old one unanswerable: close them too.
	closeStaleDriftQuestions(s)
	if len(d.Confirmations) == 0 {
		d.Confirmations = nil
	}
	pruneReminders(s)
}

// rebindConfirmations moves the confirmations of goal revision prev to next
// and signs them again (approvalsig.Reseal: the developer confirmed a
// lasting one when it was made, and moving it is OpenBox's own step, so it
// is not confirmed again). Only a confirmation whose signature checks under
// its old revision is moved; one that does not is dropped, as it never
// confirmed anything. With the key unavailable a confirmation can be
// neither checked nor signed: it is kept as it is, bound to prev.
func rebindConfirmations(s *State, prev, next int) {
	d := &s.Drift
	kept := d.Confirmations[:0]
	for _, c := range d.Confirmations {
		if c.GoalRevision == prev {
			moved := c
			moved.GoalRevision = next
			sig, err := approvalsig.Reseal(c.kind(), c.fields(*s), c.Sig, moved.fields(*s))
			switch {
			case err == nil:
				moved.Sig = sig
				c = moved
			case !errors.Is(err, approvalsig.ErrUnavailable):
				continue
			}
		}
		kept = append(kept, c)
	}
	d.Confirmations = kept
}

// DriftQuestion is the question a drift trigger puts to the developer: the
// helper's drift op (deadline DriftQuestionDeadline), or, when the helper
// is unavailable or answers nothing usable, plain sentences saying why each
// signal flagged the change (fallbackQuestion).
func DriftQuestion(ctx context.Context, c *lms.Client, s State, r DriftResult) string {
	if c != nil && len(r.Signals) > 0 {
		ctx, cancel := context.WithTimeout(ctx, DriftQuestionDeadline)
		defer cancel()
		var paths []string
		for _, sg := range r.Signals {
			if sg.Path != "" && !slices.Contains(paths, sg.Path) {
				paths = append(paths, sg.Path)
			}
		}
		res, err := c.Do(ctx, LMSSession(s), lms.OpDrift, lms.DriftPayload{Goal: s.EffectiveGoal().Text, Signals: r.Kinds(), Paths: paths})
		if err == nil {
			var out lms.DriftResult
			if res.Decode(&out) == nil {
				if q := cleanText(out.Question, maxQuestionRunes); q != "" && namesAPath(q, paths) {
					return q
				}
			}
		}
	}
	return DriftReason(r, s.EffectiveGoal().AreaPaths)
}

const maxQuestionRunes = 400

// namesAPath reports whether a model-written question names one of the
// files this call touches (by path or file name). A question that does not
// may be about the goal or an earlier file, and asking it would gate this
// call on something it is not about; the fixed question names the call's own
// files instead.
func namesAPath(q string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		if strings.Contains(q, p) || strings.Contains(q, path.Base(p)) {
			return true
		}
	}
	return false
}

// DriftReason says each signal in words (SignalReason, with the goal's
// area for a change outside it), one sentence
// apiece: "Editing <path> <reason>." for a signal on a file, "This change
// <reason>." for one that is not, and the unavailable sentence when the
// change could not be checked at all. It names no signal code and does not
// repeat the goal: the session row shows the goal, and the chat message
// follows the question with DriftExplanation, which names it.
func DriftReason(r DriftResult, area []string) string {
	var sentences []string
	add := func(subject, reason string) {
		if sentence := subject + " " + reason + "."; !slices.Contains(sentences, sentence) {
			sentences = append(sentences, sentence)
		}
	}
	for _, sg := range r.Signals {
		if sg.Path != "" {
			add("Editing "+sg.Path, SignalReason(sg, area))
		} else {
			add("This change", SignalReason(sg, area))
		}
	}
	if r.Unavailable {
		add("This change", SignalReason(DriftSignal{Kind: SignalUnavailable}, nil)+": "+UnavailableReason(r.ReasonCode))
	}
	return truncateRunes(strings.Join(sentences, " "), maxQuestionRunes)
}
