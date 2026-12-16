package shellcmd

import "strings"

// OptionCommand is a command a git option makes git run: `git rebase --exec
// <cmd>`, `git filter-branch --tree-filter <cmd>`, `git fetch --upload-pack
// <cmd>`, `git bisect run <cmd>...`.
type OptionCommand struct {
	// Option names the option as it was spelled ("--exec", "bisect run").
	Option string
	// Script is the command line to read with Parse.
	Script string
	// Readable is false when the command is not literal.
	Readable bool
}

// gitCommandOptions are the options, per subcommand, whose value is a command
// line git runs. short is the one-letter spelling, if there is one.
var gitCommandOptions = map[string]struct {
	long  []string
	short byte
}{
	"rebase":        {long: []string{"exec"}, short: 'x'},
	"difftool":      {long: []string{"extcmd"}, short: 'x'},
	"filter-branch": {long: []string{"env-filter", "tree-filter", "index-filter", "parent-filter", "msg-filter", "commit-filter", "tag-name-filter"}},
	"fetch":         {long: []string{"upload-pack"}},
	"pull":          {long: []string{"upload-pack"}},
	"clone":         {long: []string{"upload-pack"}, short: 'u'},
	"push":          {long: []string{"receive-pack", "exec"}},
	"ls-remote":     {long: []string{"upload-pack", "exec"}},
	"archive":       {long: []string{"exec"}},
}

// GitOptionCommands lists the commands a git call's options run. A call that
// is not git, or whose subcommand is not literal, has none.
func GitOptionCommands(c Call) []OptionCommand {
	if c.Name != "git" || len(c.Operands) == 0 || !c.OperandLiteral(0) {
		return nil
	}
	sub := c.Operands[0]
	from := c.opIdx[0] + 1
	if sub == "bisect" {
		return bisectRun(c)
	}
	if sub == "grep" {
		return gitOptionValues(c, from, []string{"open-files-in-pager"}, 'O', true)
	}
	spec, ok := gitCommandOptions[sub]
	if !ok {
		return nil
	}
	return gitOptionValues(c, from, spec.long, spec.short, false)
}

// gitOptionValues reads Argv[from:] for the long options and the short letter
// that take a command. A value is the next word, or attached (--exec=cmd,
// -xcmd); with optional it can only be attached. Reading stops at --.
func gitOptionValues(c Call, from int, long []string, short byte, optional bool) []OptionCommand {
	var out []OptionCommand
	for i := from; i < len(c.Argv); i++ {
		w := c.Argv[i]
		if w == "--" && !c.nonLit[i] {
			break
		}
		var val string
		valIdx, hasVal := -1, false
		switch {
		case strings.HasPrefix(w, "--"):
			name, v, attached := strings.Cut(w[2:], "=")
			// git takes a unique prefix of a long option (--exe is --exec).
			if name = optionPrefix(long, name); name == "" {
				continue
			}
			if attached {
				val, valIdx, hasVal = v, i, true
			} else if !optional {
				valIdx = i + 1
			} else {
				continue
			}
			w = "--" + name
		case short != 0 && len(w) >= 2 && w[0] == '-' && (w[1] == short || (w[len(w)-1] == short && !optional && onlyLetters(w[1:len(w)-1]))):
			if w[1] == short && len(w) > 2 {
				val, valIdx, hasVal = w[2:], i, true
			} else if !optional {
				valIdx = i + 1
			} else {
				continue
			}
			w = "-" + string(short)
		default:
			continue
		}
		if hasVal {
			out = append(out, OptionCommand{Option: w, Script: val, Readable: !c.nonLit[i]})
			continue
		}
		if valIdx >= len(c.Argv) {
			continue
		}
		out = append(out, OptionCommand{Option: w, Script: c.Argv[valIdx], Readable: !c.nonLit[valIdx]})
		i = valIdx
	}
	return out
}

// optionPrefix is the one name of long that name spells exactly or as a
// unique prefix, as git's option parser reads an abbreviation; "" when
// none or more than one.
func optionPrefix(long []string, name string) string {
	canon, _ := newTable("", strings.Join(long, " "), "").withAbbrev().longName(name)
	return canon
}

func onlyLetters(s string) bool {
	for i := 0; i < len(s); i++ {
		if !(s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
			return false
		}
	}
	return true
}

// bisectRun is `git bisect run <command> [args...]`: git runs the command
// with its arguments.
func bisectRun(c Call) []OptionCommand {
	if len(c.Operands) < 2 || c.Operands[1] != "run" || !c.OperandLiteral(1) {
		return nil
	}
	from := c.opIdx[1] + 1
	if from >= len(c.Argv) {
		return nil
	}
	script, ok := c.argvScript(from, len(c.Argv))
	return []OptionCommand{{Option: "bisect run", Script: script, Readable: ok}}
}
