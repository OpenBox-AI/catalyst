package rulefile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// Version-2 rule files hold only what people write: an id OpenBox writes on
// save, the text, and an optional scope, status, owner, on_violation and
// reference. The check each rule is enforced by lives in the lockfile beside
// the file (.openbox/constraints.lock.yaml, ~/.openbox/rules.lock.yaml) and is
// attached with SetCheck; a rule without one is uncompiled.

// DefaultRepoOwner is the owner of a repo-file rule that names none.
const DefaultRepoOwner = "repository"

// LockFileName is the repo lockfile's path, beside FileName.
const LockFileName = ".openbox/constraints.lock.yaml"

var v2RuleKeys = []string{"id", "text", "scope", "status", "owner", "on_violation", "reference"}

// Options are the per-file defaults a version-2 file is read with.
type Options struct {
	// Owner is the owner of a rule that names none: DefaultRepoOwner for a
	// repo file (the default when empty), the signed-in developer for the
	// personal file.
	Owner string
}

// MCPSelector uses the same validation as the shared action evaluator.
type MCPSelector = constraints.MCPSelector

// Projection supplies the canonical, versioned scope for rule and lock hashing.
func (t Trigger) Projection() map[string]any {
	scope := map[string]any{"paths": t.Paths}
	if s := t.Selector; s != nil {
		selector := map[string]any{"version": s.Version, "server": s.Server, "operation": s.Operation}
		if s.Version == 2 {
			selector["review_above_pence"] = s.ReviewAbovePence
		}
		scope["selector"] = selector
	}
	return scope
}

func parseSelector(raw any) (*MCPSelector, error) {
	obj, ok := raw.(*object)
	if !ok {
		return nil, specErrorf("scope.selector must be an object")
	}
	if err := onlyKeys(obj, []string{"version", "server", "operation", "review_above_pence"}, "scope.selector"); err != nil {
		return nil, err
	}
	v, _ := obj.get("version")
	if v != float64(1) && v != float64(2) {
		return nil, specErrorf("scope.selector.version must be 1 or 2")
	}
	server, _ := obj.vals["server"].(string)
	operation, _ := obj.vals["operation"].(string)
	selector := &MCPSelector{Version: int(v.(float64)), Server: server, Operation: operation}
	if n := obj.threshold; n != nil {
		amount, err := strconv.ParseInt(n.Value, 10, 64)
		if n.ShortTag() != "!!int" || err != nil || amount <= 0 || strconv.FormatInt(amount, 10) != n.Value {
			return nil, specErrorf("scope.selector.review_above_pence must be a positive decimal integer")
		}
		selector.ReviewAbovePence = amount
	}
	if err := selector.Validate(); err != nil {
		return nil, specErrorf("scope.selector: %s", err)
	}
	return selector, nil
}

// V2Rule is one rule as a version-2 file spells it. Empty fields are
// omitted when written; they take their defaults when read.
type V2Rule struct {
	ID          string
	Text        string
	ScopePaths  []string
	Selector    *MCPSelector
	Status      string
	Owner       string
	OnViolation string
	Reference   string
}

// ExactBlocks applies the default action to a compiled version-2 rule that
// does not write on_violation: a rule checked exactly blocks the change it
// matches (and so blocks on timeout), while a judged rule keeps acknowledge,
// which asks. A rule whose action changes this way gets a revision derived
// from its content hash and the action, so an acknowledgement given while it
// asked never carries over to the rule that blocks.
func (fr *FileRule) ExactBlocks() {
	if fr.Trigger.Selector != nil && fr.Trigger.Selector.Version == 2 {
		return
	}
	if fr.Format != 2 || !fr.OnViolationDefault || fr.Uncompiled() || fr.CheckKind == CheckKindJudged {
		return
	}
	if fr.OnViolation == "block" && fr.OnTimeout == "block" {
		return
	}
	fr.OnViolation, fr.OnTimeout = "block", "block"
	sum := sha256.Sum256([]byte("openbox-local-exact-block/v1\x00" + fr.Hash))
	fr.Hash = hex.EncodeToString(sum[:])
}

// JudgedAsks runs a rule whose check is judged and whose on_violation would
// block or wait for an admin (written by hand, or by an older OpenBox) as a
// judged rule runs by default: it asks (acknowledge) and allows on timeout.
// A judged rule cannot tell before a call runs which files it covers, so
// blocking would refuse every change in the repository. The rule gets a
// revision derived from its content hash, as ExactBlocks does, and JudgedAsks
// reports whether it changed the rule.
func (fr *FileRule) JudgedAsks() bool {
	if fr.CheckKind != CheckKindJudged || (fr.OnViolation != "block" && fr.OnViolation != "approve") {
		return false
	}
	if fr.ConfiguredAction == "" {
		fr.ConfiguredAction = fr.OnViolation
	}
	fr.OnViolation, fr.OnTimeout = "acknowledge", "allow"
	sum := sha256.Sum256([]byte("openbox-local-judged-asks/v1\x00" + fr.Hash))
	fr.Hash = hex.EncodeToString(sum[:])
	return true
}

// JudgedCannotBlock is what is said about a rule JudgedAsks changed.
const JudgedCannotBlock = "AI-judged rules can't block; this rule asks instead"

// Uncompiled reports a rule that has no check to enforce yet.
func (fr FileRule) Uncompiled() bool { return fr.Check == nil || fr.CheckKind == "" }

// SetCheck attaches a compiled or migrated check to a rule, validated as the
// backend validates a check. It never changes the rule's content hash.
func (fr *FileRule) SetCheck(check map[string]any) error {
	norm, kind, err := NormaliseCheck(check)
	if err != nil {
		return err
	}
	fr.Check, fr.CheckKind = norm, kind
	return nil
}

// NormaliseCheck validates a check object and returns it normalised (sets
// sorted, defaults filled) with its kind.
func NormaliseCheck(check map[string]any) (map[string]any, string, error) {
	if check == nil {
		return nil, "", specErrorf("check must be an object")
	}
	b, err := json.Marshal(check)
	if err != nil {
		return nil, "", fmt.Errorf("check: %w", err)
	}
	doc, err := loadJSONYAML(b)
	if err != nil {
		return nil, "", fmt.Errorf("check: %w", err)
	}
	return validateCheck(doc)
}

// SlugID is the id OpenBox writes for a rule's text: lowercase letters,
// digits and single dashes, at most 64 characters, made unique against taken
// by a -2, -3 ... suffix. It never changes once written, even when the text
// does.
func SlugID(text string, taken map[string]bool) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(text) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	base := strings.TrimRight(b.String(), "-")
	if len(base) > 64 {
		base = strings.TrimRight(base[:64], "-")
	}
	if base == "" {
		base = "rule"
	}
	id := base
	for n := 2; taken[id]; n++ {
		suffix := "-" + strconv.Itoa(n)
		stem := base
		if len(stem)+len(suffix) > 64 {
			stem = strings.TrimRight(stem[:64-len(suffix)], "-")
		}
		id = stem + suffix
	}
	return id
}

func parseV2(list []any, opts Options) ([]FileRule, error) {
	owner := opts.Owner
	if owner == "" {
		owner = DefaultRepoOwner
	}
	// Written ids are reserved first, so a derived id never takes one.
	taken := map[string]bool{}
	for _, raw := range list {
		if r, ok := raw.(*object); ok {
			if id, ok := r.vals["id"].(string); ok {
				taken[id] = true
			}
		}
	}
	out := make([]FileRule, 0, len(list))
	seen := map[string]bool{}
	for i, raw := range list {
		rule, err := parseV2Rule(raw, fmt.Sprintf("rules[%d]", i), seen, taken, owner)
		if err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, nil
}

func parseV2Rule(raw any, where string, seen, taken map[string]bool, owner string) (FileRule, error) {
	r, ok := raw.(*object)
	if !ok {
		return FileRule{}, specErrorf("%s must be a mapping", where)
	}
	var unknown []string
	hasCheck := false
	for _, k := range r.orderedKeys() {
		switch {
		case k == "check":
			hasCheck = true
		case !slices.Contains(v2RuleKeys, k):
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return FileRule{}, specErrorf("%s: unknown key %s", where, strings.Join(unknown, ", "))
	}
	t, _ := r.get("text")
	text, _ := t.(string)
	label, derived := "", false
	if v, present := r.get("id"); present {
		id, ok := v.(string)
		if !ok || !validLabel(id) {
			return FileRule{}, specErrorf("%s: id is lowercase letters, digits and dashes", where)
		}
		if seen[id] {
			return FileRule{}, specErrorf("%s: id %s repeats", where, id)
		}
		label = id
	} else {
		label, derived = SlugID(text, taken), true
		taken[label] = true
	}
	seen[label] = true
	if hasCheck {
		return FileRule{}, specErrorf("%s (%s): checks live in %s; edit the text instead", where, label, LockFileName)
	}
	if jsTrim(text) == "" || jsLen(text) > maxInstruction {
		return FileRule{}, specErrorf("%s (%s): text is a 1..%d character string", where, label, maxInstruction)
	}
	status, ok := orDefault(r, "status", "active").(string)
	if !ok || !slices.Contains(fileStatuses, status) {
		return FileRule{}, specErrorf("%s (%s): status must be one of %s", where, label, strings.Join(fileStatuses, ", "))
	}
	c, err := buildV2Content(r, text, owner)
	if err != nil {
		return FileRule{}, specErrorf("%s (%s): %s", where, label, err.Error())
	}
	hash, err := c.humanHash()
	if err != nil {
		return FileRule{}, fmt.Errorf("%s (%s): content hash: %w", where, label, err)
	}
	_, wroteAction := r.get("on_violation")
	return FileRule{
		Format: 2, IDDerived: derived, Label: label, Status: status, Instruction: c.instruction, OnViolationDefault: !wroteAction,
		Trigger: Trigger{Paths: c.trigger, Selector: c.selector}, OnViolation: c.onViolation, OnTimeout: c.onTimeout,
		ReasonPolicy: c.reasonPolicy, Owner: c.owner, Reference: c.reference, Hash: hash,
	}, nil
}

// buildV2Content materialises a version-2 rule's defaults before hashing, so
// writing a default out explicitly never changes the hash. on_timeout is not
// written by people: a rule that blocks or needs an approval also blocks on
// timeout (the backend refuses anything looser); every other rule allows.
func buildV2Content(r *object, text, defaultOwner string) (content, error) {
	owner, ok := orDefault(r, "owner", defaultOwner).(string)
	if !ok || jsTrim(owner) == "" || jsLen(owner) > maxOwner {
		return content{}, specErrorf("owner is a 1..%d character string", maxOwner)
	}
	reference := ""
	if ref, present := r.get("reference"); present {
		s, ok := ref.(string)
		if !ok || jsLen(s) > maxReference {
			return content{}, specErrorf("reference is a string of at most %d characters", maxReference)
		}
		reference = s
	}
	onViolation, ok := orDefault(r, "on_violation", "acknowledge").(string)
	if !ok || !slices.Contains(violationOrder, onViolation) {
		return content{}, specErrorf("on_violation must be one of %s", strings.Join(violationOrder, ", "))
	}
	onTimeout := "allow"
	if onViolation == "block" || onViolation == "approve" {
		onTimeout = "block"
	}
	trigger := []string{"**"}
	var selector *MCPSelector
	if sc, present := r.get("scope"); present && sc != nil {
		s, ok := sc.(*object)
		if !ok {
			return content{}, specErrorf("scope must be an object")
		}
		if err := onlyKeys(s, []string{"paths", "selector"}, "scope"); err != nil {
			return content{}, err
		}
		var err error
		if raw, ok := s.get("selector"); ok {
			selector, err = parseSelector(raw)
			if err != nil {
				return content{}, err
			}
		}
		if trigger, err = globList(orDefault(s, "paths", []any{"**"}), "scope.paths", false); err != nil {
			return content{}, err
		}
	}
	if selector != nil && selector.Version == 2 {
		if !slices.Equal(trigger, []string{"**"}) {
			return content{}, specErrorf("transfer review cannot use file path filters")
		}
		if onViolation != "acknowledge" {
			return content{}, specErrorf("transfer review requires Ask (on_violation: acknowledge)")
		}
		onTimeout = "block"
	}
	return content{
		instruction: jsTrim(text), trigger: trigger, selector: selector, onViolation: onViolation, onTimeout: onTimeout,
		reasonPolicy: "required", owner: jsTrim(owner), reference: reference,
	}, nil
}

// ConvertV1 turns version-1 rules into version-2 rules and returns each
// rule's old check keyed by id, which a conversion keeps as the rule's
// compiled check (marked corrected_by: migration in the lockfile). The id is
// the old label, so every rule_uid is unchanged; the content hash, and so the
// revision, changes once because the check leaves it.
func ConvertV1(rules []FileRule) ([]V2Rule, map[string]map[string]any) {
	out := make([]V2Rule, 0, len(rules))
	checks := make(map[string]map[string]any, len(rules))
	for _, fr := range rules {
		v := V2Rule{ID: fr.Label, Text: fr.Instruction, Owner: fr.Owner, Reference: fr.Reference}
		if !(len(fr.Trigger.Paths) == 1 && fr.Trigger.Paths[0] == "**") {
			v.ScopePaths = slices.Clone(fr.Trigger.Paths)
		}
		if fr.Status != "active" {
			v.Status = fr.Status
		}
		// A version-1 rule always writes its on_violation, and the
		// converted rule keeps it: left out, an exact rule would block by
		// default instead (ExactBlocks).
		if !fr.OnViolationDefault {
			v.OnViolation = fr.OnViolation
		}
		out = append(out, v)
		if fr.Check != nil {
			checks[fr.Label] = fr.Check
		}
	}
	return out, checks
}

// MarshalV2 writes a version-2 file. Every string is a JSON-quoted YAML
// scalar, so no text can change the file's structure.
func MarshalV2(rules []V2Rule) []byte {
	var b strings.Builder
	b.WriteString("version: 2\n")
	if len(rules) == 0 {
		b.WriteString("rules: []\n")
		return []byte(b.String())
	}
	b.WriteString("rules:\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "  - id: %s\n", quote(r.ID))
		fmt.Fprintf(&b, "    text: %s\n", quote(r.Text))
		if r.Selector != nil {
			trigger := Trigger{Paths: r.ScopePaths, Selector: r.Selector}
			if len(trigger.Paths) == 0 {
				trigger.Paths = []string{"**"}
			}
			data, _ := json.Marshal(trigger)
			fmt.Fprintf(&b, "    scope: %s\n", data)
		} else if len(r.ScopePaths) > 0 {
			qs := make([]string, 0, len(r.ScopePaths))
			for _, p := range r.ScopePaths {
				qs = append(qs, quote(p))
			}
			fmt.Fprintf(&b, "    scope: { paths: [%s] }\n", strings.Join(qs, ", "))
		}
		for _, kv := range [][2]string{{"status", r.Status}, {"owner", r.Owner}, {"on_violation", r.OnViolation}, {"reference", r.Reference}} {
			if kv[1] != "" {
				fmt.Fprintf(&b, "    %s: %s\n", kv[0], quote(kv[1]))
			}
		}
	}
	return []byte(b.String())
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// AsV2 is a parsed version-2 rule as its file spells it, with every field
// that holds its default left out (defaultOwner is the file's owner) and an
// on_violation kept exactly when the file wrote one.
func AsV2(fr FileRule, defaultOwner string) V2Rule {
	if defaultOwner == "" {
		defaultOwner = DefaultRepoOwner
	}
	v := V2Rule{ID: fr.Label, Text: fr.Instruction, Reference: fr.Reference, Selector: fr.Trigger.Selector}
	if !(len(fr.Trigger.Paths) == 1 && fr.Trigger.Paths[0] == "**") {
		v.ScopePaths = slices.Clone(fr.Trigger.Paths)
	}
	if fr.Status != "active" {
		v.Status = fr.Status
	}
	if fr.Owner != defaultOwner {
		v.Owner = fr.Owner
	}
	// An on_violation the file wrote is kept as written, acknowledge too:
	// left out, an exact rule would block by default instead (ExactBlocks).
	if !fr.OnViolationDefault {
		v.OnViolation = fr.OnViolation
	}
	return v
}
