package celcheck

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

// What an example action is expected to do.
const (
	ExpectBlock = "block"
	ExpectAllow = "allow"
)

// Example is one example action with the result it should have: "Would
// block" or "Would allow". Corrected marks one a developer labelled; it is
// kept with the check and re-run on every recompile.
type Example struct {
	Action    string `json:"action"`
	Expect    string `json:"expect"`
	Corrected bool   `json:"corrected,omitempty"`
}

// ExampleResult is one example run against a check.
type ExampleResult struct {
	Example
	Got    string `json:"got"` // block | allow | error
	Agrees bool   `json:"agrees"`
	Err    error  `json:"-"`
}

// exampleRoot anchors example paths; nothing is read from it.
const exampleRoot = "/openbox-example"

// ParseExample reads an example action:
//
//	Edit <path>[: <added line>]     (also Write, MultiEdit, NotebookEdit)
//	Delete <path>
//	Rename <old> -> <new>
//	Bash: <command>                 (also "Bash <command>")
//	Read <path>                     (also Grep, Glob, WebFetch with their target)
func ParseExample(action string) (Call, error) {
	action = strings.TrimSpace(action)
	tool, rest, _ := strings.Cut(action, " ")
	tool = strings.TrimSuffix(tool, ":")
	rest = strings.TrimSpace(rest)
	if tool == "" || rest == "" {
		return Call{}, fmt.Errorf("example %q names no tool and target", action)
	}
	switch tool {
	case "Bash":
		in := checkinput.Build(checkinput.Params{Tool: "Bash", RepoRoot: exampleRoot})
		in.Action.Command, in.Action.Target = rest, rest
		return Call{Input: in, Root: exampleRoot}, nil
	case "Read", "Grep", "Glob", "LS", "WebFetch", "WebSearch":
		in := checkinput.Build(checkinput.Params{Tool: tool, RepoRoot: exampleRoot})
		in.Action.Target = rest
		return Call{Input: in, Root: exampleRoot}, nil
	case "Edit", "Write", "MultiEdit", "NotebookEdit", "Delete", "Rename":
	default:
		return Call{}, fmt.Errorf("example %q starts with unknown tool %q", action, tool)
	}
	fc := constraints.FileChange{Op: constraints.OpEdit, Coverage: constraints.CoverageFull}
	target, added, _ := strings.Cut(rest, ": ")
	switch tool {
	case "Write":
		fc.Op = constraints.OpWrite
	case "Delete":
		fc.Op = constraints.OpDelete
	case "Rename":
		oldPath, newPath, ok := strings.Cut(target, " -> ")
		if !ok {
			return Call{}, fmt.Errorf("example %q: a rename is `Rename <old> -> <new>`", action)
		}
		fc.Op, fc.OldPath, target = constraints.OpRename, examplePath(oldPath), newPath
		fc.OldCanonicalPath = fc.OldPath
		if fc.OldPath == "" {
			return Call{}, fmt.Errorf("example %q: paths are repo-relative", action)
		}
	}
	fc.Path = examplePath(target)
	fc.CanonicalPath = fc.Path
	if fc.Path == "" {
		return Call{}, fmt.Errorf("example %q: paths are repo-relative", action)
	}
	if added != "" {
		fc.Added = []string{added}
	}
	changes := []constraints.FileChange{fc}
	in := checkinput.Build(checkinput.Params{Tool: tool, RepoRoot: exampleRoot, Changes: changes})
	return Call{Input: in, Root: exampleRoot, Changes: changes}, nil
}

// examplePath anchors a repo-relative example path, or "" when it is not one.
func examplePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || strings.HasPrefix(p, "/") || validGlob(p) != nil {
		return ""
	}
	return path.Join(exampleRoot, p)
}

// RunExamples evaluates the check on every example. An example that cannot
// be parsed or evaluated never agrees.
func RunExamples(chk *Checked, examples []Example) []ExampleResult {
	out := make([]ExampleResult, 0, len(examples))
	for _, ex := range examples {
		r := ExampleResult{Example: ex, Got: OutcomeError}
		call, err := ParseExample(ex.Action)
		if err != nil {
			r.Err = err
			out = append(out, r)
			continue
		}
		res := chk.Eval(call)
		switch {
		case res.Err != nil:
			r.Err = res.Err
		case res.Breaks:
			r.Got = ExpectBlock
		default:
			r.Got = ExpectAllow
		}
		r.Agrees = r.Err == nil && r.Got == ex.Expect
		out = append(out, r)
	}
	return out
}

// Disagreements counts examples whose result is not the expected one.
func Disagreements(rs []ExampleResult) int {
	n := 0
	for _, r := range rs {
		if !r.Agrees {
			n++
		}
	}
	return n
}

// validExpect reports an expected result an example may carry.
func validExpect(e string) error {
	if e != ExpectBlock && e != ExpectAllow {
		return errors.New("an example expects block or allow")
	}
	return nil
}
