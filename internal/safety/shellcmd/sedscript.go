package shellcmd

import (
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// sedParts are a sed call's script, whether every word of it is literal,
// and the index of its first file operand. A script read from a file (-f)
// is not here: fromFile reports it. macOS's `sed -i ”` gives -i an empty
// operand, which is skipped.
func sedParts(c Call) (script string, literal, fromFile bool, from int) {
	if c.Flags["i"] && len(c.Operands) > 0 && c.Operands[0] == "" {
		from = 1
	}
	literal = true
	if len(c.FlagArgs["f"]) > 0 {
		fromFile = true
	}
	if es := c.FlagArgs["e"]; len(es) > 0 {
		for i := range es {
			literal = literal && c.FlagArgLiteral("e", i)
		}
		return strings.Join(es, "\n"), literal, fromFile, from
	}
	if fromFile || from >= len(c.Operands) {
		return "", literal, fromFile, from
	}
	return c.Operands[from], c.OperandLiteral(from), false, from + 1
}

// sedWrites are the files a sed call writes: each file it edits in place
// (-i) and each file its script's w and W commands and s///w flags name.
// A script word the parser cannot read, or one this reader cannot follow,
// is unknown.
func sedWrites(c Call) ([]check.FileChange, bool) {
	script, literal, _, from := sedParts(c)
	var out []check.FileChange
	if c.Flags["i"] {
		got, ok := operandsFrom(c, from, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = got
	}
	if !literal {
		return nil, false
	}
	files, _, _, ok := sedScript(script)
	if !ok {
		return nil, false
	}
	for _, f := range files {
		if ignoredDevice(f) {
			continue
		}
		fc, ok := change(c, f, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	return out, true
}

// SedScriptWords are the Argv indexes of a sed call's script words, when
// the script is literal, read in full here, runs no command (no e command,
// no s///e flag) and opens no file (no r, R, w or W command, no s///w flag):
// text sed only matches, replaces and prints. A script that reads or writes
// a file is not text, and sed's own input files are never script words.
func SedScriptWords(c Call) ([]int, bool) {
	if c.Name != "sed" || sedRunsUnread(c) || SedOpensFiles(c) {
		return nil, false
	}
	if idx := c.flagArgIdx["e"]; len(idx) > 0 {
		return slices.Clone(idx), true
	}
	_, _, _, from := sedParts(c)
	if from < 1 || from > len(c.opIdx) {
		return nil, false
	}
	return []int{c.opIdx[from-1]}, true
}

// sedRunsUnread reports a sed whose script this package cannot read in
// full: one read from a file, a word the parser cannot read, a script this
// reader cannot follow, or one that runs a command (e, s///e).
func sedRunsUnread(c Call) bool {
	script, literal, fromFile, _ := sedParts(c)
	if fromFile || !literal {
		return true
	}
	_, _, runs, ok := sedScript(script)
	return runs || !ok
}

// SedOpensFiles reports a sed call whose script reads or writes a file of its
// own (r, R, w, W, s///w): beside the files it is given, it names some, and
// its script is not text.
func SedOpensFiles(c Call) bool {
	if c.Name != "sed" {
		return false
	}
	script, _, _, _ := sedParts(c)
	writes, reads, _, _ := sedScript(script)
	return len(writes) > 0 || len(reads) > 0
}

// sedScript reads a sed script's commands far enough to list the files its
// w and W commands and s///w flags write and its r and R commands read, and
// to tell whether it runs a command (the e command, the s///e flag). ok is
// false for a script it cannot follow; the caller then knows nothing of what
// it writes.
func sedScript(s string) (writes, reads []string, runs, ok bool) {
	i, n := 0, len(s)
	skipBlank := func() {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}
	// toLineEnd returns the rest of the line from i, leaving i on the
	// newline.
	toLineEnd := func() string {
		start := i
		for i < n && s[i] != '\n' {
			i++
		}
		return s[start:i]
	}
	// toCommandEnd skips an argument that ends at a newline or a semicolon.
	toCommandEnd := func() {
		for i < n && s[i] != '\n' && s[i] != ';' {
			i++
		}
	}
	for {
		for i < n && strings.IndexByte(" \t\n;", s[i]) >= 0 {
			i++
		}
		if i >= n {
			return writes, reads, runs, true
		}
		var good bool
		if i, good = sedAddress(s, i, false); !good {
			return nil, nil, false, false
		}
		skipBlank()
		if i < n && s[i] == ',' {
			i++
			skipBlank()
			if i, good = sedAddress(s, i, true); !good {
				return nil, nil, false, false
			}
			skipBlank()
		}
		for i < n && s[i] == '!' {
			i++
			skipBlank()
		}
		if i >= n {
			return nil, nil, false, false
		}
		cmd := s[i]
		i++
		switch cmd {
		case '{', '}', '=', 'd', 'D', 'g', 'G', 'h', 'H', 'n', 'N', 'p', 'P', 'x', 'z', 'F':
		case '#':
			toLineEnd()
		case ':', 'b', 't', 'T', 'v':
			toCommandEnd()
		case 'l', 'L', 'q', 'Q':
			skipBlank()
			for i < n && s[i] >= '0' && s[i] <= '9' {
				i++
			}
		case 'a', 'i', 'c':
			// Text to the end of the line, continued past a trailing
			// backslash.
			for {
				line := toLineEnd()
				if !strings.HasSuffix(line, `\`) || i >= n {
					break
				}
				i++
			}
		case 'r', 'R':
			skipBlank()
			reads = append(reads, toLineEnd())
		case 'w', 'W':
			skipBlank()
			name := toLineEnd()
			if name == "" {
				return nil, nil, false, false
			}
			writes = append(writes, name)
		case 'e':
			runs = true
			toLineEnd()
		case 's':
			var file string
			var exec bool
			if i, file, exec, good = sedSubstitute(s, i); !good {
				return nil, nil, false, false
			}
			runs = runs || exec
			if file != "" {
				writes = append(writes, file)
			}
		case 'y':
			if i, good = sedDelimited(s, i, 2); !good {
				return nil, nil, false, false
			}
		default:
			return nil, nil, false, false
		}
	}
}

// sedAddress skips an address at i: a line number (with a GNU ~step), $, a
// /regex/ or \cregexc with its I and M flags, and, as a second address,
// +N or ~N. No address leaves i where it was.
func sedAddress(s string, i int, second bool) (int, bool) {
	n := len(s)
	digits := func() {
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	switch {
	case i >= n:
		return i, true
	case s[i] >= '0' && s[i] <= '9':
		digits()
		if i < n && s[i] == '~' {
			i++
			digits()
		}
		return i, true
	case second && (s[i] == '+' || s[i] == '~'):
		i++
		digits()
		return i, true
	case s[i] == '$':
		return i + 1, true
	case s[i] == '/', s[i] == '\\':
		if s[i] == '\\' {
			i++
		}
		var ok bool
		if i, ok = sedDelimited(s, i, 1); !ok {
			return i, false
		}
		for i < n && (s[i] == 'I' || s[i] == 'M') {
			i++
		}
		return i, true
	}
	return i, true
}

// sedDelimited skips parts delimited sections that start with the
// delimiter at i (s/a/b/ has two after the s), honouring backslash escapes.
func sedDelimited(s string, i, parts int) (int, bool) {
	if i >= len(s) || s[i] == '\\' || s[i] == '\n' {
		return i, false
	}
	d := s[i]
	i++
	for range parts {
		for {
			switch {
			case i >= len(s):
				return i, false
			case s[i] == '\\':
				i += 2
				continue
			case s[i] == d:
			default:
				i++
				continue
			}
			break
		}
		i++
	}
	return i, true
}

// sedSubstitute skips an s command from its delimiter at i and reads its
// flags: the file a w flag writes, and whether the e flag runs the result.
func sedSubstitute(s string, i int) (next int, file string, exec, ok bool) {
	if i, ok = sedDelimited(s, i, 2); !ok {
		return i, "", false, false
	}
	n := len(s)
	for i < n {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', strings.IndexByte("gpiImM", c) >= 0:
			i++
		case c == 'e':
			exec = true
			i++
		case c == 'w':
			i++
			for i < n && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			start := i
			for i < n && s[i] != '\n' {
				i++
			}
			if file = s[start:i]; file == "" {
				return i, "", false, false
			}
			return i, file, exec, true
		case strings.IndexByte(" \t\n;}#", c) >= 0:
			return i, "", exec, true
		default:
			return i, "", false, false
		}
	}
	return i, "", exec, true
}
