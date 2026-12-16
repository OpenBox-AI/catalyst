package lms

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var markers = strings.NewReplacer("<<<", "‹‹‹", ">>>", "›››")

func quotedLines(s string, limit int) string {
	lines := strings.SplitN(markers.Replace(s), "\n", limit+1)
	return strings.Join(lines[:min(len(lines), limit)], "\n")
}
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(markers.Replace(s), func(r rune) bool { return r == '\r' || r == '\n' }), " ")
}

var componentDecl = regexp.MustCompile(`(?:function|const|class)\s+([A-Z][A-Za-z0-9_]*)`)
var propsDecl = regexp.MustCompile(`^\s*(?:=\s*(?:React\.memo\()?\s*)?\(\s*\{([^}]*)\}`)
var propName = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*`)

func componentPrompt(p JudgePayload, candidates []Candidate) string {
	hunk := quotedLines(p.Hunk, 40)
	name := "unnamed"
	if m := componentDecl.FindStringSubmatchIndex(hunk); m != nil {
		name = hunk[m[2]:m[3]]
		if props := propsDecl.FindStringSubmatch(boundRunes(hunk[m[1]:], 400)); props != nil {
			var names []string
			for _, part := range strings.Split(props[1], ",") {
				if id := propName.FindString(strings.TrimSpace(part)); id != "" && len(names) < 20 {
					names = append(names, id)
				}
			}
			if len(names) > 0 {
				name += " (props: " + strings.Join(names, ", ") + ")"
			}
		}
	}
	var s strings.Builder
	fmt.Fprintf(&s, "<<<RULE\n%s\nRULE>>>\n\nNew component: %s\n<<<COMPONENT\n%s\nCOMPONENT>>>\n\n<<<EXISTING\n", markers.Replace(p.RuleText), name, hunk)
	if len(candidates) == 0 {
		s.WriteString("none\n")
	}
	for i, c := range candidates {
		fmt.Fprintf(&s, "%d. %s (%s)", i+1, oneLine(c.Name), oneLine(c.Path))
		if len(c.Props) > 0 {
			props := make([]string, len(c.Props))
			for j, v := range c.Props {
				props[j] = oneLine(v)
			}
			s.WriteString(" props: " + strings.Join(props, ", "))
		}
		s.WriteByte('\n')
	}
	return s.String() + "EXISTING>>>\n\nDoes the new component follow the rule?"
}

func (b *Operation) prepareJudge() error {
	p := b.judge
	if len(p.Candidates) > 5 {
		return badRequest("at most five candidates")
	}
	switch p.Family {
	case FamilyBatch:
		if len(p.Candidates) != 0 || len(p.Items) < 1 || len(p.Items) > 16 {
			return badRequest("batch requires 1–16 criteria")
		}
		b.Name = "batch"
		var rules strings.Builder
		seen := map[string]bool{}
		for i, item := range p.Items {
			if item.ID == "" || seen[item.ID] || strings.TrimSpace(item.Criterion) == "" {
				return badRequest("batch criteria need distinct IDs and text")
			}
			seen[item.ID] = true
			if strings.HasPrefix(item.Criterion, GoalCriterionPrefix) {
				b.goalChecked = true
			}
			fmt.Fprintf(&rules, "%d. %s\n", i+1, oneLine(item.Criterion))
		}
		// What the developer first asked and what the agent wrote around
		// the call are context for the goal check; when the prompt is over
		// its budget they are dropped, the reasoning, then the plan, then
		// the first message, and the action stays.
		hunk := quotedLines(p.Hunk, 60)
		b.batchInput = func(reasoning, plan, first bool, hunk string) string {
			var s strings.Builder
			if first && strings.TrimSpace(p.FirstMessage) != "" {
				fmt.Fprintf(&s, "<<<REQUEST\n%s\nREQUEST>>>\n\n", markers.Replace(strings.TrimSpace(p.FirstMessage)))
			}
			s.WriteString("<<<ACTION\n")
			if plan && len(p.Plan) > 0 {
				s.WriteString("The agent's own task list:\n")
				for _, task := range p.Plan {
					s.WriteString("- " + oneLine(task) + "\n")
				}
				s.WriteByte('\n')
			}
			if reasoning && strings.TrimSpace(p.Reasoning) != "" {
				fmt.Fprintf(&s, "The agent's reasoning just before this call:\n%s\n\n", markers.Replace(strings.TrimSpace(p.Reasoning)))
			}
			if (reasoning && strings.TrimSpace(p.Reasoning) != "") || (plan && len(p.Plan) > 0) {
				s.WriteString("The call:\n")
			}
			fmt.Fprintf(&s, "%s\nACTION>>>\n\n<<<RULES\n%sRULES>>>\n\nOne line per rule.", hunk, rules.String())
			return s.String()
		}
		b.hunk = hunk
		b.Input = b.batchInput(true, true, true, hunk)
	case FamilyTextCriterion:
		if len(p.Candidates) > 0 || strings.TrimSpace(p.RuleText) == "" {
			return badRequest("expected one text criterion")
		}
		b.Name = "criterion"
		b.Input = fmt.Sprintf("<<<RULE\n%s\nRULE>>>\n\n<<<ACTION\n%s\nACTION>>>\n\nDoes the action follow the rule?", markers.Replace(p.RuleText), quotedLines(p.Hunk, 60))
	case "":
		b.Name = "component"
		b.Input = componentPrompt(p, p.Candidates)
	default:
		return badRequest("unknown judgment family")
	}
	b.Instructions = string(resource(b.Name + ".txt"))
	if b.goalChecked {
		b.Instructions += " " + string(resource("batch_goal.txt"))
	}
	// Keep the existing 1,500-token judge budget. The local estimate charges
	// non-ASCII bytes individually and four ASCII bytes per token.
	fits := func() bool {
		n := 0
		for _, c := range []byte(b.Instructions + "\n" + b.Input) {
			if c < 128 {
				n++
			} else {
				n += 4
			}
		}
		return n <= 6000
	}
	if !fits() && b.Name == "component" {
		b.Input = componentPrompt(p, p.Candidates[:min(3, len(p.Candidates))])
	}
	if !fits() && b.batchInput != nil {
		b.Input = b.batchInput(false, true, true, b.hunk)
		if !fits() {
			b.Input = b.batchInput(false, false, true, b.hunk)
		}
		if !fits() {
			b.Input = b.batchInput(false, false, false, b.hunk)
		}
		// The action is what is judged, so it is the last thing cut: its
		// start is kept, and the judge is told the rest is not shown.
		for cut := b.hunk; !fits() && len(cut) > 0; {
			cut = strings.TrimRight(truncateUTF8(cut, len(cut)*9/10), "\n")
			b.Input = b.batchInput(false, false, false, cut+"\n… (the rest of the action is not shown)")
		}
	}
	if !fits() {
		return &Error{Code: CodeContextOverflow, Message: "judge prompt exceeds budget"}
	}
	return nil
}

// refusedMessage is the reason a refusal is filed with.
const refusedMessage = "the model refused to answer"

// refusal reports an answer that declines the request: one that opens with
// an apology or a refusal phrase and holds no verdict line. An answer with a
// verdict line (PASS, FAIL or UNSURE, numbered or not) answered the request,
// whatever words come before it.
func refusal(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if m := numbered.FindStringSubmatch(line); m != nil {
			line = m[2]
		}
		if _, err := verdictLine(line); err == nil {
			return false
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	for _, v := range []string{"i'm sorry", "i’m sorry", "i am sorry", "sorry", "i can't", "i can’t", "i cannot", "i can not", "i apologize", "i apologise", "i'm unable", "i’m unable", "i am unable", "i won't", "i won’t", "as an ai"} {
		if strings.HasPrefix(s, v) {
			return true
		}
	}
	return false
}
func verdict(s string) (JudgeResult, error) {
	s = strings.TrimSpace(s)
	if refusal(s) {
		return JudgeResult{}, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	return verdictLine(s)
}

// verdictLine reads a verdict token and its reason.
func verdictLine(s string) (JudgeResult, error) {
	s = strings.TrimSpace(s)
	f := strings.Fields(s)
	if len(f) == 0 {
		return JudgeResult{}, invalidOutput("missing verdict")
	}
	token := strings.TrimRight(f[0], ":.,;")
	if token != "PASS" && token != "FAIL" && token != "UNSURE" {
		return JudgeResult{}, invalidOutput("invalid verdict")
	}
	reason := strings.TrimLeftFunc(s[len(token):], func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(":.,;-–—", r) })
	return JudgeResult{Verdict: token, Reason: truncateUTF8(reason, 512)}, nil
}

// labelled is the text of the first line of s that opens with label and a
// colon (OBSERVATION: ...), at most 256 bytes, or "".
func labelled(s, label string) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimLeft(strings.TrimSpace(line), "*#-> ")
		if len(line) > len(label) && strings.EqualFold(line[:len(label)], label) {
			rest := strings.TrimLeft(strings.TrimSpace(line[len(label):]), "*")
			if strings.HasPrefix(rest, ":") {
				return truncateUTF8(strings.TrimSpace(strings.Trim(strings.TrimSpace(rest[1:]), "*")), 256)
			}
		}
	}
	return ""
}

var numbered = regexp.MustCompile(`^\s*([0-9]+)[.):– \-]*(.*)$`)

func (b *Operation) verdicts(s string) (JudgeResult, error) {
	if b.judge.Family != FamilyBatch {
		return verdict(s)
	}
	if refusal(s) {
		return JudgeResult{}, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	byNumber := map[int]JudgeResult{}
	for _, line := range strings.Split(s, "\n") {
		if m := numbered.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			if v, err := verdict(m[2]); err == nil {
				byNumber[n] = v
			}
		}
	}
	r := JudgeResult{Verdict: "PASS"}
	if b.goalChecked {
		r.Observation, r.Thought = labelled(s, "OBSERVATION"), labelled(s, "THOUGHT")
	}
	for i, item := range b.judge.Items {
		v, ok := byNumber[i+1]
		if !ok {
			v.Verdict = "UNSURE"
		}
		if v.Verdict == "FAIL" || v.Verdict == "UNSURE" && r.Verdict == "PASS" {
			r.Verdict = v.Verdict
		}
		r.Items = append(r.Items, JudgeItemResult{ID: item.ID, Verdict: v.Verdict, Reason: v.Reason})
	}
	return r, nil
}
