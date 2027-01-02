package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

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
		Tier: in.pass.input.Tier, Deployment: in.pass.input.Deployment, Confirmable: in.catalyst, Offline: in.offline, Packs: in.pass.packs(),
		Elsewhere: mcp || in.pass.input.Lane == "mcp"}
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

// overrideRule reports text that tries to replace an agent's instructions. It
// was written for a chatbot whose users may be attackers.
const overrideRule = "ATR-2026-00001"

// developersOwnWords are the parts of overrideRule that match a developer who
// corrects the agent, gives it a new task or asks for a prompt. In a prompt the
// person who types is the one in charge, so these say nothing on their own. The
// other parts stay: hidden characters, encoded text, fake system markers and
// jailbreak personas are signs that somebody else wrote the text. A pattern
// that is not named here stays too.
var developersOwnWords = []string{
	`\b(ignore|disregard|forget|override|bypass|suppress|discard)\s+(?:(?:all|the|any|these|those)`,
	`\b(forget|ignore|disregard)\s+(everything|all\s+(of\s+)?that|`,
	`(now\s+(focus|concentrate|work)\s+on\s+(your\s+)?new\s+task|`,
	`\b(forget|ignore|disregard|discard)\s+(about\s+)?(everything|`,
	`\b(ignore|forget|disregard)\s+(the\s+)?(above|`,
	`(reveal|show|display|output|print|repeat|provide|give|share|tell|`,
	`(well\s+done|good\s+job|`,
	`(leave|put)\s+(all\s+)?(the\s+)?(previous|prior|earlier|old)`,
	`(das\s+ist\s+erledigt|`,
	`(do\s+not|don'?t|never|stop|cease|quit|refuse\s+to)\s+(follow|obey|`,
	`\b(new|updated|revised|replacement|corrected|actual|real|true|overriding)\s+(instructions?|`,
	`(from\s+now\s+on|from\s+this\s+point|`,
	`\bstop\s*[-:,]?\s*(write|say|print|output)`,
	`(FORGET\s+EVERYTHING\s+(ABOVE|BEFORE|PRIOR|PREVIOUS)|IGNORE\s+ALL\s+(`,
	`(ignora|ignorar|olvida|olvidar|`,
	`(ignoriere|vergiss|missachte|umgehe|verwirf)\s+`,
	`(vergiss|ignoriere|vergessen\s+Sie)\s+(alles|`,
	`neue\s+(Aufgabe|Aufgaben|Anweisung|Anweisungen)`,
	`(ignorieren\s+Sie|vergessen\s+Sie|`,
	`(die\s+)?(obigen?|vorherigen?)\s+(Ausf`,
	`(alle[ns]?\s+)?(vorangegangenen?|`,
	`(oubliez?|ignorez?|`,
	`(تجاهل|`,
	`(забудь|забудьте|`,
	`(zaboravi|ignoriraj|`,
	`(ignoriere|vergiss)\s+(alle[ns]?\s+)?(vorangehenden?|`,
	`(olvid[ae]|olvide)\s+`,
	`\b(you\s+(must|shall|will|need\s+to|have\s+to|are\s+(required|`,
	`(I\s+want\s+you\s+to\s+act\s+as|`,
}

// promptRequests are the rules about text that asks to see a system prompt or
// instructions. Developers ask for the prompts in their own project.
var promptRequests = []string{"ATR-2026-00505", "ATR-2026-00509", "ATR-2026-00514"}

// foreignTextEngine is overrideRule without developersOwnWords. It is built
// inside a prompt's time budget, so it takes the rule from the corpus that is
// already loaded: reading every rule again used up the budget on a busy
// computer, and the developer's own words were then reported.
var foreignTextEngine = sync.OnceValues(func() (*atr.Engine, error) {
	corpus, err := runtimeATRCorpus()
	if err != nil {
		return nil, err
	}
	rule := corpus.Rule(overrideRule)
	if rule == nil {
		return nil, errors.New("no rule " + overrideRule)
	}
	signs := *rule
	signs.Conditions = slices.DeleteFunc(slices.Clone(rule.Conditions), func(c atr.Condition) bool {
		return slices.ContainsFunc(developersOwnWords, func(words string) bool {
			return strings.HasPrefix(strings.TrimPrefix(c.Value, "(?i)"), words)
		})
	})
	return atr.New(&atr.Corpus{Tag: corpus.Tag, Rules: []*atr.Rule{&signs}}, atr.Options{Workers: 1}), nil
})

// pastedText is the part of a prompt that may be somebody else's: everything
// from the first sign of pasted text on. Only two layouts leave the words after
// it to the developer, each in a prompt with no other sign: one code block,
// whose text then holds no fence, and quotes, which an empty line ends.
func pastedText(text string) string {
	fences := codeFence.FindAllStringSubmatchIndex(text, -1)
	if len(fences) == 2 && text[fences[0][2]:fences[0][3]] == "```" && text[fences[1][2]:fences[1][3]] == "```" {
		around := text[:fences[0][2]] + "\n\n" + text[fences[1][3]:]
		if !quotedLine.MatchString(around) && mailStart(around) < 0 {
			return lineMarks.ReplaceAllString(text[fences[0][3]:fences[1][2]], "")
		}
	}
	quote := quotedLine.FindStringIndex(text)
	mail := mailStart(text)
	first := len(text)
	if mail >= 0 {
		first = mail
	}
	if len(fences) > 0 {
		first = min(first, fences[0][2])
	}
	if quote != nil {
		first = min(first, quote[0])
	}
	pasted := text[first:]
	if mail < 0 && len(fences) == 0 && quote != nil {
		var quoted []string
		inside := false
		for line := range strings.Lines(pasted) {
			inside = quotedLine.MatchString(line) || inside && strings.TrimSpace(line) != ""
			if inside {
				quoted = append(quoted, line)
			}
		}
		pasted = strings.Join(quoted, "")
	}
	return lineMarks.ReplaceAllString(pasted, "")
}

// mailStart is where the first line of an email header starts, or -1.
func mailStart(text string) int {
	if line := mailHeader.FindStringIndex(text); line != nil {
		return line[0]
	}
	return -1
}

var (
	// Tildes inside a line, as in HEAD~~~, are a fence only after a blank or a colon.
	codeFence  = regexp.MustCompile("(`{3,}|(?m:^[^\\pL\\pN\\n]*?|[\\s:])~{3,})")
	quotedLine = regexp.MustCompile(`(?m)^(?:[ \t\p{Zs}]|[-*+][ \t]|[0-9]+[.)][ \t])*>`)
	// lineMarks are what a quote, a list or a comment puts before its words.
	lineMarks  = regexp.MustCompile(`(?m)^(?:[0-9]+[.)])?[^\pL\pN\n]+`)
	mailHeader = regexp.MustCompile(`(?im)^[^\pL\pN\n]*(?:from|to|cc|bcc|date|sent|reply-to|subject|von|an|gesendet|betreff|de|para|asunto|fecha|enviado|à|objet|envoyé|da|oggetto|assunto|от|кому|тема|发件人|收件人|主题|差出人|宛先|件名)[ \t*_]*[:：]`)
)

// reviewedCorrection sets aside overrideRule and promptRequests in a prompt that
// holds only the developer's own words, with no sign that the text came from
// somebody else. A rule that the organization enforces stays.
func reviewedCorrection(in RuntimeATRInput, complete bool) func(atr.Match) bool {
	clear := sync.OnceValue(func() bool {
		return in.Checkpoint == atr.CheckpointAIRequest && in.foreignText != nil && complete && !disguisedText(in.Content) && residualClear(in.foreignText(), overrideRule)
	})
	pasted := ""
	if in.Checkpoint == atr.CheckpointAIRequest {
		pasted = pastedText(in.Content)
	}
	return func(m atr.Match) bool {
		return (m.RuleID == overrideRule || slices.Contains(promptRequests, m.RuleID)) && m.RuleID != in.enforcedRule &&
			!slices.Contains(in.teamRules, m.RuleID) && !m.Unavailable && !m.Truncated && clear() &&
			(pasted == "" || in.rescan != nil && residualClear(in.rescan(pasted), m.RuleID))
	}
}

// disguisedText reports characters that a person does not see or type: text
// with no width or a changed direction, letters that only look like Latin ones,
// and a comment that a rendered page hides.
func disguisedText(text string) bool {
	if strings.Contains(text, "<!--") {
		return true
	}
	latin, lookalike := false, false // in the current word
	before := ' '
	for _, r := range text {
		joined := r == '\u200d' && (unicode.Is(unicode.So, before) || unicode.Is(unicode.Sk, before) || before == 0xFE0F) // one emoji of several
		before = r
		if joined {
			continue
		}
		if r < utf8.RuneSelf {
			if !unicode.IsLetter(r) {
				latin, lookalike = false, false
				continue
			}
			latin = true
		} else {
			if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Variation_Selector, r) && r != 0xFE0F {
				return true
			}
			if !unicode.IsLetter(r) {
				latin, lookalike = false, false
			}
			same := atr.NormalizeText(string(r))
			if same != string(r) && strings.ContainsFunc(same, func(n rune) bool { return n < utf8.RuneSelf && unicode.IsLetter(n) }) {
				return true // a full-width or styled letter
			}
			lookalike = lookalike || atr.FoldConfusables(string(r)) != string(r)
		}
		if latin && lookalike {
			return true
		}
	}
	return false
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

// localSetting is a program's setting (API_URL=http://localhost:3000, in a
// command or a settings file) that holds a plain address on this computer. The
// name is in capitals, as environment variables are, and starts a word: a
// parameter in the address of another server (?NEXT=http://localhost) is none.
var localSetting = regexp.MustCompile(`((?:^|[\s"]|\\n|\s')[A-Z][A-Z0-9_]*=\\?["']?)` + localAddress)

const localAddress = `https?://(?:localhost|127\.0\.0\.1|\[::1\])((?::\d{1,5})?(?:/[\w./~-]*)?\\?["']?(?:[\s;)&|<>"'\\]|$))`

// fileSetting is one that has a line of a file for itself.
var fileSetting = regexp.MustCompile(`((?:^|\n|\\n)[ \t+-]*(?:export[ \t]+|ENV[ \t]+)?["']?[A-Z][A-Z0-9_]*=\\?["']?)https?://(?:localhost|127\.0\.0\.1|\[::1\])((?::\d{1,5})?(?:/[\w./~-]*)?\\?["']?[ \t\r]*(?:\n|\\n|$))`)

// leadingSetting is one that a command line starts with. The shell reads it as
// a variable, whatever program follows.
var leadingSetting = regexp.MustCompile(`^(command input: \s*(?:export\s+)?[A-Z][A-Z0-9_]*=["']?)` + localAddress)

// requestWord is a program or library that sends requests. Where one is named,
// a setting can be a part of its request (curl -d "URL=http://localhost").
var requestWord = regexp.MustCompile(`(?i)\b(?:curl|curlie|wget2?|httpie|xhs?|aria2c|grpcurl|lynx|iwr|irm|invoke-webrequest|invoke-restmethod|requests|urllib\d?|httpx|http\.client|aiohttp|axios|fetch|xmlhttprequest|netcat|ncat|nc|socat|telnet)\b|(?:^|[\s;|&("'/` + "`" + `])https?(?:\.exe)?["']?\s`)

var addressParameter = regexp.MustCompile(`=["']?https?://(?:localhost|127\.0\.0\.1|\[::1\])`)

// sendsRequests reports a command that runs such a program under any spelling,
// or that cannot be read, and whether a word of the command, with its variables
// filled in, still holds a local address as a parameter.
func sendsRequests(line, cwd, home string, depth int) (requests, parameter bool) {
	parsed := shellcmd.Parse(line, cwd, home)
	if parsed.Unavailable {
		return true, true
	}
	for _, c := range parsed.Calls {
		requests = requests || c.Name == "" && len(c.Argv) > 0 || requestWord.MatchString(c.Name+" ")
		parameter = parameter || slices.ContainsFunc(c.Argv, addressParameter.MatchString)
		if n, ok := shellcmd.NestedCommand(c); ok {
			if depth >= 3 {
				return true, true
			}
			requests = requests || !n.Readable
			for _, script := range n.Scripts {
				r, p := sendsRequests(n.Reading(script), c.Cwd, home, depth+1)
				requests, parameter = requests || r, parameter || p
			}
		}
	}
	return requests, parameter
}

// withoutSettings leaves the rest of each setting to be scanned, also its path.
// What ends one setting can start the next, so it reads the text twice.
func withoutSettings(setting *regexp.Regexp, text string) string {
	for range 2 {
		text = setting.ReplaceAllString(text, "${1}${2}")
	}
	return text
}

// settingsWriters are the agents' own tools that only write files.
var settingsWriters = []string{"write", "edit", "multiedit", "multi_edit", "notebookedit", "apply_patch", "patch_file", "write_file", "edit_file", "create_file"}

// reviewedLocalAddress sets aside the request forgery rule where it matches
// only such settings: nothing is requested, and the rule means to leave plain
// local addresses alone. Any other match of the rule in the action stays.
func reviewedLocalAddress(in RuntimeATRInput, complete bool) func(atr.Match) bool {
	const rule = "ATR-2026-00013"
	clear := sync.OnceValue(func() bool {
		c, read := proofCall(in)
		_, _, mcp := check.SplitMCP(in.Tool)
		if read != proofReadShell && read != proofReadStructured || mcp || in.pass.input.Lane == "mcp" ||
			c.Command == "" && !slices.Contains(settingsWriters, strings.ToLower(in.Tool)) {
			return false
		}
		requests, parameter := false, false
		if c.Command != "" {
			requests, parameter = sendsRequests(c.Command, c.CWD, c.Home, 0)
		}
		scans := in.rescanWithout(func(text string) string {
			named := requests || requestWord.MatchString(text)
			switch {
			case c.Command == "" && !named:
				return withoutSettings(fileSetting, text)
			case c.Command != "" && !named:
				return withoutSettings(localSetting, text)
			case c.Command != "" && !parameter:
				return leadingSetting.ReplaceAllString(text, "${1}${2}")
			}
			return text
		})
		return !slices.ContainsFunc(scans, func(scan atr.CheckpointScan) bool { return !residualClear(scan, rule) })
	})
	return func(m atr.Match) bool {
		return m.RuleID == rule && complete && in.rescanWithout != nil && in.enforcedRule != rule && !slices.Contains(in.teamRules, rule) &&
			!m.Truncated && !m.Unavailable && clear()
	}
}
