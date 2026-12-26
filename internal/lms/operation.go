package lms

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed prompts/*.txt prompts/*.json
var prompts embed.FS

// OpSecurityAudit is private to the resident Jev scheduler. It is never a
// provider operation accepted by Prepare, Client.Do or the LMS wire protocol.
const OpSecurityAudit = "security_audit"

// Operation holds the model input and the contract used to validate its answer.
// Session metadata, paths of configuration files and host transcripts never enter it.
type Operation struct {
	Name         string
	Instructions string
	Input        string
	Schema       json.RawMessage
	schemaName   string
	extract      ExtractPayload
	spans        []string
	judge        JudgePayload
	driftReply   DriftReplyPayload
	finops       FinopsPayload
	// goalChecked is set for a batch that checks the goal; batchInput builds
	// that batch's prompt with or without the agent's reasoning and plan.
	goalChecked bool
	hunk        string
	batchInput  func(reasoning, plan, first bool, hunk string) string
}

func resource(name string) []byte {
	raw, err := prompts.ReadFile("prompts/" + name)
	if err != nil {
		panic(err)
	}
	return bytes.TrimSpace(raw)
}

func invalidOutput(reason string) error { return &Error{Code: CodeUnparseable, Message: reason} }

func Prepare(op string, payload any) (*Operation, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, badRequest("invalid operation payload")
	}
	if len(raw) > MaxLineBytes {
		return nil, &Error{Code: CodeTooLarge}
	}
	b := &Operation{}
	switch op {
	case OpExtract:
		p := &b.extract
		if err = json.Unmarshal(raw, p); err != nil || p.InterpretationVersion != InterpretationVersion || p.Revision < 1 || len(p.Prompts) < 1 || len(p.Prompts) > 3 {
			return nil, badRequest("invalid extraction input")
		}
		for _, g := range []*CurrentGoal{p.AcceptedMemory, p.CurrentGoal} {
			if g != nil {
				for _, ref := range g.Constraints {
					if !ruleID.MatchString(ref.ID) {
						return nil, badRequest("invalid constraint ID")
					}
				}
			}
		}
		b.Name = p.Schema
		b.schemaName = b.Name
		switch b.Name {
		case SchemaSessionGoal:
			if p.CurrentGoal != nil && p.CurrentGoal.Text != "" {
				b.schemaName = "goal_update"
			}
			b.Instructions = string(resource(b.Name + ".txt"))
			if err = b.prepareGoal(); err != nil {
				return nil, err
			}
		case SchemaConstraintCheck, RuleCompileSchema:
			if p.CurrentGoal != nil || p.AcceptedMemory != nil || strings.TrimSpace(p.Prompts[0]) == "" || (b.Name == SchemaConstraintCheck && len(p.Prompts) != 1) {
				return nil, badRequest("invalid rule input")
			}
			b.Instructions = string(resource(b.Name + ".txt"))
			b.Input = "Rule: " + strings.TrimSpace(p.Prompts[0]) + "\n"
			for _, s := range p.Prompts[1:] {
				if s != "" {
					b.Input += s + "\n"
				}
			}
			if !fitsContext(b.Instructions, b.Input) {
				return nil, &Error{Code: CodeContextOverflow}
			}
		default:
			return nil, badRequest("unknown extraction schema")
		}
		b.Schema = resource(b.schemaName + ".json")
	case OpJudge:
		if json.Unmarshal(raw, &b.judge) != nil {
			return nil, badRequest("invalid judgment input")
		}
		if b.judge.Family == FamilyAdjudication {
			err = b.prepareAdjudication(b.judge.Adjudication)
		} else {
			err = b.prepareJudge()
		}
		if err != nil {
			return nil, err
		}
	case OpATRSecurity:
		if err := b.prepareATRSecurity(raw); err != nil {
			return nil, err
		}
	case OpDriftReply:
		if err := b.prepareDriftReply(raw); err != nil {
			return nil, err
		}
	case OpFinops:
		if err := b.prepareFinops(raw); err != nil {
			return nil, err
		}
	case OpFinopsTitle:
		if err := b.prepareFinopsTitle(raw); err != nil {
			return nil, err
		}
	case OpDrift:
		var p DriftPayload
		if json.Unmarshal(raw, &p) != nil {
			return nil, badRequest("invalid drift input")
		}
		b.Name = "drift"
		sig := strings.Join(p.Signals, ", ")
		if sig == "" {
			sig = "none"
		}
		b.Input = "Goal: " + p.Goal + "\nSignals: " + sig + "\nPaths the agent is touching:\n"
		for _, path := range p.Paths[:min(len(p.Paths), 20)] {
			b.Input += "- " + path + "\n"
		}
		b.Instructions = string(resource("drift.txt"))
	default:
		return nil, badRequest("unknown operation")
	}
	return b, nil
}

var ruleID = regexp.MustCompile(`^C-[0-9]+$`)

// Budget locally before sending anything. A UTF-8 byte is a conservative
// upper bound on one token for byte-oriented provider tokenizers.
func fitsContext(inst, input string) bool { return len(inst)+len(input)+1536 <= 32768 }

func memoryText(label string, g *CurrentGoal) string {
	if g == nil {
		g = &CurrentGoal{}
	}
	goal := g.Text
	if goal == "" {
		goal = "(none)"
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(nonNil(g.Constraints))
	return label + " goal: " + goal + "\n" + label + " rules: " + strings.TrimSpace(buf.String())
}

func sentenceSpans(s string) []string {
	var spans []string
	state := -1
	for s != "" {
		var piece string
		piece, s, state = uniseg.FirstSentenceInString(s, state)
		if t := strings.TrimSpace(piece); t != "" {
			spans = append(spans, t)
		}
	}
	return spans
}
func (b *Operation) prepareGoal() error {
	p := b.extract
	memory := memoryText("Previously extracted", p.CurrentGoal)
	if p.AcceptedMemory != nil {
		memory = memoryText("Accepted", p.AcceptedMemory) + "\nThe accepted items are read-only context. Return updates only to extracted memory.\n" + memory
	}
	messages := make([][]string, len(p.Prompts))
	for i, v := range p.Prompts {
		messages[i] = sentenceSpans(v)
	}
	for start := len(messages) - 1; start >= 0; start-- {
		header := "Complete user message"
		if len(messages)-start > 1 {
			header = "Complete user messages, oldest first"
		}
		var input strings.Builder
		fmt.Fprintf(&input, "%s\n%s (span numbers are metadata):\n", memory, header)
		var spans []string
		for j, msg := range messages[start:] {
			if j > 0 {
				input.WriteString("\n\n")
			}
			for k, span := range msg {
				if k > 0 {
					input.WriteByte('\n')
				}
				spans = append(spans, span)
				fmt.Fprintf(&input, "[%d] %s", len(spans), span)
			}
		}
		if !fitsContext(b.Instructions, input.String()) {
			break
		}
		b.Input, b.spans = input.String(), spans
	}
	if b.Input == "" {
		return &Error{Code: CodeContextOverflow, Message: "memory and newest prompt exceed the extraction budget"}
	}
	return nil
}

var schemas sync.Map

func (b *Operation) validateJSON(raw []byte) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return invalidOutput("invalid JSON answer")
	}
	sch, ok := schemas.Load(b.schemaName)
	if !ok {
		spec, err := jsonschema.UnmarshalJSON(bytes.NewReader(b.Schema))
		if err != nil {
			return err
		}
		c := jsonschema.NewCompiler()
		const url = "mem://openbox/answer"
		if err = c.AddResource(url, spec); err != nil {
			return err
		}
		compiled, err := c.Compile(url)
		if err != nil {
			return err
		}
		sch, _ = schemas.LoadOrStore(b.schemaName, compiled)
	}
	if sch.(*jsonschema.Schema).Validate(v) != nil {
		return invalidOutput("answer does not match the operation schema")
	}
	return nil
}

// Normalize validates a raw structured answer or a text verdict and returns
// the typed result consumed by the existing state and decision code.
func (b *Operation) Normalize(raw []byte) (Result, error) {
	if len(raw) > MaxLineBytes || (finopsOp(b.Name) && len(raw) > FinopsOutputBytes) {
		return nil, &Error{Code: CodeTooLarge}
	}
	if b.Schema != nil {
		if err := b.validateJSON(raw); err != nil {
			return nil, err
		}
	}
	var result any
	var err error
	switch b.Name {
	case SchemaSessionGoal:
		result, err = b.goalResult(raw)
	case SchemaConstraintCheck:
		result, err = classifyResult(raw)
	case RuleCompileSchema:
		result, err = compileResult(raw)
	case FamilyAdjudication:
		result, err = b.normalizeAdjudication(raw)
	case OpATRSecurity:
		result, err = parseATRSecurityResult(raw)
	case OpDriftReply:
		result, err = b.normalizeDriftReply(raw)
	case OpFinops:
		result, err = b.normalizeFinops(raw)
	case OpFinopsTitle:
		result, err = b.normalizeFinopsTitle(raw)
	case "drift":
		s := strings.TrimSpace(string(raw))
		if refusal(s) {
			return nil, &Error{Code: CodeRefusal, Message: refusedMessage}
		}
		line, _, _ := strings.Cut(s, "\n")
		if line == "" {
			return nil, invalidOutput("empty drift question")
		}
		result = DriftResult{Question: truncateUTF8(strings.TrimSpace(line), 512)}
	default:
		result, err = b.verdicts(string(raw))
	}
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	return Result(encoded), err
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
func boundRunes(s string, n int) string { r := []rune(s); return string(r[:min(len(r), n)]) }
func boundedList(ss []string) bool {
	if len(ss) > 64 {
		return false
	}
	for _, s := range ss {
		if len(s) > 4096 {
			return false
		}
	}
	return true
}

type wholeGoal struct {
	Goal                                                     string
	Constraints, Released, Requirements, AreaPaths, NonGoals []string
	Review                                                   []int
}

func (b *Operation) goalResult(raw []byte) (ExtractResult, error) {
	var w wholeGoal
	var op string
	if b.schemaName == "goal_update" {
		var update struct {
			Op     string
			Memory wholeGoal
		}
		if err := json.Unmarshal(raw, &update); err != nil {
			return ExtractResult{}, err
		}
		w, op = update.Memory, update.Op
	} else if err := json.Unmarshal(raw, &w); err != nil {
		return ExtractResult{}, err
	}
	r := ExtractResult{Revision: b.extract.Revision, Goal: w.Goal, NonGoals: w.NonGoals, AreaPaths: w.AreaPaths, Requirements: w.Requirements}
	if len(w.Goal) > 4096 {
		return r, invalidOutput("goal exceeds output bound")
	}
	for _, a := range [][]string{w.Constraints, w.Released, w.NonGoals, w.AreaPaths, w.Requirements} {
		if !boundedList(a) {
			return r, invalidOutput("list exceeds output bound")
		}
	}
	if len(w.Review) > 2 {
		return r, invalidOutput("too many review spans")
	}
	for _, n := range w.Review {
		if n < 1 || n > len(b.spans) {
			return r, invalidOutput("unknown review span")
		}
		r.Uncertainties = append(r.Uncertainties, b.spans[n-1])
	}
	if !boundedList(r.Uncertainties) {
		return r, invalidOutput("review span exceeds output bound")
	}
	known := map[string]string{}
	accepted := map[string]bool{}
	stored := map[string]bool{}
	labels := map[string]string{}
	for _, g := range []*CurrentGoal{b.extract.CurrentGoal, b.extract.AcceptedMemory} {
		if g != nil {
			for _, v := range g.Constraints {
				known[v.ID] = v.Text
				stored[v.Text] = true
				labels[v.ID+": "+v.Text] = v.Text
				if g == b.extract.AcceptedMemory {
					accepted[v.ID] = true
				}
			}
		}
	}
	var active []string
	for _, rule := range w.Constraints {
		if label, ok := labels[rule]; ok {
			rule = label
		}
		active = append(active, rule)
		if !stored[rule] {
			r.NewConstraints = append(r.NewConstraints, rule)
		}
	}
	for _, id := range w.Released {
		rule, ok := known[id]
		if !ok {
			return r, invalidOutput("unknown release ID")
		}
		if accepted[id] {
			continue
		}
		if slices.Contains(active, rule) {
			return r, invalidOutput("released rule is active")
		}
		r.Released = append(r.Released, id)
	}
	changed := len(r.NewConstraints)+len(r.Released) > 0
	if op == "" {
		switch {
		case strings.TrimSpace(w.Goal) != "":
			op = GoalReplace
		case changed:
			op = GoalRefine
		default:
			op = GoalPreserve
		}
	} else if op == GoalPreserve && changed {
		op = GoalRefine
		r.Goal = ""
		r.NonGoals = nil
		r.Requirements = nil
		r.AreaPaths = nil
	} else if op == GoalComplete && len(r.NewConstraints) > 0 {
		return r, invalidOutput("new rules conflict with goal completion")
	}
	r.Op = op
	return r, nil
}

func classifyResult(raw []byte) (ConstraintCheckResult, error) {
	var a struct {
		Kind   string
		Scopes []struct {
			Effect  string
			Targets []string
		}
		NeedsJudge bool
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return ConstraintCheckResult{}, err
	}
	kinds := map[string]string{"pathScope": CheckKindPathScope, "designTokens": CheckKindDesignTokens, "judged": CheckKindJudged, "advisory": CheckKindAdvisory}
	r := ConstraintCheckResult{Kind: kinds[a.Kind], NeedsJudge: a.NeedsJudge}
	for _, scope := range a.Scopes {
		for _, t := range scope.Targets {
			if utf8.RuneCountInString(t) > 200 {
				return r, invalidOutput("target exceeds character bound")
			}
		}
		if scope.Effect == "onlyThese" {
			r.AllowTargets = append(r.AllowTargets, scope.Targets...)
		} else {
			r.DenyTargets = append(r.DenyTargets, scope.Targets...)
		}
	}
	if !boundedList(r.AllowTargets) || !boundedList(r.DenyTargets) {
		return r, invalidOutput("too many targets")
	}
	return r, nil
}

func compileResult(raw []byte) (RuleCompileResult, error) {
	var a struct {
		CannotExpress bool
		Explanation   string
		Nodes         []struct {
			Op, Helper string
			Args       []string
			Children   []int
		}
		Examples        []struct{ Action, Label string }
		Applicability   string
		Subject         string
		CommandTriggers []string
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return RuleCompileResult{}, err
	}
	r := RuleCompileResult{CannotExpress: a.CannotExpress, Explanation: boundRunes(strings.TrimSpace(a.Explanation), 400)}
	// Every answer carries the class, the cannotExpress one included: the
	// rules a condition cannot express are the ones most often workflow.
	r.Applicability, r.CommandTriggers = compileApplicability(a.Applicability, a.CommandTriggers)
	if r.Applicability == ApplicabilityWorkflow && a.Subject == "ui" {
		r.Subject = a.Subject
	}
	if r.CannotExpress {
		return r, nil
	}
	if len(a.Nodes) > 12 {
		return r, invalidOutput("too many condition nodes")
	}
	helpers := map[string]string{"changed": "changed", "changedOutside": "changed_outside", "addedMatches": "added_matches", "removedMatches": "removed_matches", "commandMatches": "command_matches", "historyHas": "history_has", "ticketRead": "ticket_read", "ticketMentioned": "ticket_mentioned", "tokenViolations": "token_violations"}
	for _, node := range a.Nodes {
		if len(node.Children) > 12 || len(node.Args) > 8 {
			return r, invalidOutput("condition exceeds transport bounds")
		}
		for _, arg := range node.Args {
			if utf8.RuneCountInString(arg) > 512 {
				return r, invalidOutput("condition argument exceeds transport bounds")
			}
		}
		n := ConditionNode{Op: node.Op, Children: node.Children, Args: node.Args}
		if n.Op == "call" {
			n.Call = helpers[node.Helper]
		}
		r.Nodes = append(r.Nodes, n)
	}
	for _, e := range a.Examples[:min(5, len(a.Examples))] {
		r.Examples = append(r.Examples, CompileExample{Action: boundRunes(e.Action, 512), Expect: e.Label})
	}
	return r, nil
}

// compileApplicability keeps a class the schema names, or unclear for any
// other answer. Command prefixes are kept only for an action rule, at most
// four, each a few plain words; a prefix that cannot be kept as written drops
// them all, so a rule is never narrowed to part of what the model named.
func compileApplicability(class string, triggers []string) (string, []string) {
	switch class {
	case ApplicabilityAction, ApplicabilityWorkflow, ApplicabilityUnclear:
	default:
		return ApplicabilityUnclear, nil
	}
	if class != ApplicabilityAction || len(triggers) == 0 || len(triggers) > 4 {
		return class, nil
	}
	var out []string
	for _, t := range triggers {
		words := strings.Fields(t)
		if len(words) == 0 || len(words) > 6 || len(t) > 80 || strings.ContainsAny(t, "|&;<>()$`\\\"'*?[]{}") {
			return class, nil
		}
		if norm := strings.Join(words, " "); !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	return class, out
}
