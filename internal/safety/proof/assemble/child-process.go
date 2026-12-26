package assemble

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
)

// Add child evidence to the same policy input. Never replace an outer
// finding, grant permission or feed a child reading back as the parent.
func childFindings(ctx context.Context, parent Call, parsed facts.Facts, out []decision.Finding, depth int) ([]decision.Finding, error) {
	if depth >= 2 || len(parsed.Commands) != 1 || len(parent.Command) > 8192 {
		return out, nil
	}
	c := parsed.Commands[0]
	if len(c.Wrappers) != 0 || len(c.Redirects) != 0 || len(c.Argv) != 3 || c.Program != c.Argv[0] || c.ControlFlowUncertain {
		return out, nil
	}
	children, ok := facts.ProcessChildren(c.Argv)
	if !ok {
		return out, nil
	}
	dirs, ok := parsed.CommandFolders(0)
	if !ok || len(dirs) != 1 {
		return out, nil
	}
	// Each invocation gets at most four child scans. Nested lists do not
	// multiply the bound. Later statements can add findings, never clear one.
	if len(children) > 1 {
		depth = 1
	}
	for _, proc := range children {
		var err error
		out, err = scanProcess(ctx, parent, dirs[0], proc, out, depth)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
func scanProcess(ctx context.Context, parent Call, dir string, proc facts.LiteralProcess, out []decision.Finding, depth int) ([]decision.Finding, error) {
	source := proc.Shell
	if len(proc.Argv) > 0 {
		// Preserve word boundaries. Only literal, round-tripped arguments
		// enter the shell reader. An argument never becomes shell syntax.
		words := make([]string, len(proc.Argv))
		for i, arg := range proc.Argv {
			words[i] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		}
		source = strings.Join(words, " ")
		check := facts.Analyze(facts.Input{Tool: "Bash", Command: source, CWD: dir, ActiveHome: parent.Home, DialectHint: facts.DialectPOSIX})
		if len(check.Commands) == 0 || !check.Commands[0].ArgvComplete || !slices.Equal(check.Commands[0].Argv, proc.Argv) {
			return out, nil
		}
	}
	if len(source) == 0 || len(source) > 4096 {
		return out, nil
	}
	child := parent
	child.Tool = "Bash"
	child.Command = source
	child.Input, _ = json.Marshal(map[string]string{"command": source})
	child.CWD = dir
	child.Segments = []string{source}
	child.Read, child.Matched, child.Unread = nil, nil, nil
	child.ReviewEffects = false
	more, err := scanDepth(ctx, child, depth+1)
	if err != nil {
		return out, err
	}
	for _, f := range more {
		if !slices.ContainsFunc(out, func(prior decision.Finding) bool {
			return prior.RuleID == f.RuleID && prior.Check == f.Check && prior.Class == f.Class && prior.Certainty == f.Certainty
		}) {
			out = append(out, f)
		}
	}
	return out, nil
}
