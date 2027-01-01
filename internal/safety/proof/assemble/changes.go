package assemble

import (
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

// changeKinds are the operations that change a path.
var changeKinds = []effects.Kind{effects.KindWrite, effects.KindAppend, effects.KindDelete, effects.KindLink, effects.KindPermissionChange}

// PowerShell can resolve these names to a cmdlet or to a program with other
// options, so the reader can leave their operands open.
var (
	copyPrograms    = []string{"cp", "copy", "cpi", "copy-item"}
	contentPrograms = []string{"sc", "ac", "set-content", "add-content", "out-file", "tee", "tee-object"}
	otherPrograms   = []string{"rm", "mv", "rmdir", "rd", "del", "erase", "ri", "mi", "move", "ren", "rni", "ln", "clc", "ni",
		"remove-item", "move-item", "rename-item", "clear-content", "new-item", "set-item"}
	changePrograms = slices.Concat(copyPrograms, contentPrograms, otherPrograms)
)

// changeMethods are the .NET file methods that change files, with the
// arguments that name them. The reader does not follow a method call.
var changeMethods = map[string][]int{"write": {0}, "append": {0}, "delete": {0}, "create": {0}, "move": {0, 1}, "replace": {0, 1}, "copy": {1}}

// itemMethods change the file that the object before them stands for.
var itemMethods = []string{".delete(", ".moveto("}

func changesItem(statement string) bool {
	code := strings.ToLower(blankQuotes(statement))
	return slices.ContainsFunc(itemMethods, func(m string) bool { return strings.Contains(code, m) })
}

// maxVariableText bounds a followed variable, which can hold copies of others.
const maxVariableText = 4096

// ChangedPaths lists the paths that a PowerShell call writes, removes, links
// or changes the mode of. It reads the command only, and never a file. unread
// holds the text of each destination that is only known when the command runs.
func ChangedPaths(c Call) (paths, unread []string) {
	found, unread, _ := PathChanges(c)
	for _, e := range found {
		paths = append(paths, e.Target.Path)
	}
	return paths, unread
}

// PathChanges keeps the operation and the reader's certainty for each
// resolved PowerShell destination. An incomplete parse may recover paths
// from a fragment. Those paths are only possible targets.
func PathChanges(c Call) (paths []effects.Effect, unread []string, incomplete bool) {
	paths, open, incomplete := changes(c)
	statements := splitShell(c.Command, ";\n")
	if !open && !strings.Contains(c.Command, "]::") && !changesItem(c.Command) {
		return paths, nil, incomplete
	}
	vars := map[string]string{}
	for _, original := range statements {
		s := expandVars(original, vars)
		if name, value, ok := assignment(s); ok && len(value) <= maxVariableText {
			vars[name] = value
		}
		unread = append(unread, methodTargets(s)...)
		if changesItem(s) {
			unread = append(unread, s)
		}
		c.Command = s
		found, open, partial := changes(c)
		if s != original {
			paths = append(paths, found...)
			incomplete = incomplete || partial
		}
		if open {
			unread = append(unread, destinations(c, s)...)
		}
	}
	return paths, unread, incomplete
}

// An open operand can resolve after variable expansion. A structural gap
// remains a gap even if the parser recovered a literal file name.
func changes(c Call) (paths []effects.Effect, open, incomplete bool) {
	call, opts := normalize(c)
	result := effects.Extract(call, opts)
	for _, reason := range result.Unknowns {
		switch reason.Code {
		case effects.ReasonInvalidSyntax, effects.ReasonUnparsedConstruct, effects.ReasonLimit, effects.ReasonNestingLimit, effects.ReasonParserFailure:
			incomplete = true
		}
	}
	found := result.Effects
	read := make(map[int]bool)
	for _, e := range found {
		if e.Target.Type != effects.TargetPath || !slices.Contains(changeKinds, e.Kind) {
			continue
		}
		read[e.Origin.Command] = true
		if e.Target.Path == "" {
			open = true
			continue
		}
		paths = append(paths, e)
	}
	for _, e := range found {
		if e.Kind == effects.KindExec && !read[e.Origin.Command] && slices.Contains(changePrograms, strings.ToLower(e.Origin.Program)) {
			open = true
		}
	}
	return paths, open, incomplete
}

// destinations is the text that names what one statement changes: the
// operands of each command that changes files. A command that names none takes
// them from its pipeline, so the whole statement stands for them.
func destinations(c Call, statement string) []string {
	var out []string
	for _, segment := range splitShell(statement, "|") {
		words := splitShell(segment, " \t\r")
		if len(words) > 0 && words[0] == "&" {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		program := strings.ToLower(strings.Trim(words[0], `"'`))
		program = strings.TrimSuffix(program[strings.LastIndexAny(program, `\/`)+1:], ".exe")
		if !slices.Contains(changePrograms, program) {
			c.Command = segment
			if _, open, _ := changes(c); !open {
				continue
			}
			if at := strings.LastIndex(segment, ">"); at >= 0 && !strings.ContainsAny(segment, "{(") {
				out = append(out, segment[at+1:])
				continue
			}
			return []string{statement}
		}
		operands := operandsOf(program, words[1:])
		if len(operands) == 0 {
			return []string{statement}
		}
		out = append(out, operands...)
	}
	return out
}

// operandsOf is the words of a file command that name what it changes. The
// source of a copy and the content of a write are not among them.
func operandsOf(program string, words []string) []string {
	var named, plain, redirects []string
	source := false
	for i := 0; i < len(words); i++ {
		w := strings.ToLower(words[i])
		next := ""
		if i+1 < len(words) {
			next = words[i+1]
		}
		switch {
		case strings.Contains(w, ">") && !strings.ContainsAny(w[:1], `"'(`):
			_, target, _ := strings.Cut(words[i], ">")
			if target = strings.TrimLeft(target, ">"); target == "" {
				target, i = next, i+1
			}
			redirects = append(redirects, target)
		case slices.Contains([]string{"-value", "-inputobject", "-encoding", "-itemtype", "-type", "-filter", "-include", "-exclude", "-erroraction"}, w):
			i++
		case slices.Contains([]string{"-path", "-literalpath"}, w) && slices.Contains(copyPrograms, program):
			source, i = true, i+1
		case slices.Contains([]string{"-path", "-literalpath", "-filepath", "-destination", "-target", "-newname", "-name"}, w):
			named, i = append(named, next), i+1
		case !strings.HasPrefix(w, "-"):
			plain = append(plain, words[i])
		}
	}
	switch {
	case slices.Contains(copyPrograms, program):
		if !source && len(plain) > 0 {
			plain = plain[1:]
		}
		if len(named)+len(plain) == 0 {
			named = []string{"."} // a copy with no destination lands here
		}
	case slices.Contains(contentPrograms, program):
		if len(named) > 0 {
			plain = nil
		} else if len(plain) > 1 {
			plain = plain[:1]
		}
	}
	return slices.Concat(named, plain, redirects)
}

// methodTargets is the arguments of the .NET file methods in the statement
// that name a changed file. A method named in quoted text does not run, unless
// the statement evaluates text.
func methodTargets(statement string) []string {
	code := strings.ToLower(statement)
	if !strings.Contains(code, "iex") && !strings.Contains(code, "invoke-expression") {
		code = blankQuotes(code)
	}
	var out []string
	for at := 0; ; {
		i := strings.Index(code[at:], "]::")
		if i < 0 {
			return out
		}
		at += i + len("]::")
		open := strings.IndexByte(code[at:], '(')
		if open < 0 {
			return out
		}
		method := strings.TrimSpace(code[at : at+open])
		for prefix, positions := range changeMethods {
			if !strings.HasPrefix(method, prefix) {
				continue
			}
			args := splitShell(statement[at+open+1:], ",)")
			for _, p := range positions {
				if p < len(args) {
					out = append(out, args[p])
				}
			}
		}
	}
}

// assignment is the variable that a statement sets, and the text of its value.
func assignment(statement string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(statement, "=")
	name = strings.ToLower(strings.TrimSpace(name))
	if !ok || !strings.HasPrefix(name, "$") || strings.ContainsAny(name, " \t([.\"'") {
		return "", "", false
	}
	value = strings.TrimSpace(value)
	if n := len(value); n > 1 && (value[0] == '"' || value[0] == '\'') && strings.IndexByte(value[1:], value[0]) == n-2 {
		value = value[1 : n-1]
	} else if strings.ContainsAny(value, " \t") {
		value = "(" + value + ")" // an expression stays one word
	}
	return strings.Trim(name[1:], "{}"), value, true
}

// methodArguments are the arguments of a .NET method that the statement calls.
// A method named in quoted text does not run.
func methodArguments(statement, method string) []string {
	call := "]::" + method + "("
	at := strings.Index(strings.ToLower(blankQuotes(statement)), call)
	if at < 0 {
		return nil
	}
	return splitShell(statement[at+len(call):], ",)")
}

// splatted is the arguments that a variable stands for after an at sign: the
// items of a list, or an option for each entry of a table.
func splatted(value string) string {
	for n := len(value); n > 1 && value[0] == '(' && value[n-1] == ')'; n = len(value) {
		value = strings.TrimSpace(value[1 : n-1])
	}
	inner, table := strings.CutPrefix(value, "@{")
	if !table {
		inner = strings.TrimPrefix(value, "@(")
		return strings.Join(splitShell(strings.TrimSuffix(inner, ")"), ",\n"), " ")
	}
	var words []string
	for _, entry := range splitShell(strings.TrimSuffix(inner, "}"), ";\r\n") {
		key, text, ok := strings.Cut(entry, "=")
		if text = strings.TrimSpace(text); !ok || strings.EqualFold(text, "$false") {
			continue
		}
		words = append(words, "-"+unquoted(strings.TrimSpace(key)))
		if !strings.EqualFold(text, "$true") {
			words = append(words, text)
		}
	}
	return strings.Join(words, " ")
}

// expandVars puts the text of each known variable in its place.
func expandVars(statement string, vars map[string]string) string {
	if len(vars) == 0 {
		return statement
	}
	var b strings.Builder
	for i := 0; i < len(statement); i++ {
		splat := statement[i] == '@' && i > 0 && strings.IndexByte(" \t", statement[i-1]) >= 0
		if statement[i] != '$' && !splat {
			b.WriteByte(statement[i])
			continue
		}
		end := i + 1
		braced := end < len(statement) && statement[end] == '{'
		if braced {
			end++
		}
		start := end
		for end < len(statement) && (statement[end] == '_' || statement[end] >= '0' && statement[end] <= '9' || statement[end]|0x20 >= 'a' && statement[end]|0x20 <= 'z') {
			end++
		}
		value, ok := vars[strings.ToLower(statement[start:end])]
		if braced {
			ok = ok && end < len(statement) && statement[end] == '}'
			end++
		}
		// An assignment names its variable, and does not read it.
		if !ok || strings.TrimSpace(b.String()) == "" && strings.HasPrefix(strings.TrimSpace(statement[min(end, len(statement)):]), "=") {
			b.WriteByte(statement[i])
			continue
		}
		if splat {
			value = splatted(value)
		}
		b.WriteString(value)
		i = end - 1
	}
	return b.String()
}

// splitShell splits text at any of the separators, outside quotes and
// brackets. Text with an open quote or bracket stays in one piece.
func splitShell(text, separators string) []string {
	var out []string
	code := blankQuotes(text)
	depth, start := 0, 0
	add := func(end int) {
		if part := strings.TrimSpace(text[start:end]); part != "" {
			out = append(out, part)
		}
	}
	for i := 0; i < len(code); i++ {
		switch c := code[i]; {
		case depth == 0 && strings.IndexByte(separators, c) >= 0:
			add(i)
			start = i + 1
		case c == '(' || c == '{':
			depth++
		case c == ')' || c == '}':
			depth = max(depth-1, 0)
		}
	}
	add(len(text))
	return out
}

// blankQuotes is the text with the inside of each quoted string and each
// escaped character replaced, at the same length.
func blankQuotes(text string) string {
	b := []byte(text)
	var quote byte
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '`' && quote != '\'':
			b[i] = 'x'
			if i+1 < len(b) {
				i++
				b[i] = 'x'
			}
		case quote == 0 && (b[i] == '"' || b[i] == '\''):
			quote = b[i]
		case b[i] == quote:
			quote = 0
		case quote != 0:
			b[i] = 'x'
		}
	}
	return string(b)
}
