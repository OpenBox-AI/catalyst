package constraints

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The OpenBox home holds credentials and signing keys. An agent that reads
// one can act as the developer, or sign what OpenBox trusts, from anywhere,
// so a read of one is refused like a change to the home is. A command that
// spells the home out is refused by textSelfAck; the rules here find the
// files where a file tool names them, and where a command reaches them by a
// relative path or a pattern, or search or copy the home or a folder above it.
// A search from above is allowed when it cannot reach the files: it skips
// hidden folders, keeps to other files, or leaves the home out by name.
//
// These rules read what a call says. They do not confine a program: one that
// computes a path in code OpenBox cannot read still runs as the developer.

const whySecretFile = "the call reads OpenBox's saved credentials or signing keys"

const (
	secretHelp = "Only the developer can read them, from their own terminal. `openbox status` and `openbox doctor` report on the install without showing them."
	sweepHelp  = "Name a narrower folder, or leave the OpenBox home out: `--exclude-dir=.openbox` for grep, the glob `!**/.openbox/**` for rg or a search tool."
)

func secretViolation(why, help string) Violation {
	v := violation(ruleOpenBoxFiles, why)
	v.Help = help
	return v
}

// approvalKeysDir holds the signing keys of approvals where the system has no
// key store for them.
const approvalKeysDir = "approval-keys"

// secretRel reports whether rel, a slash-separated path relative to the
// OpenBox home, is a file that holds a credential or a private key: the
// dotenv files, the copies an interrupted write leaves beside them
// (internal/cli/atomicfile), every key file,
// and the identity a Personal install signs with.
func secretRel(rel string) bool {
	parts := strings.Split(rel, "/")
	base := parts[len(parts)-1]
	switch {
	case parts[0] == approvalKeysDir:
		return len(parts) > 1
	case len(parts) <= 2 && (strings.HasPrefix(base, ".env") || strings.HasPrefix(base, "..env")):
		return true
	case len(parts) <= 2 && strings.HasPrefix(base, ".openbox-") && strings.HasSuffix(base, ".tmp"):
		return true
	case strings.HasSuffix(base, ".key"):
		return true
	}
	return rel == "standalone/identity.json"
}

// trustRel reports whether rel is a public half that OpenBox trusts by its
// content. Reading one gives nothing away; replacing one makes OpenBox trust
// another key.
func trustRel(rel string) bool {
	return rel == "approval.pub" || rel == "transport-ca.pem" || rel == "telemetry-ca.pem"
}

// secretSamples are paths that secretRel holds for, one for each place a
// pattern or a filter may reach.
func secretSamples() []string {
	return []string{".env", "claude-code/.env", "codex/.env", "muse/.env", "approval-keys/device.key", "transport-ca.key",
		"telemetry-listener.key", "telemetry-tls.key", "safety/device.key", "standalone/identity.json", "..env1", "claude-code/..env1", ".openbox-1.tmp", "claude-code/.openbox-1.tmp"}
}

// homeRel is p relative to the OpenBox home, slash-separated, for p as given
// or with its links resolved; ok is false outside the home.
func homeRel(p string, forms []string) (rel string, ok bool) {
	for _, q := range []string{p, Canonical(p)} {
		for _, h := range forms {
			if r, err := homeRelative(h, q); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				return filepath.ToSlash(r), true
			}
		}
	}
	return "", false
}

func secretPath(p string, forms []string) bool {
	rel, ok := homeRel(p, forms)
	return ok && secretRel(rel)
}

// holdsSecrets reports that dir is the home, or one of the home's own folders
// that holds a secret file. A folder deeper in the home (a tool's sessions)
// holds none.
func holdsSecrets(dir string, forms []string) bool {
	rel, ok := homeRel(dir, forms)
	return ok && (rel == "." || rel == approvalKeysDir || slices.ContainsFunc(secretSamples(), func(s string) bool { return path.Dir(s) == rel }))
}

// sweepReaches reports that reading everything below dir reads a secret file:
// dir holds one, or is a folder above the home.
func sweepReaches(dir string, forms []string) bool {
	return holdsSecrets(dir, forms) || slices.ContainsFunc([]string{dir, Canonical(dir)}, func(q string) bool {
		return slices.ContainsFunc(forms, func(h string) bool { return atOrBelow(filepath.ToSlash(h), filepath.ToSlash(filepath.Clean(q))) })
	})
}

// filterKeepsSecret reports that a file filter (grep --include, a Grep call's
// glob, find -name) may keep a secret file.
func filterKeepsSecret(filter string) bool {
	base := shellcmd.FoldCase(path.Base(filepath.ToSlash(filter)))
	if strings.ContainsAny(base, "{}") || strings.Contains(base, "**") {
		return !strings.Contains(base, ".") || strings.Contains(base, ".env") || strings.Contains(base, "key") || strings.Contains(base, "json")
	}
	return slices.ContainsFunc(secretSamples(), func(s string) bool {
		ok, err := path.Match(base, path.Base(s))
		return ok || err != nil
	})
}

// codeTypes are the file types of ripgrep, which a Grep call's type names too,
// that hold no secret file. Any other type (all, json, a name the search
// defines itself) may keep one, and limits nothing here.
var codeTypes = map[string]bool{"c": true, "cpp": true, "cs": true, "csharp": true, "css": true, "dart": true, "elixir": true, "go": true,
	"h": true, "haskell": true, "html": true, "java": true, "js": true, "kotlin": true, "lua": true, "markdown": true, "md": true, "perl": true,
	"php": true, "protobuf": true, "py": true, "python": true, "ruby": true, "rust": true, "scala": true, "sql": true, "svelte": true,
	"swift": true, "ts": true, "typescript": true, "vue": true, "zig": true}

func codeType(name string) bool { return codeTypes[name] }

// onlyCodeTypes reports an rg that searches the files of code types only. A
// search that defines or clears a type (--type-add, --type-clear) can make
// any name mean any file.
func onlyCodeTypes(c shellcmd.Call) bool {
	found := false
	for k := 1; k < len(c.Argv); k++ {
		a, value := c.Argv[k], ""
		switch {
		case strings.HasPrefix(a, "--type-add"), strings.HasPrefix(a, "--type-clear"):
			return false
		case a == "-t" || a == "--type":
			if k++; k < len(c.Argv) && !slices.Contains(c.NonLiteral, k) {
				value = c.Argv[k]
			}
		case strings.HasPrefix(a, "--type="):
			value = strings.TrimPrefix(a, "--type=")
		case strings.HasPrefix(a, "-t"):
			value = strings.TrimPrefix(strings.TrimPrefix(a, "-t"), "=")
		default:
			continue
		}
		if !codeType(value) {
			return false
		}
		found = true
	}
	return found
}

// madeLink is a link that a command makes before it uses it: the check runs
// before the command, so the link is not on the disk to be resolved.
type madeLink struct{ from, to string }

// madeLinks are the links the command's ln and mklink calls make. A link
// named after an existing folder goes inside it, so both places count.
func madeLinks(p shellcmd.Parsed, cwd, userHome string) (out []madeLink) {
	for _, c := range p.Calls {
		if c.Name != "ln" && c.Name != "mklink" {
			continue
		}
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		vars := slices.Concat(p.Vars, c.Vars)
		var words [][]string // what each operand may be
		into := []string{}
		add := func(k int) []string {
			if !slices.Contains(c.NonLiteral, k) {
				return []string{c.Argv[k]}
			}
			return slices.DeleteFunc(shellcmd.WordPatterns(c.Argv[k], vars, userHome), func(w string) bool { return strings.Contains(w, shellcmd.Wildcard) })
		}
		for k := 1; k < len(c.Argv); k++ {
			a := c.Argv[k]
			switch v, joined := strings.CutPrefix(a, "--target-directory="); {
			case joined:
				into = []string{v}
			case c.Name == "ln" && (a == "-t" || a == "--target-directory") && k+1 < len(c.Argv):
				k++
				into = add(k)
			case c.Name == "ln" && len(a) > 1 && a[0] == '-', c.Name == "mklink" && len(a) == 2 && a[0] == '/':
			default:
				words = append(words, add(k))
			}
		}
		if c.Name == "mklink" {
			slices.Reverse(words) // the link comes first
		}
		if len(words) == 0 {
			continue
		}
		targets := words
		if len(into) == 0 {
			into = []string{"."}
			if len(words) > 1 {
				targets, into = words[:len(words)-1], words[len(words)-1]
			}
		}
		for _, i := range into {
			from := placeWord(i, dir, userHome)
			for _, target := range slices.Concat(targets...) {
				to := placeWord(target, filepath.Dir(from), userHome)
				if from == "" || to == "" {
					continue
				}
				out = append(out, madeLink{filepath.Join(from, filepath.Base(to)), to})
				if len(words) > 1 && len(targets) == 1 {
					out = append(out, madeLink{from, to})
				}
			}
		}
	}
	return out
}

// throughLinks is the placed path p with the links the command makes followed.
func throughLinks(p string, links []madeLink) string {
	for range links {
		var best madeLink
		for _, l := range links {
			if len(l.from) > len(best.from) && l.from != l.to && (p == l.from || strings.HasPrefix(p, l.from+string(filepath.Separator))) {
				best = l
			}
		}
		if best.from == "" {
			break
		}
		p = filepath.Join(best.to, p[len(best.from):])
	}
	return p
}

// textTools take prose or a web address, never a file to read, so a path in
// their input is only a mention.
var textTools = map[string]bool{"task": true, "agent": true, "todowrite": true, "websearch": true, "webfetch": true, "askuserquestion": true}

// secretToolRead is the refusal of a file tool, an MCP tool included, that
// names a secret file or searches a folder that holds one or is above it. Any
// value of the call that is such a path counts, whatever its key: MCP servers
// name their arguments as they like.
func secretToolRead(tool string, input json.RawMessage, cwd, home string) Violation {
	forms := homeForms(home)
	var args map[string]any
	if textTools[strings.ToLower(tool)] || len(forms) == 0 || json.Unmarshal(input, &args) != nil {
		return Violation{}
	}
	userHome, _ := os.UserHomeDir()
	place := func(s string) string { return placeWord(strings.TrimPrefix(s, "file://"), cwd, userHome) }
	if anyString(args, 0, func(s string) bool {
		p := place(s)
		return p != "" && secretPath(p, forms)
	}) {
		return secretViolation(whySecretFile, secretHelp)
	}
	if name := strings.ToLower(tool); name != "grep" && name != "search" {
		return Violation{}
	}
	str := func(key string) string { s, _ := args[key].(string); return s }
	// A glob that names files adds them to a type's, so a type limits the
	// search only when no such glob may keep a secret file.
	if filter := str("glob"); codeType(str("type")) && (filter == "" || strings.HasPrefix(filter, "!") || !filterKeepsSecret(filter)) {
		return Violation{} // a language's files: none of the secret ones is
	}
	if filter := str("glob"); filter != "" {
		// A glob starting with ! leaves files out, so it is no limit to others.
		if out, negated := strings.CutPrefix(filter, "!"); negated && excludesHome(out, forms) || !negated && !filterKeepsSecret(filter) {
			return Violation{}
		}
	}
	root := cwd
	if p := str("path"); p != "" {
		root = place(p)
	}
	if root != "" && sweepReaches(root, forms) {
		return secretViolation("the search reads the folder that holds OpenBox's saved credentials and signing keys", sweepHelp)
	}
	return Violation{}
}

// maxPathWord is the longest text read as a path.
const maxPathWord = 4096

// placeWord is s as an absolute path: ~ and $HOME are the user's home and a
// relative path is in cwd. "" for text that is no path, or cannot be placed.
func placeWord(s, cwd, userHome string) string {
	if s == "" || len(s) > maxPathWord || strings.ContainsAny(s, "\n\x00") {
		return ""
	}
	for _, prefix := range []string{"~", "$HOME", "${HOME}"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok && userHome != "" && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator) {
			return filepath.Join(userHome, rest)
		}
	}
	switch {
	case filepath.IsAbs(s):
		return filepath.Clean(s)
	case cwd == "":
		return ""
	}
	return filepath.Join(cwd, s)
}

// anyString reports a text in v, at any depth to 8, that hit holds for.
func anyString(v any, depth int, hit func(string) bool) bool {
	if depth > 8 {
		return false
	}
	switch v := v.(type) {
	case string:
		return hit(v)
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return anyString(e, depth+1, hit) })
	case map[string]any:
		for _, e := range v {
			if anyString(e, depth+1, hit) {
				return true
			}
		}
	}
	return false
}

// setsDotGlob is a command that makes * match a leading dot.
var setsDotGlob = regexp.MustCompile(`(?i)\b(?:dot_?glob|glob_?dots)\b`)

// secretShellRead is the refusal of a command with a word, or an input
// redirect, that names a secret file, or that sweeps a folder holding one.
func secretShellRead(script string, p shellcmd.Parsed, cwd, userHome, home string) Violation {
	forms := homeForms(home)
	if len(forms) == 0 {
		return Violation{}
	}
	named := secretViolation(strings.Replace(whySecretFile, "the call", "the command", 1), secretHelp)
	dots := setsDotGlob.MatchString(script)
	links := madeLinks(p, cwd, userHome)
	place := func(word, dir, userHome string) string { return throughLinks(placeWord(word, dir, userHome), links) }
	for _, c := range p.Calls {
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		dir = throughLinks(dir, links)
		vars := slices.Concat(p.Vars, c.Vars)
		unread := func(word string) bool {
			return slices.ContainsFunc(shellcmd.WordPatterns(word, vars, userHome), func(pat string) bool {
				if strings.Contains(pat, shellcmd.Wildcard) {
					return patternInHome(pat, dir, home)
				}
				w := place(pat, dir, userHome)
				return w != "" && secretPath(w, forms)
			})
		}
		for k := 1; k < len(c.Argv); k++ {
			word := c.Argv[k]
			if slices.Contains(c.NonLiteral, k) {
				if unread(word) {
					return named
				}
				continue
			}
			_, glob := c.Glob(k)
			for _, w := range pathsInWord(word) {
				placed := place(w, dir, "")
				switch {
				case placed == "":
				case glob && patternReaches(placed, forms, secretSamples(), dots), !glob && secretPath(placed, forms):
					return named
				}
			}
		}
		for _, r := range c.Redirects {
			if r.Output() || strings.HasPrefix(r.Op, "<<") {
				continue
			}
			placed := place(r.Target, dir, "")
			if !r.Literal && unread(r.Target) || r.Literal && placed != "" &&
				(r.Glob && patternReaches(placed, forms, secretSamples(), dots) || !r.Glob && secretPath(placed, forms)) {
				return named
			}
		}
		if sweepsSecrets(c, feedsAnother(c, p), dir, forms, dots, links) {
			return secretViolation("the command reads or copies the folder that holds OpenBox's saved credentials and signing keys", sweepHelp)
		}
	}
	return Violation{}
}

// pathsInWord are the paths a command's word may hold: the word, the value of
// --option=value and of name=value, and the file of curl's @file.
func pathsInWord(word string) []string {
	out := []string{word}
	if _, v, ok := strings.Cut(word, "="); ok {
		out = append(out, v)
	}
	for _, w := range slices.Clone(out) {
		if _, f, ok := strings.Cut(w, "@"); ok {
			out = append(out, f)
		}
	}
	return out
}

// patternReaches reports that the placed pattern may match one of rels in the
// home. As in the shell, a segment matches a leading dot only when it starts
// with one, unless dots.
func patternReaches(pattern string, forms, rels []string, dots bool) bool {
	ps := strings.Split(strings.Trim(shellcmd.FoldCase(filepath.ToSlash(pattern)), "/"), "/")
	for _, h := range forms {
		for _, rel := range rels {
			ts := strings.Split(strings.Trim(shellcmd.FoldCase(filepath.ToSlash(filepath.Join(h, rel))), "/"), "/")
			if segmentsMatch(ps, ts, dots) {
				return true
			}
		}
	}
	return false
}

func segmentsMatch(ps, ts []string, dots bool) bool {
	for i, p := range ps {
		if strings.Contains(p, "**") {
			return i >= len(ts) || dots || !slices.ContainsFunc(ts[i:], func(t string) bool { return strings.HasPrefix(t, ".") })
		}
		if i >= len(ts) || !dots && strings.HasPrefix(ts[i], ".") && !strings.HasPrefix(p, ".") {
			return false
		}
		if ok, err := path.Match(p, ts[i]); err == nil && !ok {
			return false
		}
	}
	return len(ps) == len(ts)
}

// aboveHome reports that the placed pattern may match a folder above the home.
func aboveHome(pattern string, forms []string, dots bool) bool {
	return slices.ContainsFunc(forms, func(h string) bool {
		for dir := filepath.Dir(h); ; dir = filepath.Dir(dir) {
			if patternReaches(pattern, []string{dir}, []string{"."}, dots) {
				return true
			}
			if dir == filepath.Dir(dir) {
				return false
			}
		}
	})
}

// searchesHidden reports an rg or ag that also searches hidden folders.
func searchesHidden(c shellcmd.Call) bool {
	unrestricted := 0
	for _, a := range c.Argv[1:] {
		switch {
		case a == "--hidden":
			return true
		case a == "--unrestricted":
			unrestricted++
		case len(a) > 1 && a[0] == '-' && a[1] != '-':
			for _, letter := range a[1:] {
				if letter == '.' {
					return true
				}
				if strings.ContainsRune("ABCEfgejmMtTr", letter) {
					break // the rest is this option's value
				}
				if letter == 'u' {
					unrestricted++
				}
			}
		}
	}
	return unrestricted > 1 || unrestricted == 1 && c.Name == "ag"
}

// sweepsSecrets reports a call that reads everything below a folder that holds
// a secret file or is above the home: a recursive grep, a find that runs a
// program on what it finds, or a recursive copy or archive.
func sweepsSecrets(c shellcmd.Call, fed bool, dir string, forms []string, dots bool, links []madeLink) bool {
	if !c.NameLiteral() {
		return false
	}
	// short reports a one-letter option, alone or in a group (-rn).
	short := func(letters string) bool {
		return slices.ContainsFunc(c.Argv[1:], func(a string) bool {
			return len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], letters)
		})
	}
	long := func(names ...string) bool {
		return slices.ContainsFunc(c.Argv[1:], func(a string) bool { return slices.Contains(names, a) })
	}
	roots := make([]int, 0, len(c.Argv))
	for k := 1; k < len(c.Argv); k++ {
		if !slices.Contains(c.NonLiteral, k) && c.Argv[k] != "" && (c.Argv[k][0] != '-' || c.Argv[k] == "-") {
			roots = append(roots, k)
		}
	}
	search, hidden := false, true
	switch c.Name {
	case "find":
		return findSweepsSecrets(c, fed, dir, forms, dots, links)
	case "fd", "fdfind":
		// fd lists names: it reads when it runs a program on them, or when
		// another command takes the list.
		if !fed && !short("xX") && !long("--exec", "--exec-batch") {
			return false
		}
		hidden = short("HIu") || long("--hidden", "--no-ignore", "--unrestricted")
	case "diff":
		if !short("r") && !long("--recursive") {
			return false
		}
	case "git":
		// Outside a repository, git grep searches any folder it is given.
		if !long("grep") || !long("--no-index") && !long("--untracked") {
			return false
		}
		hidden = true
	case "grep", "egrep", "fgrep", "rgrep":
		if c.Name != "rgrep" && !short("rR") && !long("--recursive", "--dereference-recursive", "--directories=recurse") {
			return false
		}
		search = true
	case "rg", "ag":
		// A glob that names files adds them to a type's.
		if long("--files") || c.Name == "rg" && onlyCodeTypes(c) && !slices.ContainsFunc(searchFilters(c), filterKeepsSecret) {
			return false // names only, or a language's files
		}
		search, hidden = true, searchesHidden(c)
	case "cp", "scp":
		if !short("rRa") && !long("--recursive", "--archive") {
			return false
		}
		roots = dropDestination(c, roots)
	case "rsync", "ditto":
		roots = dropDestination(c, roots)
	case "zip":
		if !short("r") && !long("--recurse-paths") {
			return false
		}
	case "tar", "bsdtar", "gtar":
		if !short("cru") && !long("--create", "--append", "--update") &&
			(len(c.Argv) < 2 || c.Argv[1] == "" || c.Argv[1][0] == '-' || !strings.ContainsAny(c.Argv[1], "cru")) {
			return false
		}
	default:
		return false
	}
	if leavesHomeOut(c, forms) {
		return false
	}
	if search {
		if !short("ef") && len(roots) > 0 {
			roots = roots[1:] // the pattern
		}
		if filters := searchFilters(c); len(filters) > 0 && !slices.ContainsFunc(filters, filterKeepsSecret) {
			return false
		}
	}
	// -C places what follows it.
	bases := []string{dir}
	for k, a := range c.Argv {
		if v, ok := strings.CutPrefix(a, "--directory="); ok {
			bases = append(bases, placeWord(v, dir, ""))
		} else if a == "-C" && k+1 < len(c.Argv) && !search {
			bases = append(bases, placeWord(c.Argv[k+1], dir, ""))
		}
	}
	reaches := func(root string) bool {
		// A search that skips hidden folders still searches one it is given.
		return root != "" && (holdsSecrets(root, forms) || hidden && sweepReaches(root, forms))
	}
	if search && len(roots) == 0 {
		return reaches(dir)
	}
	for _, k := range roots {
		_, glob := c.Glob(k)
		for _, base := range bases {
			placed := throughLinks(placeWord(c.Argv[k], base, ""), links)
			if glob && placed != "" && (patternReaches(placed, forms, []string{".", approvalKeysDir, "claude-code", "codex", "muse", "safety", "standalone"}, dots) ||
				hidden && aboveHome(placed, forms, dots)) ||
				!glob && k != flagValue(c, "-C") && reaches(placed) {
				return true
			}
		}
	}
	return false
}

// nameFilters are commands that pass a list of names on, or count it, and
// open none of the files named.
var nameFilters = map[string]bool{"wc": true, "head": true, "tail": true, "sort": true, "uniq": true, "grep": true, "egrep": true,
	"fgrep": true, "rg": true, "cut": true, "tr": true, "less": true, "more": true, "column": true, "nl": true, "fzf": true}

// feedsAnother reports that another command takes what c prints: it is
// captured in a $(…), or a call reads it through a pipe. A list of names is
// a read of those files once a command that can open them is given it. A
// command that only counts or filters the names passes the question on to
// the one that reads from it.
func feedsAnother(c shellcmd.Call, p shellcmd.Parsed) bool {
	for range len(p.Calls) + 1 {
		var next *shellcmd.Call
		for k := range p.Calls {
			if from := p.Calls[k].PipeFrom; from != nil && slices.Equal(from.Argv, c.Argv) {
				next = &p.Calls[k]
				break
			}
		}
		if next == nil {
			return c.Captured && c.Name != "" && !nameFilters[c.Name]
		}
		if !next.NameLiteral() || !nameFilters[next.Name] {
			return true
		}
		c = *next
	}
	return true
}

// flagValue is the index of the word after flag, or -1.
func flagValue(c shellcmd.Call, flag string) int {
	if k := slices.Index(c.Argv, flag); k >= 0 && k+1 < len(c.Argv) {
		return k + 1
	}
	return -1
}

// dropDestination is a copy's roots without the folder it copies to.
func dropDestination(c shellcmd.Call, roots []int) []int {
	if k := flagValue(c, "-t"); k > 0 {
		return slices.DeleteFunc(roots, func(r int) bool { return r == k })
	}
	if slices.ContainsFunc(c.Argv, func(a string) bool { return strings.HasPrefix(a, "--target-directory") }) || len(roots) == 0 {
		return roots
	}
	return roots[:len(roots)-1]
}

// excludesHome reports an exclusion that names the home folder itself.
func excludesHome(s string, forms []string) bool {
	return slices.ContainsFunc(forms, func(h string) bool { return path.Base(strings.Trim(s, "/!*'\"")) == filepath.Base(h) })
}

// leavesHomeOut reports an option that excludes the home by its name.
func leavesHomeOut(c shellcmd.Call, forms []string) bool {
	grep := strings.HasSuffix(c.Name, "grep")
	for k, a := range c.Argv[1:] {
		option, value, joined := strings.Cut(a, "=")
		if !joined && k+2 < len(c.Argv) {
			value = c.Argv[k+2]
		}
		switch option {
		case "--exclude", "-x":
			// grep's --exclude skips files, never a folder, and its -x is no exclusion.
			if !grep && excludesHome(value, forms) {
				return true
			}
		case "--exclude-dir", "--ignore-dir", "--ignore":
			if excludesHome(value, forms) {
				return true
			}
		case "-g", "--glob", "--iglob":
			if strings.HasPrefix(value, "!") && excludesHome(value, forms) {
				return true
			}
		}
	}
	return false
}

// searchFilters are the file patterns a search keeps to.
func searchFilters(c shellcmd.Call) (out []string) {
	for k, a := range c.Argv[1:] {
		option, value, joined := strings.Cut(a, "=")
		if !joined && k+2 < len(c.Argv) {
			value = c.Argv[k+2]
		}
		switch option {
		case "--include", "-g", "--glob", "--iglob":
			if value != "" && !strings.HasPrefix(value, "!") {
				out = append(out, value)
			}
		}
	}
	return out
}

// findSweepsSecrets reports a find that runs a program on a secret file it
// may find. Listing names is no read.
//
// fed reports that another command takes the names: a pipe, or a $(…).
func findSweepsSecrets(c shellcmd.Call, fed bool, dir string, forms []string, dots bool, links []madeLink) bool {
	if !fed && !slices.ContainsFunc(c.Argv, func(a string) bool { return a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" }) {
		return false
	}
	var roots []int
	k := 1
	for ; k < len(c.Argv) && !strings.HasPrefix(c.Argv[k], "-") && c.Argv[k] != "(" && c.Argv[k] != "!"; k++ {
		if !slices.Contains(c.NonLiteral, k) {
			roots = append(roots, k)
		}
	}
	filtered, keeps, depth := false, false, -1
	for ; k+1 < len(c.Argv); k++ {
		value := c.Argv[k+1]
		not := c.Argv[k-1] == "!" || c.Argv[k-1] == "-not"
		switch c.Argv[k] {
		case "-name", "-iname":
			if not {
				continue
			}
			filtered = true
			keeps = keeps || slices.Contains(c.NonLiteral, k+1) || filterKeepsSecret(value)
		case "-path", "-ipath", "-wholename":
			matches := func(h, s string) bool { return matchAcross(value, filepath.ToSlash(filepath.Join(h, s))) }
			if not {
				// Left out only when every place a secret file is kept is.
				if !slices.Contains(c.NonLiteral, k+1) && slices.ContainsFunc(forms, func(h string) bool {
					return !slices.ContainsFunc(secretSamples(), func(s string) bool { return !matches(h, s) })
				}) {
					return false
				}
				continue
			}
			reaches := slices.Contains(c.NonLiteral, k+1) || slices.ContainsFunc(forms, func(h string) bool {
				return slices.ContainsFunc(secretSamples(), func(s string) bool { return matches(h, s) })
			})
			filtered = true
			keeps = keeps || reaches
		case "-maxdepth":
			if n, err := strconv.Atoi(value); err == nil {
				depth = n
			}
		}
	}
	if filtered && !keeps {
		return false
	}
	reaches := func(root string) bool {
		if root == "" || !sweepReaches(root, forms) {
			return false
		}
		if _, inHome := homeRel(root, forms); inHome || depth < 0 {
			return true
		}
		// From above, the first secret file is one level below the home.
		return slices.ContainsFunc(forms, func(h string) bool {
			rel, err := filepath.Rel(root, h)
			return err != nil || strings.HasPrefix(rel, "..") || strings.Count(filepath.ToSlash(rel), "/")+2 <= depth
		})
	}
	if len(roots) == 0 {
		return reaches(dir)
	}
	return slices.ContainsFunc(roots, func(k int) bool {
		placed := throughLinks(placeWord(c.Argv[k], dir, ""), links)
		if _, glob := c.Glob(k); glob {
			return placed != "" && (patternReaches(placed, forms, []string{".", approvalKeysDir, "claude-code", "codex", "muse", "safety", "standalone"}, dots) ||
				depth < 0 && aboveHome(placed, forms, dots))
		}
		return reaches(placed)
	})
}

// matchAcross is find's -path match: * matches a slash too.
func matchAcross(pattern, p string) bool {
	ok, err := path.Match(strings.ReplaceAll(shellcmd.FoldCase(pattern), "/", "\x01"), strings.ReplaceAll(shellcmd.FoldCase(p), "/", "\x01"))
	return ok || err != nil
}
