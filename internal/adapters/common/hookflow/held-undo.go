package hookflow

import (
	"context"
	"crypto/sha1" //nolint:gosec // Git names its objects this way.
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

// overwritesUnsaved is the reason for a write over content that nothing keeps.
const overwritesUnsaved = "overwrites a file with no saved copy"

const (
	heldUndoTime = 2 * time.Second
	// heldFileMax bounds the file that is compared with Git's copy.
	heldFileMax = 32 << 20
)

// heldCannotBeUndone reports why a held action cannot be undone. An action
// whose effect is unclear counts as one that cannot, and known is then false.
func heldCannotBeUndone(ctx context.Context, in PerCallInput) (reason string, bad, known bool) {
	ctx, cancel := context.WithTimeout(ctx, heldUndoTime)
	defer cancel()
	home, _ := os.UserHomeDir()
	reason, bad, local := safety.IrreversibilityHeld(in.Tool, in.Input, in.Cwd, home)
	if bad {
		return reason, true, safety.LosesRecords(reason)
	}
	_, typed := safety.TypedShellText(in.Tool, in.Input)
	shell := typed || check.KindOf(in.Tool) == check.KindShell
	if !shell {
		if check.KindOf(in.Tool) == check.KindPowerShell {
			// A list of paths cannot establish that the script can be undone.
			return "the effects of the PowerShell command are not fully known", true, false
		}
		effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
		if check.KindOf(in.Tool) == check.KindOther && len(effect.Changes) == 0 && !slices.Contains(readingTools, in.Tool) {
			return "uses a tool whose effects are not known", true, false
		}
		if !plainHeldPatch(in.Tool, in.Input) {
			return "changes files that cannot be read from the action", true, false
		}
		if namesTwoPlaces(in.Input) {
			return "names more than one place", true, false
		}
		for _, c := range effect.Changes {
			if c.Path == "" || c.Op != check.OpRead && c.Coverage != constraints.CoverageFull {
				return "changes files that cannot be read from the action", true, false
			}
			local.Changes = append(local.Changes, check.FileChange{Path: c.Path, Op: c.Op})
			if c.OldPath != "" {
				// The move can write over a file and change the content.
				return "moves a file with an edit", true, false
			}
		}
	}
	for _, c := range local.Changes {
		if c.Op != check.OpRead && controlsPrograms(in.Scope.Checkout, in.Cwd, c.Path) {
			return "changes a file that can control other programs", true, false
		}
	}
	unread := shell && (typed || !plainShellCall(in, home))
	if local.Loss == "" && len(local.Changes) == 0 && !unread {
		return "", false, true
	}
	if snapshotTakenFor(in, home) {
		return "", false, true
	}
	for _, c := range local.Changes {
		switch c.Op {
		case check.OpRead:
			continue
		case check.OpRename:
			// The content of a moved file stays at its new name, which is
			// a change of its own. A file of Git or of the computer stops
			// its work when it moves.
			path := c.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(in.Cwd, path)
			}
			if insideCheckout(constraints.Canonical(in.Scope.Checkout), constraints.Canonical(path)) {
				continue
			}
			return "moves a file that is not part of the project", true, true
		case check.OpWrite, constraints.OpEdit:
			if previousContentKept(ctx, in.Scope.Checkout, in.Cwd, c.Path) {
				continue
			}
			return overwritesUnsaved, true, true
		}
		return "deletes files with no snapshot", true, true
	}
	// A known loss is named first, because an unknown step beside it says less.
	if local.Loss != "" {
		return local.Loss, true, false
	}
	if unread {
		return "is not written in a plain form", true, false
	}
	if writesTwice(local.Changes) {
		return "writes twice to the same place", true, false
	}
	if !shell && slices.ContainsFunc(catalystInputPaths(in.Input), parentStep.MatchString) {
		return "writes to a place that the action does not show", true, false
	}
	return "", false, true
}

// plainHeldPatch reports a patch that every reader splits into the same files: its
// headers start their lines, and it ends once, at its last line.
func plainHeldPatch(tool string, input json.RawMessage) bool {
	if !strings.Contains(strings.ToLower(tool), "patch") {
		return true
	}
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return false
	}
	for _, v := range fields {
		text, ok := v.(string)
		if !ok {
			return false
		}
		if !strings.Contains(text, "***") {
			continue
		}
		lines := strings.Split(strings.TrimSpace(text), "\n")
		for i, line := range lines {
			// Readers do not agree on which space may stand before a header.
			if at := strings.LastIndex(line, "***"); at > 0 || at == 0 && strings.HasPrefix(line, "*** End Patch") != (i == len(lines)-1) {
				return false
			}
		}
		if !strings.HasPrefix(lines[len(lines)-1], "*** End Patch") {
			return false
		}
	}
	return true
}

// namesTwoPlaces reports an input with two fields that name a file. Which one
// the tool uses is not known.
func namesTwoPlaces(input json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return false
	}
	n := 0
	for name := range fields {
		if name = strings.ToLower(name); strings.HasSuffix(name, "path") || strings.HasSuffix(name, "file") || name == "filename" {
			n++
		}
	}
	return n > 1
}

// readingTools are the tools outside the shared kinds that only read this
// computer's files.
var readingTools = []string{"read_file", "search", "glob", "grep"}

// writesTwice reports two writes at the same place. What the first one leaves
// there, such as a link, decides where the second one goes.
func writesTwice(changes []check.FileChange) bool {
	var written []string
	for _, c := range changes {
		if c.Op != check.OpWrite && c.Op != constraints.OpEdit {
			continue
		}
		p := strings.ToLower(filepath.Clean(c.Path))
		if slices.ContainsFunc(written, func(w string) bool {
			return w == p || strings.HasPrefix(p, w+string(filepath.Separator)) || strings.HasPrefix(w, p+string(filepath.Separator))
		}) {
			return true
		}
		written = append(written, p)
	}
	return false
}

// parentStep is a step to the folder above. After a link it does not lead to
// the folder that the text shows.
var parentStep = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])\.\.(?:$|[^A-Za-z0-9_.])`)

// plainHeldCommand is a command line that every shell reads in the same way:
// plain words and quoted text, joined by &&, ;, | or ||, and output to a file.
// zsh can read ^ and a ~ inside a word as a pattern, and can run $(...) even
// from single quotes. A word is quoted as a whole or not at all, so its text
// is what the shell uses.
var plainHeldCommand = func() *regexp.Regexp {
	word := `(?:(?:~/)?[A-Za-z0-9_./:=,@%+-]+|'[ -#%&(-_a-~]*'|"[ #%-\[\]-_a-~]*")`
	redirect := `(?:[12]?>>?[ ]*` + word + `|2>&1)`
	call := word + `(?:[ ]+(?:` + word + `|` + redirect + `))*`
	return regexp.MustCompile(`^[ ]*` + call + `(?:[ ]*(?:&&|\|\||;|\|)[ ]*` + call + `)*[ ]*;?[ ]*$`)
}()

// plainShellFields are the inputs of a shell tool that do not change what
// runs or where.
var plainShellFields = []string{"command", "cmd", "description", "timeout", "timeout_ms", "run_in_background", "yield_time_ms", "max_output_tokens", "justification", "workdir"}

// plainShellCall reports a shell call whose text shows where it runs and what
// it writes. Another field, such as one that turns the sandbox off, can
// change both.
func plainShellCall(in PerCallInput, home string) bool {
	var fields map[string]json.RawMessage
	text, ok := shellcmd.FromToolInput(in.Input)
	if !ok || !unambiguousToolInput(in.Input) || json.Unmarshal(in.Input, &fields) != nil {
		return false
	}
	for name := range fields {
		if !slices.Contains(plainShellFields, name) {
			return false
		}
	}
	if fields["cmd"] != nil && fields["command"] != nil {
		return false
	}
	if dir, ok := constraints.ShellRunDir(in.Tool, in.Input, in.Cwd); !ok || filepath.Clean(dir) != filepath.Clean(in.Cwd) {
		return false
	}
	if !plainHeldCommand.MatchString(text) || parentStep.MatchString(text) {
		return false
	}
	parsed := shellcmd.Parse(text, in.Cwd, home)
	if len(parsed.Assigned) > 0 {
		return false // zsh calculates the value of some variables
	}
	calls := parsed.Calls
	for i, c := range calls {
		// A script inside the command has no place of its own in the text, and
		// its quotes hide what a plain form would show.
		if c.DirectNameEnd == 0 || shellcmd.RunsText(c) || !plainBuiltin(c) {
			return false
		}
		// Git works on the project of its folder, and names no file.
		if checkout, dir := constraints.Canonical(in.Scope.Checkout), constraints.Canonical(c.Cwd); c.Name == "git" && dir != checkout && !insideCheckout(checkout, dir) {
			return false
		}
		// These report no change, because they leave the content of a file.
		if slices.Contains([]string{"mkdir", "touch", "mktemp"}, c.Name) && slices.ContainsFunc(c.Argv[1:], func(a string) bool {
			if !filepath.IsAbs(a) {
				a = filepath.Join(c.Cwd, a)
			}
			if info, err := os.Lstat(a); err == nil && info.Mode()&fs.ModeSymlink != 0 {
				return true
			}
			return controlsPrograms(in.Scope.Checkout, c.Cwd, a) || !insideCheckout(constraints.Canonical(in.Scope.Checkout), constraints.Canonical(a))
		}) {
			return false
		}
		if !slices.Contains([]string{"cd", "chdir", "pushd", "popd"}, c.Name) {
			continue
		}
		// Only a first step to a folder that exists leads where it says. A
		// relative one can be looked up in other folders (CDPATH).
		if i > 0 || c.Name != "cd" || len(c.Argv) != 2 || !filepath.IsAbs(c.Argv[1]) || !opensFolder.MatchString(text) {
			return false
		}
		if info, err := os.Stat(c.Argv[1]); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// instructionFiles tell an agent how to work.
var instructionFiles = []string{"claude.md", "claude.local.md", "agents.md", "agents.override.md", "gemini.md"}

// controlsPrograms reports a hidden file of the project or a file with
// instructions for an agent, in any spelling. A saved copy does not undo what
// a program does after it reads the change.
func controlsPrograms(checkout, cwd, path string) bool {
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	for _, p := range []string{filepath.Clean(path), constraints.Canonical(path)} {
		if slices.Contains(instructionFiles, strings.ToLower(filepath.Base(p))) {
			return true
		}
		for _, root := range []string{filepath.Clean(checkout), constraints.Canonical(checkout)} {
			rel, err := filepath.Rel(root, p)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}
			for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
				if len(part) > 1 && part[0] == '.' {
					return true
				}
			}
		}
	}
	return false
}

// plainBuiltin reports a call that is not a command of the shell itself, or
// one whose arguments the shell only prints. zsh calculates a number argument
// of the others, and a calculation can run a command, even in single quotes.
func plainBuiltin(c shellcmd.Call) bool {
	switch {
	case c.Name == "printf":
		return len(c.Argv) > 1 && printsText.MatchString(c.Argv[1])
	case slices.Contains([]string{"exit", "return", "break", "continue"}, c.Name):
		return len(c.Argv) == 1 || len(c.Argv) == 2 && allDigits.MatchString(c.Argv[1])
	}
	return !slices.Contains(shellBuiltins, c.Name)
}

var (
	printsText = regexp.MustCompile(`^(?:[^%-]|%%|%s)(?:[^%]|%%|%s)*$`)
	allDigits  = regexp.MustCompile(`^[0-9]{1,3}$`)
	// shellBuiltins are the commands of zsh and Bash that do more than print
	// their arguments or change the folder.
	shellBuiltins = strings.Fields("test [ [[ alias autoload bg bind bindkey builtin caller command compgen complete compopt declare dirs disable disown emulate enable eval exec export fc " +
		"fg float functions getln getopts hash history integer jobs kill let limit local log logout mapfile noglob print pushln read readarray readonly rehash sched set setopt shift shopt " +
		"source stat suspend times trap ttyctl type typeset ulimit umask unalias unfunction unhash unlimit unset unsetopt vared wait whence where which zcompile zformat zle zmodload zparseopts zstyle")
)

// opensFolder is a command that starts with a change of folder for all that
// follows.
var opensFolder = regexp.MustCompile(`^ *cd +(?:'[^']*'|"[^"]*"|[^ ;&|'"]+) *(?:&&|;)`)

func heldToolHints(in PerCallInput) safety.HintLookup {
	return func(server, tool string) (inventory.Hints, bool) {
		facts := mcpFacts(in.Scope.Provider, in.Cwd, in.Scope.Checkout)
		if facts == nil {
			return inventory.Hints{}, false
		}
		t := facts(server, tool)
		return inventory.Hints{ReadOnlyKnown: t.ReadOnlyKnown, ReadOnly: t.ReadOnly, Destructive: t.Destructive, OpenWorld: t.OpenWorld}, t.Annotated
	}
}

// snapshotTakenFor reports a snapshot that was saved for this very call, in
// every work tree in which the call throws work away. DiscardTargets already
// refuses a call that does anything else that a snapshot does not hold.
func snapshotTakenFor(in PerCallInput, userHome string) bool {
	targets, ok := snapshot.DiscardTargets(check.Input{Kind: check.KindOf(in.Tool), Tool: in.Tool, Input: in.Input, Cwd: in.Cwd, Home: userHome})
	if !ok || len(targets) == 0 || in.ToolUseID == "" {
		return false
	}
	home, err := devconfig.Home()
	if err != nil {
		return false
	}
	saved, err := snapshot.List(home)
	if err != nil {
		return false
	}
	for _, target := range targets {
		top := workTreeOf(target.Dir)
		found := false
		for _, s := range saved {
			found = found || top != "" && s.ToolUseID == in.ToolUseID && constraints.Canonical(s.Repo) == top
		}
		if !found {
			return false
		}
	}
	return true
}

// workTreeOf is the nearest folder at or above dir that holds a .git entry.
func workTreeOf(dir string) string {
	for dir = constraints.Canonical(dir); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// previousContentKept reports a write that can be undone: the file is new in
// the checkout, or Git holds exactly the content that it has now.
func previousContentKept(ctx context.Context, checkout, cwd, path string) bool {
	if !filepath.IsAbs(path) {
		if !filepath.IsAbs(cwd) {
			return false
		}
		path = filepath.Join(cwd, path)
	}
	info, err := os.Lstat(path)
	switch {
	case err != nil && !os.IsNotExist(err):
		return false
	case err == nil && !info.Mode().IsRegular():
		// A folder does not name the file, and a link names another one.
		return false
	}
	canonical := constraints.Canonical(path)
	// A file of another project is not part of this task.
	if !insideCheckout(constraints.Canonical(checkout), canonical) {
		return false
	}
	if err != nil {
		return true
	}
	return gitHolds(ctx, canonical, info)
}

// insideCheckout leaves out Git's own folder and a folder of Git hooks: a
// file there changes what Git runs or keeps.
func insideCheckout(checkout, path string) bool {
	rel, err := filepath.Rel(checkout, path)
	if checkout == "" || !filepath.IsAbs(checkout) || err != nil || !filepath.IsLocal(rel) || rel == "." {
		return false
	}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if slices.Contains([]string{".git", ".githooks", ".husky"}, strings.ToLower(part)) {
			return false
		}
	}
	return true
}

// gitHolds compares the file's bytes with the object that the index names.
// It runs no filter, hook or monitor that the repository configures.
func gitHolds(ctx context.Context, path string, info fs.FileInfo) bool {
	if info.Size() > heldFileMax {
		return false
	}
	cmd := gitexec.CommandContext(ctx, "--no-optional-locks", "--literal-pathspecs", "ls-files", "--stage", "-z", "--", filepath.Base(path))
	cmd.Dir = filepath.Dir(path)
	cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool { return strings.HasPrefix(strings.ToUpper(kv), "GIT_") })
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	entry, rest, _ := strings.Cut(string(out), "\x00")
	fields := strings.Fields(entry)
	if rest != "" || len(fields) < 4 || !strings.HasPrefix(fields[0], "100") || fields[2] != "0" {
		return false
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) > heldFileMax {
		return false
	}
	object := append(fmt.Appendf(nil, "blob %d\x00", len(content)), content...)
	var sum []byte
	switch len(fields[1]) {
	case 2 * sha1.Size:
		s := sha1.Sum(object) //nolint:gosec
		sum = s[:]
	case 2 * sha256.Size:
		s := sha256.Sum256(object)
		sum = s[:]
	}
	return len(sum) > 0 && hex.EncodeToString(sum) == fields[1]
}
