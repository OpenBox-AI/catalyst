package rulefile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
)

// This file ports the backend's authored-content validation (check, trigger,
// actions and the content hash) so that a rule file refused there is refused
// here with the same message, and an accepted one normalises to the same
// content and hash. Lengths are UTF-16 code units and sets sort in UTF-16
// order, because that is what JavaScript's length and sort() measure.

var (
	checkKinds           = []string{"path_scope", "design_tokens", "sequence", "judged"}
	designTokenPatterns  = []string{"hex", "rgb", "arbitrary_value", "inline_style", "import"}
	sequenceRequirements = []string{"ticket_reference", "ticket_read"}
	judgedFamilies       = []string{"component-reuse", JudgedTextCriterion}
	violationOrder       = decide.ViolationActions
	timeoutOrder         = decide.TimeoutActions
)

// JudgedTextCriterion is the judged family whose criterion is free text: the
// rule's own words, or a developer's corrected wording, put to the on-device
// judge verbatim. A judged result only ever asks the developer.
const JudgedTextCriterion = "text-criterion"

const (
	maxGlobs          = 32
	maxGlobLength     = 512
	maxInstruction    = 4000
	maxOwner          = 255
	maxReference      = 1024
	contentHashPrefix = "openbox-constraint-content/v1"
)

// content is one rule's validated, normalised authored content.
type content struct {
	instruction  string
	trigger      []string
	selector     *MCPSelector
	check        map[string]any
	kind         string
	onViolation  string
	onTimeout    string
	reasonPolicy string
	owner        string
	reference    string
}

func specErrorf(format string, args ...any) error {
	return &SpecError{Msg: fmt.Sprintf(format, args...)}
}

func jsLen(s string) int {
	n := 0
	for _, r := range s {
		// Ranging over a string never yields a surrogate or an out-of-range
		// rune (invalid bytes decode to U+FFFD), so RuneLen is 1 or 2.
		n += utf16.RuneLen(r)
	}
	return n
}

// jsTrim is String.prototype.trim: JavaScript's WhiteSpace and
// LineTerminator, which add U+FEFF to Go's set and leave out U+0085.
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == '\uFEFF' || (unicode.IsSpace(r) && r != '\u0085')
	})
}

func utf16Less(a, b string) bool {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))) < 0
}

func sortedJS(in []string) []string {
	out := slices.Clone(in)
	slices.SortStableFunc(out, func(a, b string) int {
		switch {
		case utf16Less(a, b):
			return -1
		case utf16Less(b, a):
			return 1
		}
		return 0
	})
	return out
}

// validateGlob: a repo-relative glob, no absolute path, no parent escape,
// bounded.
func validateGlob(g any, where string) (string, error) {
	s, ok := g.(string)
	if !ok || s == "" || jsLen(s) > maxGlobLength {
		return "", specErrorf("%s: each glob is a 1..%d character string", where, maxGlobLength)
	}
	if strings.HasPrefix(s, "/") || hasDriveLetter(s) || strings.Contains(s, `\`) {
		return "", specErrorf(`%s: "%s" must be repo-relative with forward slashes`, where, s)
	}
	if slices.Contains(strings.Split(s, "/"), "..") {
		return "", specErrorf(`%s: "%s" escapes the repository`, where, s)
	}
	for _, r := range s {
		if r < 0x20 {
			return "", specErrorf(`%s: "%s" holds a control character`, where, s)
		}
	}
	return s, nil
}

func hasDriveLetter(s string) bool {
	return len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z'))
}

func globList(v any, where string, allowEmpty bool) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, specErrorf("%s must be an array of globs", where)
	}
	if len(list) > maxGlobs {
		return nil, specErrorf("%s holds at most %d globs", where, maxGlobs)
	}
	if !allowEmpty && len(list) == 0 {
		return nil, specErrorf("%s needs at least one glob", where)
	}
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	repeated := false
	for _, g := range list {
		s, err := validateGlob(g, where)
		if err != nil {
			return nil, err
		}
		repeated = repeated || seen[s]
		seen[s] = true
		out = append(out, s)
	}
	if repeated {
		return nil, specErrorf("%s repeats a glob", where)
	}
	return sortedJS(out), nil
}

func onlyKeys(o *object, keys []string, where string) error {
	var extra []string
	for _, k := range o.orderedKeys() {
		if !slices.Contains(keys, k) {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		return specErrorf("%s: unknown field %s", where, strings.Join(extra, ", "))
	}
	return nil
}

// orDefault is JavaScript's `v ?? def` over a looked-up field: an absent key
// and an explicit null both take the default.
func orDefault(o *object, k string, def any) any {
	if v, ok := o.get(k); ok && v != nil {
		return v
	}
	return def
}

// enumSet de-duplicates a list in first-seen order and refuses any member
// outside allowed, as `[...new Set(list)].map(validate)` does.
func enumSet(v any, allowed []string, unknownf string) ([]string, error) {
	list, _ := v.([]any)
	var out []string
	seen := map[string]bool{}
	for _, e := range list {
		// Validating on first sight reports the same member the backend does:
		// de-duplication never reorders first occurrences.
		s, ok := e.(string)
		if ok && seen[s] {
			continue
		}
		if !ok || !slices.Contains(allowed, s) {
			return nil, specErrorf(unknownf, jsString(e))
		}
		seen[s] = true
		out = append(out, s)
	}
	return sortedJS(out), nil
}

func validateCheck(raw any) (map[string]any, string, error) {
	c, ok := raw.(*object)
	if !ok {
		return nil, "", specErrorf("check must be an object")
	}
	if _, engine := c.get("engine"); engine {
		return validateEngineCheck(c)
	}
	kind, _ := orDefault(c, "kind", nil).(string)
	switch kind {
	case "path_scope":
		if err := onlyKeys(c, []string{"kind", "deny", "allow"}, "path_scope"); err != nil {
			return nil, "", err
		}
		deny, err := globList(orDefault(c, "deny", []any{}), "path_scope.deny", true)
		if err != nil {
			return nil, "", err
		}
		allow, err := globList(orDefault(c, "allow", []any{}), "path_scope.allow", true)
		if err != nil {
			return nil, "", err
		}
		if len(deny) == 0 && len(allow) == 0 {
			return nil, "", specErrorf("path_scope needs a deny or an allow glob")
		}
		return map[string]any{"kind": kind, "deny": deny, "allow": allow}, kind, nil
	case "design_tokens":
		if err := onlyKeys(c, []string{"kind", "patterns", "allowlist_reference", "files"}, "design_tokens"); err != nil {
			return nil, "", err
		}
		list, ok := orDefault(c, "patterns", nil).([]any)
		if !ok || len(list) == 0 {
			return nil, "", specErrorf("design_tokens.patterns lists at least one pattern")
		}
		patterns, err := enumSet(list, designTokenPatterns, "design_tokens: unknown pattern %s")
		if err != nil {
			return nil, "", err
		}
		ref, _ := c.get("allowlist_reference")
		allowlist, err := validateGlob(ref, "design_tokens.allowlist_reference")
		if err != nil {
			return nil, "", err
		}
		files, err := globList(orDefault(c, "files", []any{"**"}), "design_tokens.files", false)
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"kind": kind, "patterns": patterns, "allowlist_reference": allowlist, "files": files}, kind, nil
	case "sequence":
		if err := onlyKeys(c, []string{"kind", "require"}, "sequence"); err != nil {
			return nil, "", err
		}
		list, ok := orDefault(c, "require", nil).([]any)
		if !ok || len(list) == 0 {
			return nil, "", specErrorf("sequence.require lists at least one requirement")
		}
		require, err := enumSet(list, sequenceRequirements, "sequence: unknown requirement %s")
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"kind": kind, "require": require}, kind, nil
	case "judged":
		fam, present := c.get("family")
		family, ok := fam.(string)
		if !ok || !slices.Contains(judgedFamilies, family) {
			if err := onlyKeys(c, []string{"kind", "family"}, "judged"); err != nil {
				return nil, "", err
			}
			shown := jsString(fam)
			if !present {
				shown = "undefined" // String(undefined) for an absent field
			}
			return nil, "", specErrorf("judged: unknown family %s", shown)
		}
		if family != JudgedTextCriterion {
			if err := onlyKeys(c, []string{"kind", "family"}, "judged"); err != nil {
				return nil, "", err
			}
			return map[string]any{"kind": kind, "family": family}, kind, nil
		}
		if err := onlyKeys(c, []string{"kind", "family", "criterion"}, "judged"); err != nil {
			return nil, "", err
		}
		crit, _ := c.get("criterion")
		criterion, ok := crit.(string)
		if !ok || jsTrim(criterion) == "" || jsLen(criterion) > maxInstruction {
			return nil, "", specErrorf("judged.criterion is a 1..%d character string", maxInstruction)
		}
		return map[string]any{"kind": kind, "family": family, "criterion": jsTrim(criterion)}, kind, nil
	}
	return nil, "", specErrorf("check.kind must be one of %s", strings.Join(checkKinds, ", "))
}

func validateTrigger(raw any, present bool) ([]string, error) {
	if !present || raw == nil {
		return []string{"**"}, nil
	}
	t, ok := raw.(*object)
	if !ok {
		return nil, specErrorf("trigger must be an object")
	}
	if err := onlyKeys(t, []string{"paths"}, "trigger"); err != nil {
		return nil, err
	}
	return globList(orDefault(t, "paths", []any{"**"}), "trigger.paths", false)
}

func validateActions(onViolation, onTimeout any) (string, string, error) {
	v, ok := onViolation.(string)
	if !ok || !slices.Contains(violationOrder, v) {
		return "", "", specErrorf("on_violation must be one of %s", strings.Join(violationOrder, ", "))
	}
	t, ok := onTimeout.(string)
	if !ok || !slices.Contains(timeoutOrder, t) {
		return "", "", specErrorf("on_timeout must be one of %s", strings.Join(timeoutOrder, ", "))
	}
	if (v == "approve" || v == "block") && t != "block" {
		// An admin-approved or blocking rule must not become self-bypassable
		// because its check could not run.
		what := "blocks"
		if v == "approve" {
			what = "needs an admin"
		}
		return "", "", specErrorf("a rule that %s must also block on timeout", what)
	}
	return v, t, nil
}

// buildContent validates one rule's content fields in the backend's order,
// so the first problem reported is the same one.
func buildContent(r *object) (content, error) {
	instr, _ := r.get("instruction")
	instruction, ok := instr.(string)
	if !ok || jsTrim(instruction) == "" || jsLen(instruction) > maxInstruction {
		return content{}, specErrorf("instruction is a 1..%d character string", maxInstruction)
	}
	own, _ := r.get("owner")
	owner, ok := own.(string)
	if !ok || jsTrim(owner) == "" || jsLen(owner) > maxOwner {
		return content{}, specErrorf("owner is a 1..%d character string", maxOwner)
	}
	reasonPolicy, _ := orDefault(r, "reason_policy", "required").(string)
	if reasonPolicy != "optional" && reasonPolicy != "required" {
		return content{}, specErrorf("reason_policy is optional or required")
	}
	reference := ""
	if ref, present := r.get("reference"); present {
		s, ok := ref.(string)
		if !ok || jsLen(s) > maxReference {
			return content{}, specErrorf("reference is a string of at most %d characters", maxReference)
		}
		reference = s
	}
	ov, _ := r.get("on_violation")
	ot, _ := r.get("on_timeout")
	onViolation, onTimeout, err := validateActions(ov, ot)
	if err != nil {
		return content{}, err
	}
	trig, present := r.get("trigger")
	trigger, err := validateTrigger(trig, present)
	if err != nil {
		return content{}, err
	}
	chk, _ := r.get("check")
	check, kind, err := validateCheck(chk)
	if err != nil {
		return content{}, err
	}
	return content{
		instruction: jsTrim(instruction), trigger: trigger, check: check, kind: kind,
		onViolation: onViolation, onTimeout: onTimeout, reasonPolicy: reasonPolicy,
		owner: jsTrim(owner), reference: reference,
	}, nil
}

// hash is the backend's content hash: SHA-256 of the canonical JSON of the
// versioned content document, the value an eligibility record binds to.
func (c content) hash() (string, error) { return c.hashDoc(true) }

// humanHash is the content hash of a version-2 rule: the same algorithm,
// prefix and field names over the fields people write, without the check.
// A recompiled or corrected check therefore never changes it.
func (c content) humanHash() (string, error) { return c.hashDoc(false) }

func (c content) hashDoc(withCheck bool) (string, error) {
	doc := map[string]any{
		"version":       contentHashPrefix,
		"instruction":   c.instruction,
		"trigger":       Trigger{Paths: c.trigger, Selector: c.selector}.Projection(),
		"on_violation":  c.onViolation,
		"on_timeout":    c.onTimeout,
		"reason_policy": c.reasonPolicy,
		"owner":         c.owner,
		"reference":     c.reference,
	}
	if withCheck {
		doc["check"] = c.check
	}
	b, err := decide.Canonical(doc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Engines of a compiled check, the form a lockfile (and the backend store)
// keeps for a version-2 rule.
const (
	EngineCEL   = "cel"
	EngineJudge = "judge"
	// CheckKindCEL is the check kind of a CEL check.
	CheckKindCEL = "cel"
	// CheckKindJudged is the check kind of a check the selected model judges.
	CheckKindJudged = "judged"
	// maxExpr bounds a CEL expression, as the evaluator does.
	maxExpr       = 4096
	maxCheckItems = 20
)

// validateEngineCheck validates a compiled check's shape. A CEL check is
// type-checked where it is compiled and again where it is evaluated (an
// expression that fails there asks the developer, it never blocks); here
// only its shape is checked, as the backend checks it.
func validateEngineCheck(c *object) (map[string]any, string, error) {
	engine, _ := orDefault(c, "engine", nil).(string)
	switch engine {
	case EngineCEL:
		if err := onlyKeys(c, []string{"engine", "input_version", "expr", "condition", "examples", "applies_to"}, "cel"); err != nil {
			return nil, "", err
		}
		if v, _ := c.get("input_version"); v != float64(1) {
			return nil, "", specErrorf("cel.input_version must be 1")
		}
		e, _ := c.get("expr")
		expr, ok := e.(string)
		if !ok || jsTrim(expr) == "" || len(expr) > maxExpr {
			return nil, "", specErrorf("cel.expr is a 1..%d byte string", maxExpr)
		}
		out := map[string]any{"engine": engine, "input_version": 1, "expr": expr}
		if cond, present := c.get("condition"); present {
			if _, ok := cond.(*object); !ok {
				return nil, "", specErrorf("cel.condition must be an object")
			}
			out["condition"] = plain(cond)
		}
		if ex, present := c.get("examples"); present {
			list, ok := ex.([]any)
			if !ok || len(list) > maxCheckItems {
				return nil, "", specErrorf("cel.examples is a list of at most %d examples", maxCheckItems)
			}
			for _, item := range list {
				o, ok := item.(*object)
				if !ok {
					return nil, "", specErrorf("cel.examples holds {action, expect} objects")
				}
				if err := onlyKeys(o, []string{"action", "expect", "corrected"}, "cel.examples"); err != nil {
					return nil, "", err
				}
				a, _ := o.get("action")
				x, _ := o.get("expect")
				if s, ok := a.(string); !ok || s == "" || (x != "block" && x != "allow") {
					return nil, "", specErrorf("cel.examples holds {action, expect: block|allow} objects")
				}
			}
			out["examples"] = plain(ex)
		}
		if at, present := c.get("applies_to"); present {
			o, ok := at.(*object)
			if !ok {
				return nil, "", specErrorf("cel.applies_to must be an object")
			}
			if err := onlyKeys(o, []string{"kinds", "paths"}, "cel.applies_to"); err != nil {
				return nil, "", err
			}
			out["applies_to"] = plain(at)
		}
		return out, CheckKindCEL, nil
	case EngineJudge:
		if err := onlyKeys(c, []string{"engine", "family", "criterion"}, "judge"); err != nil {
			return nil, "", err
		}
		if f, _ := c.get("family"); f != JudgedTextCriterion {
			return nil, "", specErrorf("judge.family must be %s", JudgedTextCriterion)
		}
		crit, _ := c.get("criterion")
		criterion, ok := crit.(string)
		if !ok || jsTrim(criterion) == "" || jsLen(criterion) > maxInstruction {
			return nil, "", specErrorf("judge.criterion is a 1..%d character string", maxInstruction)
		}
		return map[string]any{"engine": engine, "family": JudgedTextCriterion, "criterion": jsTrim(criterion)}, CheckKindJudged, nil
	}
	return nil, "", specErrorf("check.engine must be one of %s, %s", EngineCEL, EngineJudge)
}

// plain turns a decoded value into plain JSON values the canonical encoder
// accepts: objects become maps, whole numbers ints; any other number is
// refused by the encoder, as it would be by the backend's.
func plain(v any) any {
	switch t := v.(type) {
	case *object:
		m := make(map[string]any, len(t.keys))
		for _, k := range t.keys {
			m[k] = plain(t.vals[k])
		}
		return m
	case []any:
		out := make([]any, 0, len(t))
		for _, e := range t {
			out = append(out, plain(e))
		}
		return out
	case float64:
		if t == float64(int64(t)) {
			return int(t)
		}
	}
	return v
}
