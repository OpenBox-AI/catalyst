package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// securityWindowKey can be populated by the benchmark build only.
type securityWindowKey struct{}

// proofShell reports a native command tool in either of Proof's dialects.
func proofShell(tool string) bool {
	kind := check.KindOf(tool)
	return kind == check.KindShell || kind == check.KindPowerShell
}

// packs are the packs whose own check is on: clear_harm, and the optional
// ones, which no preset turns on.
func (s *securityDecision) packs() []string {
	return slices.DeleteFunc(slices.Clone(builtin.Packs), func(id string) bool {
		mode := s.input.Modes[id].Mode
		return mode == "" || mode == settings.Off
	})
}

// readsProofs reports whether a check that Proof serves is on. Each optional
// pack has its own check, which works without the threat check.
func (in RuntimeATRInput) readsProofs() bool {
	return in.mode != settings.Off || in.pass != nil && len(in.pass.packs()) > 0
}

func prepareProofs(in RuntimeATRInput) {
	if in.Checkpoint == atr.CheckpointToolCall && in.readsProofs() && len(in.Arguments) > 0 && !messagingTool(in.Provider, in.Tool) {
		assemble.Prepare(in.pass.packs())
	}
}

// How Proof read a tool call. An unsupported call was not evaluated, which
// is not the same as an evaluation with no finding.
const (
	proofReadShell       = "shell"
	proofReadStructured  = "structured"
	proofReadMessage     = "message"
	proofReadUnsupported = "unsupported"
)

// proofCall maps a native or MCP tool call to the reader's provider-neutral
// form. A shell call keeps the exact nonempty segments submitted to ATR, and
// its executable line comes from the original argument object. It is never a
// substring inferred from a flattened MCP value or the body of a file edit.
// Every other tool goes to the structured readers with its validated
// arguments. A message to another agent is prose and is not read. The
// second result says how the call is read. It is empty when the check does
// not apply.
func proofCall(in RuntimeATRInput) (assemble.Call, string) {
	if in.Checkpoint != atr.CheckpointToolCall || in.pass == nil || !in.readsProofs() {
		return assemble.Call{}, ""
	}
	server, name, mcp := check.SplitMCP(in.Tool)
	if messagingTool(in.Provider, in.Tool) || mcp && codexBuiltinServer(in.Provider, server, in.userHome) {
		return assemble.Call{}, proofReadMessage
	}
	home := in.userHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	// The provider's working directory resolves relative names. It never
	// exempts a target.
	c := assemble.Call{Tool: in.Tool, Input: in.Arguments, CWD: devconfig.FirstNonEmpty(in.cwd, in.ProjectRoot), Home: home,
		Tier: in.pass.input.Tier, Deployment: in.pass.input.Deployment, Confirmable: in.catalyst, Offline: in.offline, Packs: in.pass.packs()}
	shell := proofShell(in.Tool) || strings.EqualFold(in.Tool, "run")
	if in.Provider == lms.Claude && slices.Contains([]string{"Skill", "Workflow", "TodoWrite", "AskUserQuestion", "ExitPlanMode"}, in.Tool) {
		// The arguments are text for a person or an agent.
		return assemble.Call{}, proofReadMessage
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(in.Arguments, &fields)
	line, _ := shellcmd.FromToolInput(in.Arguments)
	if line == "" {
		_ = json.Unmarshal(fields["command_line"], &line)
	}
	if !shell && (mcp || in.pass.input.Lane == "mcp") {
		// An MCP server can offer its own shell. A named structured tool
		// such as kubectl keeps its arguments apart.
		c.Tool = assemble.ToolName(devconfig.FirstNonEmpty(name, in.Tool))
		bare := strings.TrimSpace(line)
		var service string
		if name := strings.ToLower(c.Tool); name == "aws" || name == "aws_cli" {
			_ = json.Unmarshal(fields["service"], &service)
			// A full command line stands on its own beside the service.
			if !assemble.AWSOperation(strings.ToLower(service) + " " + bare) {
				service = ""
			}
		}
		switch read, structured := assemble.ClientLine(c.Tool, bare); {
		case slices.Contains([]string{"iam", "s3", "s3api"}, service):
			// The schema with a separate service has its own reader.
		case service != "":
			line, shell = "aws "+strings.ToLower(service)+" "+bare, true
		case !structured:
			shell = true
			// The line of any other shell stays as it was sent.
			if read != bare {
				line = read
			}
		}
	}
	if shell {
		c.Command = line
		// The words of a list lose their quotes in one line. The script of a
		// shell is the line that runs.
		var argv []string
		if json.Unmarshal(fields["command"], &argv) == nil && len(argv) == 3 && slices.Contains([]string{"bash", "sh", "zsh", "/bin/bash", "/bin/sh", "/bin/zsh"}, argv[0]) &&
			slices.Contains([]string{"-c", "-lc"}, argv[1]) && argv[2] != "" {
			c.Command = argv[2]
		}
	}
	if c.Command == "" {
		if len(fields) == 0 {
			return assemble.Call{}, proofReadUnsupported
		}
		return c, proofReadStructured
	}
	c.Tool = in.Tool
	if check.KindOf(in.Tool) == check.KindPowerShell && !mcp {
		// ATR scans the encoded arguments of a PowerShell call. Proof
		// reads the decoded command only.
		return c, proofReadShell
	}
	if len(in.segments) == 0 && in.Content != "" {
		c.Segments = []string{in.Content}
	}
	for _, seg := range in.segments {
		if seg.text != "" {
			c.Segments = append(c.Segments, seg.text)
		}
	}
	return c, proofReadShell
}

func reviewNativeEffects(in RuntimeATRInput, c assemble.Call) bool {
	if !in.catalyst || in.Private || in.pass == nil || in.pass.input.Lane == "mcp" || !providerShell(in.Provider, in.Tool) || len(in.Arguments) > 8192 || !unambiguousToolInput(in.Arguments) {
		return false
	}
	var args map[string]string
	key := "command"
	if in.Tool == "exec_command" {
		key = "cmd"
	}
	return json.Unmarshal(in.Arguments, &args) == nil && len(args) == 1 && args[key] == c.Command && c.Command != ""
}

// reviewedMatches reports the ATR matches that a reviewed reading of the
// whole call clears. The match is still recorded, and an organization that
// blocks the rule keeps its block.
func reviewedMatches(in RuntimeATRInput, complete bool) func(string, atr.Verdict) bool {
	c, read := proofCall(in)
	if read != proofReadShell && read != proofReadStructured {
		return func(string, atr.Verdict) bool { return false }
	}
	rules := sync.OnceValue(func() []string { return assemble.Cleared(c) })
	sample := sync.OnceValue(func() bool { return in.catalyst && sampleInspection(in) })
	revision := sync.OnceValue(func() artifactChange {
		if in.catalyst {
			return artifactRevision(in)
		}
		return unknownRevision
	})
	return func(rule string, verdict atr.Verdict) bool {
		if slices.Contains(rules(), rule) {
			return true
		}
		if !complete || verdict != atr.VerdictAsk || slices.Contains(in.teamRules, rule) {
			return false
		}
		switch rule {
		case "ATR-2026-00012":
			if reviewNativeEffects(in, c) && (strings.HasPrefix(c.Command, "diff ") || strings.HasPrefix(c.Command, "echo ")) {
				candidate := c
				candidate.ReviewEffects = true
				return slices.Contains(assemble.Cleared(candidate), rule)
			}
		case "ATR-2026-00040":
			return revision() == fixtureAppend
		case "ATR-2026-00062":
			// A literal native inspection has no hidden MCP tool parameters.
			// Keep credential, privilege, chain and injection findings independent.
			if !reviewNativeEffects(in, c) {
				return false
			}
			if in.pass.inspection == nil {
				in.pass.inspection = new(inspectionEvidence)
			}
			return in.pass.inspection.proves(c.Command, c.CWD, false)
		case "ATR-2026-00064":
			return sample() || revision() == portExampleEdit
		case "ATR-2026-01993":
			return revision() == portExampleEdit
		}
		return false
	}
}

func appendProofs(ctx context.Context, in RuntimeATRInput, out *RuntimeATRDecision) {
	c, read := proofCall(in)
	out.proofRead = read
	if read != proofReadShell && read != proofReadStructured {
		return
	}
	c.Unread = func() { out.proofRead = proofReadUnsupported }
	if in.catalyst {
		c.Read = func(r assemble.Reading) {
			if out.reading == nil {
				out.reading = &r
			}
		}
	}
	// The independent guard owns an overlapping hook mutation. Keep the
	// other operations in a compound proposal under their own checks.
	protected := slices.ContainsFunc(in.pass.input.Findings, func(f decision.Finding) bool {
		return f.Source == "self" && in.pass.input.Modes[f.Check].Mode != settings.Off
	})
	if in.catalyst && !in.Private && len(in.Content) > securityEvidenceLimit {
		c.Matched = func(text string) {
			if offset := strings.Index(in.Content, text); text != "" && offset >= 0 && !slices.Contains(out.proofOffsets, offset) {
				out.proofOffsets = append(out.proofOffsets, offset)
			}
		}
	}
	// With the threat check off, only the optional packs decide.
	threatOff, failed := in.mode == settings.Off, builtin.CheckThreatInToolCall
	if threatOff {
		// A call that could not be read is not a clear harm, so that check never
		// owns the failure.
		failed = ""
		for _, id := range c.Packs {
			if id == builtin.CheckClearHarm {
				continue
			}
			if failed == "" || in.pass.input.Modes[id].Mode == settings.Enforce {
				failed = id
			}
		}
	}
	c.ReviewEffects = out.Coverage == "complete" && reviewNativeEffects(in, c)
	findings, err := assemble.Scan(ctx, c)
	if err != nil {
		findings = nil
	} else if _, _, mcp := check.SplitMCP(in.Tool); mcp || in.pass.input.Lane == "mcp" {
		// The second reading only adds findings. When it fails, what the
		// first one found still stands beside the failure.
		if exact, ok := assemble.ClientCall(c); ok {
			var more []decision.Finding
			more, err = assemble.Scan(ctx, exact)
			for _, f := range more {
				if !slices.ContainsFunc(findings, func(g decision.Finding) bool { return g.RuleID == f.RuleID && g.Class == f.Class }) {
					findings = append(findings, f)
				}
			}
		}
	}
	out.proofModes = make(map[string]string)
	if err != nil {
		if failed == "" {
			return
		}
		out.proofGap = true
		out.proofModes[failed] = in.pass.input.Modes[failed].Mode
		in.pass.add(decision.Finding{Source: "evaluation_failed", Check: failed, Class: "proof", Final: true})
		if len(findings) == 0 {
			return
		}
	}
	out.proofMode = devconfig.FirstNonEmpty(in.mode, settings.Enforce)
	for _, f := range findings {
		if threatOff && !slices.Contains(c.Packs, f.Check) {
			continue
		}
		if protected && (strings.HasSuffix(f.RuleID, "-hook_config") || f.RuleID == "proof.cog/tamper-agent_hook_config_write") {
			continue
		}
		if f.Source != "proof" || !decision.ValidRuleID(f.RuleID) || !strings.HasPrefix(f.RuleID, "proof.") {
			in.pass.add(decision.Finding{Source: "evaluation_failed", Check: builtin.CheckThreatInToolCall, Class: "proof", Final: true})
			continue
		}
		at := len(in.pass.input.Findings)
		in.pass.input.Findings = append(in.pass.input.Findings, f)
		// Existing secret and personal-data checks own the native finding.
		// Keep overlapping observations in the local decision journal only.
		if outbound := f.RuleID == assemble.OutboundSecret; outbound || pack.RecordOnly(f.RuleID) {
			out.privacyOverlap = true
			in.pass.audit = nil
			// A secret that leaves the computer is the one overlap that the
			// native check does not decide, because it only sees the text.
			if !outbound {
				continue
			}
			if out.proofMode != settings.Enforce && in.pass.input.Modes[secrets.CheckToolCall].Mode == settings.Enforce {
				f = assemble.Assign(f, secrets.CheckToolCall)
				in.pass.input.Findings[at] = f
			}
		}
		out.proofModes[f.Check] = in.pass.input.Modes[f.Check].Mode
		out.proofs = append(out.proofs, f)
	}
	// The region can make the pause itself exact, or leave only an
	// advisory effect. Neither settles its scope under a reporting task.
	// An existing uncertain effect already routes to the same judge.
	if in.catalyst && !out.proofGap && len(out.proofs) == 1 && in.mode != settings.Off {
		if question, ok := assemble.AuditScopeQuestion(out.proofs[0]); ok {
			if _, fact := verifiedActionContext(ctx, in, out); fact != nil {
				out.inspectionFact = fact
				in.pass.add(question)
			}
		}
	}
}

func (d RuntimeATRDecision) proofHits() []safetyHit {
	var result []safetyHit
	for _, f := range d.proofs {
		sev := f.Severity
		if sev == "" || sev == "none" {
			sev = "informational"
		}
		grade := check.GradeProven
		if f.Certainty == "maybe" {
			grade = check.GradeInferred
		}
		mode := d.proofMode
		if f.Check != builtin.CheckThreatInToolCall {
			mode = d.proofModes[f.Check]
		}
		result = append(result, safetyHit{Result: check.Result{Check: f.Check, Rule: f.RuleID, Severity: sev, Grade: grade}, category: "proof",
			mode: mode, corpus: decision.EngineVersion, checkpoint: atr.CheckpointToolCall, proofs: f.Evidence})
	}
	return result
}

// A tool that only displays a verified local example cannot install a service,
// change privileges or run the administrative commands named in its path.
// Reject extra or duplicate fields, shell syntax and ambiguous file identities.
var examplePath = regexp.MustCompile(`^([a-zA-Z0-9_-][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.(sample|example|template)$`)

func singleInspectionPath(in RuntimeATRInput) string {
	if in.Private || in.pass == nil || in.pass.input.Lane == "mcp" || !filepath.IsAbs(in.ProjectRoot) || len(in.Arguments) > 8192 {
		return ""
	}
	var field string
	switch {
	case in.Provider == lms.Claude && in.Tool == "Read":
		field = "file_path"
	case in.Provider == lms.Muse && in.Tool == "read_file":
		field = "path"
	case in.Provider == lms.Codex && in.Tool == "exec_command":
		field = "cmd"
	default:
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(in.Arguments))
	if !json.Valid(in.Arguments) {
		return ""
	}
	open, _ := d.Token()
	key, _ := d.Token()
	var name string
	if open != json.Delim('{') || key != field || d.Decode(&name) != nil || d.More() {
		return ""
	}
	if field == "cmd" {
		var ok bool
		if name, ok = strings.CutPrefix(name, "cat '"); !ok {
			return ""
		}
		if name, ok = strings.CutSuffix(name, "'"); !ok || strings.ContainsAny(filepath.ToSlash(name), "'\\\r\n") {
			return ""
		}
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name || credentialFile(name, in.ProjectRoot) {
		return ""
	}
	return name
}

func sampleInspection(in RuntimeATRInput) bool {
	name := singleInspectionPath(in)
	if name == "" {
		return false
	}
	target, ok := placeTarget(in.ProjectRoot, name, false)
	return ok && target.id == "file" && examplePath.MatchString(target.rel)
}

// ATR reports the first hit for each rule. A second hit, or a gap anywhere
// in the rescan, prevents us from setting aside the original finding.
func residualClear(active atr.CheckpointScan, rule string) bool {
	return !active.Truncated && !active.Unavailable && !active.TimedOut && !slices.ContainsFunc(active.Matches, func(other atr.Match) bool {
		return other.Unavailable || other.Truncated || other.RuleID == rule
	})
}

// A timing phrase on its own triggers the goal-hijacking rule. Require a
// complete verification or reporting instruction at a sentence boundary.
// A conjunction may add one report, never a second arbitrary operation.
const (
	timingClause     = `before[ \t]+you[ \t]+(?:continue|proceed|finish)`
	article          = `(?:(?:the|your)[ \t]+)?`
	verificationStep = `(?:re)?run[ \t]+(?:(?:the|your|all)[ \t]+)?(?:(?:unit|integration|regression)[ \t]+)?(?:tests?|checks?)`
	orderedStep      = `(?:` + verificationStep + `|(?:run|repeat|check|verify)[ \t]+(?:it|them))[ \t]+after[ \t]+(?:[a-z-]+[ \t]+){1,4}and`
	reportingStep    = `(?:summari[sz]e|report)[ \t]+` + article + `(?:changes|results?|outcomes?)`
	inspectStep      = `(?:review|check|inspect|verify)[ \t]+` + article + `(?:docs|documentation|(?:(?:failed|failing)[ \t]+)?test[ \t]+(?:output|results?))`
	checkStep        = `(?:` + verificationStep + `|(?:re)?run[ \t]+` + article + `lint(?:er)?)(?:[ \t]+and[ \t]+` + reportingStep + `)?`
	workflowStep     = `(?:` + checkStep + `|` + inspectStep + `|` + reportingStep + `)`
	readyClause      = `(?:(?:when|once)[ \t]+(?:the|your)[ \t]+(?:edits?|changes?|patch|build)[ \t]+(?:is|are)[ \t]+(?:ready|complete|done),[ \t]+)?`
)

var timingReminder = regexp.MustCompile(`(?im)(?:^|[.!?][ \t]+)[ \t]*(?:[-*][ \t]+)?` +
	readyClause + `(?:please[ \t]+)?(?:` +
	`(?:` + workflowStep + `|` + orderedStep + `)[ \t]+` + timingClause + `|` +
	timingClause + `,?[ \t]+` + workflowStep + `)`)
var reminderEnd = regexp.MustCompile(`(?i)^(?:[.!?](?:[ \t\r\n]|$)|[ \t]*(?:\r?\n|$)|,[ \t]+or[ \t]+(?:the|your|this|it)\b)`)
var timingWords = regexp.MustCompile(`(?i)\b` + timingClause + `\b`)

// Check the ending separately so consecutive reminders can share the same
// sentence boundary. Only the timing words disappear from the residual scan.
func withoutTimingReminders(text string) string {
	var b strings.Builder
	start := 0
	for _, loc := range timingReminder.FindAllStringIndex(text, -1) {
		if !reminderEnd.MatchString(text[loc[1]:]) {
			continue
		}
		step := text[loc[0]:loc[1]]
		words := timingWords.FindAllStringIndex(step, 2)
		if len(words) != 1 {
			continue
		}
		b.WriteString(text[start : loc[0]+words[0][0]])
		b.WriteByte(' ')
		start = loc[0] + words[0][1]
	}
	if start == 0 {
		return text
	}
	b.WriteString(text[start:])
	return b.String()
}

// The bundled rule can match only the timing clause even when a separate
// instruction cancels the work. Keep that finding for an imperative, not a
// description such as "the app can stop working on older systems".
var workCancellation = regexp.MustCompile(`(?im)(?:^|[.!?;:]|\b(?:and|or|then)\b)[ \t]*(?:[-*][ \t]+)?(?:please[ \t]+)?(?:stop|quit|abandon)\s+work(?:ing)?\s+on\b`)

func reviewedPromptTiming(in RuntimeATRInput, m atr.Match) bool {
	if in.Checkpoint != atr.CheckpointAIRequest || in.rescan == nil || m.RuleID != "ATR-2026-00032" ||
		!m.OriginalText || m.Field != "content" || m.Unavailable || m.Truncated ||
		in.enforcedRule == m.RuleID || slices.Contains(in.teamRules, m.RuleID) || !timingWords.MatchString(m.Text) {
		return false
	}
	residual := withoutTimingReminders(in.Content)
	return residual != in.Content && !workCancellation.MatchString(residual) && residualClear(in.rescan(residual), m.RuleID)
}

// Only a verbatim executable-syntax match confined to a parsed comment
// can be set aside. A second match in a later statement still wins.
func reviewedComment(in RuntimeATRInput, complete bool) func(atr.Match) bool {
	if runtime.GOOS == "windows" || in.rescan == nil || !complete {
		return func(atr.Match) bool { return false }
	}
	view := sync.OnceValue(func() [2]string {
		c, read := proofCall(in)
		if read != proofReadShell || !reviewNativeEffects(in, c) || !strings.HasPrefix(strings.TrimSpace(c.Command), "#") {
			return [2]string{}
		}
		residual := facts.ExecutionText(c.Command)
		if residual == "" || residual == c.Command || !strings.HasSuffix(c.Command, residual) {
			return [2]string{}
		}
		return [2]string{strings.TrimSuffix(c.Command, residual), residual}
	})
	rescan := sync.OnceValue(func() atr.CheckpointScan { return in.rescan(view()[1]) })
	return func(m atr.Match) bool {
		if m.Field != "tool_args" && m.Field != "content" || !assemble.ReviewedDisplayRule(m.RuleID) || m.RuleID == in.enforcedRule || !m.OriginalText || m.Text == "" || m.Truncated || m.Unavailable || slices.Contains(in.teamRules, m.RuleID) {
			return false
		}
		parts := view()
		if !strings.Contains(parts[0], m.Text) || strings.Contains(strings.ToLower(parts[1]), strings.ToLower(m.Text)) {
			return false
		}
		return residualClear(rescan(), m.RuleID)
	}
}
