package orgconstraints

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// FactsKey is the event metadata key the facts ride under.
const FactsKey = "openbox_constraints"

// Reason codes the facts carry; never free text.
const (
	ReasonChangeNotInspectable = "change_not_inspectable"
	ReasonAllowlistUnreadable  = "allowlist_unreadable"
	ReasonPatternUnsupported   = "token_pattern_unsupported"
	ReasonJudgedNotEvaluated   = "judged_not_evaluated"
	ReasonCheckUnsupported     = "check_kind_unsupported"
	ReasonTicketReference      = "ticket_reference_missing"
	ReasonTicketRead           = "ticket_read_missing"
	ReasonTicketReadUnprovable = "ticket_read_unprovable"
)

// Results a rule reports.
const (
	ResultPass          = "pass"
	ResultViolation     = "violation"
	ResultUnavailable   = "unavailable"
	ResultNotApplicable = "not_applicable"
)

// Session is what the sequence check needs from the session: the ticket the
// branch or prompts reference, whether a successful read of it was observed
// after the tool completed, and whether this is the session's first change.
type Session struct {
	Branch        string
	TicketKey     string
	TicketRead    bool
	FirstMutation bool
	// ReadUnprovable is true on a host whose post-tool event carries no
	// outcome, so a successful read can never be observed there.
	ReadUnprovable bool
	// History is the session's earlier calls that ran, Running those that
	// were allowed and have no result yet. Only a CEL check reads them.
	History, Running []checkinput.Call
}

// Input is one tool call to evaluate against a pack.
type Input struct {
	Pack     *Cached
	RepoRoot string // canonical checkout root
	// Tool and ToolInput are the call itself, which a CEL check reads (a
	// command, a fetched URL); the typed checks read only Changes.
	Tool            string
	ToolInput       json.RawMessage
	Changes         []constraints.FileChange
	ActionID        string
	AttemptID       string
	Continuation    string
	ManagedSettings *bool
	Session         Session
}

type occurrence struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
}

type result struct {
	RuleUID         string       `json:"rule_uid"`
	RuleRevisionUID string       `json:"rule_revision_uid"`
	Result          string       `json:"result"`
	ReasonCode      string       `json:"reason_code,omitempty"`
	Occurrences     []occurrence `json:"occurrences,omitempty"`
}

type packRef struct {
	Generation int64  `json:"generation"`
	PolicyHash string `json:"policy_hash"`
	ETag       string `json:"etag"`
}

type hostFacts struct {
	ManagedSettings *bool `json:"managed_settings,omitempty"`
}

type sessionFacts struct {
	Branch        string `json:"branch,omitempty"`
	TicketKey     string `json:"ticket_key,omitempty"`
	TicketRead    *bool  `json:"ticket_read,omitempty"`
	FirstMutation *bool  `json:"first_mutation,omitempty"`
}

// Facts is dev-event 1.13's closed constraintFacts object.
type Facts struct {
	FactsVersion   int           `json:"facts_version"`
	ActionID       string        `json:"action_id"`
	AttemptID      string        `json:"attempt_id"`
	Continuation   string        `json:"continuation,omitempty"`
	Repo           string        `json:"repo,omitempty"`
	Pack           *packRef      `json:"pack,omitempty"`
	Coverage       string        `json:"coverage"`
	CoverageReason string        `json:"coverage_reason,omitempty"`
	Results        []result      `json:"results"`
	Host           *hostFacts    `json:"host,omitempty"`
	Session        *sessionFacts `json:"session,omitempty"`
	// Scope is ScopeOutsideRepository on facts for a call outside every
	// repository; empty on facts checked against a repository's pack.
	Scope string `json:"scope,omitempty"`
}

// ScopeOutsideRepository marks facts for a call that changes no file of any
// repository, from a session started outside one. Every authored rule is
// relative to a repository, so none has anything to check; the facts say so
// explicitly because a call that sends none is decided by each rule's
// unavailable policy instead.
const ScopeOutsideRepository = "outside_repository"

// OutsideRepository returns the facts for such a call: no repo, no pack,
// nothing checked, complete coverage.
func OutsideRepository(actionID, attemptID string, managed *bool) Facts {
	f := Facts{FactsVersion: 1, ActionID: actionID, AttemptID: attemptID, Coverage: "complete",
		Results: []result{}, Scope: ScopeOutsideRepository}
	if managed != nil {
		f.Host = &hostFacts{ManagedSettings: managed}
	}
	return f
}

var ticketRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)

// Evaluate checks every rule of the pack against one tool call and returns
// the facts. A rule whose check could not run is unavailable with a reason
// code; a rule no change touches is not_applicable; nothing is inferred.
func Evaluate(in Input) Facts {
	p := in.Pack.Pack
	f := Facts{
		FactsVersion: 1, ActionID: in.ActionID, AttemptID: in.AttemptID, Continuation: in.Continuation,
		// A pack cached before the client normalised it may still hold the
		// weak tag a compressing proxy wrote; the schema takes only the strong
		// form, and Core refuses the whole facts object otherwise.
		Repo: p.Repo, Pack: &packRef{Generation: p.Generation, PolicyHash: p.PolicyHash, ETag: strings.TrimPrefix(in.Pack.ETag, "W/")},
		Results: []result{},
	}
	if in.ManagedSettings != nil {
		f.Host = &hostFacts{ManagedSettings: in.ManagedSettings}
	}
	inRepo, unknown := repoChanges(in.RepoRoot, in.Changes)
	unavailable, decided := 0, 0
	rules := append([]Rule(nil), p.Rules...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].RuleUID < rules[j].RuleUID })
	for _, r := range rules {
		res := evaluateRule(r, in, inRepo, unknown)
		switch res.Result {
		case ResultUnavailable:
			unavailable++
		case ResultPass, ResultViolation:
			decided++
		}
		f.Results = append(f.Results, res)
	}
	switch {
	case unavailable == 0:
		f.Coverage = "complete"
	case decided == 0:
		f.Coverage = "unavailable"
	default:
		f.Coverage = "partial"
	}
	if s := in.Session; s.TicketKey != "" || s.Branch != "" {
		sf := &sessionFacts{Branch: truncate(s.Branch, 255)}
		if ticketRe.MatchString(s.TicketKey) {
			sf.TicketKey = s.TicketKey
		}
		read, first := s.TicketRead, s.FirstMutation
		sf.TicketRead, sf.FirstMutation = &read, &first
		f.Session = sf
	}
	return f
}

// Marshal is the facts as the event carries them.
func (f Facts) Marshal() json.RawMessage {
	b, _ := json.Marshal(f)
	return b
}

type repoChange struct {
	rel string
	fc  constraints.FileChange
}

// repoChanges splits a call's changes into those inside the checkout (with
// their repo-relative path) and the count whose path is not known at all.
// Changes outside the checkout are outside every authored rule of this repo.
func repoChanges(root string, changes []constraints.FileChange) ([]repoChange, int) {
	var out []repoChange
	unknown := 0
	for _, fc := range changes {
		if fc.Coverage == constraints.CoverageUnavailable && fc.Path == "" {
			unknown++
			continue
		}
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		rel, ok := relative(root, p)
		if !ok {
			continue
		}
		out = append(out, repoChange{rel: rel, fc: fc})
	}
	return out, unknown
}

func relative(root, p string) (string, bool) {
	if root == "" || p == "" {
		return "", false
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

type triggerSpec struct {
	Paths []string `json:"paths"`
}

type checkSpec struct {
	Engine    string `json:"engine"`
	Expr      string `json:"expr"`
	AppliesTo struct {
		Kinds []string `json:"kinds"`
		Paths []string `json:"paths"`
	} `json:"applies_to"`
	Kind               string   `json:"kind"`
	Deny               []string `json:"deny"`
	Allow              []string `json:"allow"`
	Patterns           []string `json:"patterns"`
	AllowlistReference string   `json:"allowlist_reference"`
	Files              []string `json:"files"`
	Require            []string `json:"require"`
}

func evaluateRule(r Rule, in Input, changes []repoChange, unknown int) result {
	res := result{RuleUID: r.RuleUID, RuleRevisionUID: r.RuleRevisionUID, Result: ResultNotApplicable}
	var trig triggerSpec
	_ = json.Unmarshal(r.Trigger, &trig)
	if len(trig.Paths) == 0 {
		trig.Paths = []string{"**"}
	}
	var spec checkSpec
	if err := json.Unmarshal(r.Check, &spec); err == nil {
		switch spec.Engine {
		case "cel":
			return celRule(res, spec, in, trig.Paths)
		case "judge":
			// A judged rule is decided on the developer's Mac by asking, never
			// here; core records the answer only.
			res.Result, res.ReasonCode = ResultUnavailable, ReasonJudgedNotEvaluated
			return res
		}
	}
	var touched []repoChange
	for _, c := range changes {
		for _, g := range trig.Paths {
			if constraints.Match(g, c.rel) {
				touched = append(touched, c)
				break
			}
		}
	}
	if len(touched) == 0 && unknown == 0 {
		return res // nothing this rule's trigger covers changed
	}
	if err := json.Unmarshal(r.Check, &spec); err != nil {
		res.Result, res.ReasonCode = ResultUnavailable, ReasonCheckUnsupported
		return res
	}
	switch spec.Kind {
	case "path_scope":
		return pathScope(res, spec, in.RepoRoot, touched, unknown)
	case "design_tokens":
		return designTokens(res, spec, in.RepoRoot, touched, unknown)
	case "sequence":
		return sequence(res, spec, in.Session)
	case "judged":
		// Judged authored rules are not evaluated until their eligibility is
		// qualified; reporting them unavailable lets each rule's own timeout
		// policy apply, never a silent pass.
		res.Result, res.ReasonCode = ResultUnavailable, ReasonJudgedNotEvaluated
		return res
	}
	res.Result, res.ReasonCode = ResultUnavailable, ReasonCheckUnsupported
	return res
}

func absGlobs(root string, globs []string) []string {
	out := make([]string, 0, len(globs))
	for _, g := range globs {
		out = append(out, filepath.ToSlash(filepath.Join(root, filepath.FromSlash(g))))
	}
	return out
}

func pathScope(res result, spec checkSpec, root string, touched []repoChange, unknown int) result {
	chk := constraints.Check{Kind: constraints.KindPathScope, Root: root, Deny: absGlobs(root, spec.Deny), Allow: absGlobs(root, spec.Allow)}
	notInspectable := unknown > 0
	for _, c := range touched {
		for _, fnd := range constraints.CheckPath(chk, c.fc) {
			switch fnd.Result {
			case constraints.ResultViolation:
				res.Occurrences = appendOccurrence(res.Occurrences, c.rel, fnd.Fingerprint)
			case constraints.ResultUnavailable:
				notInspectable = true
			}
		}
	}
	return settle(res, notInspectable, ReasonChangeNotInspectable)
}

// supportedTokenPatterns maps an authored pattern to the local scanner's.
var supportedTokenPatterns = map[string]func(match string) bool{
	"hex": func(m string) bool { return strings.Contains(m, "#") },
	"rgb": func(m string) bool { return strings.HasPrefix(strings.ToLower(m), "rgb") },
}

func designTokens(res result, spec checkSpec, root string, touched []repoChange, unknown int) result {
	allow, err := constraints.AllowlistFromReference(root, spec.AllowlistReference, spec.Files)
	if err != nil {
		res.Result, res.ReasonCode = ResultUnavailable, ReasonAllowlistUnreadable
		return res
	}
	var accept []func(string) bool
	unsupported := false
	for _, p := range spec.Patterns {
		if fn, ok := supportedTokenPatterns[p]; ok {
			accept = append(accept, fn)
		} else {
			unsupported = true
		}
	}
	chk := constraints.Check{Kind: constraints.KindDesignTokens, Root: root, Allowlist: allow}
	notInspectable := unknown > 0
	for _, c := range touched {
		for _, fnd := range constraints.CheckTokens(chk, c.fc) {
			switch fnd.Result {
			case constraints.ResultViolation:
				for _, ok := range accept {
					if ok(fnd.Match) {
						res.Occurrences = appendOccurrence(res.Occurrences, c.rel, fnd.Fingerprint)
						break
					}
				}
			case constraints.ResultUnavailable:
				notInspectable = true
			}
		}
	}
	if len(res.Occurrences) == 0 && unsupported {
		// A requested pattern this client cannot scan for: never a pass.
		res.Result, res.ReasonCode = ResultUnavailable, ReasonPatternUnsupported
		return res
	}
	return settle(res, notInspectable, ReasonChangeNotInspectable)
}

func sequence(res result, spec checkSpec, s Session) result {
	if !s.FirstMutation {
		res.Result = ResultPass
		return res
	}
	// A reference before a read, whatever order the rule lists them in: a
	// read of an unreferenced ticket proves nothing.
	reqs := append([]string(nil), spec.Require...)
	sort.Slice(reqs, func(i, j int) bool { return reqs[i] == "ticket_reference" && reqs[j] != "ticket_reference" })
	for _, req := range reqs {
		switch req {
		case "ticket_reference":
			if !ticketRe.MatchString(s.TicketKey) {
				res.Result, res.ReasonCode = ResultViolation, ReasonTicketReference
				return res
			}
		case "ticket_read":
			if !s.TicketRead && s.ReadUnprovable {
				res.Result, res.ReasonCode = ResultUnavailable, ReasonTicketReadUnprovable
				return res
			}
			if !s.TicketRead {
				res.Result, res.ReasonCode = ResultViolation, ReasonTicketRead
				return res
			}
		}
	}
	res.Result = ResultPass
	return res
}

// settle turns collected occurrences into the rule's result: a violation
// wherever one was found, otherwise unavailable when any change could not be
// inspected, otherwise a pass.
func settle(res result, notInspectable bool, reason string) result {
	switch {
	case len(res.Occurrences) > 0:
		res.Result = ResultViolation
	case notInspectable:
		res.Result, res.ReasonCode = ResultUnavailable, reason
	default:
		res.Result = ResultPass
	}
	return res
}

func appendOccurrence(occ []occurrence, path, fp string) []occurrence {
	for _, o := range occ {
		if o.Path == path && o.Fingerprint == fp {
			return occ
		}
	}
	if len(occ) >= 32 {
		return occ
	}
	return append(occ, occurrence{Path: path, Fingerprint: fp})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// celRule evaluates a CEL check. A call of a kind the check does not concern
// is not applicable; a change rule is evaluated over the changes its
// trigger covers. True is a violation located at each changed path; an
// evaluation error is unavailable, so the rule's timeout policy applies and
// it never silently passes.
func celRule(res result, spec checkSpec, in Input, trigger []string) result {
	chk, err := celcheck.Compile(spec.Expr)
	if err != nil {
		res.Result, res.ReasonCode = ResultUnavailable, ReasonCheckUnsupported
		return res
	}
	call := celcheck.Call{
		Input: checkinput.Build(checkinput.Params{Tool: in.Tool, ToolInput: in.ToolInput, RepoRoot: in.RepoRoot,
			Changes: in.Changes, Session: celSession(in.Session)}),
		Root: in.RepoRoot, Changes: in.Changes, Running: in.Session.Running,
	}
	kinds := spec.AppliesTo.Kinds
	if len(kinds) == 0 {
		kinds = []string{checkinput.KindChange}
	}
	kind := call.Input.Action.Kind
	if !slices.Contains(kinds, kind) {
		return res
	}
	if kind == checkinput.KindChange {
		if !call.Touches(trigger) {
			return res
		}
		call = call.Scoped(trigger)
		if paths := spec.AppliesTo.Paths; len(paths) > 0 && !call.Touches(paths) {
			return res
		}
	}
	out := chk.Eval(call)
	switch {
	case out.Err != nil:
		res.Result, res.ReasonCode = ResultUnavailable, ReasonChangeNotInspectable
	case out.Breaks:
		res.Result = ResultViolation
		for _, c := range call.Input.Action.Changes {
			if checkinput.IsInRepo(c.Path) {
				res.Occurrences = appendOccurrence(res.Occurrences, c.Path, constraints.Fingerprint("cel", c.Path))
			}
		}
	default:
		res.Result = ResultPass
	}
	return res
}

func celSession(s Session) checkinput.Session {
	out := checkinput.Session{TicketKey: s.TicketKey, FirstChange: s.FirstMutation, ReadUnprovable: s.ReadUnprovable, History: s.History}
	if s.TicketRead && s.TicketKey != "" {
		out.TicketsRead = []string{s.TicketKey}
	}
	return out
}
