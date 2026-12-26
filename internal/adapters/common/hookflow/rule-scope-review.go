package hookflow

import (
	"encoding/json"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// ScopePreview shows a developer what a scope would do before they confirm
// it. Both examples are decided by the filter itself.
type ScopePreview struct {
	// Checked is an action the rule would still be checked against, and
	// Skipped one it would no longer be ("" when no example is left out).
	Checked string `json:"checked"`
	Skipped string `json:"skipped"`
	// Unmatched are the path patterns that match no file in the checkout.
	Unmatched []string `json:"unmatched,omitempty"`
}

// SuggestedScope is the scope a rule's own settings already state: its paths,
// or that its check covers file changes only. The rule's wording is never
// read for one, because a plausible guess that is too narrow would leave out
// what the rule is about.
func SuggestedScope(rule orgconstraints.Rule) *rulechoice.Subject {
	active := effectiveActiveRules([]orgconstraints.Rule{rule}, constraints.State{}, false)
	if len(active) != 1 {
		return nil
	}
	r := active[0]
	var lines []string
	switch paths := strings.Join(r.Scope, ","); {
	case len(r.Scope) > 0 && !slices.Contains(r.Scope, "**"):
		lines = append(lines, rulechoice.EffectChange+" "+paths)
		if len(r.Kinds) == 0 || slices.Contains(r.Kinds, constraints.CallRead) || slices.Contains(r.Kinds, constraints.CallCommand) {
			lines = append(lines, rulechoice.EffectRead+" "+paths)
		}
	case slices.Equal(r.Kinds, []string{constraints.CallChange}):
		lines = append(lines, rulechoice.EffectChange)
	}
	if len(lines) == 0 {
		return nil
	}
	s, err := rulechoice.ParseSubject(lines)
	if err != nil {
		return nil
	}
	return s
}

// PreviewScope tries a scope on examples in the checkout at root.
func PreviewScope(root string, s *rulechoice.Subject) ScopePreview {
	var out ScopePreview
	type example struct {
		text, tool string
		input      map[string]string
	}
	command := func(c string) example { return example{c, "Bash", map[string]string{"command": c}} }
	file := func(verb, tool, rel string) example {
		return example{verb + " " + rel, tool, map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": ""}}
	}
	var examples []example
	var globs []string
	for _, a := range s.Any {
		for _, c := range a.Commands {
			examples = append(examples, command(c))
		}
		path := "src/example.txt"
		if len(a.Paths) > 0 {
			path = globExample(a.Paths[0])
			globs = append(globs, a.Paths...)
		}
		switch a.Effect {
		case rulechoice.EffectChange:
			examples = append(examples, file("Change", "Write", path))
		case rulechoice.EffectDelete:
			examples = append(examples, command("rm "+path))
		case rulechoice.EffectRead:
			examples = append(examples, file("Read", "Read", path))
		case rulechoice.EffectNetwork:
			examples = append(examples, command("curl https://example.com"))
		}
	}
	examples = append(examples, file("Change", "Write", "README.md"), file("Read", "Read", "README.md"), command("git status --short"),
		file("Change", "Write", "docs/example.md"), command("npm test"))
	rule := constraints.ActiveRule{UID: "preview", Source: constraints.SourceRepo, Method: constraints.MethodJudged}
	for _, e := range examples {
		raw, err := json.Marshal(e.input)
		if err != nil {
			continue
		}
		in := PerCallInput{Scope: constraints.Scope{Provider: lms.Claude, SessionID: "preview", Checkout: root}, Cwd: root, Tool: e.tool, Input: raw}
		frame := perCallFrameForState(in, constraints.State{}, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)))
		classes := &catalystClasses{in: in}
		skipped := classes.skip(rule, catalystClass{class: ruleclass.Action, scope: "all", about: s}, frame, catalystInspectionEvidence(frame, in)) != ""
		if skipped && out.Skipped == "" {
			out.Skipped = e.text
		} else if !skipped && out.Checked == "" {
			out.Checked = e.text
		}
	}
	out.Unmatched = unmatchedGlobs(root, globs)
	return out
}

// globExample is a path the pattern matches.
func globExample(glob string) string {
	parts := strings.Split(glob, "/")
	for i, part := range parts {
		if part == "**" {
			part = "example"
		}
		parts[i] = strings.NewReplacer("*", "example", "?", "x").Replace(part)
	}
	return strings.Join(parts, "/")
}

// maxPreviewFiles bounds the walk that looks for files a pattern matches.
const maxPreviewFiles = 50_000

func unmatchedGlobs(root string, globs []string) []string {
	left := slices.Clone(globs)
	seen := 0
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable folder says nothing about a pattern
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return nil
		}
		left = slices.DeleteFunc(left, func(g string) bool { return constraints.Match(g, filepath.ToSlash(rel)) })
		if seen++; len(left) == 0 || seen > maxPreviewFiles {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil || seen > maxPreviewFiles {
		return nil
	}
	return left
}
