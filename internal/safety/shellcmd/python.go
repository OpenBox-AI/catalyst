package shellcmd

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// A Python program run inline (python3 -c CODE, python3 - <<EOF) is read for
// every place it can write, so its effect is a write the model reads rather
// than unknown code. The reading fails closed: the program is readable only
// when
//   - it imports only the modules pyModules lists, and uses of os, shutil,
//     sys, io and pathlib only the attributes listed there;
//   - every builtin it names is one pyKnown lists, and every attribute is
//     one pyAttrs lists or one it defines: any other may do anything;
//   - it uses no module or write function except by calling it (a module or
//     open bound to another name could be called unseen);
//   - every write it makes (open in a write mode, a pathlib write method,
//     os and shutil writes) has a target the reading resolves to literal
//     paths: a string, a name every binding of which resolves, Path(...),
//     os.path.join, expanduser, the / operator.
//
// Anything else (a subprocess, a symlink, a chdir, a computed target, a
// module the table does not list) leaves the program unreadable, which is
// what any interpreter running inline code was before. Text inside string
// literals is data: it only matters where it is a write's target. A program
// Python refuses to compile (neverCompiles) runs nothing: it writes and
// reads nothing.

// pyWrite is one file a program writes, as written in the program.
type pyWrite struct {
	path string
	op   string
}

// pythonProgram is the code an interpreter call runs inline, when the call is
// a Python interpreter given its program literally: a -c argument or a
// literal here-document on its input. ok is false for any other call.
func pythonProgram(c Call) (code string, ok bool) {
	if baseInterpreter(c.Name) != "python" || len(c.FlagArgs["m"]) > 0 {
		return "", false
	}
	if cs := c.FlagArgs["c"]; len(cs) > 0 {
		if len(cs) != 1 || !c.FlagArgLiteral("c", 0) {
			return "", false
		}
		return cs[0], true
	}
	if stdinProgram(c) && c.PipeFrom == nil && hasHeredoc(&c) && c.Heredoc != "" && !stdinScript(c) {
		return c.Heredoc, true
	}
	return "", false
}

// pythonArgv is sys.argv of the inline program: "-c" or "-", then every
// word after the program, options too; "" stands for a word that is not
// literal.
func pythonArgv(c Call) []string {
	argv, program := []string{"-"}, len(c.Argv)
	if idx := c.FlagArgIndexes("c"); len(idx) > 0 {
		argv[0], program = "-c", idx[0]
	} else if len(c.opIdx) > 0 {
		program = c.opIdx[0]
	}
	for i := program + 1; i < len(c.Argv); i++ {
		word := c.Argv[i]
		if c.nonLit[i] {
			word = ""
		}
		argv = append(argv, word)
	}
	return argv
}

// readInline reads the inline Python program of c, or ok false when c runs
// none or it cannot be read. A program that never compiles reads as one that
// does nothing, unless -x skips its first line, which the reading cannot
// tell apart.
func readInline(c Call) (*pyReader, bool) {
	code, ok := pythonProgram(c)
	if !ok {
		return nil, false
	}
	if !c.Flags["x"] && neverCompiles(code) {
		return &pyReader{}, true
	}
	return readPython(code, c.home, pythonArgv(c))
}

// pythonWrites is the inline Python program's writes as file changes, or ok
// false when the program cannot be read (see above).
func pythonWrites(c Call) ([]check.FileChange, bool) {
	r, ok := readInline(c)
	if !ok {
		return nil, false
	}
	out := make([]check.FileChange, 0, len(r.writes))
	for _, w := range r.writes {
		fc, ok := change(c, w.path, w.op)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	return out, true
}

// InlineReads is the files an inline Python program reads, as absolute
// paths; placed is false when the call is no readable Python program or a
// read's path could not be resolved. A read is what a write is not: open in
// a reading mode, read_text and read_bytes, the source of a shutil copy.
func InlineReads(c Call) (paths []string, placed bool) {
	r, ok := readInline(c)
	if !ok || r.unplaced {
		return nil, false
	}
	for _, p := range r.reads {
		fc, ok := change(c, p, check.OpRead)
		if !ok {
			return nil, false
		}
		paths = append(paths, fc.Path)
	}
	return paths, true
}

// pyKind is what an attribute of a listed module does.
type pyKind uint8

const (
	pyRead     pyKind = iota // reads or computes only
	pyOpen                   // open: a write when its mode writes
	pySink                   // writes the files its arguments name
	pyPathType               // a path constructor
)

// pyAPI is a listed attribute: its kind and, for a sink, which positional
// arguments it writes (args) and which it removes (dels).
type pyAPI struct {
	kind  pyKind
	args  []int
	dels  []int
	reads []int
}

var pyOS = map[string]pyAPI{
	"path": {}, "environ": {}, "environb": {}, "getenv": {}, "getcwd": {}, "getcwdb": {}, "listdir": {}, "scandir": {},
	"walk": {}, "stat": {}, "lstat": {}, "sep": {}, "altsep": {}, "extsep": {}, "linesep": {}, "pathsep": {}, "defpath": {},
	"devnull": {}, "curdir": {}, "pardir": {}, "name": {}, "cpu_count": {}, "getpid": {}, "getppid": {}, "getuid": {},
	"geteuid": {}, "getgid": {}, "getlogin": {}, "fspath": {}, "fsencode": {}, "fsdecode": {}, "access": {}, "readlink": {},
	"get_terminal_size": {}, "R_OK": {}, "W_OK": {}, "X_OK": {}, "F_OK": {}, "isatty": {}, "urandom": {}, "strerror": {},
	"uname": {}, "times": {}, "PathLike": {}, "DirEntry": {}, "stat_result": {},
	"rename": {kind: pySink, args: []int{1}, dels: []int{0}}, "renames": {kind: pySink, args: []int{1}, dels: []int{0}},
	"replace": {kind: pySink, args: []int{1}, dels: []int{0}},
	"remove":  {kind: pySink, dels: []int{0}}, "unlink": {kind: pySink, dels: []int{0}}, "rmdir": {kind: pySink, dels: []int{0}},
	"removedirs": {kind: pySink, dels: []int{0}},
	"mkdir":      {kind: pySink, args: []int{0}}, "makedirs": {kind: pySink, args: []int{0}}, "chmod": {kind: pySink, args: []int{0}},
	"chown": {kind: pySink, args: []int{0}}, "lchown": {kind: pySink, args: []int{0}}, "truncate": {kind: pySink, args: []int{0}},
	"utime": {kind: pySink, args: []int{0}}, "mkfifo": {kind: pySink, args: []int{0}}, "open": {kind: pySink, args: []int{0}},
}

var pyShutil = map[string]pyAPI{
	"which": {}, "disk_usage": {}, "get_terminal_size": {}, "Error": {}, "SameFileError": {},
	"copy": {kind: pySink, args: []int{1}, reads: []int{0}}, "copy2": {kind: pySink, args: []int{1}, reads: []int{0}}, "copyfile": {kind: pySink, args: []int{1}, reads: []int{0}},
	"copytree": {kind: pySink, args: []int{1}, reads: []int{0}}, "copymode": {kind: pySink, args: []int{1}, reads: []int{0}}, "copystat": {kind: pySink, args: []int{1}, reads: []int{0}},
	"move": {kind: pySink, args: []int{1}, dels: []int{0}}, "rmtree": {kind: pySink, dels: []int{0}}, "chown": {kind: pySink, args: []int{0}},
}

var pySys = map[string]pyAPI{
	"argv": {}, "stdin": {}, "stdout": {}, "stderr": {}, "exit": {}, "version": {}, "version_info": {}, "platform": {},
	"maxsize": {}, "getsizeof": {}, "executable": {}, "byteorder": {}, "getdefaultencoding": {}, "getrecursionlimit": {},
	"setrecursionlimit": {}, "flags": {}, "float_info": {}, "implementation": {},
}

// pyPathWrites are the pathlib methods that write their receiver: the
// methods of the same name on other types (str.replace) take a different
// number of arguments (pathWriteCall).
var pyPathWrites = map[string]string{
	"write_text": check.OpWrite, "write_bytes": check.OpWrite, "touch": check.OpWrite, "mkdir": check.OpWrite,
	"chmod": check.OpWrite, "lchmod": check.OpWrite, "unlink": check.OpDelete, "rmdir": check.OpDelete,
	"rename": check.OpDelete, "replace": check.OpDelete, "open": check.OpWrite,
}

// pyAliasing are the pathlib methods that make a second name for a path: a
// later write through it cannot be placed.
var pyAliasing = map[string]bool{"symlink_to": true, "hardlink_to": true, "link_to": true}

// maxPyValues bounds the values a target may resolve to.
const maxPyValues = 32

// pyReader reads one program.
type pyReader struct {
	toks []pyTok
	home string
	// mods maps a name to the module it is bound to; funcs to the module
	// attribute it is bound to (from os import remove).
	mods  map[string]string
	funcs map[string]string
	// binds lists, per name, each value expression bound to it; loose names
	// were bound some way the reader does not follow.
	binds map[string][][]pyTok
	loose map[string]bool
	// attrs are the attributes the program itself assigns or declares.
	attrs map[string]bool
	// params lists, per name, each function parameter it is: its value is
	// what every call of the function passes there.
	params map[string][]pyParam
	argv   []string
	writes []pyWrite
	// reads are the files the program reads that the reader placed;
	// unplaced is set by a read it could not place.
	reads    []string
	unplaced bool
	// imports marks the tokens of import statements, which name modules
	// rather than use them.
	imports []bool
}

// pyParam is one parameter of a function the program defines: the
// function's name, its place among the positional parameters, its default.
type pyParam struct {
	fn   string
	at   int
	name string
	def  []pyTok
}

// readPython reads a program for its writes and reads; ok is false when it
// cannot. argv is the program's sys.argv as the command gives it.
func readPython(code, home string, argv []string) (*pyReader, bool) {
	toks, ok := lexPython(code)
	if !ok {
		return nil, false
	}
	r := &pyReader{toks: toks, home: home, mods: map[string]string{}, funcs: map[string]string{},
		binds: map[string][][]pyTok{}, loose: map[string]bool{}, attrs: map[string]bool{}, imports: make([]bool, len(toks)),
		params: map[string][]pyParam{}, argv: argv}
	if !r.statements() {
		return nil, false
	}
	r.innerBindings()
	// A module or imported function bound again (os = ..., def Path(...))
	// is no longer what the table says it is.
	for _, names := range []map[string]string{r.mods, r.funcs} {
		for name := range names {
			if r.loose[name] || r.binds[name] != nil {
				return nil, false
			}
		}
	}
	if !r.uses() {
		return nil, false
	}
	return r, true
}

// statements reads imports and bindings, statement by statement.
func (r *pyReader) statements() bool {
	start := 0
	depth := 0
	for i := 0; i <= len(r.toks); i++ {
		if i < len(r.toks) {
			t := r.toks[i]
			switch {
			case t.kind == pyOp && strings.Contains("([{", t.val):
				depth++
				continue
			case t.kind == pyOp && strings.Contains(")]}", t.val):
				depth--
				continue
			case !(t.kind == pyNewline || (t.kind == pyOp && t.val == ";") || (t.kind == pyOp && t.val == ":" && depth == 0 && blockHead(r.toks[start:i]))) || depth > 0:
				continue
			}
		}
		if !r.statement(r.toks[start:i]) {
			return false
		}
		if start < i && (r.toks[start].is(pyName, "import") || r.toks[start].is(pyName, "from")) {
			for k := start; k < i; k++ {
				r.imports[k] = true
			}
		}
		start = i + 1
	}
	return true
}

// blockHead reports a statement that a top-level colon ends (def, for,
// with, if, ...), so the block's first line on the same line is read as a
// statement of its own.
func blockHead(s []pyTok) bool {
	if len(s) == 0 || s[0].kind != pyName {
		return false
	}
	switch s[0].val {
	case "def", "class", "for", "while", "if", "elif", "else", "with", "try", "except", "finally", "async", "lambda":
		return true
	}
	return false
}

func (r *pyReader) statement(s []pyTok) bool {
	if len(s) == 0 {
		return true
	}
	if s[0].is(pyName, "async") {
		if s = s[1:]; len(s) == 0 {
			return false
		}
	}
	if bindsLate(s) {
		return false
	}
	switch {
	case (s[0].is(pyName, "match") || s[0].is(pyName, "case")) && topLevelIndex(s, ":") > 1:
		return false // a pattern binds names this reader does not follow
	case s[0].is(pyName, "class"):
		end := min(len(s), 2)
		if len(s) > 2 && s[2].is(pyOp, "[") { // class C[T]
			end = matchForward(s, 2) + 1
		}
		if end < 2 {
			return false
		}
		r.looseNames(s[1:end])
		return true
	case s[0].is(pyName, "import"):
		return r.importNames(s[1:])
	case s[0].is(pyName, "from"):
		return r.fromImport(s[1:])
	case s[0].is(pyName, "def"):
		r.def(s[1:])
		return true
	case s[0].is(pyName, "lambda"):
		r.looseNames(s[1:])
		return true
	case s[0].is(pyName, "for"):
		return r.forTargets(s[1:])
	case s[0].is(pyName, "with"):
		r.asNames(s)
		return true
	case s[0].is(pyName, "except"):
		r.asNames(s)
		return true
	case s[0].is(pyName, "global"), s[0].is(pyName, "nonlocal"):
		r.looseNames(s[1:])
		return true
	}
	// An augmented assignment (x += ...) leaves x unknown.
	for k, t := range s {
		if t.kind == pyOp && strings.HasSuffix(t.val, "=") && len(t.val) > 1 && !pyCompare[t.val] {
			r.looseTargets(s[:k])
			return true
		}
	}
	// An assignment: targets = ... = value. A target that is one name binds
	// it to the value; any other target binds nothing a write could use,
	// but each name in it is loose.
	parts := splitTop(s, "=")
	if len(parts) < 2 {
		if len(s) > 1 && s[0].kind == pyName && s[1].is(pyOp, ":") { // x: str
			r.attrs[s[0].val] = true
		}
		return true
	}
	value := parts[len(parts)-1]
	for _, target := range parts[:len(parts)-1] {
		if len(target) >= 2 && target[1].is(pyOp, ":") && target[0].kind == pyName { // x: str = ...
			target = target[:1]
		}
		if len(target) == 1 && target[0].kind == pyName {
			r.binds[target[0].val] = append(r.binds[target[0].val], value)
			continue
		}
		r.looseTargets(target)
	}
	return true
}

// innerBindings marks loose each name an expression binds: a comprehension's
// targets, a lambda's parameters and a name before :=. It also collects the
// attributes the program assigns (x.y = ...).
func (r *pyReader) innerBindings() {
	depth := 0
	for i, t := range r.toks {
		switch {
		case t.kind == pyOp && strings.Contains("([{", t.val):
			depth++
		case t.kind == pyOp && strings.Contains(")]}", t.val):
			depth--
		case t.is(pyOp, ":=") && i > 0:
			r.looseTargets(r.toks[i-1 : i])
		case t.is(pyName, "for") && depth > 0:
			if n := slices.IndexFunc(r.toks[i:], func(t pyTok) bool { return t.is(pyName, "in") }); n > 0 {
				r.looseTargets(r.toks[i+1 : i+n])
			}
		case t.is(pyName, "lambda"):
			if end := topLevelIndex(r.toks[i+1:], ":"); end > 0 {
				for _, param := range splitTop(r.toks[i+1:i+1+end], ",") {
					for len(param) > 0 && param[0].kind == pyOp { // *args, **kw
						param = param[1:]
					}
					if len(param) > 0 {
						r.looseNames(param[:1])
					}
				}
			}
		case t.kind == pyName && i > 0 && r.toks[i-1].is(pyOp, ".") && i+1 < len(r.toks) &&
			r.toks[i+1].kind == pyOp && strings.HasSuffix(r.toks[i+1].val, "=") && !pyCompare[r.toks[i+1].val]:
			r.attrs[t.val] = true
		}
	}
}

// topLevelIndex is the index of the first operator op outside any bracket of
// s, or -1.
func topLevelIndex(s []pyTok, op string) int {
	if head := splitTop(s, op)[0]; len(head) < len(s) {
		return len(head)
	}
	return -1
}

// bindsLate reports a statement with a keyword that binds names after its
// start, where the reader does not look for it: a form of Python it does not
// know (lazy import x). A name it missed would pass for an undefined one.
func bindsLate(s []pyTok) bool {
	for _, word := range []string{"import", "def", "class", "for", "with", "except", "global", "nonlocal"} {
		if topLevel(s[1:], pyName, word) && !(word == "import" && s[0].is(pyName, "from")) {
			return true
		}
	}
	return topLevel(s[1:], pyName, "as") && !slices.ContainsFunc([]string{"import", "from", "with", "except"},
		func(word string) bool { return s[0].is(pyName, word) })
}

// pyCompare are the operators ending in = that assign nothing.
var pyCompare = map[string]bool{"==": true, "!=": true, "<=": true, ">=": true, ":=": true}

// looseTargets marks each plain name of an assignment target that is not one
// name (a, b = ...; x[0] = ...; x.y = ...): only the names a, b are bound.
func (r *pyReader) looseTargets(t []pyTok) {
	for i, tok := range t {
		if tok.kind == pyName && (i == 0 || !t[i-1].is(pyOp, ".")) {
			r.loose[tok.val] = true
		}
	}
}

// def reads def name(params): each plain parameter is bound by the calls
// of name; *args, **kwargs, keyword-only parameters and anything else the
// reader does not follow are loose.
func (r *pyReader) def(s []pyTok) {
	if len(s) < 3 || s[0].kind != pyName || !s[1].is(pyOp, "(") {
		r.looseNames(s)
		return
	}
	fn := s[0].val
	r.loose[fn] = true // a function is no path
	end := matchForward(s, 1)
	if end < 0 {
		r.looseNames(s)
		return
	}
	at := 0
	kwOnly := false
	for _, part := range splitTop(s[2:end], ",") {
		switch {
		case len(part) == 0:
			continue
		case part[0].is(pyOp, "/"):
			continue
		case part[0].is(pyOp, "*") || part[0].is(pyOp, "**"):
			kwOnly = true
			r.looseNames(part)
			continue
		case part[0].kind != pyName:
			r.looseNames(part)
			continue
		}
		var def []pyTok
		if eq := slices.IndexFunc(part, func(t pyTok) bool { return t.is(pyOp, "=") }); eq > 0 {
			def = part[eq+1:]
		}
		if kwOnly || fn == "__init__" {
			r.loose[part[0].val] = true
			continue
		}
		r.params[part[0].val] = append(r.params[part[0].val], pyParam{fn: fn, at: at, name: part[0].val, def: def})
		at++
	}
}

// paramValues is every value a parameter is given by the calls of its
// function: a positional argument at its place, a keyword argument by its
// name, else its default. A function used other than by a plain call (as a
// value, through unpacked arguments) gives nothing that can be followed.
// An attribute of the same name (s.replace for a function replace) is
// another object's method when the program defines no class and the
// function once: the function is then reachable only by its name, and any
// use of the name that is not a call already gives nothing.
func (r *pyReader) paramValues(p pyParam, depth int) ([]string, bool) {
	var out []string
	calls := 0
	methodsAreOthers := r.definedOnce(p.fn)
	for i, t := range r.toks {
		if t.kind != pyName || t.val != p.fn || r.imports[i] {
			continue
		}
		if i > 0 && r.toks[i-1].is(pyName, "def") {
			continue
		}
		if i > 0 && r.toks[i-1].is(pyOp, ".") && methodsAreOthers {
			continue
		}
		if i > 0 && r.toks[i-1].is(pyOp, ".") || i+1 >= len(r.toks) || !r.toks[i+1].is(pyOp, "(") {
			return nil, false
		}
		args, kw, ok := callArgs(r.toks, i+1)
		if !ok {
			return nil, false
		}
		arg := kw[p.name]
		switch {
		case p.at < len(args):
			arg = args[p.at]
		case arg == nil:
			arg = p.def
		}
		if arg == nil {
			return nil, false
		}
		got, ok := r.resolve(arg, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
		calls++
	}
	return out, calls > 0
}

// definedOnce reports a function the program defines with one def and no
// class anywhere: no method of that name is the program's own.
func (r *pyReader) definedOnce(fn string) bool {
	defs := 0
	for i, t := range r.toks {
		switch {
		case t.is(pyName, "class"):
			return false
		case t.kind == pyName && t.val == fn && i > 0 && r.toks[i-1].is(pyName, "def"):
			defs++
		}
	}
	return defs == 1
}

// looseNames marks every name in s loose (function parameters, globals).
func (r *pyReader) looseNames(s []pyTok) {
	for _, t := range s {
		if t.kind == pyName {
			r.loose[t.val] = true
		}
	}
}

// asNames marks each name after as loose: a with's handle or an
// exception, never a path.
func (r *pyReader) asNames(s []pyTok) {
	for i := 0; i+1 < len(s); i++ {
		if !s[i].is(pyName, "as") {
			continue
		}
		end := i + 2
		if s[i+1].is(pyOp, "(") || s[i+1].is(pyOp, "[") { // as (a, b)
			end = max(end, matchForward(s, i+1)+1)
		}
		r.looseTargets(s[i+1 : end])
	}
}

// forTargets binds a for loop's targets to the items of the literal list,
// tuple or dict it walks (written in the loop, or bound once to a name; a
// dict's keys, or its items(), keys() or values()): one name to each item,
// or a tuple of names to the matching element of each item that is a tuple
// of the same size. Any other loop makes its target names loose.
func (r *pyReader) forTargets(s []pyTok) bool {
	in := slices.IndexFunc(s, func(t pyTok) bool { return t.is(pyName, "in") })
	if in < 0 {
		r.looseNames(s)
		return true
	}
	target, iter := s[:in], s[in+1:]
	if len(iter) > 0 && iter[len(iter)-1].is(pyOp, ":") {
		iter = iter[:len(iter)-1]
	}
	names, ok := targetNames(target)
	items, isList := r.literalItems(iter)
	if !ok || !isList || len(items) == 0 {
		r.looseTargets(target)
		return true
	}
	for _, it := range items {
		parts := [][]pyTok{it}
		if len(names) > 1 {
			if len(it) < 2 || !it[0].is(pyOp, "(") && !it[0].is(pyOp, "[") || matchForward(it, 0) != len(it)-1 {
				r.looseTargets(target)
				return true
			}
			parts = splitTop(it[1:len(it)-1], ",")
			if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
				parts = parts[:len(parts)-1]
			}
			if len(parts) != len(names) {
				r.looseTargets(target)
				return true
			}
		}
		for k, n := range names {
			if len(parts[k]) == 0 {
				r.loose[n] = true
				continue
			}
			r.binds[n] = append(r.binds[n], parts[k])
		}
	}
	return true
}

// targetNames reads a loop target: one name, or names separated by
// commas, in parentheses or not.
func targetNames(t []pyTok) ([]string, bool) {
	if len(t) >= 2 && (t[0].is(pyOp, "(") || t[0].is(pyOp, "[")) && matchForward(t, 0) == len(t)-1 {
		t = t[1 : len(t)-1]
	}
	var names []string
	for _, part := range splitTop(t, ",") {
		if len(part) != 1 || part[0].kind != pyName {
			return nil, false
		}
		names = append(names, part[0].val)
	}
	return names, len(names) > 0
}

// literalItems is the items of a list, tuple or dict written out, or of
// the one such literal a name is bound to and used for nothing but loops (a
// list that is appended to, indexed or handed to a function may hold other
// items by the time a loop walks it). A dict's items are its keys; walked
// through items() each is the tuple (key, value), through values() the
// value. A comprehension is no literal: its items are computed.
func (r *pyReader) literalItems(e []pyTok) ([][]pyTok, bool) {
	view := ""
	if n := len(e); n >= 5 && e[n-4].is(pyOp, ".") && e[n-3].kind == pyName && dictViews[e[n-3].val] && e[n-2].is(pyOp, "(") && e[n-1].is(pyOp, ")") {
		view, e = e[n-3].val, e[:n-4]
	}
	if len(e) == 1 && e[0].kind == pyName {
		name := e[0].val
		if r.loose[name] || len(r.binds[name]) != 1 || len(r.params[name]) != 0 || !r.onlyWalked(name) {
			return nil, false
		}
		e = r.binds[name][0]
	}
	if len(e) < 2 || !(e[0].is(pyOp, "[") || e[0].is(pyOp, "(") || e[0].is(pyOp, "{")) || matchForward(e, 0) != len(e)-1 {
		return nil, false
	}
	inner := e[1 : len(e)-1]
	if topLevel(inner, pyName, "for") {
		return nil, false
	}
	dict := e[0].is(pyOp, "{")
	if view != "" && !dict {
		return nil, false
	}
	var out [][]pyTok
	for _, it := range splitTop(inner, ",") {
		if len(it) == 0 {
			continue
		}
		if !dict {
			out = append(out, it)
			continue
		}
		kv := splitTop(it, ":")
		if len(kv) != 2 || len(kv[0]) == 0 || len(kv[1]) == 0 {
			return nil, false // a set, or **other: not a dict written out
		}
		switch view {
		case "", "keys":
			out = append(out, kv[0])
		case "values":
			out = append(out, kv[1])
		case "items":
			tuple := append([]pyTok{{kind: pyOp, val: "("}}, kv[0]...)
			tuple = append(tuple, pyTok{kind: pyOp, val: ","})
			tuple = append(tuple, kv[1]...)
			out = append(out, append(tuple, pyTok{kind: pyOp, val: ")"}))
		}
	}
	return out, true
}

// dictViews are the dict methods a loop may walk a literal dict through.
var dictViews = map[string]bool{"items": true, "keys": true, "values": true}

// topLevel reports a token of kind k and value v outside any bracket of s.
func topLevel(s []pyTok, k pyTokKind, v string) bool {
	depth := 0
	for _, t := range s {
		switch {
		case t.kind == pyOp && strings.Contains("([{", t.val):
			depth++
		case t.kind == pyOp && strings.Contains(")]}", t.val):
			depth--
		case depth == 0 && t.is(k, v):
			return true
		}
	}
	return false
}

// onlyWalked reports a name that appears once where it is bound and
// otherwise only as what a for loop walks (for x in name:, or a dict's
// name.items(), name.keys() or name.values()).
func (r *pyReader) onlyWalked(name string) bool {
	uses, walks := 0, 0
	for i, t := range r.toks {
		if t.kind != pyName || t.val != name || i > 0 && r.toks[i-1].is(pyOp, ".") {
			continue
		}
		uses++
		if i == 0 || !r.toks[i-1].is(pyName, "in") {
			continue
		}
		next := i + 1
		if next+3 < len(r.toks) && r.toks[next].is(pyOp, ".") && r.toks[next+1].kind == pyName && dictViews[r.toks[next+1].val] &&
			r.toks[next+2].is(pyOp, "(") && r.toks[next+3].is(pyOp, ")") {
			next += 4
		}
		if next < len(r.toks) && r.toks[next].is(pyOp, ":") {
			walks++
		}
	}
	return uses == walks+1
}

// importNames reads import a.b as c, d.
func (r *pyReader) importNames(s []pyTok) bool {
	for _, part := range splitTop(s, ",") {
		name, as := dotted(part)
		if name == "" {
			return false
		}
		if _, ok := pyModules[name]; !ok {
			// import os.path binds os: its own module must be listed too.
			return false
		}
		switch {
		case as != "":
			if !r.importAs(as, as == name, name, r.mods) {
				return false
			}
		default:
			top, _, _ := strings.Cut(name, ".")
			if _, ok := pyModules[top]; !ok {
				return false
			}
			if !r.importAs(top, true, top, r.mods) {
				return false
			}
		}
	}
	return true
}

// importAs records in names, r.mods or r.funcs, that an import binds name to
// what full names. A name has one meaning in the whole program here, so an
// import cannot take one that means something else before it runs: another
// import's, a builtin's that the reader follows, or, under an alias (own is
// false), any builtin's.
func (r *pyReader) importAs(name string, own bool, full string, names map[string]string) bool {
	followed := name == "open" && full != "io.open" || name == "type" || pyBanned[name] || pyOld[name]
	if followed || pyKnown[name] && !own {
		return false
	}
	for _, had := range []string{r.mods[name], r.funcs[name]} {
		if had != "" && had != full {
			return false
		}
	}
	names[name] = full
	return true
}

// fromImport reads from a.b import x as y, z.
func (r *pyReader) fromImport(s []pyTok) bool {
	imp := slices.IndexFunc(s, func(t pyTok) bool { return t.is(pyName, "import") })
	if imp < 0 {
		return false
	}
	mod, as := dotted(s[:imp])
	if mod == "" || as != "" {
		return false
	}
	table, listed := pyModules[mod]
	if !listed {
		return false
	}
	names := s[imp+1:]
	if len(names) > 0 && names[0].is(pyOp, "(") && names[len(names)-1].is(pyOp, ")") {
		names = names[1 : len(names)-1]
	}
	for _, part := range splitTop(names, ",") {
		if len(part) == 0 {
			continue
		}
		attr, alias := dotted(part)
		if attr == "" || attr == "*" || strings.Contains(attr, ".") {
			return false
		}
		if alias == "" {
			alias = attr
		}
		if _, sub := pyModules[mod+"."+attr]; sub {
			if !r.importAs(alias, alias == attr, mod+"."+attr, r.mods) {
				return false
			}
			continue
		}
		if _, ok := table[attr]; !ok {
			return false
		}
		if !r.importAs(alias, alias == attr, mod+"."+attr, r.funcs) {
			return false
		}
	}
	return true
}

// dotted reads a.b.c [as d].
func dotted(s []pyTok) (name, as string) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		t := s[i]
		switch {
		case t.kind == pyName && t.val == "as":
			if i+2 != len(s) || s[i+1].kind != pyName {
				return "", ""
			}
			return b.String(), s[i+1].val
		case t.kind == pyName && i%2 == 0:
			b.WriteString(t.val)
		case t.is(pyOp, ".") && i%2 == 1:
			b.WriteByte('.')
		case t.is(pyOp, "*") && len(s) == 1:
			return "*", ""
		default:
			return "", ""
		}
	}
	return b.String(), ""
}

// bound reports a name the program itself binds.
func (r *pyReader) bound(name string) bool {
	return r.loose[name] || r.binds[name] != nil || r.params[name] != nil
}

// dunder reports a name Python keeps for itself (__builtins__, __class__).
func dunder(name string) bool {
	return strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__")
}

// undefined reports a name that no builtin has and nothing in the program
// binds. Python stops where it is used, with a NameError: it is never called
// and has no attributes.
func (r *pyReader) undefined(name string) bool {
	return !r.bound(name) && r.mods[name] == "" && r.funcs[name] == "" && !pyKnown[name] && !pyBanned[name] && !pyOld[name] &&
		name != "open" && name != "type"
}

// uses checks every name the program uses and collects its writes.
func (r *pyReader) uses() bool {
	depth := 0
	for i := 0; i < len(r.toks); i++ {
		t := r.toks[i]
		switch {
		case t.kind == pyOp && strings.Contains("([{", t.val):
			depth++
		case t.kind == pyOp && strings.Contains(")]}", t.val):
			depth--
		}
		if t.kind != pyName || r.imports[i] {
			continue
		}
		if i > 0 && r.toks[i-1].is(pyOp, ".") {
			if !r.attribute(i) {
				return false
			}
			continue
		}
		if depth > 0 && i+1 < len(r.toks) && r.toks[i+1].is(pyOp, "=") && (r.toks[i-1].is(pyOp, "(") || r.toks[i-1].is(pyOp, ",")) {
			continue // a keyword argument's name
		}
		if pyBanned[t.val] {
			return false
		}
		if dunder(t.val) && !pyKnown[t.val] && !(i > 0 && r.toks[i-1].is(pyName, "def")) && !(i+1 < len(r.toks) && r.toks[i+1].is(pyOp, "=")) {
			return false // more than a class's own method or setting
		}
		called := i+1 < len(r.toks) && r.toks[i+1].is(pyOp, "(")
		switch mod, isMod := r.mods[t.val]; {
		case isMod:
			end, ok := r.moduleUse(i, mod)
			if !ok {
				return false
			}
			i = end
		case r.funcs[t.val] != "":
			if !r.apiUse(i, r.funcs[t.val]) {
				return false
			}
		case t.val == "open":
			if !called || !r.openCall(i+1, nil) {
				return false
			}
		case t.val == "type" && (called || !r.bound("type")):
			if !called || !r.typeCall(i) {
				return false
			}
		case pyOld[t.val] && !r.bound(t.val):
			return false
		}
	}
	return true
}

// typeCall reports a type(x) at i whose result is only shown, named or
// compared. The class of an open file opens another when it is called, so one
// that goes anywhere else cannot be followed.
func (r *pyReader) typeCall(i int) bool {
	end := matchForward(r.toks, i+1)
	if end < 0 {
		return false
	}
	at := func(k int) pyTok {
		if k < 0 || k >= len(r.toks) {
			return pyTok{kind: pyNewline}
		}
		return r.toks[k]
	}
	compares := func(t pyTok) bool {
		return t.is(pyOp, "==") || t.is(pyOp, "!=") || t.is(pyName, "is") || t.is(pyName, "in") || t.is(pyName, "not")
	}
	before, after := at(i-1), at(end+1)
	switch {
	case after.is(pyOp, "."):
		return at(end+2).is(pyName, "__name__")
	case compares(after):
		return true
	case !after.is(pyOp, ")") && !after.is(pyOp, ",") && after.kind != pyNewline:
		return false
	case compares(before):
		return true
	case !before.is(pyOp, "(") && !before.is(pyOp, ","):
		return false
	}
	depth := 0
	for k := i - 1; k > 0; k-- {
		switch {
		case r.toks[k].kind == pyOp && strings.Contains(")]}", r.toks[k].val):
			depth++
		case r.toks[k].kind == pyOp && strings.Contains("([{", r.toks[k].val):
			if depth--; depth < 0 {
				fn := r.toks[k-1]
				return r.toks[k].val == "(" && fn.kind == pyName && slices.Contains([]string{"print", "repr", "str", "format"}, fn.val) &&
					!r.bound(fn.val) && !at(k-2).is(pyOp, ".")
			}
		}
	}
	return false
}

// attribute reads the attribute name at i on a receiver that is not a module.
// One that is neither known (pyAttrs, pyPathWrites) nor the program's own, on
// a value that exists, leaves the program unreadable, and so does __init__ on
// anything but super(): called on an open file, it opens another.
func (r *pyReader) attribute(i int) bool {
	name := r.toks[i].val
	if name == "__init__" {
		if i < 2 || !r.toks[i-2].is(pyOp, ")") {
			return false
		}
		open := matchBack(r.toks, i-2)
		return open > 0 && r.toks[open-1].is(pyName, "super")
	}
	_, writes := pyPathWrites[name]
	own := (r.attrs[name] || r.bound(name)) && !pyUnsafeAttrs[name] && !dunder(name)
	if !pyAttrs[name] && !writes && !own {
		// Not one that leads to the interpreter, in case the name does exist.
		recv := receiver(r.toks, i-1)
		return !dunder(name) && !pyUnsafeAttrs[name] && len(recv) > 0 && recv[0].kind == pyName && r.undefined(recv[0].val)
	}
	return r.method(i)
}

// moduleUse reads mod.attr[.attr...] at i: the attribute chain must stay in
// listed modules and end in a listed attribute. It returns the index of the
// chain's last name.
func (r *pyReader) moduleUse(i int, mod string) (int, bool) {
	j := i
	for {
		if j+2 >= len(r.toks) || !r.toks[j+1].is(pyOp, ".") || r.toks[j+2].kind != pyName {
			return j, false // a module used as a value: it could be called under another name
		}
		attr := r.toks[j+2].val
		j += 2
		if _, sub := pyModules[mod+"."+attr]; sub {
			mod += "." + attr
			continue
		}
		if _, ok := pyModules[mod][attr]; !ok {
			return j, false
		}
		return j, r.apiUse(j, mod+"."+attr)
	}
}

// apiUse reads a use of the listed attribute full (os.remove) whose name
// ends at i.
func (r *pyReader) apiUse(i int, full string) bool {
	mod, attr := full[:strings.LastIndexByte(full, '.')], full[strings.LastIndexByte(full, '.')+1:]
	api := pyModules[mod][attr]
	called := i+1 < len(r.toks) && r.toks[i+1].is(pyOp, "(")
	switch api.kind {
	case pyRead, pyPathType:
		return true
	case pyOpen:
		return called && r.openCall(i+1, nil)
	}
	if !called {
		return false
	}
	args, _, ok := callArgs(r.toks, i+1)
	if !ok {
		return false
	}
	for _, k := range api.args {
		if !r.target(args, k, check.OpWrite) {
			return false
		}
	}
	for _, k := range api.dels {
		if !r.target(args, k, check.OpDelete) {
			return false
		}
	}
	for _, k := range api.reads {
		if k < len(args) {
			r.read(args[k])
		}
	}
	return true
}

// read records a file the program reads: placed when its path resolves,
// else the program has a read the reader could not place.
func (r *pyReader) read(e []pyTok) {
	vals, ok := r.resolve(e, 0)
	if !ok {
		r.unplaced = true
		return
	}
	r.reads = append(r.reads, vals...)
}

// target records positional argument k of a write as a write of op.
func (r *pyReader) target(args [][]pyTok, k int, op string) bool {
	if k >= len(args) {
		return false
	}
	vals, ok := r.resolve(args[k], 0)
	if !ok {
		return false
	}
	for _, v := range vals {
		r.writes = append(r.writes, pyWrite{path: v, op: op})
	}
	return true
}

// openCall reads open(file, mode, ...) at the ( of index open: a write when
// the mode is not a literal that only reads. recv, when set, is the
// receiver of a Path.open, whose arguments start with the mode.
func (r *pyReader) openCall(open int, recv []pyTok) bool {
	args, kw, ok := callArgs(r.toks, open)
	if !ok {
		return false
	}
	file := recv
	modeAt := 0
	if recv == nil {
		if len(args) == 0 {
			file = kw["file"]
		} else {
			file = args[0]
		}
		modeAt = 1
	}
	mode, buffering := kw["mode"], kw["buffering"]
	if mode == nil && len(args) > modeAt {
		mode = args[modeAt]
	}
	if buffering == nil && len(args) > modeAt+1 {
		buffering = args[modeAt+1]
	}
	if buffering != nil && (len(buffering) != 1 || buffering[0].kind != pyNum || strings.Trim(buffering[0].val, "0_") == "") {
		return false // an unbuffered file is of the class that opens files by name
	}
	if mode == nil || len(mode) == 1 && mode[0].kind == pyStr && mode[0].literal && !strings.ContainsAny(mode[0].val, "wax+") {
		// A read.
		if file == nil {
			r.unplaced = true
		} else {
			r.read(file)
		}
		return true
	}
	if file == nil {
		return false
	}
	vals, ok := r.resolve(file, 0)
	if !ok {
		return false
	}
	for _, v := range vals {
		r.writes = append(r.writes, pyWrite{path: v, op: check.OpWrite})
	}
	return true
}

// method reads the attribute name at i on a receiver that is not a module:
// a pathlib write writes its receiver (and a rename's or replace's
// argument), a pathlib alias or a write method that is not called where it is
// named cannot be followed, and anything else (a string's, a list's, a file's
// methods) writes no file of its own.
func (r *pyReader) method(i int) bool {
	name := r.toks[i].val
	if pyAliasing[name] {
		return false
	}
	op, writes := pyPathWrites[name]
	if name == "read_text" || name == "read_bytes" {
		if recv := receiver(r.toks, i-1); len(recv) > 0 {
			r.read(recv)
		} else {
			r.unplaced = true
		}
		return true
	}
	called := i+1 < len(r.toks) && r.toks[i+1].is(pyOp, "(")
	if !writes {
		// A list's, a dict's and a digest's copy() takes no argument; a
		// path's names the file it writes.
		return name != "copy" || called && i+2 < len(r.toks) && r.toks[i+2].is(pyOp, ")")
	}
	if !called {
		return false
	}
	args, kw, ok := callArgs(r.toks, i+1)
	if !ok {
		return false
	}
	switch name {
	case "rename":
		if len(args) != 1 || len(kw) > 0 {
			return false
		}
	case "replace":
		// Path.replace(target) takes one argument; str.replace(old, new) two
		// or three, and a date's only keywords of its own.
		if kw["target"] != nil {
			return false
		}
		if len(args) != 1 || len(kw) > 0 {
			return true
		}
	case "open":
		recv := receiver(r.toks, i-1)
		if len(recv) == 0 {
			return false
		}
		return r.openCall(i+1, recv)
	}
	recv := receiver(r.toks, i-1)
	if len(recv) == 0 {
		return false
	}
	vals, ok := r.resolve(recv, 0)
	if !ok {
		return false
	}
	for _, v := range vals {
		r.writes = append(r.writes, pyWrite{path: v, op: op})
	}
	if name == "replace" || name == "rename" {
		return r.target(args, 0, check.OpWrite)
	}
	return true
}

// receiver is the primary expression that ends just before the dot at
// index dot: names, strings, dots and balanced brackets, back to an
// operator, a comma or the statement's start.
func receiver(toks []pyTok, dot int) []pyTok {
	j := dot - 1
	for j >= 0 {
		t := toks[j]
		switch {
		case t.kind == pyName || t.kind == pyStr:
			if j > 0 && toks[j-1].is(pyOp, ".") {
				j -= 2
				continue
			}
			return toks[j:dot]
		case t.is(pyOp, ")") || t.is(pyOp, "]"):
			open := matchBack(toks, j)
			if open < 0 {
				return nil
			}
			j = open - 1
			if j >= 0 && (toks[j].kind == pyName || toks[j].is(pyOp, ")") || toks[j].is(pyOp, "]")) {
				continue
			}
			return toks[open:dot]
		default:
			return nil
		}
	}
	return nil
}

// matchBack is the index of the bracket that closes at index j.
func matchBack(toks []pyTok, j int) int {
	depth := 0
	for k := j; k >= 0; k-- {
		switch {
		case toks[k].kind == pyOp && strings.Contains(")]}", toks[k].val):
			depth++
		case toks[k].kind == pyOp && strings.Contains("([{", toks[k].val):
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}

// callArgs splits the call whose ( is at open into positional and keyword
// arguments.
func callArgs(toks []pyTok, open int) (args [][]pyTok, kw map[string][]pyTok, ok bool) {
	depth := 0
	end := -1
	for k := open; k < len(toks); k++ {
		switch {
		case toks[k].kind == pyOp && strings.Contains("([{", toks[k].val):
			depth++
		case toks[k].kind == pyOp && strings.Contains(")]}", toks[k].val):
			depth--
		}
		if depth == 0 {
			end = k
			break
		}
	}
	if end < 0 {
		return nil, nil, false
	}
	kw = map[string][]pyTok{}
	for _, a := range splitTop(toks[open+1:end], ",") {
		switch {
		case len(a) == 0:
		case len(a) >= 2 && a[0].kind == pyName && a[1].is(pyOp, "="):
			kw[a[0].val] = a[2:]
		case a[0].is(pyOp, "*") || a[0].is(pyOp, "**"):
			return nil, nil, false // unpacked arguments: which is which cannot be told
		default:
			args = append(args, a)
		}
	}
	return args, kw, true
}

// splitTop splits s at each top-level sep.
func splitTop(s []pyTok, sep string) [][]pyTok {
	var out [][]pyTok
	depth, start := 0, 0
	for k, t := range s {
		switch {
		case t.kind == pyOp && strings.Contains("([{", t.val):
			depth++
		case t.kind == pyOp && strings.Contains(")]}", t.val):
			depth--
		case depth == 0 && t.is(pyOp, sep):
			out = append(out, s[start:k])
			start = k + 1
		}
	}
	return append(out, s[start:])
}

// resolve is the literal paths an expression can be, or ok false.
func (r *pyReader) resolve(e []pyTok, depth int) ([]string, bool) {
	if depth > 8 || len(e) == 0 {
		return nil, false
	}
	// The + operator, which binds looser than /, joins strings.
	if parts := splitTop(e, "+"); len(parts) > 1 {
		vals := []string{""}
		for _, p := range parts {
			got, ok := r.resolve(p, depth+1)
			if !ok {
				return nil, false
			}
			var next []string
			for _, a := range vals {
				for _, b := range got {
					next = append(next, a+b)
				}
			}
			if len(next) > maxPyValues {
				return nil, false
			}
			vals = next
		}
		return vals, true
	}
	// The / operator joins paths.
	if parts := splitTop(e, "/"); len(parts) > 1 {
		vals := []string{""}
		for k, p := range parts {
			got, ok := r.resolve(p, depth+1)
			if !ok {
				return nil, false
			}
			var next []string
			for _, a := range vals {
				for _, b := range got {
					if k == 0 {
						next = append(next, b)
					} else {
						next = append(next, joinPy(a, b))
					}
				}
			}
			if len(next) > maxPyValues {
				return nil, false
			}
			vals = next
		}
		return vals, true
	}
	if e[0].is(pyOp, "(") && matchForward(e, 0) == len(e)-1 {
		return r.resolve(e[1:len(e)-1], depth+1)
	}
	// Adjacent string literals concatenate.
	if slices.IndexFunc(e, func(t pyTok) bool { return t.kind != pyStr || !t.literal }) < 0 {
		var b strings.Builder
		for _, t := range e {
			b.WriteString(t.val)
		}
		return []string{b.String()}, true
	}
	if len(e) == 1 && e[0].kind == pyName {
		return r.resolveName(e[0].val, depth)
	}
	// sys.argv[k]: the command's literal operand.
	if len(e) == 6 && e[0].kind == pyName && r.mods[e[0].val] == "sys" && e[1].is(pyOp, ".") && e[2].is(pyName, "argv") &&
		e[3].is(pyOp, "[") && e[4].kind == pyNum && e[5].is(pyOp, "]") {
		k, err := strconv.Atoi(e[4].val)
		if err != nil || k < 1 || k >= len(r.argv) || r.argv[k] == "" {
			return nil, false
		}
		return []string{r.argv[k]}, true
	}
	// A call or method chain: name(...)[.method(...)...].
	return r.resolveCall(e, depth)
}

// resolveName is every value a name's bindings resolve to.
func (r *pyReader) resolveName(name string, depth int) ([]string, bool) {
	bs, ps := r.binds[name], r.params[name]
	if r.loose[name] || len(bs)+len(ps) == 0 {
		return nil, false
	}
	var out []string
	for _, b := range bs {
		got, ok := r.resolve(b, depth+1)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	for _, p := range ps {
		got, ok := r.paramValues(p, depth)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxPyValues {
		return nil, false
	}
	return out, true
}

// resolveCall resolves Path(x), os.path.join(...), expanduser(x),
// abspath(x), str(x), Path.home(), and a value's .resolve(), .absolute(),
// .expanduser() and .parent.
func (r *pyReader) resolveCall(e []pyTok, depth int) ([]string, bool) {
	// A trailing method or attribute on a value.
	if n := len(e); n >= 3 {
		switch {
		case e[n-1].is(pyOp, ")") && n >= 4 && e[n-2].is(pyOp, "(") && e[n-3].kind == pyName && e[n-4].is(pyOp, "."):
			base := e[:n-4]
			switch e[n-3].val {
			case "resolve", "absolute":
				return r.resolve(base, depth+1)
			case "expanduser":
				vals, ok := r.resolve(base, depth+1)
				return r.expandAll(vals), ok
			case "home":
				if r.pathType(base) && r.home != "" {
					return []string{r.home}, true
				}
			case "cwd":
				if r.pathType(base) {
					return []string{"."}, true
				}
			}
		case e[n-1].is(pyName, "parent") && e[n-2].is(pyOp, "."):
			vals, ok := r.resolve(e[:n-2], depth+1)
			for k := range vals {
				vals[k] = filepath.Dir(vals[k])
			}
			return vals, ok
		}
	}
	// fn(args) where fn is a name or a module attribute chain.
	open := slices.IndexFunc(e, func(t pyTok) bool { return t.is(pyOp, "(") })
	if open < 1 || matchForward(e, open) != len(e)-1 {
		return nil, false
	}
	fn := r.callee(e[:open])
	args, kw, ok := callArgs(e, open)
	if !ok || len(kw) > 0 {
		return nil, false
	}
	one := func() ([]string, bool) {
		if len(args) != 1 {
			return nil, false
		}
		return r.resolve(args[0], depth+1)
	}
	switch fn {
	case "pathlib.Path", "pathlib.PurePath", "pathlib.PosixPath", "pathlib.PurePosixPath":
		if len(args) == 0 {
			return []string{"."}, true
		}
		return r.joinArgs(args, depth)
	case "os.path.join", "posixpath.join":
		return r.joinArgs(args, depth)
	case "os.path.expanduser", "posixpath.expanduser":
		vals, ok := one()
		return r.expandAll(vals), ok
	case "os.path.abspath", "os.path.normpath", "os.path.realpath", "posixpath.abspath", "posixpath.normpath",
		"posixpath.realpath", "os.fspath", "str":
		return one()
	case "os.path.dirname", "posixpath.dirname":
		vals, ok := one()
		for k := range vals {
			vals[k] = filepath.Dir(vals[k])
		}
		return vals, ok
	}
	return nil, false
}

// callee names what a call's function expression is: a listed module
// attribute by its full name, str, or "".
func (r *pyReader) callee(f []pyTok) string {
	if len(f) == 1 && f[0].kind == pyName {
		switch {
		case r.funcs[f[0].val] != "":
			return r.funcs[f[0].val]
		case f[0].val == "str" && r.binds["str"] == nil && !r.loose["str"]:
			return "str"
		}
		return ""
	}
	if len(f) < 3 || f[0].kind != pyName || len(f)%2 == 0 {
		return ""
	}
	mod, ok := r.mods[f[0].val]
	if !ok {
		return ""
	}
	full := mod
	for k := 1; k < len(f); k += 2 {
		if !f[k].is(pyOp, ".") || f[k+1].kind != pyName {
			return ""
		}
		full += "." + f[k+1].val
	}
	return full
}

// pathType reports an expression that names a pathlib path class.
func (r *pyReader) pathType(e []pyTok) bool {
	switch fn := r.callee(e); {
	case len(e) == 1 && strings.HasPrefix(r.funcs[e[0].val], "pathlib."):
		return true
	default:
		return strings.HasPrefix(fn, "pathlib.")
	}
}

// joinArgs joins each argument's values in order.
func (r *pyReader) joinArgs(args [][]pyTok, depth int) ([]string, bool) {
	vals := []string{""}
	for k, a := range args {
		got, ok := r.resolve(a, depth+1)
		if !ok {
			return nil, false
		}
		var next []string
		for _, x := range vals {
			for _, y := range got {
				if k == 0 {
					next = append(next, y)
				} else {
					next = append(next, joinPy(x, y))
				}
			}
		}
		if len(next) > maxPyValues {
			return nil, false
		}
		vals = next
	}
	return vals, true
}

// joinPy joins as os.path.join does: an absolute element starts over.
func joinPy(a, b string) string {
	if filepath.IsAbs(b) || a == "" {
		return b
	}
	return filepath.Join(a, b)
}

// expandAll expands a leading ~ in each value against the user's home. A
// value it cannot expand (no home, ~user) stays, and a relative ~ path
// names a directory called ~ under the working directory, as Python's
// expanduser would leave it.
func (r *pyReader) expandAll(vals []string) []string {
	for k, v := range vals {
		switch {
		case r.home == "":
		case v == "~":
			vals[k] = r.home
		case strings.HasPrefix(v, "~/"):
			vals[k] = r.home + v[1:]
		}
	}
	return vals
}

// matchForward is the index of the bracket that closes the one at open.
func matchForward(toks []pyTok, open int) int {
	depth := 0
	for k := open; k < len(toks); k++ {
		switch {
		case toks[k].kind == pyOp && strings.Contains("([{", toks[k].val):
			depth++
		case toks[k].kind == pyOp && strings.Contains(")]}", toks[k].val):
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return -1
}
