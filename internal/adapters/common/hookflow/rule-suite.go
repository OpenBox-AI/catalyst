package hookflow

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func checkoutDigest(snapshot *worktreeSnapshot) string {
	if snapshot == nil || snapshot.Gap != "" {
		return ""
	}
	type input struct {
		Path, Hash string
		Mode       uint32
	}
	files := make([]input, 0, len(snapshot.Files))
	for path, file := range snapshot.Files {
		if file.Digest == "" {
			return ""
		}
		files = append(files, input{path, file.Digest, uint32(file.Mode)})
	}
	slices.SortFunc(files, func(a, b input) int { return strings.Compare(a.Path, b.Path) })
	raw, _ := json.Marshal(files)
	return constraints.TextHash(string(raw))
}

var suitePassLine = regexp.MustCompile(`^ok[[:space:]]+[^[:space:]]+[[:space:]]+[0-9]+(?:\.[0-9]+)?s$`)

// A generic successful shell call cannot prove a suite actually ran. The
// receiver must supply an explicit exit status and uncached Go test output.
func completedSuite(t WorktreeTool) bool {
	if !t.Capture || t.Failed || t.InProgress || len(t.Response) > 65536 {
		return false
	}
	var result struct {
		Exit   *int   `json:"exit_code"`
		Output string `json:"output"`
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal(t.Response, &result) != nil || result.Exit == nil || *result.Exit != 0 {
		return false
	}
	lines := strings.Split(strings.TrimSpace(result.Output+result.Stdout), "\n")
	for _, line := range lines {
		if !suitePassLine.MatchString(strings.TrimSpace(line)) {
			return false
		}
	}
	return len(lines) > 0
}

func recordSuiteObservation(s *constraints.State, t WorktreeTool, e WorktreeEffect, prior []orgconstraints.Rule) {
	if len(s.FollowThrough.Items) == 0 || e.Outcome != "no_change" || e.pathGap || e.Window == nil || !e.Window.Single || len(e.Window.OtherRunning) > 0 || len(e.Window.Gaps) > 0 || len(e.Window.nativeMembers) != 1 || !completedSuite(t) {
		return
	}
	m := e.Window.nativeMembers[0]
	if m.Rewritten || m.Key != t.key() || m.Fingerprint != t.fingerprint() || e.Window.Checkout != s.ProjectRoot || filepath.Clean(t.Cwd) != s.ProjectRoot {
		return
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(t.Input, &fields) != nil {
		return
	}
	for k, v := range fields {
		switch k {
		case "command", "cmd", "max_output_tokens", "yield_time_ms", "description", "timeout":
		case "workdir":
			var d string
			if json.Unmarshal(v, &d) != nil || filepath.Clean(d) != s.ProjectRoot {
				return
			}
		default:
			return
		}
	}
	in := PerCallInput{Scope: t.Scope, Cwd: t.Cwd, Tool: t.Tool, Input: t.Input, ruleCheckout: s.ProjectRoot, Rules: prior}
	cmd := nativeShellCommand(in)
	if !slices.Contains(strings.Fields(cmd), "-count=1") {
		return
	}
	for _, set := range e.sets {
		if set.root == s.ProjectRoot && set.err == nil {
			in.Rules = set.rules
			break
		}
	}
	classes := newCatalystClasses(in, *s)
	for _, r := range catalystActiveRules(in, *s, perCallFrame{}) {
		text := r.Text
		for _, row := range in.Rules {
			if row.RuleUID == r.UID && ruleSource(row.ScopeType) == r.Source {
				text = row.Instruction
				break
			}
		}
		if r.Probation() || !constraints.MatchRequiredSuite(text, cmd) {
			continue
		}
		mode := "enforced"
		if r.Method == constraints.MethodJudged && classes.of(r).class == ruleclass.Workflow {
			mode = "reminder"
		}
		ref := constraints.ObligationRef(*s, r, s.ProjectRoot, mode)
		if !slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Ref == ref }) {
			continue
		}
		work := checkoutDigest(e.after)
		if work == "" {
			return
		}
		constraints.ReviseObligationWork(s, ref, work)
		// The current wire contracts identify the requested command but
		// do not attest the resolved Go executable, GOFLAGS, or GOWORK.
		// Keep the correlated result available without certifying the suite.
		for i := range s.FollowThrough.Items {
			if s.FollowThrough.Items[i].Ref == ref {
				s.FollowThrough.Items[i].SuiteObserved = true
			}
		}
	}
}
