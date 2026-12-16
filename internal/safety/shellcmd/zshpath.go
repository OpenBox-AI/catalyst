package shellcmd

import (
	"path/filepath"
	"strings"
)

// A change to PATH matters to zsh's =name only for the folders it may add.
// A folder written out ($HOME/go/bin, ~/.local/bin, /opt/homebrew/bin,
// node_modules/.bin) is placed and given to the reader's PathFolder, and
// $PATH (or $path) is the PATH the read already knows; any other
// expansion, a pattern, or a folder the read cannot place leaves the
// folders unknown, and the change sets PathEdit.

// Marks in a PATH value read by zshPathText.
const (
	pathMarkParam  = '\x00' // around the name of $HOME, $PATH or $path
	pathMarkTilde  = '\x02' // a quoted ~, which is a folder's name
	pathMarkEquals = '\x03' // an unquoted =, which starts =name after a :
)

// pathMarkText turns the marks of a quoted ~ and an unquoted = back into
// the folder's text.
var pathMarkText = strings.NewReplacer(string(rune(pathMarkTilde)), "~", string(rune(pathMarkEquals)), "=")

// folderKind is how a PATH folder is placed.
type folderKind uint8

const (
	folderLiteral folderKind = iota // as written: absolute, or in the working folder
	folderHome                      // in $HOME (written $HOME/..., ~/...)
	folderCurrent                   // the PATH already set: $PATH, $path
)

// pathValue reads the value of an assignment to PATH (colon-separated
// folders) or to path or one of its elements (one folder), raw as
// written, appending when += set it.
func (l *zshLexer) pathValue(value string, colons, appending bool) {
	z := l.z
	key := pathValueKey{value, colons, appending}
	if z.pathValues[key] {
		return
	}
	if z.pathValues == nil {
		z.pathValues = map[pathValueKey]bool{}
	}
	if len(z.pathValues) < zshMaxVars {
		z.pathValues[key] = true
	}
	text, ok := zshPathText(value)
	if !ok {
		l.pathUnknown()
		return
	}
	pieces := []string{text}
	if colons {
		pieces = strings.Split(text, ":")
		if appending && len(pieces) > 1 && pieces[0] == "" {
			// PATH+=:dir: the colon joins dir to PATH; it adds no empty entry.
			pieces = pieces[1:]
		}
	}
	for _, p := range pieces {
		l.pathFolder(p)
	}
}

// pathValueKey is a PATH value as pathValue reads it.
type pathValueKey struct {
	value             string
	colons, appending bool
}

// pathElement reads one element of an array assigned to path.
func (l *zshLexer) pathElement(raw string) {
	l.pathValue(raw, false, false)
}

// pathUnknown records a change to PATH whose folders cannot be read.
func (l *zshLexer) pathUnknown() {
	l.z.facts.PathEdit = true
}

// pathFolder places one folder of a PATH value read by zshPathText and
// gives it to PathFolder.
func (l *zshLexer) pathFolder(piece string) {
	z := l.z
	switch {
	case z.r.PathFolder == nil:
		l.pathUnknown()
		return
	case z.pathFull:
		return
	}
	dir, kind, ok := zshFolder(piece)
	switch {
	case !ok:
		l.pathUnknown()
		return
	case kind == folderCurrent:
		return
	case kind == folderHome:
		if z.r.Home == "" {
			l.pathUnknown()
			return
		}
		z.homeUsed = true
		dir = filepath.Join(z.r.Home, dir)
	case !filepath.IsAbs(dir):
		if z.r.Cwd == "" {
			l.pathUnknown()
			return
		}
		z.cwdUsed = true
		dir = filepath.Join(z.r.Cwd, dir)
	}
	if !z.r.PathFolder(filepath.Clean(dir)) {
		z.pathFull = true
		l.pathUnknown()
	}
}

// zshPathText is the text of a PATH value as zsh assigns it: quotes and
// backslashes removed, $HOME, $PATH and $path (or ${...} of each) kept as a
// marked name, a quoted ~ and an unquoted = marked. ok is false for any
// other expansion and for a pattern or brace character, whose folders
// cannot be read.
func zshPathText(v string) (string, bool) {
	var b strings.Builder
	inDQ := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '\'' && !inDQ:
			end := strings.IndexByte(v[i+1:], '\'')
			if end < 0 {
				end = len(v) - i - 1
			}
			writeQuoted(&b, v[i+1:i+1+end])
			i += end + 1
		case c == '"':
			inDQ = !inDQ
		case c == '\\':
			if i+1 >= len(v) {
				continue
			}
			i++
			if inDQ && strings.IndexByte("$`\"\\\n", v[i]) < 0 {
				b.WriteByte('\\')
			}
			if v[i] != '\n' {
				writeQuoted(&b, v[i:i+1])
			}
		case c == '$':
			name, n := plainParam(v[i:])
			switch name {
			case "HOME", "PATH", "path":
				b.WriteByte(pathMarkParam)
				b.WriteString(name)
				b.WriteByte(pathMarkParam)
				i += n - 1
			default:
				return "", false
			}
		case c == '`':
			return "", false
		case !inDQ && strings.IndexByte("*?[]{}()<>|&;", c) >= 0:
			return "", false
		case !inDQ && c == '=':
			b.WriteByte(pathMarkEquals)
		case inDQ && c == '~':
			b.WriteByte(pathMarkTilde)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

// writeQuoted writes quoted text, whose ~ names a folder rather than the
// home and whose = starts nothing.
func writeQuoted(b *strings.Builder, s string) {
	for k := 0; k < len(s); k++ {
		if s[k] == '~' {
			b.WriteByte(pathMarkTilde)
			continue
		}
		b.WriteByte(s[k])
	}
}

// plainParam is the name of the $NAME or ${NAME} at the start of s, and
// its length; n is 0 for any other expansion.
func plainParam(s string) (name string, n int) {
	if len(s) < 2 || s[0] != '$' {
		return "", 0
	}
	if s[1] == '{' {
		end := strings.IndexByte(s[2:], '}') + 2
		if end < 2 {
			return "", 0
		}
		name = s[2:end]
		for k := 0; k < len(name); k++ {
			if !nameByte(name[k]) {
				return "", 0
			}
		}
		return name, end + 1
	}
	k := 1
	for k < len(s) && nameByte(s[k]) {
		k++
	}
	return s[1:k], k
}

// zshFolder places one folder of a PATH value (zshPathText): dir is
// relative to $HOME for folderHome, and as written for folderLiteral.
func zshFolder(p string) (dir string, kind folderKind, ok bool) {
	const home = "\x00HOME\x00"
	switch {
	case p == "\x00PATH\x00" || p == "\x00path\x00":
		return "", folderCurrent, true
	case strings.HasPrefix(p, home):
		dir, kind = p[len(home):], folderHome
	case p == "~" || strings.HasPrefix(p, "~/"):
		dir, kind = p[1:], folderHome
	case strings.HasPrefix(p, "~"), strings.HasPrefix(p, string(rune(pathMarkEquals))):
		// ~user, ~+, ~-; =name after a colon
		return "", 0, false
	default:
		dir, kind = p, folderLiteral
	}
	if strings.IndexByte(dir, pathMarkParam) >= 0 {
		return "", 0, false
	}
	if strings.ContainsAny(dir, string([]byte{pathMarkTilde, pathMarkEquals})) {
		dir = pathMarkText.Replace(dir)
	}
	if kind == folderHome {
		dir = strings.TrimPrefix(dir, "/")
	}
	if dir == "" && kind == folderLiteral {
		dir = "." // an empty entry is the working folder
	}
	return dir, kind, true
}

// zshOption reports text that may name the zsh option name (lower-case,
// no underscores): zsh reads option names in any case, with any
// underscores (GLOB_SUBST, globSubst, glob_subst).
func zshOption(s, name string) bool {
	for i := 0; i < len(s); i++ {
		if lowerByte(s[i]) != name[0] {
			continue
		}
		j, k := i, 0
		for j < len(s) && k < len(name) {
			c := lowerByte(s[j])
			if c == '_' && k > 0 {
				j++
				continue
			}
			if c != name[k] {
				break
			}
			j++
			k++
		}
		if k == len(name) {
			return true
		}
	}
	return false
}

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
