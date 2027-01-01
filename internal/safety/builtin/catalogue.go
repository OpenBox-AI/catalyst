package builtin

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
)

//go:embed catalogue/checks.json
var catalogueJSON []byte

// CheckSpec is one catalogue entry.
type CheckSpec struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Checkpoint string `json:"checkpoint"`
	Severity   string `json:"severity"`
	Category   string `json:"category"`
	Technique  struct {
		Category    string `json:"category"`
		Subcategory string `json:"subcategory"`
	} `json:"technique"`
	Lane        string            `json:"lane"`
	References  []string          `json:"references"`
	Modes       map[string]string `json:"modes"`
	Description string            `json:"description"`
	// OnUnknown is what a result the check could not read (GradeUnknown)
	// does: fail_closed for the invariants, ask_once otherwise. A check
	// that declares nothing is ask_once (ParseCatalogue fills it).
	OnUnknown check.OnUnknown `json:"on_unknown"`
	FastPath  bool            `json:"fast_path"`
	SRS       []string        `json:"srs"`
}

// RuleSpec is one rule a built-in check can report.
type RuleSpec struct {
	ID       string
	Check    string
	Title    string
	Severity string
	// Grade is the grade the rule's results carry: proven for a fact,
	// inferred for a guess, unknown for a rule that reports what its check
	// could not read.
	Grade check.Grade
	// Addition marks a rule beyond the PRD, shipped monitor-only until the
	// product owner keeps it.
	Addition bool
	// FastPath marks a detector precise by construction (a provider-prefixed
	// token or PEM block, an exact MAL- listing, OpenBox's own key files):
	// exempt from the 200-hit precision floor.
	FastPath bool
	// Precise marks a detector whose measured precision cleared the
	// enforce bar (see preciseRules) although its check's did not.
	Precise bool
	Labels  check.Labels
	// OnUnknown overrides the check's on_unknown for this rule, when set:
	// the secret checks' unscanned rule is an input too large to scan, a
	// check that could not decide, and is a silent note although the
	// secret checks fail closed on a secret they found but cannot place.
	OnUnknown check.OnUnknown
}

// CatalogueFile is the loaded catalogue: the checks with their preset modes
// and every fixed rule id the built-in checks report.
type CatalogueFile struct {
	Version int         `json:"version"`
	Checks  []CheckSpec `json:"checks"`
	Rules   []RuleSpec  `json:"-"`
}

// Security checks that can stop an action, beside the privacy checks the
// secrets and pii packages name. Each is a catalogue entry, so its mode
// resolves like any other check's.
const (
	CheckThreatInPrompt       = "threat_in_prompt"
	CheckThreatInToolCall     = "threat_in_tool_call"
	CheckThreatInToolResult   = "threat_in_tool_result"
	CheckPersonalDataTransfer = "personal_data_transfer"
	CheckOrgBlockList         = "org_block_list"
	CheckSelfProtection       = "self_protection"
	CheckProxySecretHold      = "proxy_secret_hold"
	// CheckClearHarm is a short list of actions with an exact reader each. It
	// is the one check that Personal mode can block with, and it does so by
	// default (PersonalDefault).
	CheckClearHarm = "clear_harm"
)

// Optional names the checks that no preset turns on. Each one selects a pack
// of rules for an environment that holds production systems.
var Optional = []string{"cloud_production", "database_destruction", "infrastructure_destruction", "kubernetes_production"}

// Packs names every check that a pack of rules serves.
var Packs = append([]string{CheckClearHarm}, Optional...)

// Presets a catalogue default is defined for.
var presets = []string{"relaxed", "recommended", "lockdown"}

var loadCatalogue = sync.OnceValues(func() (CatalogueFile, error) { return ParseCatalogue(catalogueJSON) })

// ParseCatalogue reads privacy check descriptors and preset configuration.
func ParseCatalogue(raw []byte) (CatalogueFile, error) {
	var c CatalogueFile
	if err := json.Unmarshal(raw, &c); err != nil {
		return CatalogueFile{}, fmt.Errorf("safety catalogue: %w", err)
	}
	if len(c.Checks) == 0 {
		return CatalogueFile{}, errors.New("safety catalogue: no checks")
	}
	for i, ch := range c.Checks {
		switch ch.OnUnknown {
		case "":
			c.Checks[i].OnUnknown = check.OnUnknownAskOnce
		case check.OnUnknownFailClosed, check.OnUnknownPosture, check.OnUnknownAskOnce:
		default:
			return CatalogueFile{}, fmt.Errorf("safety catalogue: %s has on_unknown %q", ch.ID, ch.OnUnknown)
		}
		for _, p := range presets {
			if !slices.Contains(Modes, ch.Modes[p]) {
				return CatalogueFile{}, fmt.Errorf("safety catalogue: %s has mode %q for %s", ch.ID, ch.Modes[p], p)
			}
		}
	}
	piiRules := pii.Rules()
	for id, grade := range piiRules {
		_, name, _ := strings.Cut(id, "/")
		c.Rules = append(c.Rules, RuleSpec{ID: id, Check: pii.CheckID, Title: "Personal data: " + strings.ReplaceAll(name, "-", " "), Severity: check.SeverityMedium, Grade: grade})
	}
	slices.SortFunc(c.Rules, func(a, b RuleSpec) int { return strings.Compare(a.ID, b.ID) })
	return c, nil
}

// Catalogue returns the embedded catalogue.
func Catalogue() (CatalogueFile, error) { return loadCatalogue() }

// Default is the mode a preset gives a check, empty for an unknown check or
// preset.
func (c CatalogueFile) Default(checkID, preset string) string {
	if !slices.Contains(presets, preset) {
		return ""
	}
	if ch, ok := c.Check(checkID); ok {
		return ch.Modes[preset]
	}
	return ""
}

// PersonalDefault is the mode a preset gives a check in Personal mode. Block
// becomes Warn there, except for clear_harm, which blocks unless the preset is
// relaxed.
func (c CatalogueFile) PersonalDefault(checkID, preset string) string {
	mode := c.Default(checkID, preset)
	switch {
	case checkID == CheckClearHarm && mode != "" && preset != "relaxed":
		return "enforce"
	case checkID != CheckClearHarm && mode == "enforce":
		return "monitor"
	}
	return mode
}

// Check looks up a check by id.
func (c CatalogueFile) Check(id string) (CheckSpec, bool) {
	for _, ch := range c.Checks {
		if ch.ID == id {
			return ch, true
		}
	}
	return CheckSpec{}, false
}

// Rule looks up a rule by id. Secret rules are named by the scanner's
// category, so any "secret_in_prompt/<category>" or
// "secret_in_tool_call/<category>" resolves.
func (c CatalogueFile) Rule(id string) (RuleSpec, bool) {
	for _, r := range c.Rules {
		if r.ID == id {
			return r, true
		}
	}
	checkID, cat, ok := strings.Cut(id, "/")
	if !ok || cat == "" || (checkID != secrets.CheckPrompt && checkID != secrets.CheckToolCall) {
		return RuleSpec{}, false
	}
	title := "Secret in tool call"
	if checkID == secrets.CheckPrompt {
		title = "Secret in prompt"
	}
	grade, on := secrets.Grade(cat), check.OnUnknown("")
	if cat == "unscanned" {
		title, grade, on = "Input too large to scan for secrets", check.GradeUnknown, check.OnUnknownAskOnce
	}
	return RuleSpec{ID: id, Check: checkID, Title: title, Severity: check.SeverityHigh, Grade: grade, FastPath: grade == check.GradeProven, OnUnknown: on}, true
}

// OnUnknown is what a result of rule that could not decide does: the
// rule's own declaration when it has one, else its check's (ask_once for a
// check the catalogue does not list).
func (c CatalogueFile) OnUnknown(rule, checkID string) check.OnUnknown {
	if r, ok := c.Rule(rule); ok && r.OnUnknown != "" {
		return r.OnUnknown
	}
	if ch, ok := c.Check(checkID); ok {
		return ch.OnUnknown
	}
	return check.OnUnknownAskOnce
}
