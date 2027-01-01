// Package atr is the Go port of the Agent Threat Rules TypeScript engine at
// the vendored tag: the corpus loader, the regex dialect and its two engine
// lanes, routing, normalisation, windows, evaluation, the literal prefilter, the
// synchronous block-list engine, the checkpoint mapping, the coverage matrix and
// the oracle-replay harness. Each ported function names the TypeScript function
// it mirrors; third_party/atr/reference/src holds those sources.
//
// Runtime and manual entry points load the pinned corpus for their lane.
// Independent organization block lists use the catalogue and NewSync.
package atr

import (
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	atrcorpus "github.com/openbox-ai/openbox-shift-left/third_party/atr"
	"go.yaml.in/yaml/v3"
)

// Rule is one parsed ATR rule with the fields the engine reads, plus its
// declared test cases for the harness.
type Rule struct {
	ID          string
	Title       string
	Category    string
	Subcategory string
	Severity    string
	Confirm     string
	Maturity    string // raw; laneAllows normalises it
	Status      string
	SourceType  string
	// SourceTypeSet is false when agent_source.type is missing or not a
	// string; sourceTypeAdmits then admits the rule on untyped events only.
	SourceTypeSet bool
	Method        string // detection.method, "pattern" when absent
	ConditionMode string // detection.condition
	// Named is true when detection.conditions is a map of named condition
	// blocks rather than an array.
	Named                   bool
	Conditions              []Condition
	ScanTarget              string
	SuppressInCodeBlocks    bool // tags.suppress_in_code_blocks === true
	SemanticFallbackPattern bool // detection.semantic.fallback_method === "pattern"
	Signature               *Signature
	Tags                    map[string]string
	// ResponseActions is response.actions: the responses the rule's author
	// allows on a match. RuntimeVerdict denies only when one of them blocks.
	ResponseActions []string
	// Source is the rule's source marker; OverlaySource for OpenBox's
	// local overlay, empty for vendored rules.
	Source     string
	References References
	TestCases  []TestCase
	File       string
	// Lane, EngineGap and SyncEligible come from the embedded lane table.
	Lane         string
	EngineGap    bool
	SyncEligible bool
}

// References are the three reference families shown next to a match.
type References struct {
	OwaspLLM     []string `json:"owasp_llm"`
	OwaspAgentic []string `json:"owasp_agentic"`
	MitreAtlas   []string `json:"mitre_atlas"`
}

// Condition is one detection condition: an array entry
// {field, operator, value} or a named block {field, patterns, match_type}.
type Condition struct {
	Name     string // the index for the array format, the key for the named one
	Field    string
	Operator string
	Value    string
	HasValue bool // value is a string
	Language language
	// Steps are a sequence condition's per-step pattern lists.
	Steps      [][]string
	Sequence   bool
	Behavioral bool
	// Named-format pattern block.
	Patterns      []string
	HasPatterns   bool
	MatchType     string
	CaseSensitive bool
}

// Signature is detection.signature for method=signature rules.
type Signature struct {
	MatchLogic string
	Indicators []Indicator
}

// Indicator is one signature indicator.
type Indicator struct {
	Type, Value, TargetField string
}

// TestCase is one declared case: tp:<i>, tn:<i> or ev:<i>.
type TestCase struct {
	ID       string
	Expected bool
	Case     *Value
}

// Corpus is the parsed rule set at the vendored tag.
type Corpus struct {
	Tag   string
	Rules []*Rule
	byID  map[string]*Rule
}

// Rule returns the rule with id, or nil.
func (c *Corpus) Rule(id string) *Rule { return c.byID[id] }

// Load parses every rule file of the embedded corpus and attaches the lane
// table. It is the expensive call: the scanner and the atr CLI make it once
// per process.
func Load() (*Corpus, error) {
	return loadFrom(atrcorpus.FS, "rules")
}

// ParseCorpus parses the rule files under root in fsys (a corpus other than
// the embedded one: a bump candidate, or a test's synthetic rules).
func ParseCorpus(fsys fs.FS, root string) (*Corpus, error) {
	return loadFrom(fsys, root)
}

func loadFrom(fsys fs.FS, root string) (*Corpus, error) {
	lanes, err := loadLaneTable()
	if err != nil {
		return nil, err
	}
	return loadCorpus(fsys, root, atrcorpus.Tag, lanes)
}

func loadCorpus(fsys fs.FS, root, tag string, lanes *LaneTable) (*Corpus, error) {
	c := &Corpus{Tag: tag, byID: map[string]*Rule{}}
	var files []string
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || (path.Ext(p) != ".yaml" && path.Ext(p) != ".yml") {
			return nil
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("atr: load corpus: %w", err)
	}
	rules, errs := make([]*Rule, len(files)), make([]error, len(files))
	parallelDo(len(files), func(i int) {
		raw, err := fs.ReadFile(fsys, files[i])
		if err == nil {
			rules[i], err = parseRule(raw, files[i])
		}
		errs[i] = err
	})
	for i, r := range rules {
		if errs[i] != nil {
			return nil, fmt.Errorf("atr: load corpus: %w", errs[i])
		}
		if _, dup := c.byID[r.ID]; dup {
			return nil, fmt.Errorf("atr: load corpus: atr: duplicate rule id %s (%s)", r.ID, files[i])
		}
		c.byID[r.ID] = r
		c.Rules = append(c.Rules, r)
	}
	if len(c.Rules) == 0 {
		return nil, fmt.Errorf("atr: no rule files under %s", root)
	}
	sort.Slice(c.Rules, func(i, j int) bool { return c.Rules[i].ID < c.Rules[j].ID })
	if lanes != nil {
		lanes.apply(c)
	}
	return c, nil
}

// parseRule parses one rule file the way loadRuleFile in loader.ts does
// (js-yaml, then id, title and detection required).
func parseRule(raw []byte, file string) (*Rule, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	v, err := valueFromNode(&doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return ruleFromValue(v, file)
}

func ruleFromValue(v *Value, file string) (*Rule, error) {
	det := v.Get("detection")
	if !v.Get("id").Truthy() || !v.Get("title").Truthy() || !det.Truthy() {
		return nil, fmt.Errorf("%s: missing required fields (id, title, detection)", file)
	}
	tags := v.Get("tags")
	src := v.Get("agent_source").Get("type")
	r := &Rule{
		ID:                      v.Get("id").JSString(),
		Title:                   v.Get("title").JSString(),
		Category:                tags.Get("category").Str(),
		Subcategory:             tags.Get("subcategory").Str(),
		ScanTarget:              tags.Get("scan_target").Str(),
		SuppressInCodeBlocks:    tags.Get("suppress_in_code_blocks").IsTrue(),
		Severity:                v.Get("severity").Str(),
		Confirm:                 v.Get("confirm").Str(),
		Source:                  v.Get("source").Str(),
		Status:                  v.Get("status").Str(),
		SourceType:              src.Str(),
		SourceTypeSet:           src.IsString(),
		Method:                  "pattern",
		ConditionMode:           det.Get("condition").Str(),
		SemanticFallbackPattern: det.Get("semantic").Get("fallback_method").Str() == "pattern",
		File:                    strings.TrimPrefix(file, "rules/"),
		Tags:                    map[string]string{},
	}
	if m := v.Get("maturity"); !m.nullish() {
		r.Maturity = strings.TrimSpace(m.JSString())
	}
	if m := det.Get("method"); m.IsString() {
		r.Method = m.str
	}
	for _, k := range tags.Keys() {
		if s := tags.Get(k); s.IsString() {
			r.Tags[k] = s.str
		}
	}
	for _, action := range v.Get("response").Get("actions").Items() {
		if action.IsString() {
			r.ResponseActions = append(r.ResponseActions, action.str)
		}
	}
	refs := v.Get("references")
	r.References = References{
		OwaspLLM:     stringList(refs.Get("owasp_llm")),
		OwaspAgentic: stringList(refs.Get("owasp_agentic")),
		MitreAtlas:   stringList(refs.Get("mitre_atlas")),
	}
	conds := det.Get("conditions")
	switch {
	case conds.Items() != nil || (conds != nil && conds.kind == kindArray):
		for i, c := range conds.Items() {
			r.Conditions = append(r.Conditions, conditionFromValue(fmt.Sprint(i), c))
		}
	case conds.IsObject():
		r.Named = true
		for _, k := range conds.Keys() {
			r.Conditions = append(r.Conditions, conditionFromValue(k, conds.Get(k)))
		}
	}
	if sig := det.Get("signature"); sig.IsObject() {
		r.Signature = &Signature{MatchLogic: sig.Get("match_logic").Str()}
		for _, ind := range sig.Get("indicators").Items() {
			r.Signature.Indicators = append(r.Signature.Indicators, Indicator{
				Type: ind.Get("type").Str(), Value: ind.Get("value").Str(), TargetField: ind.Get("target_field").Str(),
			})
		}
	}
	tc := v.Get("test_cases")
	for i, c := range tc.Get("true_positives").Items() {
		r.TestCases = append(r.TestCases, TestCase{ID: fmt.Sprintf("tp:%d", i), Expected: true, Case: c})
	}
	for i, c := range tc.Get("true_negatives").Items() {
		r.TestCases = append(r.TestCases, TestCase{ID: fmt.Sprintf("tn:%d", i), Expected: false, Case: c})
	}
	for i, c := range v.Get("evasion_tests").Items() {
		exp := c.Get("expected").Str()
		if exp != "triggered" && exp != "not_triggered" {
			return nil, fmt.Errorf("%s: %s ev:%d: expected is %q", file, r.ID, i, exp)
		}
		r.TestCases = append(r.TestCases, TestCase{ID: fmt.Sprintf("ev:%d", i), Expected: exp == "triggered", Case: c})
	}
	return r, nil
}

func conditionFromValue(name string, c *Value) Condition {
	cond := Condition{Name: name}
	if !c.IsObject() {
		return cond
	}
	cond.Field = c.Get("field").Str()
	cond.Operator = c.Get("operator").Str()
	if val := c.Get("value"); val.IsString() {
		cond.Value, cond.HasValue = val.str, true
	}
	if l := c.Get("language"); l.IsString() {
		cond.Language = language(l.str)
	}
	if steps := c.Get("steps"); steps != nil && steps.kind == kindArray {
		cond.Sequence = true
		for _, st := range steps.Items() {
			cond.Steps = append(cond.Steps, stringList(st.Get("patterns")))
		}
	}
	if c.Get("metric").Truthy() && c.Get("operator").Truthy() && c.Get("threshold") != nil {
		cond.Behavioral = true
	}
	if p := c.Get("patterns"); p != nil && p.kind == kindArray {
		cond.HasPatterns = true
		cond.Patterns = stringList(p)
	}
	cond.MatchType = c.Get("match_type").Str()
	cond.CaseSensitive = c.Get("case_sensitive").IsTrue()
	return cond
}

func stringList(v *Value) []string {
	out := []string{}
	for _, e := range v.Items() {
		out = append(out, e.JSString())
	}
	return out
}

// Effective reports whether the rule fires at all: not draft, not deprecated.
func (r *Rule) Effective() bool { return r.Status != "draft" && r.Status != "deprecated" }
