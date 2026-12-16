// Package rulefile reads rule files -- a repo's .openbox/constraints.yaml or
// the developer's own ~/.openbox/rules.yaml -- exactly as the backend's repo
// sync reads a connected repo's file, and turns the rules into a pack the
// existing facts evaluator and the copied decider accept unchanged.
//
// Version 1 carries a typed check in every rule. Version 2 carries only what
// people write (text and optional scope); each rule's check lives in the
// machine-written lockfile beside it and is attached with SetCheck.
//
// A whole file applies or nothing does: Parse returns every rule or the
// first problem, never a partial list.
package rulefile

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// PrivateRepoStoreDir is the reserved private rules directory under Git's common directory.
const PrivateRepoStoreDir = "openbox-private-rules"

// InPrivateRepoStore also matches the store directory itself so protections
// cover an edit or removal of the entire store.
func InPrivateRepoStore(path string) bool {
	return PrivateRepoStore(path) != ""
}

// PrivateRepoStore returns the directory at the reserved component of path.
// A caller protecting filesystem changes should also confirm it is a Git
// metadata location.
func PrivateRepoStore(path string) string {
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		name := filepath.Base(dir)
		if strings.EqualFold(name, PrivateRepoStoreDir) {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// Limits and the legacy file name used by the backend's messages. The
// standalone reader attaches the path it actually opened to parse errors.
const (
	FileName     = ".openbox/constraints.yaml"
	MaxFileBytes = 256 * 1024
	MaxFileRules = 200
)

// Scopes a pack is built for. A repo rule belongs to one canonical repo; a
// user rule follows the developer into every repo.
const (
	ScopeRepo = "repo"
	ScopeUser = "user"
)

var (
	fileStatuses   = []string{"draft", "active", "advisory", "probation", "disabled"}
	ruleKeys       = []string{"label", "status", "instruction", "trigger", "check", "on_violation", "on_timeout", "reason_policy", "owner", "reference"}
	servedStatuses = []string{"active", "advisory", "probation"}
)

// identityNamespace is the fixed UUIDv5 namespace of locally derived rule
// identities. Changing it changes every local rule_uid and so orphans every
// stored local acknowledgement; it is a constant for that reason.
var identityNamespace = uuid.MustParse("4e1d9cf0-f089-4a5b-97c5-986eb4d156ad")

// SpecError is a rule file the backend would refuse; Msg is the backend's
// message for the same file.
type SpecError struct{ Msg string }

func (e *SpecError) Error() string { return e.Msg }

// Trigger combines repo-relative globs with an optional exact MCP operation.
type Trigger struct {
	Paths    []string     `json:"paths"`
	Selector *MCPSelector `json:"selector,omitempty"`
}

// FileRule is one validated rule of a file, normalised as the backend
// stores it: sets sorted, defaults filled, instruction and owner trimmed.
// Hash is the backend's content hash of the rule.
type FileRule struct {
	// ConfiguredAction preserves the authored action after legacy normalization.
	ConfiguredAction string `json:"-"`

	// Format is the file version the rule was read from (1 or 2).
	Format int
	// IDDerived is true for a version-2 rule whose id was not written in
	// the file and was derived from its text; doctor reports it.
	IDDerived   bool
	Label       string
	Status      string
	Instruction string
	Trigger     Trigger
	Check       map[string]any
	CheckKind   string
	OnViolation string
	OnTimeout   string
	// OnViolationDefault is true for a version-2 rule that does not write
	// on_violation, so its action follows how it is checked (ExactBlocks).
	OnViolationDefault bool
	ReasonPolicy       string
	Owner              string
	Reference          string
	Hash               string
}

// Parse reads and validates a whole rule file, with the repo file's owner
// default.
func Parse(text []byte) ([]FileRule, error) { return ParseWith(text, Options{}) }

// ParseWith reads and validates a whole rule file of either version.
func ParseWith(text []byte, opts Options) ([]FileRule, error) {
	if len(text) > MaxFileBytes {
		return nil, specErrorf("%s is larger than %d bytes", FileName, MaxFileBytes)
	}
	doc, err := loadJSONYAML(text)
	if err != nil {
		first, _, _ := strings.Cut(err.Error(), "\n")
		return nil, specErrorf("%s is not valid YAML: %s", FileName, first)
	}
	top, ok := doc.(*object)
	if !ok {
		return nil, specErrorf("%s must be a mapping", FileName)
	}
	var extra []string
	for _, k := range top.orderedKeys() {
		if k != "version" && k != "rules" {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		return nil, specErrorf("unknown top-level key %s", strings.Join(extra, ", "))
	}
	version, _ := top.get("version")
	if version != float64(1) && version != float64(2) {
		return nil, specErrorf("version must be 1 or 2")
	}
	rawRules, _ := top.get("rules")
	list, ok := rawRules.([]any)
	if !ok {
		return nil, specErrorf("rules must be a list")
	}
	if len(list) > MaxFileRules {
		return nil, specErrorf("at most %d rules", MaxFileRules)
	}
	if version == float64(2) {
		return parseV2(list, opts)
	}
	out := make([]FileRule, 0, len(list))
	seen := map[string]bool{}
	for i, raw := range list {
		rule, err := parseRule(raw, fmt.Sprintf("rules[%d]", i), seen)
		if err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, nil
}

func parseRule(raw any, where string, seen map[string]bool) (FileRule, error) {
	r, ok := raw.(*object)
	if !ok {
		return FileRule{}, specErrorf("%s must be a mapping", where)
	}
	var unknown []string
	for _, k := range r.orderedKeys() {
		if !slices.Contains(ruleKeys, k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		return FileRule{}, specErrorf("%s: unknown key %s", where, strings.Join(unknown, ", "))
	}
	l, _ := r.get("label")
	label, ok := l.(string)
	if !ok || !validLabel(label) {
		return FileRule{}, specErrorf("%s: label is lowercase letters, digits and dashes", where)
	}
	if seen[label] {
		return FileRule{}, specErrorf("%s: label %s repeats", where, label)
	}
	seen[label] = true
	status, ok := orDefault(r, "status", "active").(string)
	if !ok || !slices.Contains(fileStatuses, status) {
		return FileRule{}, specErrorf("%s: status must be one of %s", where, strings.Join(fileStatuses, ", "))
	}
	c, err := buildContent(r)
	if err != nil {
		return FileRule{}, specErrorf("%s (%s): %s", where, label, err.Error())
	}
	hash, err := c.hash()
	if err != nil {
		return FileRule{}, fmt.Errorf("%s (%s): content hash: %w", where, label, err)
	}
	return FileRule{
		Format: 1, Label: label, Status: status, Instruction: c.instruction, Trigger: Trigger{Paths: c.trigger},
		Check: c.check, CheckKind: c.kind, OnViolation: c.onViolation, OnTimeout: c.onTimeout,
		ReasonPolicy: c.reasonPolicy, Owner: c.owner, Reference: c.reference, Hash: hash,
	}, nil
}

// validLabel is the backend's /^[a-z0-9][a-z0-9-]{0,63}$/.
func validLabel(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		alnum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if !alnum && (i == 0 || ch != '-') {
			return false
		}
	}
	return true
}

// ToPack builds the pack for rules of one scope, as the backend's snapshot
// would serve them: only active, advisory and probation rules, generation 1,
// the default settings, and the policy hash over the served rules.
//
// Identifiers are stable UUIDv5 values, so the same file yields the same
// pack and stored acknowledgements stay bound across runs: a rule's identity
// is its scope and label, a content revision changes with its content hash,
// and a status revision changes with its status. repo must be a canonical
// host/owner/repo (the local fallback is local/<user>/<basename>).
func ToPack(rules []FileRule, scope, agentID, repo string) (orgconstraints.Pack, error) {
	if scope != ScopeRepo && scope != ScopeUser {
		return orgconstraints.Pack{}, fmt.Errorf("rule scope %q is neither %s nor %s", scope, ScopeRepo, ScopeUser)
	}
	if repo == "" || len(repo) > 255 || orgconstraints.CanonicalRepo(repo) != repo {
		return orgconstraints.Pack{}, fmt.Errorf("repo %q is not a canonical host/owner/repo", repo)
	}
	scopeRef := ""
	if scope == ScopeRepo {
		scopeRef = repo
	}
	served := make([]orgconstraints.Rule, 0, len(rules))
	seen := map[string]bool{}
	for _, fr := range rules {
		if seen[fr.Label] {
			return orgconstraints.Pack{}, fmt.Errorf("rule label %s appears twice in one scope", fr.Label)
		}
		seen[fr.Label] = true
		if !slices.Contains(servedStatuses, fr.Status) || fr.Uncompiled() {
			// An uncompiled rule has no check yet: it is listed by the
			// commands that show rules, and served once it is compiled.
			continue
		}
		r, err := packRule(fr, scope, scopeRef)
		if err != nil {
			return orgconstraints.Pack{}, err
		}
		served = append(served, r)
	}
	settings := decide.Settings{JudgedInterruptionCap: decide.DefaultJudgedCap}
	hash, err := PolicyHash(served, settings)
	if err != nil {
		return orgconstraints.Pack{}, err
	}
	readiness := decide.ReadinessReady
	if len(served) == 0 {
		readiness = decide.ReadinessReadyEmpty
	}
	return orgconstraints.Pack{
		PackVersion:  1,
		AgentID:      agentID,
		Repo:         repo,
		Readiness:    readiness,
		Generation:   1,
		PolicyHash:   hash,
		Settings:     map[string]int{"judged_interruption_cap": settings.JudgedInterruptionCap},
		Rules:        served,
		Suppressions: []orgconstraints.Suppression{},
		Ledger:       []orgconstraints.LedgerRecord{},
	}, nil
}

// Checked reports whether a rule with status is compiled and checked on each
// call: an active rule, and a rule in probation, which Catalyst evaluates and
// records without stopping anything, so it must be compiled to be measured
// and armed.
func Checked(status string) bool { return status == "active" || status == "probation" }

// UncheckedRules are the checked rules (Checked) of one scope that have no
// check yet, shaped as a pack would serve them but with a null check. They
// are never served or decided; the hook tells the agent about them and
// reports each call they would apply to as not checked.
func UncheckedRules(rules []FileRule, scope, repo string) []orgconstraints.Rule {
	scopeRef := ""
	if scope == ScopeRepo {
		scopeRef = repo
	}
	var out []orgconstraints.Rule
	for _, fr := range rules {
		if !Checked(fr.Status) || !fr.Uncompiled() {
			continue
		}
		fr.Check, fr.CheckKind = nil, ""
		if r, err := packRule(fr, scope, scopeRef); err == nil {
			out = append(out, r)
		}
	}
	return out
}

func packRule(fr FileRule, scope, scopeRef string) (orgconstraints.Rule, error) {
	trigger, err := json.Marshal(fr.Trigger)
	if err != nil {
		return orgconstraints.Rule{}, fmt.Errorf("rule %s trigger: %w", fr.Label, err)
	}
	check, err := json.Marshal(fr.Check)
	if err != nil {
		return orgconstraints.Rule{}, fmt.Errorf("rule %s check: %w", fr.Label, err)
	}
	ruleUID := uuid.NewSHA1(identityNamespace, []byte(scope+"\x00"+fr.Label)).String()
	return orgconstraints.Rule{
		RuleUID:           ruleUID,
		RuleRevisionUID:   uuid.NewSHA1(identityNamespace, []byte("revision\x00"+ruleUID+"\x00"+fr.Hash)).String(),
		StatusRevisionUID: uuid.NewSHA1(identityNamespace, []byte("status\x00"+ruleUID+"\x00"+fr.Status)).String(),
		ScopeType:         scope,
		ScopeRef:          scopeRef,
		Label:             fr.Label,
		Status:            fr.Status,
		Instruction:       fr.Instruction,
		Trigger:           trigger,
		Check:             check,
		CheckKind:         fr.CheckKind,
		OnViolation:       fr.OnViolation,
		OnTimeout:         fr.OnTimeout,
		ReasonPolicy:      fr.ReasonPolicy,
		Owner:             fr.Owner,
		Reference:         fr.Reference,
	}, nil
}

// ETag is the quoted policy hash, the entity tag a locally built pack is
// reported under in the facts.
func ETag(p orgconstraints.Pack) string { return `"` + p.PolicyHash + `"` }

// PolicyHash is core's policy hash over rules as a pack carries them.
func PolicyHash(rules []orgconstraints.Rule, settings decide.Settings) (string, error) {
	members := make([]decide.Member, 0, len(rules))
	for _, r := range rules {
		trigger, err := decide.DecodeJSONObject(r.Trigger)
		if err != nil {
			return "", fmt.Errorf("rule %s trigger: %w", r.RuleUID, err)
		}
		check, err := decide.DecodeJSONObject(r.Check)
		if err != nil {
			return "", fmt.Errorf("rule %s check: %w", r.RuleUID, err)
		}
		members = append(members, decide.Member{
			RuleUID: r.RuleUID, RuleRevisionUID: r.RuleRevisionUID, StatusRevisionUID: r.StatusRevisionUID,
			Status: r.Status, ScopeType: r.ScopeType, ScopeRef: r.ScopeRef, Label: r.Label,
			Instruction: r.Instruction, Trigger: trigger, Check: check,
			OnViolation: r.OnViolation, OnTimeout: r.OnTimeout, ReasonPolicy: r.ReasonPolicy,
			Owner: r.Owner, Reference: r.Reference,
		})
	}
	hash, err := decide.PolicyHash(members, settings)
	if err != nil {
		return "", fmt.Errorf("policy hash: %w", err)
	}
	return hash, nil
}
