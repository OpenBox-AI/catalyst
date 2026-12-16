package constraints

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// zshEqualsSelfAck refuses a command in which zsh's =name may stand for a
// protected program: an executable whose resolved path is directly in the
// OpenBox home's bin folder (protectedPrograms), signed records excepted.
// Nothing else is one: not another folder in the home (the managed agent
// runtimes OpenBox Desktop keeps there are verified before each launch),
// not the administrator-owned confirmation helper (root-owned, and run by
// its full path anyway). No real install has that folder (install.sh puts
// openbox in ~/.local/bin), so on one nothing is refused for its =name.
//
// zsh replaces a word that starts with an unquoted =name by that name's
// path on PATH, and such a word starts in more places than a reader can
// list, so the command's text is read as zsh reads it, on the parsed and
// the unparsed path alike (shellcmd.ZshEqualsReader): every unquoted = that
// may start one, and the quoted text a shell reads again as code (eval,
// trap, zsh -c, a script piped into zsh), read as the nested script it is.
// Quoted text nothing reads again (an argument, a commit message, a
// here-document cat writes) is never read: zsh does not expand it. zsh is
// set when zsh runs the text itself; a script another shell runs counts
// only for the zsh it runs.
//
// A ref names a protected program when its name is not empty and starts
// with the program's name, or is open and the program's name starts with
// it; a ref that names nothing ($k=$v) never does. It is refused only when
// the program is in reach:
//   - the home's bin folder is a PATH folder, or a folder the command adds
//     to PATH that the read can place ($HOME/..., a folder written out);
//   - a closed name resolves on those folders through a link to it; or
//   - the command changes PATH or zsh's command table in a way the read
//     cannot place (a folder with another expansion, hash name=...,
//     commands[...]=..., a program named at run time given a name=value
//     word, which may be hash).
//
// Otherwise a write through =name is judged by the parser as a write to
// the path =name stands for.
func zshEqualsSelfAck(script string, zsh bool, cwd, home string) Violation {
	if !strings.Contains(script, "=") {
		return Violation{}
	}
	programs := protectedPrograms(home)
	if len(programs) == 0 {
		return Violation{}
	}
	dirs := pathDirs(cwd)
	m := newZshMatcher(zshTargets(dirs, home, programs, false), dirs, home, cwd)
	facts := m.read(script, zsh)
	switch {
	case m.hit.hit():
		return m.hit
	case !facts.Refs:
		return Violation{}
	}
	unplaced := facts.PathEdit || facts.TableEdit || facts.RuntimeTableEdit
	if !unplaced && len(m.added) == 0 {
		return Violation{}
	}
	dirs = append(slices.Clone(dirs), m.added...)
	m = newZshMatcher(zshTargets(dirs, home, programs, unplaced), dirs, home, cwd)
	m.reader.PathFolder = nil
	m.read(script, zsh)
	return m.hit
}

// zshScriptViolation is zshEqualsSelfAck over a shell script a command or
// a file tool writes, p with lines: run by zsh when it is a zsh startup file
// or its #! line names zsh (zshRunsFile); any other shell script counts
// only for the zsh it runs.
func zshScriptViolation(p string, lines []string, home string) Violation {
	if filepath.Base(p) == "package.json" {
		// npm runs each script in sh: only a zsh one runs counts.
		return zshEqualsSelfAck(jsonStrings(strings.Join(lines, "\n")), false, "", home)
	}
	if !shellFamily(p, lines) {
		return Violation{}
	}
	return zshEqualsSelfAck(strings.Join(lines, "\n"), zshRunsFile(p, lines), "", home)
}

// jsonString is a JSON string literal.
var jsonString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// jsonStrings is every string literal in text (JSON, or part of it as an
// edit adds), decoded, one per line: package.json's scripts among them.
func jsonStrings(text string) string {
	var b strings.Builder
	for _, lit := range jsonString.FindAllString(text, -1) {
		var s string
		if json.Unmarshal([]byte(lit), &s) == nil {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// zshStartupFiles are the files zsh runs on its own.
var zshStartupFiles = []string{".zshenv", ".zprofile", ".zshrc", ".zlogin", ".zlogout"}

// zshRunsFile reports a script zsh runs: a zsh startup file, or one whose
// #! line names zsh.
func zshRunsFile(p string, lines []string) bool {
	return slices.Contains(zshStartupFiles, filepath.Base(p)) || len(lines) > 0 && zshShebang(lines[0])
}

// zshShebang reports a #! line that runs zsh, directly or through env.
func zshShebang(line string) bool {
	fields := strings.Fields(strings.TrimPrefix(line, "#!"))
	if !strings.HasPrefix(line, "#!") {
		return false
	}
	for len(fields) > 0 && (filepath.Base(fields[0]) == "env" || strings.HasPrefix(fields[0], "-")) {
		fields = fields[1:]
	}
	return len(fields) > 0 && strings.HasPrefix(filepath.Base(fields[0]), "zsh")
}

// maxZshLookups bounds the names zshEqualsSelfAck looks up on PATH; the
// target names (zshTargets) are matched past it.
const maxZshLookups = 64

// maxZshName bounds a name looked up on PATH: longer than a file's name.
const maxZshName = 256

// maxZshAddedDirs bounds the folders a command's PATH changes add that
// the matcher looks in; past it the folders count as unread.
const maxZshAddedDirs = 16

// zshMatcher matches each ref a read gives it against the targets (the
// protected programs in reach, folded as paths are, shellcmd.FoldCase), and
// looks up other names on PATH for one that resolves to a protected program
// through a link. It keeps no ref: it stops at the first that hits. It
// collects the folders the command's PATH changes add (added).
type zshMatcher struct {
	reader  shellcmd.ZshEqualsReader
	targets [][]byte
	longest int
	dirs    []string
	home    string
	looked  map[string]bool
	added   []string
	hit     Violation
}

func newZshMatcher(targets [][]byte, dirs []string, home, cwd string) *zshMatcher {
	m := &zshMatcher{targets: targets, dirs: dirs, home: home, looked: map[string]bool{}}
	for _, t := range targets {
		m.longest = max(m.longest, len(t))
	}
	userHome, _ := os.UserHomeDir()
	m.reader = shellcmd.ZshEqualsReader{MaxName: m.limit(), Visit: m.visit, PathFolder: m.folder, Home: userHome, Cwd: cwd}
	return m
}

// folder takes a folder a PATH change adds, up to maxZshAddedDirs.
func (m *zshMatcher) folder(dir string) bool {
	switch {
	case slices.Contains(m.dirs, dir) || slices.Contains(m.added, dir):
	case len(m.added) >= maxZshAddedDirs:
		return false
	default:
		m.added = append(m.added, dir)
	}
	return true
}

// limit is the longest name a ref needs: a whole file name while names
// are still looked up, and past that one byte more than the longest target.
func (m *zshMatcher) limit() int {
	if len(m.looked) < maxZshLookups {
		return maxZshName
	}
	return m.longest + 1
}

func (m *zshMatcher) read(script string, zsh bool) shellcmd.ZshEqualsFacts {
	return m.reader.Read(script, zsh)
}

// visit refuses a ref that names a target: a name that is, or (open) may
// go on to be, a target's; or a closed name that resolves on PATH to a
// protected program. A ref with no name names nothing.
func (m *zshMatcher) visit(r shellcmd.ZshEqualsRef) bool {
	if len(r.Name) == 0 {
		return false
	}
	for _, t := range m.targets {
		if bytes.HasPrefix(r.Name, t) || r.Open && bytes.HasPrefix(t, r.Name) {
			m.hit = violation(ruleHomeFolder, whyZshEqualsHome)
			return true
		}
	}
	if r.Open {
		return false
	}
	// Another name may resolve to a protected program through a link.
	for _, name := range [][]byte{r.Name, r.Name[:plainNameEnd(r.Name)]} {
		if len(name) == 0 || len(m.looked) >= maxZshLookups || bytes.IndexByte(name, '/') >= 0 || m.looked[string(name)] {
			continue
		}
		key := string(name)
		m.looked[key] = true
		if zshResolved(key, m.dirs, m.home) {
			m.hit = violation(ruleHomeFolder, whyZshEqualsHome)
			return true
		}
	}
	m.reader.MaxName = m.limit()
	return false
}

// plainNameEnd is where a run of the characters a program's name is
// usually made of ends in s: the name of ${x:-=name} or ${x/a/=name} ends
// at the } or / that zsh reads as the end of the word.
func plainNameEnd(s []byte) int {
	for i, c := range s {
		if !nameChar(c) && strings.IndexByte(".+-@%", c) < 0 {
			return i
		}
	}
	return len(s)
}

func nameChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

const whyZshEqualsHome = "the command may name a program in " + subjectHomeFolder + " through zsh's =name"

// pathDirs are the folders of this process's PATH: an empty entry is the
// working folder, and a relative one is placed in cwd (dropped when cwd is
// not known).
func pathDirs(cwd string) []string {
	var dirs []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		if !filepath.IsAbs(dir) {
			if cwd == "" {
				continue
			}
			dir = filepath.Join(cwd, dir)
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

// zshTargets are the names of the protected programs in reach: all of
// programs when the home's bin folder is one of dirs, or when reached is
// set (a PATH or command-table change the read cannot place), and none
// otherwise.
func zshTargets(dirs []string, home string, programs []string, reached bool) [][]byte {
	if !reached && !slices.ContainsFunc(dirs, func(dir string) bool { return homeBinFolder(dir, home) }) {
		return nil
	}
	out := make([][]byte, 0, len(programs))
	for _, name := range programs {
		out = append(out, []byte(shellcmd.FoldCase(name)))
	}
	return out
}

// homeBin is the OpenBox home's bin folder, links resolved; empty when it
// does not exist or resolves outside the home (a bin link to another
// folder would otherwise make that folder's tools protected programs).
func homeBin(home string) string {
	forms := homeForms(home)
	if len(forms) == 0 {
		return ""
	}
	root, err := filepath.EvalSymlinks(forms[0])
	if err != nil {
		return ""
	}
	bin, err := filepath.EvalSymlinks(filepath.Join(forms[0], "bin"))
	if err != nil || !samePath(filepath.Dir(bin), root) {
		return ""
	}
	return bin
}

// homeBinFolder reports dir, links resolved, as the OpenBox home's bin
// folder (compared as paths are, shellcmd.FoldCase).
func homeBinFolder(dir, home string) bool {
	bin := homeBin(home)
	if bin == "" {
		return false
	}
	d, err := filepath.EvalSymlinks(dir)
	return err == nil && samePath(d, bin)
}

func samePath(a, b string) bool {
	return shellcmd.FoldCase(filepath.ToSlash(filepath.Clean(a))) == shellcmd.FoldCase(filepath.ToSlash(filepath.Clean(b)))
}

// protectedPrograms are the names of the protected programs: the entries of
// the OpenBox home's bin folder that are protected (protectedProgram). A
// home with no bin folder has none.
func protectedPrograms(home string) []string {
	bin := homeBin(home)
	if bin == "" {
		return nil
	}
	entries, err := os.ReadDir(bin)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if protectedProgram(filepath.Join(bin, e.Name()), home) {
			out = append(out, e.Name())
		}
	}
	return out
}

// protectedProgram reports p as an executable whose resolved path is
// directly in the OpenBox home's bin folder, and not a signed record.
func protectedProgram(p, home string) bool {
	if !executableFile(p) || signedRecordPath(p, home) {
		return false
	}
	bin := homeBin(home)
	resolved, err := filepath.EvalSymlinks(p)
	return bin != "" && err == nil && samePath(filepath.Dir(resolved), bin)
}

// zshResolved reports the program zsh's =name resolves to, the first
// executable of that name in dirs, as a protected program.
func zshResolved(name string, dirs []string, home string) bool {
	for _, dir := range dirs {
		if p := filepath.Join(dir, name); executableFile(p) {
			return protectedProgram(p, home)
		}
	}
	return false
}

// adminHelperPath is the confirmation helper the CLI runs: the one the
// install puts in the administrator-owned engine folder (the folder of
// devconfig.AdminEnginePathFor("darwin"), which this package cannot import:
// devconfig imports it). Only macOS has one; a test points it elsewhere.
var adminHelperPath = func() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return filepath.Join("/Library/Application Support/OpenBox/bin", confirm.Binary)
}()

// executableFile reports a file, links followed, that is not a directory
// and has an execute bit set.
func executableFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode().Perm()&0o111 != 0
}
