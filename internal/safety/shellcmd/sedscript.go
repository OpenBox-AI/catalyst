package shellcmd

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// sedReading is a sed call as one sed program takes its words. GNU sed and
// the BSD sed macOS ships read the same words differently, and nothing in a
// command says which of them runs.
type sedReading struct {
	call Call
	bsd  bool
	// script is the script given on the command line and words the Argv
	// indexes it came from; literal is false when one of them cannot be read,
	// and fromFile is set when -f adds a script that is not here.
	script            string
	words             []int
	literal, fromFile bool
	// from is the index of the first file operand.
	from int
	// writes and reads are the files the script names, and runs reports one
	// that runs a command (sedScript).
	writes, reads []string
	runs          bool
	// refused is a script this sed stops at: it edits no file, but a w
	// command before the error has already created its own. unread is a
	// script the reader cannot follow.
	refused, unread bool
}

// bsdSedOptions are the options of macOS's sed. It ends them at the first
// operand (sed 'w f' -e p runs the script w f), and -i and -I always take the
// next word as the suffix of the backup, also an empty one.
var bsdSedOptions = newTable("E H a l n r u e f i I=i", "", "e f i").withOperandsLast()

// sedReadings are the ways a sed may take the call's words: GNU's, and BSD's
// unless it refuses an option. An empty word after -i is how BSD's is told to
// keep no backup; GNU's would take it for an empty script, which changes no
// file, so that call is read as BSD's alone. A script one sed refuses says
// nothing of the files when the other can follow it. When neither can, the
// reader may be what is wrong, so the script is unread.
func sedReadings(c Call) []sedReading {
	bsd := reread(c, bsdSedOptions)
	bsdTakes := form{options: bsdSedOptions}.lists(bsd)
	var out []sedReading
	if !bsdTakes || !slices.Contains(bsd.FlagArgs["i"], "") {
		out = append(out, readSed(c, false))
	}
	if bsdTakes {
		out = append(out, readSed(bsd, true))
	}
	if !slices.ContainsFunc(out, func(r sedReading) bool { return !r.refused }) {
		for i := range out {
			out[i].refused, out[i].unread = false, true
		}
	}
	return out
}

// readSed is c, whose flags are read as one sed reads them, with its script
// read in that sed's language.
func readSed(c Call, bsd bool) sedReading {
	r := sedReading{call: c, bsd: bsd, literal: true, fromFile: len(c.FlagArgs["f"]) > 0}
	switch es := c.FlagArgs["e"]; {
	case len(es) > 0:
		for i := range es {
			r.literal = r.literal && c.FlagArgLiteral("e", i)
		}
		r.script, r.words = strings.Join(es, "\n"), c.FlagArgIndexes("e")
	case !r.fromFile && len(c.Operands) > 0:
		r.script, r.words, r.literal, r.from = c.Operands[0], c.opIdx[:1:1], c.OperandLiteral(0), 1
	}
	if !r.literal {
		r.unread = true
		return r
	}
	var ok bool
	r.writes, r.reads, r.runs, ok = sedScript(r.script, bsd)
	r.refused = !ok
	return r
}

// backups are the copies -i's suffix keeps of the files it edits. BSD's sed
// appends the suffix to the name. GNU's puts the name for each * in it, and
// one that then holds a / is a path of its own. The copy of a glob's match lies
// in the directory already reported for it.
func (r sedReading) backups(edited []check.FileChange) ([]check.FileChange, bool) {
	suffixes := r.call.FlagArgs["i"]
	if len(suffixes) == 0 || suffixes[len(suffixes)-1] == "" {
		return nil, true
	}
	suffix := suffixes[len(suffixes)-1]
	if !r.call.FlagArgLiteral("i", len(suffixes)-1) {
		return nil, false
	}
	var out []check.FileChange
	for _, fc := range edited {
		if fc.Possible {
			if strings.Contains(suffix, "/") {
				return nil, false
			}
			continue
		}
		name := fc.Path + suffix
		if !r.bsd && strings.Contains(suffix, "*") {
			if name = strings.ReplaceAll(suffix, "*", filepath.Base(fc.Path)); !strings.Contains(name, "/") {
				name = filepath.Join(filepath.Dir(fc.Path), name)
			}
		}
		backup, ok := change(r.call, name, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = append(out, backup)
	}
	return out, true
}

// sedWrites are the files a sed call writes: each file it edits in place
// (-i), the backup it keeps of it, and each file its script's w and W commands and s///w flags name, as
// any sed may read the call. A script word the parser cannot read, or one
// this reader cannot follow, is unknown.
func sedWrites(c Call) ([]check.FileChange, bool) {
	var out []check.FileChange
	add := func(changes ...check.FileChange) {
		for _, fc := range changes {
			if !slices.ContainsFunc(out, func(o check.FileChange) bool { return o.Path == fc.Path }) {
				out = append(out, fc)
			}
		}
	}
	for _, r := range sedReadings(c) {
		if r.unread {
			return nil, false
		}
		if r.call.Flags["i"] && !r.refused {
			got, ok := operandsFrom(r.call, r.from, check.OpWrite)
			if !ok {
				return nil, false
			}
			add(got...)
			backups, ok := r.backups(got)
			if !ok {
				return nil, false
			}
			add(backups...)
		}
		for _, f := range r.writes {
			if ignoredDevice(f) {
				continue
			}
			fc, ok := change(c, f, check.OpWrite)
			if !ok {
				return nil, false
			}
			add(fc)
		}
	}
	return out, true
}

// SedScriptWords are the Argv indexes of a sed call's script words, when
// every sed takes the same words for its script and the script is literal,
// read in full here, runs no command (no e command, no s///e flag) and opens
// no file (no r, R, w or W command, no s///w flag): text sed only matches,
// replaces and prints. A script that reads or writes a file is not text, and
// sed's own input files are never script words.
func SedScriptWords(c Call) ([]int, bool) {
	if c.Name != "sed" || sedRunsUnread(c) || SedOpensFiles(c) {
		return nil, false
	}
	var words []int
	for _, r := range sedReadings(c) {
		if r.refused || len(r.words) == 0 {
			continue
		}
		if words != nil && !slices.Equal(words, r.words) {
			return nil, false
		}
		words = r.words
	}
	return slices.Clone(words), len(words) > 0
}

// sedRunsUnread reports a sed whose script this package cannot read in
// full: one read from a file, a word the parser cannot read, a script this
// reader cannot follow, or one that runs a command (e, s///e).
func sedRunsUnread(c Call) bool {
	return slices.ContainsFunc(sedReadings(c), func(r sedReading) bool { return r.fromFile || r.unread || r.runs })
}

// SedOpensFiles reports a sed call whose script reads or writes a file of its
// own (r, R, w, W, s///w): beside the files it is given, it names some, and
// its script is not text.
func SedOpensFiles(c Call) bool {
	return c.Name == "sed" && slices.ContainsFunc(sedReadings(c), func(r sedReading) bool { return len(r.writes) > 0 || len(r.reads) > 0 })
}

// gnuSedCommands are the commands only GNU sed has.
const gnuSedCommands = "eFLQRTvWz"

// sedScript reads a sed script's commands far enough to list the files its
// w and W commands and s///w flags write and its r and R commands read, and
// to tell whether it runs a command (the e command, the s///e flag). bsd
// leaves out the commands, flags and one-line texts only GNU sed has. ok is false for a
// script it cannot follow; writes then holds the files named before that
// place, which sed creates as it reads the script.
func sedScript(s string, bsd bool) (writes, reads []string, runs, ok bool) {
	i, n := 0, len(s)
	// lost is a jump to a label the script does not have. sed looks for labels
	// once it has read the whole script and created its files.
	lost := false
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
	// endsCommand reports that nothing but the end of the command follows,
	// as after a command that takes no argument.
	endsCommand := func() bool {
		skipBlank()
		return i >= n || strings.IndexByte("\r\n;}#", s[i]) >= 0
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
			return writes, reads, runs, !lost
		}
		var good bool
		if i, good = sedAddress(s, i, false); !good {
			return writes, nil, false, false
		}
		skipBlank()
		if i < n && s[i] == ',' {
			i++
			skipBlank()
			if i, good = sedAddress(s, i, true); !good {
				return writes, nil, false, false
			}
			skipBlank()
		}
		for i < n && s[i] == '!' {
			i++
			skipBlank()
		}
		if i >= n {
			return writes, nil, false, false
		}
		cmd := s[i]
		i++
		if bsd && strings.IndexByte(gnuSedCommands, cmd) >= 0 {
			return writes, nil, false, false
		}
		switch cmd {
		case '{':
		case '}', '=', 'd', 'D', 'g', 'G', 'h', 'H', 'n', 'N', 'p', 'P', 'x', 'z', 'F':
			if !endsCommand() {
				return writes, nil, false, false
			}
		case '#':
			toLineEnd()
		case ':', 'b', 't', 'T', 'v':
			skipBlank()
			label := i
			toCommandEnd()
			lost = lost || bsd && cmd != ':' && i > label && !strings.Contains(s, ":")
		case 'l', 'L', 'q', 'Q':
			skipBlank()
			for i < n && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			if !endsCommand() {
				return writes, nil, false, false
			}
		case 'a', 'i', 'c':
			if skipBlank(); bsd && (i >= n || s[i] != '\\') {
				return writes, nil, false, false // BSD's text starts on the next line
			}
			// Text to the end of the line, continued past a trailing
			// backslash that no other backslash escapes.
			for {
				line := toLineEnd()
				if (len(line)-len(strings.TrimRight(line, `\`)))%2 == 0 || i >= n {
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
				return writes, nil, false, false
			}
			writes = append(writes, name)
		case 'e':
			runs = true
			toLineEnd()
		case 's':
			var file string
			var exec bool
			if i, file, exec, good = sedSubstitute(s, i, bsd); !good {
				return writes, nil, false, false
			}
			runs = runs || exec
			if file != "" {
				writes = append(writes, file)
			}
		case 'y':
			// y lists characters: a [ in it is one of them.
			if i, good = sedDelimited(s, i, 2, false); !good || !endsCommand() {
				return writes, nil, false, false
			}
		default:
			return writes, nil, false, false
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
		if i, ok = sedDelimited(s, i, 1, true); !ok {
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
// When the first section is a pattern, a delimiter in one of its bracket
// expressions is a character of the set. A sed that ends the pattern there
// instead refuses it for the open bracket, so this holds for any sed.
func sedDelimited(s string, i, parts int, pattern bool) (int, bool) {
	if i >= len(s) || s[i] == '\\' || s[i] == '\n' {
		return i, false
	}
	d := s[i]
	i++
	for part := range parts {
		for {
			switch {
			case i >= len(s):
				return i, false
			case s[i] == '[' && d != '[' && pattern && part == 0:
				var ok bool
				if i, ok = sedBracket(s, i); !ok {
					return i, false
				}
				continue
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

// sedBracket skips the bracket expression that opens at i. A ] first in the
// set and the ] of a class ([:alpha:], [.x.], [=x=]) do not close it, and a
// backslash is a character like any other.
func sedBracket(s string, i int) (int, bool) {
	i++
	if i < len(s) && s[i] == '^' {
		i++
	}
	if i < len(s) && s[i] == ']' {
		i++
	}
	for i < len(s) {
		switch {
		case s[i] == ']':
			return i + 1, true
		case s[i] == '[' && i+1 < len(s) && strings.IndexByte(".:=", s[i+1]) >= 0:
			end := strings.Index(s[i+2:], s[i+1:i+2]+"]")
			if end < 0 {
				return i, false
			}
			i += 2 + end + 2
		default:
			i++
		}
	}
	return i, false
}

// sedSubstitute skips an s command from its delimiter at i and reads its
// flags: the file a w flag writes, and whether the e flag runs the result.
func sedSubstitute(s string, i int, bsd bool) (next int, file string, exec, ok bool) {
	if i, ok = sedDelimited(s, i, 2, true); !ok {
		return i, "", false, false
	}
	n := len(s)
	for i < n {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', strings.IndexByte("gpiImM", c) >= 0:
			i++
		case c == 'e' && !bsd:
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
