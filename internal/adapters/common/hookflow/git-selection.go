package hookflow

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Index selection is separate from the file reads used for data flow.
type gitSelection uint8

const (
	gitUnknown gitSelection = iota
	gitNoStage
	gitNamed
	gitDirectory
	gitWhole
)

type gitOperation struct {
	verb, root, dir string
	selection       gitSelection
	targets         []scopeTarget
}

// Resolve shell and Git directory operands identically. Absolute operands
// must already be inside this checkout. Never infer a checkout by basename.
func checkoutDirectory(root, base, name string) (string, scopeTarget, bool) {
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "//") || strings.ContainsAny(name, "~\\") || slices.Contains(strings.Split(name, "/"), "..") {
		return "", scopeTarget{}, false
	}
	full := name
	if !filepath.IsAbs(name) {
		full = filepath.Join(base, name)
	}
	t, ok := placeTarget(root, full, false)
	if !ok || !t.dir || strings.EqualFold(strings.Split(t.rel, "/")[0], ".git") {
		return "", scopeTarget{}, false
	}
	return filepath.Clean(full), t, true
}

func gitSelectionFor(root, dir string, args []string) gitOperation {
	g := gitOperation{root: root, dir: dir}
	plan := shellcmd.GitInvocation(args)
	if plan.Verb == "" || plan.Helper || plan.Output || plan.ExternalInput || plan.Network {
		return g
	}
	for _, base := range plan.Directories {
		resolved, _, ok := checkoutDirectory(root, g.dir, base)
		if !ok {
			return g
		}
		g.dir = resolved
	}
	literal := plan.Literal
	args = plan.Arguments
	g.verb = plan.Verb
	switch g.verb {
	case "add", "stage":
	case "reset":
		// With this exact source and delimiter Git copies the selected
		// entries from HEAD into the index. Mixed, hard and revision resets
		// are different operations.
		if len(args) >= 2 && args[1] == "HEAD" {
			args = args[1:]
		}
		if len(args) < 3 || args[1] != "--" {
			return g
		}
	case "config":
		if len(args) == 2 && (args[1] == "--list" || args[1] == "-l") || len(args) == 3 && (args[1] == "--get" || args[1] == "--get-all") && revisionName.MatchString(args[2]) && !strings.HasPrefix(args[2], "-") {
			g.selection = gitNoStage
		}
		return g
	case "commit":
		// A message-only commit records the existing index. Explicit
		// paths instead select worktree content. Do not start an editor.
		var ok bool
		args, g.selection, ok = commitSelection(args[1:])
		if !ok || g.selection != gitNamed {
			return g
		}
		args = append([]string{"commit", "--"}, args...)
		g.selection = gitUnknown
	case "branch", "tag":
		if len(args) > 2 && (args[1] == "-d" || args[1] == "--delete" || g.verb == "branch" && (args[1] == "-m" || args[1] == "-M" || args[1] == "--move")) {
			for _, a := range args[2:] {
				if !revisionName.MatchString(a) || strings.HasPrefix(a, "-") {
					return g
				}
			}
			g.selection = gitNoStage
			return g
		}
		if !plan.Metadata {
			return g
		}
		g.selection = gitNoStage
		return g
	case "diff":
		for _, a := range args[1:] {
			switch a {
			case "--cached", "--staged", "--stat", "--name-only", "--check", "--quiet", "--no-ext-diff", "--":
			default:
				if strings.HasPrefix(a, "-") || !revisionName.MatchString(a) {
					return g
				}
			}
		}
		g.selection = gitNoStage
		return g
	case "status":
		for _, flag := range args[1:] {
			switch flag {
			case "-s", "--short", "--porcelain", "-sb", "--branch":
			default:
				return g
			}
		}
		g.selection = gitNoStage
		return g
	case "ls-files", "rev-parse", "show-ref", "count-objects", "merge-base", "describe", "log", "ls-tree", "rev-list", "remote":
		if !plan.Metadata {
			return g
		}
		g.selection = gitNoStage
		return g
	default:
		return g
	}
	all, options := false, true
	for _, a := range args[1:] {
		if options && strings.HasPrefix(a, "-") {
			switch a {
			case "--":
				options = false
			case "-u", "--update", "-A", "--all", "--no-ignore-removal":
				all = true
			case "-f", "--force", "-v", "--verbose", "-N", "--intent-to-add", "--ignore-removal", "--no-all":
			default:
				// Short options without a value can be bundled. A pathless -u
				// or -A remains broad regardless of the other flags.
				if len(a) < 2 || strings.Trim(a[1:], "AuvfN") != "" {
					return g
				}
				all = all || strings.ContainsAny(a, "Au")
			}
			continue
		}
		// Top anchors the path at the checkout, regardless of -C. Do
		// not guess at exclusions, globbing or environment overrides.
		base := g.dir
		if !literal {
			for _, prefix := range []string{":(literal)", ":(top,literal)", ":(literal,top)", ":(top)", ":/"} {
				if strings.HasPrefix(a, prefix) {
					if prefix != ":(literal)" {
						base = root
					}
					a = strings.TrimPrefix(a, prefix)
					break
				}
			}
		}
		// Other magic, wildcards, environment expansion and external pathspec
		// sources cannot prove a bounded selection.
		if a == "" || !filepath.IsLocal(a) || strings.ContainsAny(a, ":*?[]{}\\~\r\n") || slices.Contains(strings.Split(filepath.ToSlash(a), "/"), "..") {
			return g
		}
		full := filepath.Join(base, a)
		if full == root {
			g.selection = gitWhole
			return g
		}
		t, ok := placeTarget(root, full, false)
		if !ok || t.rel == "." || strings.EqualFold(strings.Split(t.rel, "/")[0], ".git") {
			return g
		}
		g.targets = append(g.targets, t)
	}
	if len(g.targets) == 0 {
		if all {
			g.selection = gitWhole
		}
		return g
	}
	g.selection = gitNamed
	if slices.ContainsFunc(g.targets, func(t scopeTarget) bool { return t.dir }) {
		g.selection = gitDirectory
	}
	return g
}

// A missing message, unknown option or implicit path source may invoke
// an editor, helper or broader operation. Never infer its selection.
func commitSelection(args []string) ([]string, gitSelection, bool) {
	var paths []string
	message, only, options := false, false, true
	for i := 0; i < len(args); i++ {
		a := args[i]
		if options && strings.HasPrefix(a, "-") {
			switch a {
			case "--":
				options = false
			case "-a", "--all", "-am", "-ma":
				return nil, gitWhole, false
			case "-m", "--message":
				i++
				if i >= len(args) {
					return nil, gitUnknown, false
				}
				message = true
			case "--only", "-o":
				only = true
			case "-q", "--quiet", "--allow-empty":
			default:
				return nil, gitUnknown, false
			}
			continue
		}
		paths = append(paths, a)
	}
	if !message || only && len(paths) == 0 {
		return nil, gitUnknown, false
	}
	if len(paths) == 0 {
		return nil, gitNoStage, true
	}
	return paths, gitNamed, true
}

// Only the unresolved duty returns to the normal judge. A local decision
// applies to this duty alone, never to security, goals or other rules.
type stageDecision uint8

const (
	stageResidual stageDecision = iota
	stageClear
	stageViolation
)

func (c *catalystClasses) boundedGitStages(f perCallFrame, cmd, dir string, d *RuntimeATRDecision) stageDecision {
	if f.commandGap || f.external != nil || f.native != nil || c.in.Activity.ContentPrivate || d.Coverage != "complete" || d.reading == nil || d.proofRead != proofReadShell || len(cmd) > 8192 || d.reading.Facts.CWD != dir || !strings.Contains(cmd, "git") {
		return stageResidual
	}
	root := f.call.Root
	if !filepath.IsAbs(root) || !filepath.IsAbs(dir) || runtime.GOOS == "windows" {
		return stageResidual
	}
	p := shellcmd.Parse(cmd, dir, "")
	if !stagingCalls(cmd, p, d.reading.Facts.Commands) {
		return stageResidual
	}
	// Each verb can trigger different hooks. Keep order for the approval
	// basis, and never reuse these observations on another evaluation.
	type checkoutKey struct{ dir, verb string }
	var checkouts []checkoutKey
	var targets []scopeTarget
	writes := stageWrites{}
	var placements int
	var staged []string // what every add and commit names, together
	folders := false
	result := stageClear
	// Check every potential execution, including failure branches. A prior
	// write, opaque helper or unresolved process cannot prove a later selection.
	for i, call := range p.Calls {
		proof := d.reading.Facts.Commands[i]
		dirs, placed := d.reading.Facts.CommandFolders(i)
		if !placed || len(proof.Wrappers) != 0 || proof.Program != call.Name || !slices.Equal(proof.Argv, call.Argv) || len(dirs)+placements > 32 {
			return stageResidual
		}
		// A literal reader may consume data, but a pipe must never supply
		// a directory, a pathspec or an executable program to a later stage.
		if call.PipeFrom != nil && (call.Name == "git" || call.Name == "cd" || !localPrograms[call.Name] || !inspectionStages(shellcmd.Parsed{Calls: []shellcmd.Call{call}}, true)) {
			return stageResidual
		}
		if len(proof.Redirects) != 0 || len(call.Redirects) != 0 || call.Name == "mkdir" {
			if len(dirs) != 1 || call.Cwd != dirs[0] || call.PipeFrom != nil {
				return stageResidual
			}
			t, ok := writes.record(root, dirs[0], call, proof)
			if !ok {
				return stageResidual
			}
			targets = append(targets, t)
			continue
		}
		placements += len(dirs)
		agrees := false
		for _, base := range dirs {
			t, ok := placeTarget(root, base, false)
			if !ok || !t.dir {
				return stageResidual
			}
			targets = append(targets, t)
			switch call.Name {
			case "cd":
				if len(call.Argv) != 2 || os.Getenv("CDPATH") != "" {
					return stageResidual
				}
				_, dest, ok := checkoutDirectory(root, base, call.Argv[1])
				if !ok {
					return stageResidual
				}
				targets = append(targets, dest)
				agrees = agrees || call.Cwd == base
			case "git":
				g := gitSelectionFor(root, base, call.Argv[1:])
				agrees = agrees || g.dir == call.Cwd
				if g.selection == gitUnknown || len(writes) > 0 && g.verb != "add" && g.verb != "stage" {
					return stageResidual
				}
				k := checkoutKey{g.dir, g.verb}
				if !slices.Contains(checkouts, k) {
					if !directGitCheckout(root, k.dir, k.verb) {
						return stageResidual
					}
					checkouts = append(checkouts, k)
				}
				if g.selection == gitWhole {
					// Reset, commit and ambiguous option combinations still require
					// the original judge. Only explicit blanket adds prove a breach.
					if (g.verb == "add" || g.verb == "stage") && len(call.Argv) == 3 && (call.Argv[2] == "." || call.Argv[2] == "-A" || call.Argv[2] == "--all") {
						result = stageViolation
					} else {
						return stageResidual
					}
				}
				if g.verb != "reset" {
					for _, t := range g.targets {
						staged, folders = append(staged, t.rel), folders || t.dir
					}
				}
				targets = append(targets, g.targets...)
			default:
				agrees = agrees || call.Cwd == base
				placedCall := call
				placedCall.Cwd = base
				if !shellcmd.RunsAsNamed(placedCall) || !(localPrograms[call.Name] && localCall(placedCall, root) || inspectionStages(shellcmd.Parsed{Calls: []shellcmd.Call{placedCall}}, true)) {
					return stageResidual
				}
			}
		}
		if !agrees {
			return stageResidual
		}
		// No later uncertainty may downgrade an already proven direct breach.
		// Before any other command the checkout and starting directory are
		// independent of all later writes, helpers and branching.
		if i == 0 && result == stageViolation {
			break
		}
	}
	if len(checkouts) == 0 {
		return stageResidual
	}
	if result != stageViolation {
		if len(writes) > 0 {
			for _, k := range checkouts {
				if !directGitCheckoutWithWrites(root, k.dir, k.verb, writes) {
					return stageResidual
				}
			}
		}
		pending := make(stageWrites, len(writes))
		for name, kind := range writes {
			pending[name] = kind
		}
		for _, e := range d.reading.Effects {
			switch e.Kind {
			case effects.KindExec:
				if e.Origin.Depth != 0 || e.Target.Type != effects.TargetProcess || e.TargetState != effects.TargetStateKnown {
					return stageResidual
				}
				// The generic file reader does not know every Git flag. The
				// operation reader above consumes every argument of every stage.
				// Only that exact uncertainty can be settled for the staging duty.
				if e.RoleState != effects.RoleStateKnown && !(e.Origin.Program == "git" && len(e.Reasons) == 1 && e.Reasons[0].Code == effects.ReasonUnknownFlag && e.Reasons[0].Scope == effects.ScopeRole) {
					return stageResidual
				}
			case effects.KindWrite, effects.KindAppend:
				if e.TargetState != effects.TargetStateKnown || e.RoleState != effects.RoleStateKnown || e.Target.Type != effects.TargetPath || e.Target.Subtree || pending[e.Target.Path] != e.Kind {
					return stageResidual
				}
				delete(pending, e.Target.Path)
			case effects.KindRead:
				if e.TargetState != effects.TargetStateKnown || e.RoleState != effects.RoleStateKnown {
					return stageResidual
				}
			default:
				return stageResidual
			}
		}
		if len(pending) != 0 {
			return stageResidual
		}
	}
	// Folders can add up to the whole tree. Files that are each named cannot
	// stage anything the command does not show.
	if result == stageClear && folders {
		if !leavesFilesOut(context.Background(), root, staged) {
			return stageResidual
		}
		c.facts = append(c.facts, catalystFact{"partial", func(ctx context.Context) string {
			if leavesFilesOut(ctx, root, staged) {
				return "partial"
			}
			return "changed"
		}})
	}
	meta := filepath.Join(root, ".git")
	identity, err := os.Lstat(meta)
	if err != nil || !identity.IsDir() {
		return stageResidual
	}
	seen := make(map[scopeTarget]bool, len(targets))
	for _, t := range targets {
		if !seen[t] {
			c.facts = append(c.facts, scopeFileFact(root, t))
			seen[t] = true
		}
	}
	for _, g := range checkouts {
		c.facts = append(c.facts, catalystFact{"direct", func(context.Context) string {
			if current, err := os.Lstat(meta); err == nil && os.SameFile(identity, current) && directGitCheckoutWithWrites(root, g.dir, g.verb, writes) {
				return "direct"
			}
			return "changed"
		}})
	}
	return result
}

// leavesFilesOut reports that the checkout has a file, tracked or new and not
// ignored, outside every named path. Git reads its index and the folders for
// this and runs no other program.
func leavesFilesOut(ctx context.Context, root string, named []string) bool {
	ctx, cancel := context.WithTimeout(ctx, gitRunTimeout)
	defer cancel()
	args := []string{"--no-optional-locks", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "."}
	for _, name := range named {
		args = append(args, ":(top,exclude,literal)"+name)
	}
	cmd := gitexec.CommandContext(ctx, args...)
	cmd.Dir = root
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return false
	}
	n, _ := io.ReadFull(out, make([]byte, 1)) // one name is enough
	cancel()
	_ = cmd.Wait()
	return n == 1
}
