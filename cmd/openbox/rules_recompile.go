package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type compileReference struct {
	ID       string `json:"id"`
	Personal bool   `json:"personal,omitempty"`
}
type ruleCandidate struct {
	ID       string          `json:"id"`
	Revision string          `json:"expected_revision"`
	Rule     candidateRule   `json:"rule"`
	Current  *rulelock.Entry `json:"current,omitempty"`
	Compiled compileView     `json:"compiled"`
}

type candidateRule struct {
	Selector    *rulefile.MCPSelector `json:"selector,omitempty"`
	Text        string                `json:"text"`
	Paths       []string              `json:"paths"`
	Status      string                `json:"status"`
	Owner       string                `json:"owner"`
	OnViolation string                `json:"on_violation"`
	Reference   string                `json:"reference"`
}

func candidateSource(fr rulefile.FileRule) candidateRule {
	onViolation := ""
	if !fr.OnViolationDefault {
		onViolation = fr.OnViolation
	}
	return candidateRule{
		Selector:    fr.Trigger.Selector,
		Text:        fr.Instruction,
		Paths:       fr.Trigger.Paths,
		Status:      fr.Status,
		Owner:       fr.Owner,
		OnViolation: onViolation,
		Reference:   fr.Reference,
	}
}

func ruleRevision(fr rulefile.FileRule, lock rulelock.File) string {
	var entry *rulelock.Entry
	for _, e := range lock.Entries {
		if e.ID == fr.Label {
			entry = &e
			break
		}
	}
	data, _ := json.Marshal(struct {
		Rule  rulefile.FileRule
		Entry *rulelock.Entry
	}{fr, entry})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readCompileRule(file string, opts rulefile.Options, id string) (rulefile.FileRule, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return rulefile.FileRule{}, err
	}
	rules, err := rulefile.ParseWith(raw, opts)
	if err != nil {
		return rulefile.FileRule{}, err
	}
	for _, r := range rules {
		if r.Label == id {
			return r, nil
		}
	}
	return rulefile.FileRule{}, fmt.Errorf("rule %q no longer exists; reload the rules", id)
}

// A source-wide, nonblocking lease also covers personal rules reached through
// different repositories. Storage locks are held only during the final write.
func compilationLease(file string) (func(), error) {
	path, err := rulelock.LockPathFor(file + ".compilation")
	if err != nil {
		return nil, err
	}
	lock := flock.New(path, flock.SetPermissions(0600))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &lms.Error{Code: lms.CodeBusy, Message: "another compilation is using this rule source"}
	}
	return func() { _ = lock.Unlock() }, nil
}

func (a *app) compileProgress(ctx context.Context, file, id string) context.Context {
	writer := machine.NewWriter(a.stdout)
	return lms.WithCompilationProgress(ctx, func(p lms.CompilationProgress) {
		_ = writer.Event("compilation", map[string]any{"kind": "rule_compilation", "file": file, "id": id, "model": rulesModelID(a), "progress": p})
	})
}

func outcomeView(out celcheck.Outcome) compileView {
	return compileView{Model: out.Model, Method: out.Method, Check: out.Check, Explanation: out.Explanation, Examples: nonNilExamples(out.Examples), Reason: out.Reason}
}

func (a *app) previewRecompile(ctx context.Context, root, home string, req compileRequest, progress bool) int {
	if req.Text != "" || req.Scope != nil || req.Replaces != nil || req.Rule.ID == "" {
		return a.errorf("a persisted rule reference cannot be combined with text or scope")
	}
	file, opts, err := ruleEditFile(root, home, req.Rule.Personal, false)
	if err != nil {
		return a.errorf("%v", err)
	}
	release, err := compilationLease(file)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer release()
	fr, err := readCompileRule(file, opts, req.Rule.ID)
	if err != nil {
		return a.errorf("%v", err)
	}
	if fr.Format != 2 {
		return a.errorf("edit this legacy rule before recompiling it")
	}
	lock, err := rulelock.Read(rulelock.PathFor(file))
	if err != nil {
		return a.errorf("%v", err)
	}
	candidate := ruleCandidate{ID: fr.Label, Revision: ruleRevision(fr, lock), Rule: candidateSource(fr)}
	if current, fresh := lock.Lookup(fr); fresh {
		candidate.Current = &current
	}
	if progress {
		ctx = a.compileProgress(ctx, file, fr.Label)
	}
	req.Text, req.Scope = fr.Instruction, &ruleScope{Paths: fr.Trigger.Paths, Selector: fr.Trigger.Selector}
	out, err := compileRuleContext(ctx, a, root, req)
	if err != nil {
		return a.errorf("%v", err)
	}
	candidate.Compiled = outcomeView(out)
	view := outcomeView(out)
	view.Candidate = &candidate
	if view.History, err = a.recompileHistory(ctx, root, home, *req.Rule, candidate, out.Check); err != nil {
		return a.errorf("%v", err)
	}
	if why := markedRealRefusal(view.History.Diff); why != "" {
		// The developer marked an action real for this rule; a check that
		// lets it through is not offered for applying.
		return a.errorf("%s", why)
	}
	return a.printJSON(view)
}

// recompileHistory replays the proposed check and the rule's current one
// over recorded history. The actions the developer marked real for the rule
// are what the refusal reads; with none, the diff says there is no recorded
// evidence for the rule, and the replacement is not reported as checked.
func (a *app) recompileHistory(ctx context.Context, root, home string, ref compileReference, candidate ruleCandidate, check map[string]any) (*replayView, error) {
	defer trace.SetDefault(nil)()
	saved, err := savedRule(root, home, ref)
	if err != nil {
		return nil, err
	}
	current := saved
	if candidate.Current != nil {
		current = withCheck(saved, candidate.Current.Check)
	} else {
		current.Check = nil
	}
	now := replayNow()
	countsOnly := governedSessionMarker(a.getenv) != ""
	r := replayRequest{root: root, home: home, since: now.AddDate(0, 0, -devconfig.RetentionDays()), now: now,
		rule: withCheck(saved, check), replaces: &current, countsOnly: countsOnly,
		view: replayRuleView{ID: saved.Label, Source: "rule", Action: saved.OnViolation}}
	v, err := replayHistory(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("replay on recorded history: %w", err)
	}
	return v, nil
}

func validateCandidate(fr rulefile.FileRule, v compileView) error {
	if v.Candidate != nil {
		return errors.New("nested compilation candidate")
	}
	if _, _, err := rulefile.NormaliseCheck(v.Check); err != nil {
		return err
	}
	switch v.Method {
	case celcheck.MethodJudged:
		return validateJudgedCandidate(fr, v)
	case celcheck.MethodExact:
		return validateExactCandidate(v)
	default:
		return errors.New("invalid compilation method")
	}
}

func validateJudgedCandidate(fr rulefile.FileRule, candidate compileView) error {
	if candidate.Check["engine"] != celcheck.EngineJudge ||
		candidate.Check["family"] != celcheck.JudgeFamily ||
		candidate.Check["criterion"] != fr.Instruction {
		return errors.New("judged candidate does not match the rule")
	}
	return nil
}

func validateExactCandidate(candidate compileView) error {
	if candidate.Check["engine"] != celcheck.EngineCEL {
		return errors.New("exact candidate must use CEL")
	}

	raw, err := json.Marshal(candidate.Check["condition"])
	if err != nil {
		return err
	}
	var condition celcheck.Condition
	if err := json.Unmarshal(raw, &condition); err != nil {
		return err
	}
	rendered, err := celcheck.Render(condition)
	if err != nil {
		return err
	}
	if rendered.Expr != candidate.Check["expr"] {
		return errors.New("candidate condition and expression disagree")
	}

	checked, err := celcheck.Compile(rendered.Expr)
	if err != nil {
		return err
	}
	raw, _ = json.Marshal(candidate.Check["examples"])
	var examples []celcheck.Example
	if err := json.Unmarshal(raw, &examples); err != nil {
		return err
	}
	results := celcheck.RunExamples(checked, examples)
	if celcheck.Disagreements(results) != 0 {
		return errors.New("candidate examples disagree")
	}

	expected, _ := json.Marshal(results)
	supplied, _ := json.Marshal(nonNilExamples(candidate.Examples))
	if string(expected) != string(supplied) {
		return errors.New("candidate preview examples disagree")
	}

	actual, _ := json.Marshal(candidate.Check["applies_to"])
	wanted, _ := json.Marshal(rendered.AppliesTo)
	var actualValue, wantedValue any
	_ = json.Unmarshal(actual, &actualValue)
	_ = json.Unmarshal(wanted, &wantedValue)
	actual, _ = json.Marshal(actualValue)
	wanted, _ = json.Marshal(wantedValue)
	if string(actual) != string(wanted) {
		return errors.New("candidate applicability disagrees with its condition")
	}
	return nil
}

func (a *app) applyRecompile(file string, opts rulefile.Options, req setRequest, dryRun bool) (setView, error) {
	view := setView{ID: req.ID, File: file, LockFile: rulelock.PathFor(file), DryRun: dryRun}
	c := req.Recompile
	if c.ID == "" || c.ID != req.ID || c.Revision == "" || req.Remove || req.Compiled != nil || req.Text != "" || req.Scope != nil || req.Status != "" || req.Owner != "" || req.OnViolation != "" || req.Reference != "" || len(req.Feedback) > 0 {
		return view, errors.New("recompile applies only a candidate to its original rule")
	}
	err := updateRuleLock(view.LockFile, dryRun, func(lock *rulelock.File) error {
		fr, err := readCompileRule(file, opts, req.ID)
		if err != nil {
			return err
		}
		if fr.Format != 2 || ruleRevision(fr, *lock) != c.Revision {
			return errors.New("rule or check changed since preview; reload and recompile")
		}
		if err := validateCandidate(fr, c.Compiled); err != nil {
			return err
		}
		view.Method, view.Explanation, view.Examples = c.Compiled.Method, c.Compiled.Explanation, c.Compiled.Examples
		if !fr.OnViolationDefault && judgedBlocks(fr.OnViolation, c.Compiled.Method) {
			// A judged check cannot block: the rule already asks under it
			// (FileRule.JudgedAsks), so the file is written to say so in the
			// same update, as a save that keeps the action does.
			rules, _, err := readOrConvert(file, opts, lock)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(rules, func(r rulefile.V2Rule) bool { return r.ID == req.ID })
			if i < 0 {
				return fmt.Errorf("no rule %q in %s", req.ID, file)
			}
			rules[i].OnViolation = "acknowledge"
			if err := writeRuleFile(file, rules, dryRun, &view); err != nil {
				return err
			}
			view.Note = joinNote(view.Note, judgedNowAsks)
		}
		return lock.Put(fr, rulelock.Entry{Method: c.Compiled.Method, Check: c.Compiled.Check, Explanation: c.Compiled.Explanation}, c.Compiled.Model, rulesCompilePromptVersion)
	})
	if !dryRun {
		view.RuleFile = ""
	}
	return view, err
}
