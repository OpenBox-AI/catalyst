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
	if baseInterpreter(c.Name) == "perl" && c.Flags["i"] {
		return operandsFrom(c, 1, check.OpWrite)
	}
	return nil, true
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
	awkTable   = newTable("F=field-separator v=assign f=file i=include l=load E=exec e=source",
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
