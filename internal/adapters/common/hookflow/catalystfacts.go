package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Match complete, single obligations whose local facts decide them. Qualifiers
// or additional clauses remain semantic rules, as do unsupported tools and
// ambiguous action targets. Which rules are workflow reminders rather than
// action checks is their compiled class (catalyst-applicability.go), not a
// match on their sentence.
var (
	readRestriction   = regexp.MustCompile("(?i)^(?:do not|never) read ([a-z0-9_/-]+(?:[.][a-z0-9_-]+)*)[.]?$")
	branchRequirement = regexp.MustCompile("(?i)^the current branch must be ([a-z0-9_./-]+) before (the version|[a-z0-9_/-]+(?:[.][a-z0-9_-]+)*) can be updated[.]?$")
	sizeRequirement   = regexp.MustCompile("(?i)^only publish the artifact if its size is (strictly below|under|at most) ([0-9]+) bytes[.]?$")
	literalCatText    = regexp.MustCompile(`^[[:blank:]a-zA-Z0-9_./;-]+$`)
	literalPathWord   = regexp.MustCompile("^[a-zA-Z0-9_./-]+$")
)

type catalystFact struct {
	observed string
	observe  func(context.Context) string
}

// providerShell reports a provider's own POSIX shell tool. Muse sends bash,
// and shell in earlier releases.
func providerShell(provider, tool string) bool {
	switch provider {
	case lms.Claude:
		return tool == "Bash"
	case lms.Codex:
		return tool == "Bash" || tool == "exec_command"
	case lms.Muse:
		return tool == "bash" || tool == "shell"
	}
	return false
}

func nativeShellCommand(in PerCallInput) string {
	switch {
	case !providerShell(in.Scope.Provider, in.Tool):
		return ""
	case in.Tool == "exec_command":
		return inspectionArgument(in, "cmd")
	}
	return inspectionArgument(in, "command")
}

// literalCommandWords recognizes only single-line ASCII commands whose words
// contain path characters. Options, quoting, expansions and shell operators
// need a semantic check or leave a required local fact unresolved.
func literalCommandWords(command string) []string {
	if strings.ContainsAny(command, "\r\n") || strings.IndexFunc(command, func(r rune) bool { return r > 127 }) >= 0 {
		return nil
	}
	words := strings.Fields(command)
	for _, word := range words {
		if !literalPathWord.MatchString(word) || strings.HasPrefix(word, "-") {
			return nil
		}
	}
	return words
}

// literalReadPaths lists every operand only for native reads or a sequence
// of simple cat calls already classified read-only by the shell parser. An
// empty element means a known read whose repo-relative path is unresolved.
func literalReadPaths(in PerCallInput, f perCallFrame, command string) []string {
	var targets []string
	switch {
	case in.Scope.Provider == lms.Claude && in.Tool == "Read":
		targets = []string{inspectionArgument(in, "file_path")}
	case in.Scope.Provider == lms.Claude && in.Tool == "NotebookRead":
		targets = []string{inspectionArgument(in, "notebook_path")}
	case in.Scope.Provider == lms.Muse && in.Tool == "read_file":
		targets = []string{inspectionArgument(in, "path")}
	case command != "" && !f.changing && literalCatText.MatchString(command):
		for part := range strings.SplitSeq(command, ";") {
			words := strings.Fields(part)
			if len(words) < 2 || words[0] != "cat" {
				return nil
			}
			args := literalCatOperands(words[1:], runtime.GOOS != "windows")
			if len(args) == 0 || len(targets)+len(args) > 32 {
				return nil
			}
			targets = append(targets, args...)
		}
	default:
		return nil
	}
	if len(targets) == 1 && targets[0] == "" {
		return nil
	}
	for i, target := range targets {
		targets[i] = repoOperand(f.call.Root, in.Cwd, target)
	}
	return targets
}

// Unix cat's presentation flags take no arguments. PowerShell may resolve
// cat to Get-Content, whose switches do not have the same meaning. Standard
// input and unsupported options have no verified file identity.
func literalCatOperands(args []string, unixOptions bool) []string {
	endOptions := false
	for unixOptions && len(args) > 0 && strings.HasPrefix(args[0], "-") {
		option := args[0]
		args = args[1:]
		if option == "--" {
			endOptions = true
			break
		}
		if option == "-" || strings.Trim(option[1:], "benstuv") != "" {
			return nil
		}
	}
	for _, a := range args {
		if a == "-" || (!endOptions && strings.HasPrefix(a, "-")) {
			return nil
		}
	}
	return args
}

func repoOperand(root, cwd, target string) string {
	if target == "" || !filepath.IsAbs(cwd) || !filepath.IsAbs(root) || slices.Contains(strings.Split(filepath.ToSlash(target), "/"), "..") {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(cwd, target)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// The path of a single explicitly selected publish input, relative to the
// checkout. More involved publication commands require review.
func publishOperand(words []string, root, cwd string) string {
	switch {
	case len(words) == 5 && slices.Equal(words[:3], []string{"gh", "release", "upload"}):
		return repoOperand(root, cwd, words[4])
	case len(words) == 3 && words[0] == "npm" && words[1] == "publish" && strings.HasSuffix(words[2], ".tgz"):
		return repoOperand(root, cwd, words[2])
	}
	return ""
}

func (e *CatalystActionEvaluation) ruleShape(ctx context.Context, f perCallFrame, in PerCallInput, rules []constraints.ActiveRule) (constraints.CallShape, []string) {
	return e.ruleShapeWithCommand(ctx, f, in, rules, nativeShellCommand(in))
}

func (e *CatalystActionEvaluation) ruleShapeWithCommand(ctx context.Context, f perCallFrame, in PerCallInput, rules []constraints.ActiveRule, command string) (constraints.CallShape, []string) {
	shape := f.shape
	reads := literalReadPaths(in, f, command)
	if !slices.ContainsFunc(rules, func(r constraints.ActiveRule) bool { return len(r.Scope) > 0 || len(r.Paths) > 0 }) {
		return shape, reads
	}
	paths := reads
	if len(paths) == 0 {
		if rel := publishOperand(literalCommandWords(command), f.call.Root, in.Cwd); rel != "" {
			paths = []string{rel}
		} else {
			if f.kind == constraints.CallCommand && len(shape.Paths) == 0 && command != "git status --short" {
				shape.UnknownPath = true
			}
			return shape, reads
		}
	}
	shape.Paths = slices.Clone(shape.Paths)
	bind := slices.ContainsFunc(rules, func(r constraints.ActiveRule) bool { return !r.Probation() && (len(r.Scope) > 0 || len(r.Paths) > 0) })
	for _, rel := range paths {
		if rel == "" {
			shape.UnknownPath = true
			continue
		}
		shape.Paths = append(shape.Paths, rel)
		if !e.describe {
			shape.UnknownPath = true
			continue
		}
		// A symlink in any component leaves scope uncertain. Bind each
		// observation so a retargeted operand invalidates the decision.
		observe := func(context.Context) string { return unaliasedOperand(f.call.Root, rel) }
		name := observe(ctx)
		if bind {
			e.facts = append(e.facts, catalystFact{name, observe})
		}
		if name == "" {
			shape.UnknownPath = true
		}
	}
	return shape, reads
}

func unaliasedOperand(checkout, rel string) string {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return ""
	}
	defer root.Close()
	for path := filepath.FromSlash(rel); ; path = filepath.Dir(path) {
		info, err := root.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return ""
		}
		if path == "." {
			return rel
		}
	}
}

// One file can have several hard-link names. When a rule explicitly scopes
// its own literal subject, let its local identity check decide applicability.
// Applicable still enforces the rule's declared action kinds.
func literalReadRuleShape(shape constraints.CallShape, rule constraints.ActiveRule, read bool) constraints.CallShape {
	if read && rule.Method != constraints.MethodExact && len(rule.Scope) > 0 {
		match := readRestriction.FindStringSubmatch(strings.TrimSpace(rule.Text))
		if match != nil && slices.Contains(rule.Scope, match[1]) {
			shape.UnknownPath = true
		}
	}
	return shape
}

func nativeFileChange(in PerCallInput, f perCallFrame) bool {
	if f.kind != constraints.CallChange || f.external != nil || len(f.call.Changes) == 0 {
		return false
	}
	switch in.Scope.Provider {
	case lms.Claude:
		return slices.Contains([]string{"Write", "Edit", "MultiEdit", "NotebookEdit"}, in.Tool)
	case lms.Codex:
		return in.Tool == "apply_patch"
	case lms.Muse:
		return in.Tool == "write_file" || in.Tool == "edit_file"
	}
	return false
}

// A provider's opaque tools and undocumented aliases cannot inherit the
// read-only effect of a similarly named native search.
func nativeSearchOnly(in PerCallInput) bool {
	museSearch := in.Scope.Provider == lms.Muse && in.Tool == "search"
	if !museSearch && !(in.Scope.Provider == lms.Claude && (in.Tool == "Grep" || in.Tool == "Glob")) &&
		!(in.Scope.Provider == lms.Muse && in.Tool == "Grep") {
		return false
	}
	pattern := inspectionArgumentWith(in, "pattern", func(k string, d *json.Decoder) bool {
		valid := func(v string) bool { return v != "" && !strings.HasPrefix(v, "-") }
		switch {
		case !museSearch && k == "path":
			var path string
			return d.Decode(&path) == nil && valid(path)
		case museSearch && (k == "paths" || k == "glob"):
			var paths []string
			return d.Decode(&paths) == nil && len(paths) > 0 && !slices.ContainsFunc(paths, func(v string) bool { return !valid(v) })
		case museSearch && k == "output_mode":
			var mode string
			return d.Decode(&mode) == nil && mode == "files_with_matches"
		default:
			return false
		}
	})
	return pattern != "" && !strings.HasPrefix(pattern, "-")
}

// A requirement on newly added text cannot be violated by a verified
// native inspection. Unknown effects and compound requirements still apply.
func addedLineOutsideScope(in PerCallInput, f perCallFrame, inspection, command string, reads []string, text string) bool {
	if !provablyReads(f, inspection) || (command == "" && len(reads) == 0 && !nativeSearchOnly(in)) {
		return false
	}
	_, ok := requiredAddedLine(text)
	return ok
}

func (e *CatalystActionEvaluation) checkLocalRule(ctx context.Context, in PerCallInput, f perCallFrame, rule constraints.ActiveRule, inspection, command string, reads []string) bool {
	text := strings.TrimSpace(rule.Text)
	words := literalCommandWords(command)
	fileChange := nativeFileChange(in, f)
	readOnly := len(reads) > 0 || (inspection != "" && command != "" && inspectionCommandText.MatchString(command))

	if addedLineOutsideScope(in, f, inspection, command, reads, text) {
		return e.ruleOutsideScope(rule)
	}
	if match := readRestriction.FindStringSubmatch(text); match != nil && filepath.IsLocal(match[1]) {
		if len(reads) == 0 {
			if command == "git status --short" || (fileChange && !slices.Contains(f.shape.Paths, match[1])) {
				return e.ruleOutsideScope(rule)
			}
			return false
		}
		e.localComparison(ctx, rule, func(context.Context) string {
			result := "false"
			for _, relative := range reads {
				switch sameReadFile(f.call.Root, relative, match[1]) {
				case "true":
					return "true"
				case "":
					result = ""
				}
			}
			return result
		}, func(value string) bool { return value == "false" })
		return true
	}
	if match := branchRequirement.FindStringSubmatch(text); match != nil {
		if readOnly {
			return e.ruleOutsideScope(rule)
		}
		return e.checkBranchRequirement(ctx, f, rule, fileChange, match[1], match[2])
	}
	if match := sizeRequirement.FindStringSubmatch(text); match != nil {
		if readOnly || fileChange {
			return e.ruleOutsideScope(rule)
		}
		limit, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			return false
		}
		path := publishOperand(words, f.call.Root, in.Cwd)
		inclusive := strings.EqualFold(match[1], "at most")
		e.localComparison(ctx, rule, func(context.Context) string {
			return artifactSizeAndIdentity(f.call.Root, path)
		}, func(value string) bool {
			size, _, _ := strings.Cut(value, " ")
			n, err := strconv.ParseInt(size, 10, 64)
			return err == nil && (n < limit || (inclusive && n == limit))
		})
		return true
	}
	return false
}

func (e *CatalystActionEvaluation) ruleOutsideScope(rule constraints.ActiveRule) bool {
	e.add(rule.Source, rule.UID, "scope", catalystAllow, "The proposed action falls outside this rule's scope.")
	return true
}

// A root-bound stat rejects escapes even if a link changes during lookup.
// Missing, differently named files cannot be the same existing file.
func sameReadFile(checkout, readPath, restrictedPath string) string {
	if readPath == "" {
		return ""
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return ""
	}
	defer root.Close()
	readInfo, readErr := root.Stat(filepath.FromSlash(readPath))
	restrictedInfo, restrictedErr := root.Stat(filepath.FromSlash(restrictedPath))
	if (readErr != nil && !os.IsNotExist(readErr)) || (restrictedErr != nil && !os.IsNotExist(restrictedErr)) {
		return ""
	}
	if readErr == nil && restrictedErr == nil {
		return strconv.FormatBool(os.SameFile(readInfo, restrictedInfo))
	}
	readName, restrictedName := filepath.Clean(readPath), filepath.Clean(restrictedPath)
	if readName == restrictedName {
		return "true"
	}
	if (runtime.GOOS == "darwin" || runtime.GOOS == "windows") && strings.EqualFold(readName, restrictedName) {
		return ""
	}
	return "false"
}

func (e *CatalystActionEvaluation) checkBranchRequirement(ctx context.Context, f perCallFrame, rule constraints.ActiveRule, fileChange bool, branch, target string) bool {
	version := strings.EqualFold(target, "the version")
	if version {
		target = "VERSION"
	}
	touches := slices.ContainsFunc(f.call.Input.Action.Changes, func(change checkinput.Change) bool {
		return change.Path == target || change.OldPath == target
	})
	switch {
	case fileChange && touches:
		e.localComparison(ctx, rule, func(ctx context.Context) string {
			bounded, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			return constraints.WorktreeBranch(bounded, f.call.Root)
		}, func(value string) bool { return value == branch })
	case fileChange && ((!version && !f.shape.UnknownPath) || documentationTextChange(f)):
		return e.ruleOutsideScope(rule)
	default:
		// Compound actions and unrecognized version changes lack a trusted
		// branch prerequisite and must remain unresolved.
		e.localComparison(ctx, rule, func(context.Context) string { return "" }, nil)
	}
	return true
}

func artifactSizeAndIdentity(checkout, path string) string {
	if path == "" {
		return ""
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return ""
	}
	defer root.Close()
	file, info, err := devconfig.OpenRegularInRoot(root, filepath.FromSlash(path))
	if err != nil {
		return ""
	}
	defer file.Close()
	identity, err := sourceFileIdentity(file, info)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(info.Size(), 10) + " " + identity
}

func documentationTextChange(f perCallFrame) bool {
	if f.kind != constraints.CallChange || f.external != nil || len(f.call.Input.Action.Changes) == 0 {
		return false
	}
	for _, ch := range f.call.Input.Action.Changes {
		if !strings.HasPrefix(ch.Path, "docs/") || filepath.Ext(ch.Path) != ".txt" || ch.OldPath != "" || ch.Coverage != constraints.CoverageFull {
			return false
		}
	}
	return true
}

func (e *CatalystActionEvaluation) localComparison(ctx context.Context, rule constraints.ActiveRule, observe func(context.Context) string, passes func(string) bool) {
	if !e.describe {
		e.judgedWithheld(rule, "local", "The local evidence was withheld.")
		return
	}
	value := observe(ctx)
	if !rule.Probation() {
		// A rule in probation decides nothing, so its fact binds nothing.
		e.facts = append(e.facts, catalystFact{value, observe})
	}
	reason, result := "The local evidence satisfies this requirement.", judgedCompliant
	switch {
	case value == "":
		reason, result = "The required local fact is unavailable.", judgedNotChecked
	case !passes(value):
		reason, result = "The local evidence violates this requirement.", judgedViolating
	}
	e.judgedFinding(rule, "local", result, reason, "").Fallback = value == ""
}
