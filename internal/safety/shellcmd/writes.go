package shellcmd

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Writes lists the files the parsed command writes, deletes or renames. The
// second value is false when that cannot be known: a parse that is itself
// unavailable, a non-literal destination, a relative destination after a cd
// to a non-literal, a patch whose files are named inside the patch, or an
// interpreter running an inline script. False means "could not tell", never
// "not writing".
func Writes(p Parsed) ([]check.FileChange, bool) {
	if p.Unavailable {
		return nil, false
	}
	var out []check.FileChange
	for _, c := range p.CallsByDirectory {
		for _, r := range c.Redirects {
			if !r.Output() {
				continue
			}
			if !r.Literal {
				return nil, false
			}
			fc, ok := wordChange(c, r.Target, r.GlobDir, r.Glob, check.OpWrite)
			if !ok {
				return nil, false
			}
			out = append(out, fc)
		}
		got, ok := callWrites(c)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	return out, true
}

func writeRedirect(r Redirect) bool {
	switch r.Op {
	case ">", ">>", ">|", "&>", "&>>", "<>":
		return true
	case ">&":
		return r.Target != "-" && strings.Trim(r.Target, "0123456789") != ""
	}
	return false
}

func ignoredDevice(p string) bool {
	switch p {
	case "/dev/null", "/dev/stdout", "/dev/stderr", "/dev/tty":
		return true
	}
	return strings.HasPrefix(p, "/dev/fd/")
}

func change(c Call, path, op string) (check.FileChange, bool) {
	if path == "" {
		return check.FileChange{}, false
	}
	if !filepath.IsAbs(path) {
		if c.Cwd == "" {
			return check.FileChange{}, false
		}
		path = filepath.Join(c.Cwd, path)
	}
	path = filepath.Clean(path)
	return check.FileChange{Path: path, CanonicalPath: check.CanonicalPath(path, "/", ""), Op: op, Coverage: check.CoveragePathOnly}, true
}

// wordChange is the change a literal path word makes: the path it names, or,
// for a glob, a Possible change at the directory its matches lie in, so a
// reader placing the change never takes the pattern's text for a path.
func wordChange(c Call, word, globDir string, glob bool, op string) (check.FileChange, bool) {
	if !glob {
		return change(c, word, op)
	}
	fc, ok := change(c, globDir, op)
	fc.Possible = ok
	return fc, ok
}

// operandsFrom returns the operands from index from on, failing on a
// non-literal one.
func operandsFrom(c Call, from int, op string) ([]check.FileChange, bool) {
	var out []check.FileChange
	for i := from; i < len(c.Operands); i++ {
		got, ok := operandAt(c, i, op)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	return out, true
}

func operandAt(c Call, i int, op string) ([]check.FileChange, bool) {
	if i < 0 || i >= len(c.Operands) {
		return nil, true
	}
	if !c.OperandLiteral(i) {
		return nil, false
	}
	dir, glob := c.OperandGlob(i)
	fc, ok := wordChange(c, c.Operands[i], dir, glob, op)
	if !ok {
		return nil, false
	}
	return []check.FileChange{fc}, true
}

func flagPath(c Call, flag, op string) ([]check.FileChange, bool) {
	vals := c.FlagArgs[flag]
	if len(vals) == 0 {
		return nil, true
	}
	if !c.FlagArgLiteral(flag, len(vals)-1) {
		return nil, false
	}
	dir, glob := c.FlagArgGlob(flag, len(vals)-1)
	fc, ok := wordChange(c, vals[len(vals)-1], dir, glob, op)
	if !ok {
		return nil, false
	}
	return []check.FileChange{fc}, true
}

// The program knowledge every check shares (Writes, Effect, ReadsOnly) is
// these tables, beside the parser that reads the calls they judge. A name
// list anywhere else in the checks is a second copy that will disagree.
var (
	// modelled are the programs callWrites reads the writes of; for any
	// other, an empty answer from Writes means only that it found no shell
	// redirect, not that the program writes nothing.
	modelled = map[string]bool{
		"tee": true, "touch": true, "truncate": true, "mkdir": true, "rm": true, "rmdir": true, "unlink": true, "shred": true,
		"cp": true, "install": true, "mv": true, "ln": true, "dd": true, "sed": true, "chmod": true, "chown": true,
		"chgrp": true, "chflags": true, "git": true, "curl": true, "wget": true, "patch": true, "find": true,
		"sort": true, "uniq": true, "rsync": true, "ditto": true, "tar": true, "unzip": true, "awk": true, "gawk": true,
	}
	// readOnlyPrograms print what they read and write no file, whatever
	// their arguments; ReadsOnly checks the options of some further. None
	// runs another program either: RunsOnlyItself relies on that, so a
	// program that can (less, man, an editor) does not belong here.
	readOnlyPrograms = map[string]bool{
		"cat": true, "head": true, "tail": true, "wc": true, "ls": true, "stat": true, "du": true,
		"grep": true, "egrep": true, "fgrep": true, "jq": true, "diff": true, "cmp": true, "comm": true,
		"cut": true, "nl": true, "tac": true, "rev": true, "sort": true, "uniq": true,
		"shasum": true, "sha1sum": true, "sha224sum": true, "sha256sum": true, "sha384sum": true, "sha512sum": true,
		"md5": true, "md5sum": true, "cksum": true, "b2sum": true,
		"basename": true, "dirname": true, "realpath": true, "readlink": true,
		"echo": true, "test": true, "[": true, "pwd": true, "which": true, "true": true, "false": true,
		"printf": true, "tr": true, "file": true, "seq": true, "column": true, "id": true, "whoami": true, "uname": true,
		"sw_vers": true, "printenv": true, "type": true, "ps": true, "pgrep": true, "lsof": true, "sleep": true,
		"exit": true, "return": true, "break": true, "continue": true, ":": true,
	}
	// gitReadOnly are the git subcommands that only read the repository
	// (gitReadsOnly also reads branch, stash and remote's listing forms).
	gitReadOnly = map[string]bool{
		"log": true, "status": true, "diff": true, "show": true, "rev-parse": true, "rev-list": true,
		"ls-files": true, "ls-tree": true, "cat-file": true, "blame": true, "grep": true, "describe": true,
		"shortlog": true, "merge-base": true, "name-rev": true, "for-each-ref": true, "show-ref": true,
		"diff-tree": true, "diff-files": true, "diff-index": true, "count-objects": true, "check-ignore": true,
		"whatchanged": true, "version": true, "var": true,
	}
	// gitReadGlobals are git's global options that leave a reading
	// subcommand reading: where it runs and whether it pages, never -c or
	// --exec-path, which run what they name, nor --git-dir or --work-tree,
	// which make any folder a repository whose configuration names programs.
	gitReadGlobals = map[string]bool{
		"C": true, "no-pager": true, "paginate": true, "namespace": true, "bare": true,
	}
)

func callWrites(c Call) ([]check.FileChange, bool) {
	if isPowerShell(c.Name) {
		return powerShellWrites(c)
	}
	n := len(c.Operands)
	switch c.Name {
	case "chflags":
		return operandsFrom(c, 1, check.OpWrite)
	case "tee", "touch", "truncate", "mkdir":
		return operandsFrom(c, 0, check.OpWrite)
	case "rm", "rmdir", "unlink", "shred":
		return operandsFrom(c, 0, check.OpDelete)
	case "cp", "install":
		if c.Name == "install" && c.Flags["d"] {
			return operandsFrom(c, 0, check.OpWrite)
		}
		if len(c.FlagArgs["t"]) > 0 {
			return flagPath(c, "t", check.OpWrite)
		}
		if n < 2 {
			return nil, true
		}
		return operandAt(c, n-1, check.OpWrite)
	case "mv":
		return moveWrites(c, 0)
	case "ln":
		if len(c.FlagArgs["t"]) > 0 {
			return flagPath(c, "t", check.OpWrite)
		}
		if n == 1 {
			if !c.OperandLiteral(0) {
				return nil, false
			}
			fc, ok := change(c, filepath.Base(c.Operands[0]), check.OpWrite)
			if !ok {
				return nil, false
			}
			return []check.FileChange{fc}, true
		}
		return operandAt(c, n-1, check.OpWrite)
	case "dd":
		for i, o := range c.Operands {
			if !c.OperandLiteral(i) {
				return nil, false
			}
			if p, found := strings.CutPrefix(o, "of="); found {
				fc, ok := change(c, p, check.OpWrite)
				if !ok {
					return nil, false
				}
				return []check.FileChange{fc}, true
			}
		}
		return nil, true
	case "sed":
		return sedWrites(c)
	case "chmod", "chown", "chgrp":
		from := 1
		if len(c.FlagArgs["reference"]) > 0 {
			from = 0
		}
		return operandsFrom(c, from, check.OpWrite)
	case "git":
		if n == 0 {
			return nil, true
		}
		switch c.Operands[0] {
		case "log", "diff", "show":
			return flagPath(c, "output", check.OpWrite)
		case "apply", "am":
			return nil, false
		case "mv":
			return moveWrites(c, 1)
		case "checkout":
			return gitCheckoutWrites(c)
		case "restore":
			if c.Flags["staged"] && !c.Flags["worktree"] {
				return nil, true
			}
			return operandsFrom(c, 1, check.OpWrite)
		case "rm":
			if c.Flags["cached"] {
				return nil, true
			}
			return operandsFrom(c, 1, check.OpDelete)
		}
		return nil, true
	case "curl":
		return curlWrites(c)
	case "wget":
		return wgetWrites(c)
	case "patch":
		return nil, false
	case "find":
		return findWrites(c)
	case "sort":
		return flagPath(reread(c, sortTable), "output", check.OpWrite)
	case "uniq":
		r := reread(c, uniqTable)
		if len(r.Operands) < 2 || r.Operands[1] == "-" {
			return nil, true
		}
		return operandAt(r, 1, check.OpWrite)
	case "rsync":
		return rsyncWrites(c)
	case "ditto":
		if n < 2 {
			return nil, true
		}
		return operandAt(c, n-1, check.OpWrite)
	case "tar":
		return tarWrites(c)
	case "unzip":
		return unzipWrites(c)
	case "awk", "gawk":
		return awkWrites(c)
	}
	if inlineScript(c) {
		// A Python program whose every write is read (pythonWrites) writes
		// just those files; any other inline code could write anything.
		return pythonWrites(c)
	}
	edits, _ := inPlaceEdits(c)
	if slices.ContainsFunc(edits, func(fc check.FileChange) bool { return fc.Coverage == check.CoverageUnavailable }) {
		return nil, false
	}
	return edits, true
}

// inPlaceOptions is a call of Perl or Ruby under -i, read by its options. A
// variable before them can be empty or hold more of them (perl $OPTS -i), and
// the call is then read without it.
func inPlaceOptions(c Call) (r Call, ok bool) {
	table := map[string]*flagTable{"perl": perlTable, "ruby": rubyTable}[baseInterpreter(c.Name)]
	if table == nil {
		return c, false
	}
	// Each pass reads every word, so the last one takes all such words away.
	for pass := 0; ; pass++ {
		r = rereadOptions(c, table)
		if r.Flags["i"] || len(r.opIdx) == 0 || !c.nonLit[r.opIdx[0]] || pass > maxOptionPasses {
			return r, r.Flags["i"]
		}
		at := r.opIdx[0]
		program := slices.ContainsFunc(c.Argv[at+1:], evalOption.MatchString)
		kept := c
		kept.Argv, kept.nonLit, kept.globs = slices.Clone(c.Argv[:at]), map[int]bool{}, map[int]string{}
		for k := 1; k < at; k++ {
			kept.keep(c, k, k)
		}
		dropping := true
		for k := at; k < len(c.Argv); k++ {
			if dropping && c.nonLit[k] && mayBeOptions(c.Argv[k], program) {
				continue
			}
			if k == at {
				return r, false
			}
			dropping = pass == maxOptionPasses
			kept.Argv = append(kept.Argv, c.Argv[k])
			kept.keep(c, k, len(kept.Argv)-1)
		}
		c = kept
	}
}

const maxOptionPasses = 4

// keep copies what is known of word from of c for word to.
func (k *Call) keep(c Call, from, to int) {
	if c.nonLit[from] {
		k.nonLit[to] = true
	}
	if g, ok := c.globs[from]; ok {
		k.globs[to] = g
	}
}

// inPlaceEdits are the files Perl or Ruby rewrites under -i: each operand, or
// each after the first when that is the program's file (no -e), and the copy
// that a suffix (-i.bak) keeps of it. Perl puts the file for each * in the
// suffix, which can name another folder (-i'old/*'). A file that is
// only known when the shell runs is an unavailable change. ok is false for any
// other call. What the program itself writes is not read here.
func inPlaceEdits(c Call) (files []check.FileChange, ok bool) {
	program := baseInterpreter(c.Name)
	r, ok := inPlaceOptions(c)
	if !ok {
		return nil, false
	}
	// ruby -C changes the folder first.
	for i, dir := range r.FlagArgs["C"] {
		if program != "ruby" {
			break
		}
		to, known := change(r, dir, check.OpWrite)
		if r.Cwd = ""; known && r.FlagArgLiteral("C", i) {
			r.Cwd = to.Path
		}
	}
	from := 1
	if r.Flags["e"] || r.Flags["E"] && program != "ruby" {
		from = 0
	}
	suffix, suffixKnown := "", true
	if n := len(r.FlagArgs["i"]); n > 0 {
		suffix, suffixKnown = r.FlagArgs["i"][n-1], r.FlagArgLiteral("i", n-1)
	}
	unread := check.FileChange{Op: check.OpWrite, Coverage: check.CoverageUnavailable}
	for i := from; i < len(r.Operands); i++ {
		got, known := operandAt(r, i, check.OpWrite)
		if !known || slices.ContainsFunc(c.placeholders, func(p string) bool { return p != "" && strings.Contains(r.Operands[i], p) }) {
			files = append(files, unread)
			continue
		}
		files = append(files, got...)
		star := program != "ruby" && strings.Contains(suffix, "*")
		_, glob := r.OperandGlob(i)
		switch {
		case suffix == "":
			continue
		case glob && !star && suffixKnown:
			continue // beside the file, in the folder already reported
		}
		name := r.Operands[i] + suffix
		if star {
			name = strings.ReplaceAll(suffix, "*", r.Operands[i])
		}
		backup, known := change(r, name, check.OpWrite)
		if !known || glob || !suffixKnown {
			backup = unread
		}
		files = append(files, backup)
	}
	return files, true
}

// hexSeparator is Perl's -0xHHH, whose digits are not options.
var hexSeparator = regexp.MustCompile(`^-0[xX][0-9a-fA-F]+`)

// onlyExpansion is a word that is one variable or command substitution and no
// other text.
var onlyExpansion = regexp.MustCompile("^(?:\\$(?:[A-Za-z0-9_@*]+|\\{[^{}]*\\}|\\([^()]*\\))|`[^`]*`)$")

// mayBeOptions reports that a word of a Perl or Ruby call, known only when it
// runs, may hold options or nothing. In quotes it is one word, and the program's
// file unless an option after it gives the program (-e).
func mayBeOptions(word string, program bool) bool {
	return onlyExpansion.MatchString(word) || program && onlyExpansion.MatchString(strings.Trim(word, `"`))
}

var evalOption = regexp.MustCompile(`^-[A-Za-z0-9]*[eE]$`)

// rubyLevel is Ruby's -W0 or -Ku, which more options can follow in one word.
var rubyLevel = regexp.MustCompile(`^(-[aclnpsSvw]*)(?:W[0-2]?|K[a-zA-Z])([^:]|$)`)

// rereadOptions is reread where a word that is only partly known but spells an
// option (-I"$LIB") is that option and not the operand. Its value stays
// non-literal.
func rereadOptions(c Call, t *flagTable) Call {
	words := slices.Clone(c.Argv[1:])
	lit := make([]bool, len(words))
	for i, w := range words {
		if c.nonLit[i+1] && (strings.HasPrefix(w, `"-`) || strings.HasPrefix(w, "'-")) {
			w = w[1:] // "-I$LIB"
		}
		lit[i] = !c.nonLit[i+1] || len(w) > 1 && w[0] == '-' && !strings.ContainsRune("$`\"'", rune(w[1]))
		words[i] = hexSeparator.ReplaceAllString(w, "-0")
		if t == rubyTable {
			words[i] = rubyLevel.ReplaceAllString(words[i], "${1}w${2}")
		}
	}
	r := rereadWords(c, t, words, lit)
	r.globs, r.nonLit = c.globs, c.nonLit
	return r
}

// EditsInPlace reports a program that rewrites the files it names by a script:
// sed -i, and Perl or Ruby with -i.
func EditsInPlace(c Call) bool {
	_, ok := inPlaceOptions(c)
	return ok || c.Name == "sed"
}

// Tables for commands whose flags Parse keeps verbatim but whose writes
// depend on them; reread applies one.
var (
	sortTable = newTable("o=output k=key t=field-separator T=temporary-directory S=buffer-size b d f g h i M n R r s u V c C z m",
		"output key field-separator temporary-directory buffer-size compress-program random-source files0-from parallel batch-size sort",
		"output key field-separator temporary-directory buffer-size compress-program random-source files0-from parallel batch-size sort").withAbbrev()
	uniqTable = newTable("f=skip-fields s=skip-chars w=check-chars c d D i u z",
		"skip-fields skip-chars check-chars count repeated all-repeated ignore-case unique zero-terminated group", "skip-fields skip-chars check-chars").withAbbrev()
	tarTable = newTable("x=extract c=create t=list r=append u=update A=catenate d=diff f=file C=directory O=to-stdout T=files-from X=exclude-from b=blocking-factor H=format I=use-compress-program N=newer L=tape-length V=label g=listed-incremental z j J Z a v p k m P h",
		"extract get=extract create list append update catenate diff file directory to-stdout files-from exclude-from exclude blocking-factor format use-compress-program newer tape-length label listed-incremental strip-components transform owner group mode mtime",
		"file directory files-from exclude-from exclude blocking-factor format use-compress-program newer tape-length label listed-incremental strip-components transform owner group mode mtime").withAbbrev()
	unzipTable = newTable("d=exdir l t p c v z Z o n q j x f u a b C L M X K V D U W", "", "exdir")
	// Perl and Ruby read no option after their first operand, and -i, -F and
	// the like take only the rest of their own word.
	perlTable = newTable("e E M m I i F C D d x", "", "e E M m I").withAttached("i", "F", "C", "D", "d", "x").withOperandsLast()
	rubyTable = newTable("e r I C X=C E i F K W x", "encoding external-encoding internal-encoding enable disable parser backtrace-limit", "e r I C E encoding external-encoding internal-encoding enable disable parser backtrace-limit").
			withAttached("i", "F", "K", "W", "x").withOperandsLast()
	awkTable = newTable("F=field-separator v=assign f=file i=include l=load E=exec e=source",
		"field-separator assign file include load exec source", "field-separator assign file include load exec source").withAbbrev()
)

var (
	// oldStyleTar is tar's first argument written without a dash (tar xzf
	// a.tgz): bundled letters whose values follow in order.
	oldStyleTar = regexp.MustCompile(`^[A-Za-z]*[Acdrtux][A-Za-z]*$`)
	// awkAssign is an awk operand that sets a variable rather than naming a
	// file.
	awkAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// reread is c with its arguments read by table t.
func reread(c Call, t *flagTable) Call {
	words := c.Argv[1:]
	lit := make([]bool, len(words))
	for i := range words {
		lit[i] = !c.nonLit[i+1]
	}
	r := rereadWords(c, t, words, lit)
	r.globs = c.globs
	return r
}

// rereadWords is c with words, standing for its arguments, read by table t.
func rereadWords(c Call, t *flagTable, words []string, lit []bool) Call {
	r := Call{Argv: append([]string{c.Argv[0]}, words...), Name: c.Name, Cwd: c.Cwd, nonLit: map[int]bool{}}
	for i, l := range lit {
		if !l {
			r.nonLit[i+1] = true
		}
	}
	var fr flagResult
	parseFlags(t, words, lit, 1, &fr)
	r.Flags, r.FlagArgs, r.Operands, r.opIdx, r.flagArgIdx = fr.flags, fr.flagArgs, fr.operands, fr.opIdx, fr.flagArgIdx
	return r
}

// rsyncWrites is rsync's local destination, and its sources when
// --remove-source-files deletes them.
func rsyncWrites(c Call) ([]check.FileChange, bool) {
	n := len(c.Operands)
	if n < 2 {
		return nil, true
	}
	var dest, srcs []check.FileChange
	for i := range n {
		op := check.OpDelete
		switch {
		case i == n-1:
			op = check.OpWrite
		case !c.Flags["remove-source-files"]:
			continue
		}
		if c.OperandLiteral(i) && remotePath(c.Operands[i]) {
			continue
		}
		got, ok := operandAt(c, i, op)
		if !ok {
			return nil, false
		}
		if op == check.OpWrite {
			dest = got
		} else {
			srcs = append(srcs, got...)
		}
	}
	return append(dest, srcs...), true
}

// remotePath is an rsync operand on another host (host:path, rsync://).
func remotePath(p string) bool {
	if strings.HasPrefix(p, "rsync://") {
		return true
	}
	i := strings.IndexByte(p, ':')
	return i > 0 && !strings.Contains(p[:i], "/")
}

// workingDir is a write of the call's whole working directory.
func workingDir(c Call) ([]check.FileChange, bool) {
	fc, ok := change(c, ".", check.OpWrite)
	if !ok {
		return nil, false
	}
	return []check.FileChange{fc}, true
}

// tarWrites is the archive a create writes (tarArchive), the files
// --remove-files deletes, or the directory an extract writes into: each -C
// directory, or the working directory.
func tarWrites(c Call) ([]check.FileChange, bool) {
	r := reread(c, tarTable)
	if len(c.Argv) > 1 && !c.nonLit[1] && oldStyleTar.MatchString(c.Argv[1]) {
		words, lit := unbundleTar(c)
		r = rereadWords(c, tarTable, words, lit)
	}
	dirs := r.FlagArgs["directory"]
	var out []check.FileChange
	if r.Flags["create"] || r.Flags["append"] || r.Flags["update"] || r.Flags["catenate"] {
		got, ok := tarArchive(r)
		if !ok {
			return nil, false
		}
		out = got
	}
	if r.Flags["remove-files"] {
		got, ok := tarRemoved(r, dirs)
		if !ok {
			return nil, false
		}
		return append(out, got...), true
	}
	if out != nil || !r.Flags["extract"] || r.Flags["to-stdout"] {
		return out, true
	}
	if len(dirs) == 0 {
		return workingDir(r)
	}
	for i, d := range dirs {
		if !r.FlagArgLiteral("directory", i) {
			return nil, false
		}
		fc, ok := change(r, d, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	return out, true
}

// tarArchive is the archive a create, append, update or catenate writes:
// its last -f, read in the directory tar starts in (-C moves only the
// members). With no -f, or -f -, the archive goes to standard output or the
// default device.
func tarArchive(r Call) ([]check.FileChange, bool) {
	files := r.FlagArgs["file"]
	if len(files) == 0 || files[len(files)-1] == "-" {
		return nil, true
	}
	return flagPath(r, "file", check.OpWrite)
}

// tarRemoved are the files tar --remove-files deletes once archived: its
// operands, under the last -C directory when there is one.
func tarRemoved(r Call, dirs []string) ([]check.FileChange, bool) {
	if len(dirs) > 0 {
		if !r.FlagArgLiteral("directory", len(dirs)-1) {
			return nil, false
		}
		fc, ok := change(r, dirs[len(dirs)-1], check.OpWrite)
		if !ok {
			return nil, false
		}
		r.Cwd = fc.Path
	}
	return operandsFrom(r, 0, check.OpDelete)
}

// unbundleTar is c's arguments with an old-style first argument rewritten
// as dashed flags, each value-taking letter followed by the next argument.
func unbundleTar(c Call) ([]string, []bool) {
	letters := c.Argv[1]
	var words []string
	var lit []bool
	k := 2
	for i := 0; i < len(letters); i++ {
		words, lit = append(words, "-"+letters[i:i+1]), append(lit, true)
		if tarTable.takes[tarTable.short[letters[i]]] && k < len(c.Argv) {
			words, lit = append(words, c.Argv[k]), append(lit, !c.nonLit[k])
			k++
		}
	}
	for ; k < len(c.Argv); k++ {
		words, lit = append(words, c.Argv[k]), append(lit, !c.nonLit[k])
	}
	return words, lit
}

// unzipWrites is the directory unzip extracts into (-d, or the working
// directory); listing, testing and printing write nothing.
func unzipWrites(c Call) ([]check.FileChange, bool) {
	r := reread(c, unzipTable)
	for _, f := range []string{"l", "t", "p", "c", "v", "z", "Z"} {
		if r.Flags[f] {
			return nil, true
		}
	}
	if len(r.FlagArgs["exdir"]) > 0 {
		return flagPath(r, "exdir", check.OpWrite)
	}
	return workingDir(r)
}

// awkWrites are the files gawk's inplace extension (-i inplace) rewrites:
// every operand after the program that is not a variable assignment.
func awkWrites(c Call) ([]check.FileChange, bool) {
	r := reread(c, awkTable)
	if !slices.ContainsFunc(r.FlagArgs["include"], func(s string) bool { return s == "inplace" || s == "inplace.awk" }) {
		return nil, true
	}
	from := 1
	if len(r.FlagArgs["file"]) > 0 || len(r.FlagArgs["source"]) > 0 || len(r.FlagArgs["exec"]) > 0 {
		from = 0
	}
	var out []check.FileChange
	for i := from; i < len(r.Operands); i++ {
		if r.OperandLiteral(i) && (r.Operands[i] == "-" || awkAssign.MatchString(r.Operands[i])) {
			continue
		}
		got, ok := operandAt(r, i, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	return out, true
}

// awkProgramWrites is awk program text that may write a file (print >
// file), pipe to or from a command, or run one (system): every > and |
// counts, comparisons included, since telling them apart needs awk's
// grammar. A backslash at the end of a line joins it with the next, so one may
// stand between system and its parenthesis.
var awkProgramWrites = regexp.MustCompile(`[>|]|\bsystem(?:\s|\\\r?\n)*\(`)

// awkRunsUnread reports an awk whose program is not all on the command
// line or may write, pipe or run beyond what awkWrites lists: a program
// file (-f, -E), a library it loads (-i other than inplace, -l), or program
// text awkProgramWrites matches.
func awkRunsUnread(c Call) bool {
	r := reread(c, awkTable)
	if len(r.FlagArgs["file"]) > 0 || len(r.FlagArgs["exec"]) > 0 || len(r.FlagArgs["load"]) > 0 {
		return true
	}
	for _, inc := range r.FlagArgs["include"] {
		if inc != "inplace" && inc != "inplace.awk" {
			return true
		}
	}
	var programs []string
	for i, p := range r.FlagArgs["source"] {
		if !r.FlagArgLiteral("source", i) {
			return true
		}
		programs = append(programs, p)
	}
	if len(programs) == 0 {
		if len(r.Operands) == 0 || !r.OperandLiteral(0) {
			return len(r.Operands) > 0
		}
		programs = r.Operands[:1]
	}
	for _, p := range programs {
		if awkProgramWrites.MatchString(p) {
			return true
		}
	}
	return false
}

// gitCheckoutWrites are the paths a checkout puts back: those after --, or,
// with no --, every operand once there are two (the first may be a commit
// or a path). A lone operand is read as a branch.
func gitCheckoutWrites(c Call) ([]check.FileChange, bool) {
	if !c.Flags["--"] {
		if len(c.Operands) < 3 {
			return nil, true
		}
		return operandsFrom(c, 1, check.OpWrite)
	}
	dd := len(c.Argv)
	for k := c.opIdx[0] + 1; k < len(c.Argv); k++ {
		if c.Argv[k] == "--" && !c.nonLit[k] {
			dd = k
			break
		}
	}
	var out []check.FileChange
	for i := 1; i < len(c.Operands); i++ {
		if c.opIdx[i] < dd {
			continue
		}
		got, ok := operandAt(c, i, check.OpWrite)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	return out, true
}

// GitDiscard is a Git call that can replace or remove files of a work tree
// without naming each one: a hard reset, a clean, a stash, and a checkout,
// switch or restore of paths. Which files change depends on the repository, so
// it says how to ask Git.
type GitDiscard struct {
	// Dir is the folder the call runs in, "" when only the shell knows it.
	Dir string
	// Globals are the call's --git-dir and --work-tree.
	Globals []string
	// Unread reports that the command does not show what the call changes.
	Unread bool
	// Reads list the files between them.
	Reads []GitFileList
	// Earlier are the Git calls that run before this one and can change what
	// Reads would say, which leaves it unread.
	Earlier []GitEarlier
	// Paths are words that Reads take as paths. One that Git does not track can
	// be a range of commits, which leaves the call unread.
	Paths []string

	// named reports a commit other than HEAD, and compares any commit.
	// repeating reports a call whose next run goes further back.
	named, compares, repeating bool
	// word is the first word of a checkout that can be a path or a commit.
	word string
}

// GitEarlier is a Git call that runs before another one.
type GitEarlier struct {
	// Path, when set, is a word that can be a path or a commit. When it is only
	// a path that Git tracks from Dir, the call restores files and moves nothing.
	Dir, Path string
	// Makes reports a call that can make a new folder with a repository.
	Makes bool
}

// GitFileList is one read-only Git command that lists files, each ended by
// NUL: from the top of the work tree for diff, and for ls-files too.
type GitFileList struct {
	Args []string
	// If is a Git command that must succeed for the list to count, and print
	// Is when Is is set.
	If []string
	Is string
	// OnDisk keeps only the files that exist.
	OnDisk bool
	// SkipFolders leaves out the entries that are whole folders.
	SkipFolders bool
}

// everyFile is the pathspec of the whole work tree, from any folder in it.
const everyFile = ":/"

// gitPlaceVars are the variables that point Git at another repository, work
// tree or index than the one its folder shows.
var gitPlaceVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}

// gitStep is one Git call of a command, in the order they run.
type gitStep struct {
	call    Call
	discard GitDiscard
	ok      bool // discard is one
	repeats bool
}

// GitDiscards are the calls of p, and of the commands its calls run, that can
// discard files. It reads only the command.
func GitDiscards(p Parsed, home string) []GitDiscard {
	return stepDiscards(gitSteps(p, home, 0, false))
}

// stepDiscards keeps the discards of steps. The hook asks Git before the whole
// command runs, so a discard is read only when no other call can change the
// answer first. It does not weigh which repository a call is in.
func stepDiscards(steps []gitStep) []GitDiscard {
	var out []GitDiscard
	for i, step := range steps {
		if !step.ok {
			continue
		}
		d := step.discard
		for j, other := range steps {
			// A loop or a function can run a call after any other one.
			if j < i || step.repeats && (j > i || d.repeating) {
				if e, changes := other.changes(d); changes {
					d.Earlier = append(d.Earlier, e)
				}
			}
		}
		out = append(out, d)
	}
	return out
}

// repeatingPrograms run the command they are given any number of times.
var repeatingPrograms = []string{"xargs", "watch", "parallel", "find"}

func gitSteps(p Parsed, home string, depth int, repeats bool) []gitStep {
	moved := func(vars []VarAssign) bool {
		return slices.ContainsFunc(vars, func(v VarAssign) bool { return slices.Contains(gitPlaceVars, v.Name) })
	}
	var out []gitStep
	for _, c := range p.CallsByDirectory {
		again := repeats || c.Repeats || slices.Contains(repeatingPrograms, c.Name) ||
			slices.ContainsFunc(c.Wrappers, func(w string) bool { return slices.Contains(repeatingPrograms, w) })
		if c.Name == "git" {
			d, ok := gitDiscard(c)
			d.Unread = d.Unread || moved(c.Vars) || moved(p.Vars)
			out = append(out, gitStep{c, d, ok, again})
			if ok {
				continue
			}
		}
		n, ok := NestedCommand(c)
		if !ok || depth >= maxGitDepth {
			continue
		}
		for _, script := range n.Scripts {
			switch {
			case n.Dialect == DialectPowerShell:
				out = append(out, powerShellSteps(script, c.Cwd, home, depth+1, again)...)
			case n.Readable:
				out = append(out, gitSteps(Parse(n.Reading(script), c.Cwd, home), home, depth+1, again)...)
			}
		}
	}
	return out
}

// PowerShellGitDiscards is GitDiscards for a PowerShell command.
func PowerShellGitDiscards(command, cwd, home string) []GitDiscard {
	return stepDiscards(powerShellSteps(command, cwd, home, 0, false))
}

var (
	// powerShellOnly is what a shell reads in another way than PowerShell: a
	// block, a variable, a call operator and a line continuation.
	powerShellOnly = regexp.MustCompile("[{}()$`@]|(^|[^&>])&([^&]|$)")
	// powerShellMoves are the cmdlets that change the folder or run text.
	powerShellMoves = regexp.MustCompile(`(?i)\b(set-location|push-location|pop-location|sl|chdir|pushd|popd|start-process|saps|start|invoke-expression|iex)\b`)
	// powerShellGit is one Git call, up to the end of its statement.
	powerShellGit = regexp.MustCompile(`(?i)\bgit(?:\.exe)?["']?\s((?:"[^"]*"|'[^']*'|[^\n;|&{}()"'])*)([({]?)`)
	// powerShellSplat is an array given as arguments, or a quoted text.
	powerShellSplat = regexp.MustCompile(`"[^"]*"|'[^']*'|\s@\w*`)
	powerShellCd    = regexp.MustCompile(`(?i)\bcd\b`)
)

// powerShellSteps reads the Git calls of a PowerShell command. The part of the
// language that a shell shares is read as a shell reads it. From any other
// command it takes the Git calls alone. A discard among them is one that cannot
// be read when the command also changes the folder.
func powerShellSteps(command, cwd, home string, depth int, repeats bool) []gitStep {
	command = strings.NewReplacer("`\r\n", " ", "`\n", " ", ">&", ">").Replace(command)
	moves := powerShellMoves.MatchString(command) || slices.ContainsFunc(gitPlaceVars, func(name string) bool { return strings.Contains(strings.ToUpper(command), name) })
	if p := Parse(WindowsReading(command), cwd, home); !p.Unavailable && !moves && !powerShellOnly.MatchString(command) {
		return gitSteps(p, home, depth, repeats)
	}
	repeats = repeats || strings.Contains(command, "{")
	var out []gitStep
	for _, call := range powerShellGit.FindAllStringSubmatch(command, -1) {
		splat := false
		args := powerShellSplat.ReplaceAllStringFunc(" "+call[1], func(word string) string {
			if word[0] == '"' || word[0] == '\'' {
				return word
			}
			splat = true
			return ` "$array"`
		})
		p := Parse(WindowsReading("git"+args), cwd, home)
		unread := gitStep{discard: GitDiscard{Dir: cwd, Unread: true}, ok: true, repeats: repeats}
		if p.Unavailable || len(p.Calls) == 0 {
			out = append(out, unread)
			continue
		}
		for _, step := range gitSteps(p, home, depth, repeats) {
			// The rest is in an expression, or a variable can hold options.
			if step.call.powerShellHides(splat, call[2] != "") && gitDiscardWord.MatchString(command) {
				step = unread
			}
			step.repeats = step.repeats || repeats
			step.discard.Unread = step.discard.Unread || moves || powerShellCd.MatchString(command)
			out = append(out, step)
		}
	}
	return out
}

// gitDiscardWord is a subcommand that can discard files.
var gitDiscardWord = regexp.MustCompile(`(?i)\b(reset|clean|checkout|switch|restore|stash|read-tree|checkout-index)\b`)

// powerShellHides reports a Git call whose variables or expressions can make it
// discard files. splat is an array among its words; cut is an expression after
// them.
func (c Call) powerShellHides(splat, cut bool) bool {
	if len(c.Operands) == 0 {
		return cut && len(c.Argv) > 1
	}
	if !c.OperandLiteral(0) {
		return true
	}
	hidden := cut || !c.Literal
	switch c.Operands[0] {
	case "reset":
		return hidden && !c.Flags["soft"] && !c.Flags["mixed"]
	case "clean":
		return hidden
	case "checkout", "restore":
		return splat || cut && !c.Flags["b"] && !c.Flags["B"]
	case "switch", "stash", "read-tree", "checkout-index":
		return splat
	}
	return false
}

// changes reports whether the call can change what Git says of d before d runs.
func (s gitStep) changes(d GitDiscard) (GitEarlier, bool) {
	c := s.call
	e := GitEarlier{Dir: c.Cwd}
	if s.discard.Unread {
		return e, true
	}
	if len(c.Operands) == 0 || c.asksHelp() {
		return e, false
	}
	verb, second := c.Operands[0], ""
	if len(c.Operands) > 1 {
		second = c.Operands[1]
	}
	switch {
	case !c.OperandLiteral(0):
	case s.discard.word != "" && c.Cwd != "":
		e.Path = s.discard.word
	case s.ok:
		return e, s.discard.named
	case verb == "add", verb == "commit" && !c.hasOption("--am"):
		// The lists of untracked files, and of changes since the index, still
		// hold every file at risk.
		return e, d.compares
	case verb == "push", verb == "fetch" && !c.hasOption("-u") && !c.hasOption("--up") && !slices.ContainsFunc(c.Operands, func(w string) bool { return strings.Contains(w, ":") }):
		return e, d.named
	case verb == "tag", verb == "branch", verb == "remote", verb == "stash" && (second == "drop" || second == "clear"):
		return e, d.named && !gitReadsOnly(c)
	case slices.Contains([]string{"clean", "status", "log", "diff", "show", "rev-parse", "ls-files"}, verb), verb == "stash" && (second == "list" || second == "show"),
		verb == "config" && (c.hasOption("--get") || c.hasOption("--li") || c.hasOption("-l") || second == "get" || second == "list"):
		return e, false
	case verb == "clone", verb == "init", verb == "worktree":
		e.Makes = true
	default:
		return e, !gitReadsOnly(c)
	}
	return e, true
}

// asksHelp reports git COMMAND --help and git COMMAND -h, which only print.
func (c Call) asksHelp() bool {
	words := c.Argv[c.opIdx[0]+1:]
	return len(words) > 0 && words[0] == "--help" || len(words) == 1 && words[0] == "-h"
}

// maxGitDepth bounds commands that run commands.
const maxGitDepth = 5

func gitDiscard(c Call) (GitDiscard, bool) {
	if c.Name != "git" || len(c.Operands) == 0 || !c.OperandLiteral(0) || c.asksHelp() {
		return GitDiscard{}, false
	}
	d := GitDiscard{Dir: c.Cwd}
	for _, setting := range append(c.FlagArgs["git:c"], c.FlagArgs["git:config-env"]...) {
		d.Unread = d.Unread || strings.HasPrefix(strings.ToLower(setting), "core.worktree=")
	}
	for _, name := range []string{"git-dir", "work-tree"} {
		values := c.FlagArgs["git:"+name]
		if c.Flags["git:"+name] && len(values) == 0 {
			d.Unread = true
		}
		for i, v := range values {
			d.Globals = append(d.Globals, "--"+name+"="+v)
			d.Unread = d.Unread || !c.FlagArgLiteral("git:"+name, i)
		}
	}
	switch c.Operands[0] {
	case "reset":
		d.reset(c)
	case "clean":
		d.clean(c)
	case "checkout":
		d.checkout(c)
	case "switch":
		if c.Flags["force"] || c.Flags["discard-changes"] {
			d.forced(c, 1)
		}
	case "restore":
		d.restore(c)
	case "stash":
		d.stash(c)
	case "read-tree":
		if c.Flags["reset"] && c.Flags["u"] {
			tree := c.gitPaths(1, len(c.Operands))
			d.Unread = d.Unread || len(tree) != 1 || !c.OperandLiteral(1)
			d.diff(GitFileList{}, append(tree, "HEAD")[0], nil, nil)
		}
	case "checkout-index":
		if c.Flags["f"] || c.Flags["force"] {
			d.diff(GitFileList{}, "", nil, []string{everyFile})
		}
	case "merge":
		// It is reset --merge, and drops the resolved conflicts.
		if c.hasOption("--ab") {
			d.diff(GitFileList{}, "HEAD", []string{"--cached"}, nil)
		}
	case "rebase", "cherry-pick", "revert", "am":
		// Where these go back to is kept in Git's own files.
		if c.hasOption("--ab") || c.hasOption("--sk") {
			d.Unread = true
			d.diff(GitFileList{}, "HEAD", nil, nil)
		}
	}
	return d, len(d.Reads) > 0
}

// hasOption reports an option of the subcommand that starts with prefix. Git
// takes any unique start of an option.
func (c Call) hasOption(prefix string) bool {
	return slices.ContainsFunc(c.Argv[c.opIdx[0]+1:], func(w string) bool { return strings.HasPrefix(w, prefix) })
}

// gitTree is the name of a commit as diff and rev-parse read it: checkout and
// switch also take "-" for the branch before.
func gitTree(name string) string {
	if name == "-" {
		return "@{-1}"
	}
	return name
}

// diff lists the files whose content differs from tree, or from the index
// when tree is "", within paths. A name that Git would read here as an option
// or as a range of commits is not passed on.
func (d *GitDiscard) diff(l GitFileList, tree string, options, paths []string) {
	tree = gitTree(tree)
	d.compares = d.compares || tree != ""
	d.named = d.named || tree != "" && tree != "HEAD"
	if strings.HasPrefix(tree, "-") || strings.HasPrefix(tree, "^") || strings.Contains(tree, "..") {
		if len(l.If) > 0 {
			d.Paths = append(d.Paths, tree)
			return
		}
		d.Unread = true
		tree = "HEAD"
	}
	l.Args = append([]string{"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--ignore-submodules=all"}, options...)
	if tree != "" {
		l.Args = append(l.Args, tree)
	}
	l.Args = append(append(l.Args, "--"), paths...)
	d.Reads = append(d.Reads, l)
}

// others lists the files Git does not track, within paths.
func (d *GitDiscard) others(l GitFileList, options, paths []string) {
	l.Args = append([]string{"ls-files", "--others", "--full-name", "-z"}, options...)
	l.Args = append(append(l.Args, "--"), paths...)
	d.Reads = append(d.Reads, l)
}

func isTree(name string) []string {
	return []string{"rev-parse", "--quiet", "--verify", gitTree(name) + "^{tree}"}
}

func (d *GitDiscard) reset(c Call) {
	if !c.Flags["hard"] && !c.Flags["merge"] && !c.Flags["keep"] {
		return
	}
	tree := "HEAD"
	if len(c.Operands) > 1 {
		tree = c.Operands[1]
		d.Unread = d.Unread || !c.OperandLiteral(1)
	} else if slices.Contains(c.Wrappers, "xargs") {
		d.Unread = true
	}
	d.repeating = strings.ContainsAny(tree, "~^@:") || tree == "ORIG_HEAD"
	switch {
	case c.Flags["hard"]:
		d.diff(GitFileList{}, tree, nil, nil)
	case c.Flags["keep"]:
		// It stops at a file with changes, and keeps the others' changes.
		d.diff(GitFileList{}, tree, []string{"HEAD"}, nil)
	default:
		d.diff(GitFileList{}, tree, []string{"--cached"}, nil)
	}
}

// forced is a checkout or switch that drops changes. from is the first
// operand that can be the branch.
func (d *GitDiscard) forced(c Call, from int) {
	d.diff(GitFileList{}, "HEAD", nil, nil)
	// A file Git does not track is replaced by the branch's own.
	d.named = from < len(c.Operands)
	d.repeating = d.named
	d.Unread = d.Unread || d.named && !c.OperandLiteral(from)
	if d.named && c.OperandLiteral(from) {
		d.diff(GitFileList{If: isTree(c.Operands[from]), OnDisk: true}, c.Operands[from], []string{"--diff-filter=D"}, nil)
	}
}

func (d *GitDiscard) checkout(c Call) {
	dash := len(c.Argv)
	for k := c.opIdx[0] + 1; k < len(c.Argv); k++ {
		if c.Argv[k] == "--" && !c.nonLit[k] {
			dash = k
			break
		}
	}
	split := 1
	for split < len(c.Operands) && c.opIdx[split] < dash {
		split++
	}
	before, after := c.gitPaths(1, split), c.gitPaths(split, len(c.Operands))
	// A checkout of paths leaves the files that the commit does not have.
	overlay := []string{"--diff-filter=a"}
	if c.hasOption("--no-ov") {
		overlay = nil
	}
	treeLiteral := split > 1 && c.OperandLiteral(1)
	if c.Flags["pathspec-from-file"] || dash < len(c.Argv) && len(after) == 0 && slices.Contains(c.Wrappers, "xargs") {
		after = []string{everyFile}
	}
	switch {
	case len(after) > 0 && len(before) == 0:
		d.diff(GitFileList{}, "", nil, after)
	case len(after) > 0:
		d.Unread = d.Unread || !treeLiteral
		d.diff(GitFileList{}, c.Operands[1], overlay, after)
	case c.Flags["force"]:
		d.forced(c, 1)
	case dash < len(c.Argv):
		return // a branch
	case len(before) == 1 && d.Dir == "" && !looksLikePath(c.Operands[1]):
		return // a branch, in a folder only the shell knows
	}
	if len(after) == 0 && dash == len(c.Argv) && len(before) > 0 {
		// Each word can be a path, and the first one a commit. Git refuses a
		// word that is both, and a branch's name matches no path.
		d.diff(GitFileList{}, "", nil, before)
		d.named = d.named || !treeLiteral
		if treeLiteral && (len(before) == 1 || c.Operands[1] != "HEAD") {
			d.word = c.Operands[1]
		}
		if len(before) > 1 && treeLiteral {
			d.diff(GitFileList{If: isTree(c.Operands[1])}, c.Operands[1], overlay, before[1:])
		}
	}
}

func looksLikePath(word string) bool {
	return strings.HasPrefix(word, ".") || strings.ContainsAny(word, ":*?[")
}

func (d *GitDiscard) restore(c Call) {
	if c.Flags["staged"] && !c.Flags["worktree"] {
		return
	}
	paths := c.gitPaths(1, len(c.Operands))
	if c.Flags["pathspec-from-file"] || len(paths) == 0 && slices.Contains(c.Wrappers, "xargs") {
		paths = []string{everyFile}
	}
	if len(paths) == 0 {
		return
	}
	tree := ""
	if c.Flags["staged"] {
		tree = "HEAD"
	}
	if from := c.FlagArgs["source"]; len(from) > 0 {
		tree = from[len(from)-1]
		d.Unread = d.Unread || !c.FlagArgLiteral("source", len(from)-1)
	}
	d.diff(GitFileList{}, tree, nil, paths)
}

func (d *GitDiscard) clean(c Call) {
	if c.Flags["dry-run"] {
		return
	}
	var l GitFileList
	// An interactive clean asks on its input, which the command can give.
	if !c.Flags["force"] && !c.Flags["interactive"] && !c.Flags["i"] {
		if len(c.FlagArgs["git:c"]) == 0 {
			l.If, l.Is = []string{"config", "--includes", "--type=bool", "--get", "clean.requireForce"}, "false"
		}
	}
	var options []string
	switch {
	case c.Flags["X"]:
		options = append(options, "--ignored", "--exclude-standard")
	case !c.Flags["x"]:
		options = append(options, "--exclude-standard")
	}
	for i, pattern := range c.FlagArgs["exclude"] {
		if c.FlagArgLiteral("exclude", i) {
			options = append(options, "--exclude="+pattern)
		}
	}
	paths := c.gitPaths(1, len(c.Operands))
	if !c.Flags["d"] && len(paths) == 0 {
		// Without -d it leaves the folders that hold no tracked file.
		options = append(options, "--directory")
		l.SkipFolders = true
	}
	// Another repository inside this one takes a second -f.
	l.SkipFolders = l.SkipFolders || !c.forcedTwice()
	d.others(l, options, paths)
}

// forcedTwice counts -f and --force in the words after the subcommand.
func (c Call) forcedTwice() bool {
	n := 0
	for _, w := range c.Argv[c.opIdx[0]+1:] {
		switch {
		case w == "--":
			return n > 1
		case strings.HasPrefix(w, "--f"):
			n++
		case strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--"):
			letters, _, _ := strings.Cut(w, "e")
			n += strings.Count(letters, "f")
		}
	}
	return n > 1
}

func (d *GitDiscard) stash(c Call) {
	from := 1
	if len(c.Operands) > 1 && !(c.Flags["--"] && c.Argv[c.opIdx[1]-1] == "--") {
		switch verb := c.Operands[1]; {
		case !c.OperandLiteral(1), verb == "push":
			from = 2
		case verb == "save":
			from = len(c.Operands) // the rest is its message
		default:
			return
		}
	}
	paths := c.gitPaths(from, len(c.Operands))
	switch {
	case c.Flags["pathspec-from-file"]:
		paths = []string{everyFile}
	case c.Flags["staged"]:
		d.diff(GitFileList{}, "HEAD", []string{"--cached"}, paths)
		return
	}
	if c.Flags["keep-index"] {
		d.diff(GitFileList{}, "", nil, paths)
	} else {
		d.diff(GitFileList{}, "HEAD", nil, paths)
	}
	untracked := paths
	if len(untracked) == 0 {
		untracked = []string{everyFile}
	}
	switch {
	case c.Flags["all"]:
		d.others(GitFileList{SkipFolders: true}, nil, untracked)
	case c.Flags["include-untracked"]:
		d.others(GitFileList{SkipFolders: true}, []string{"--exclude-standard"}, untracked)
	}
}

// gitPaths are the operands as pathspecs. One that only the shell knows can
// name any file.
func (c Call) gitPaths(from, to int) []string {
	var out []string
	for i := from; i < to; i++ {
		word := c.Operands[i]
		if !c.OperandLiteral(i) {
			word = everyFile
		}
		out = append(out, word)
	}
	return out
}

// moveWrites handles mv and git mv: the destination is written, each source
// renamed. from skips git's subcommand operand.
func moveWrites(c Call, from int) ([]check.FileChange, bool) {
	n := len(c.Operands)
	srcEnd := n - 1
	var dest []check.FileChange
	var ok bool
	if len(c.FlagArgs["t"]) > 0 {
		dest, ok = flagPath(c, "t", check.OpWrite)
		srcEnd = n
	} else {
		if n-from < 2 {
			return nil, true
		}
		dest, ok = operandAt(c, n-1, check.OpWrite)
	}
	if !ok {
		return nil, false
	}
	var srcs []check.FileChange
	for i := from; i < srcEnd; i++ {
		src, ok := operandAt(c, i, check.OpRename)
		if !ok {
			return nil, false
		}
		srcs = append(srcs, src...)
	}
	if from > 0 {
		return append(srcs, dest...), true
	}
	return append(dest, srcs...), true
}

func findWrites(c Call) ([]check.FileChange, bool) {
	var out []check.FileChange
	if c.Flags["delete"] || hasExecRm(c) {
		if len(c.Operands) == 0 {
			fc, ok := change(c, ".", check.OpDelete)
			if !ok {
				return nil, false
			}
			out = append(out, fc)
		}
		got, ok := operandsFrom(c, 0, check.OpDelete)
		if !ok {
			return nil, false
		}
		out = append(out, got...)
	}
	got, ok := flagPath(c, "fprint", check.OpWrite)
	if !ok {
		return nil, false
	}
	return append(out, got...), true
}

// hasOnlyExecRm reports a find whose every -exec or -ok runs a remove the
// model reads (rm, rmdir, shred, unlink).
func hasOnlyExecRm(c Call) bool {
	names := c.FlagArgs["exec-name"]
	if len(names) != len(c.FlagArgs["exec"]) || len(names) == 0 {
		return false
	}
	for _, n := range names {
		switch n {
		case "rm", "rmdir", "shred", "unlink":
		default:
			return false
		}
	}
	return true
}

func hasExecRm(c Call) bool {
	for _, n := range c.FlagArgs["exec-name"] {
		switch n {
		case "rm", "rmdir", "shred", "unlink":
			return true
		}
	}
	return false
}

// inlineScript reports an interpreter running a program that is not a file:
// a -c/-e argument, "-", or its input (a pipe or a heredoc).
func inlineScript(c Call) bool {
	switch baseInterpreter(c.Name) {
	case "python":
		return len(c.FlagArgs["c"]) > 0 || stdinProgram(c)
	case "node":
		return c.Flags["eval"] || c.Flags["print"] || stdinProgram(c)
	case "perl":
		return c.Flags["e"] || c.Flags["E"] || stdinProgram(c)
	case "ruby":
		return c.Flags["e"] || stdinProgram(c)
	}
	return false
}

// stdinProgram reports an interpreter fed its program on its input.
func stdinProgram(c Call) bool {
	if len(c.FlagArgs["m"]) > 0 {
		return false
	}
	if len(c.Operands) > 0 && c.Operands[0] != "-" {
		return false
	}
	return c.PipeFrom != nil || hasHeredoc(&c) || (len(c.Operands) > 0 && c.Operands[0] == "-")
}

// ReadsScriptFromStdin reports a shell or interpreter whose program is its
// input (curl … | sh, python3 - <<EOF).
func ReadsScriptFromStdin(c Call) bool {
	if isShell(c.Name) {
		return c.Flags["s"] || len(c.Operands) == 0 || c.Operands[0] == "-"
	}
	switch baseInterpreter(c.Name) {
	case "":
		return false
	case "python":
		if len(c.FlagArgs["c"]) > 0 || len(c.FlagArgs["m"]) > 0 {
			return false
		}
	case "node":
		if c.Flags["eval"] || c.Flags["print"] {
			return false
		}
	case "perl", "ruby":
		if c.Flags["e"] || c.Flags["E"] {
			return false
		}
	}
	return len(c.Operands) == 0 || c.Operands[0] == "-"
}

// IsInterpreter reports a shell or a script interpreter.
func IsInterpreter(name string) bool { return isShell(name) || baseInterpreter(name) != "" }

// IsShell reports a shell Parse opens the -c script of (sh, bash, zsh, dash,
// ksh).
func IsShell(name string) bool { return isShell(name) }
