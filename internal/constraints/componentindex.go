package constraints

// The component index: what React components a repo already has, so a check
// can ask "reuse Button?" when an agent writes a near-duplicate. It is built
// lexically (no TypeScript toolchain on the hook path), cached per repo and
// commit under <OpenBox home>/index/, and only ever read by the hook; the
// build runs in a detached `openbox lms index` child.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

// IndexSchemaVersion is the cached file's shape; a file of another version
// is a cache miss and is rebuilt.
const IndexSchemaVersion = 1

const (
	// maxIndexedFileBytes skips generated or vendored bundles: no hand-written
	// component file is this large.
	maxIndexedFileBytes = 1 << 20
	// maxIndexFileBytes bounds the cached index a hook reads.
	maxIndexFileBytes = 64 << 20
	// maxIndexesPerRepo bounds the cached commits kept for one repo.
	maxIndexesPerRepo = 3
	// maxTagsPerComponent bounds the JSX tag list a file contributes.
	maxTagsPerComponent = 64
	// gitTimeout bounds every git call the index makes.
	gitTimeout = 30 * time.Second
	// refreshLockWait is how long a hook's refresh waits for a running
	// builder before giving up; a hook must stay fast.
	refreshLockWait = 500 * time.Millisecond
)

// ErrIndexBusy reports that another process holds the repo's index lock.
var ErrIndexBusy = errors.New("constraints: another process is building this repo's component index")

// Component is one exported React component found in the repo.
type Component struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"` // slash-separated, relative to the repo root
	Props []string `json:"props"`
	Tags  []string `json:"tags"` // JSX tags rendered in the component's file
}

// Index is a repo's components at one commit (plus the untracked files of
// the worktree it was built from).
type Index struct {
	SchemaVersion    int         `json:"schema_version"`
	RetrieverVersion string      `json:"retriever_version"`
	Repo             string      `json:"repo"`
	Commit           string      `json:"commit"`
	BuiltAt          time.Time   `json:"built_at"`
	Components       []Component `json:"components"`
}

// indexLoc is where one repo's index for its current HEAD lives.
type indexLoc struct {
	root   string // repo top level, symlinks resolved
	repo   string // canonical repo identity
	key    string // sha256(repo)[:8]
	commit string // HEAD
	dir    string // <home>/index
}

func (l indexLoc) indexPath() string { return l.pathFor(l.commit) }
func (l indexLoc) pathFor(commit string) string {
	return filepath.Join(l.dir, l.key+"-"+commit+".json")
}
func (l indexLoc) lockPath() string { return filepath.Join(l.dir, l.key+".lock") }

// RepoRoot is the top level of the git work tree containing dir.
func RepoRoot(dir string) (string, error) {
	out, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", fmt.Errorf("constraints: %s is not inside a git work tree", dir)
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	return filepath.Clean(root), nil
}

func locateIndex(repoDir string) (indexLoc, error) {
	root, err := RepoRoot(repoDir)
	if err != nil {
		return indexLoc{}, err
	}
	head, err := runGit(root, "rev-parse", "HEAD")
	if err != nil {
		return indexLoc{}, err
	}
	home, err := devconfig.Home()
	if err != nil {
		return indexLoc{}, err
	}
	repo := canonicalRepo(root)
	sum := sha256.Sum256([]byte(repo))
	return indexLoc{
		root:   root,
		repo:   repo,
		key:    hex.EncodeToString(sum[:])[:8],
		commit: strings.TrimSpace(string(head)),
		dir:    filepath.Join(home, "index"),
	}, nil
}

// canonicalRepo names the repo the same way from every worktree: its origin
// as host/path, else its shared git directory. The remote form mirrors
// adapters/common/git's CanonicalRemote, which this package cannot import
// (that package imports hookflow, which imports this one).
func canonicalRepo(root string) string {
	if out, err := runGit(root, "config", "--get", "remote.origin.url"); err == nil {
		u := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
		switch {
		case strings.HasPrefix(u, "git@"):
			return strings.Replace(strings.TrimPrefix(u, "git@"), ":", "/", 1)
		case strings.Contains(u, "://"):
			rest := strings.SplitN(u, "://", 2)[1]
			if at := strings.LastIndex(rest, "@"); at >= 0 {
				rest = rest[at+1:]
			}
			return rest
		case u != "":
			return u
		}
	}
	if out, err := runGit(root, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		d := strings.TrimSpace(string(out))
		if r, err := filepath.EvalSymlinks(d); err == nil {
			d = r
		}
		return "local:" + filepath.ToSlash(d)
	}
	return "local:" + filepath.ToSlash(root)
}

// runGit runs git in dir with a deadline, ignoring any GIT_DIR-style
// variables inherited from a git hook so the repo is always dir's.
// It starts no monitor program the repository configures (gitexec.Args): a
// session start reads the index before the developer has asked for anything.
func runGit(dir string, args ...string) ([]byte, error) {
	return runGitContext(context.Background(), dir, args...)
}

func runGitContext(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := gitexec.CommandContext(ctx, append([]string{"-C", dir}, args...)...)
	env := make([]string, 0, len(cmd.Env))
	for _, kv := range cmd.Env {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX":
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("constraints: git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// BuildIndex parses the repo's *.tsx and *.jsx files (tracked, plus untracked
// files git does not ignore) into an Index. It writes nothing.
func BuildIndex(repoDir string) (Index, error) {
	loc, err := locateIndex(repoDir)
	if err != nil {
		return Index{}, err
	}
	return buildAt(loc)
}

func buildAt(loc indexLoc) (Index, error) {
	out, err := runGit(loc.root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.tsx", "*.jsx")
	if err != nil {
		return Index{}, err
	}
	seen := map[string]bool{}
	var comps []Component
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		comps = append(comps, parseFile(loc.root, rel)...)
	}
	sortComponents(comps)
	return Index{
		SchemaVersion:    IndexSchemaVersion,
		RetrieverVersion: RetrieverVersion,
		Repo:             loc.repo,
		Commit:           loc.commit,
		BuiltAt:          time.Now().UTC().Round(0),
		Components:       comps,
	}, nil
}

// parseFile reads one root-relative file; a missing, unreadable or oversized
// file contributes nothing.
func parseFile(root, rel string) []Component {
	p := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxIndexedFileBytes {
		return nil
	}
	src, err := ReadRegular(p, maxIndexedFileBytes)
	if err != nil {
		return nil
	}
	return parseComponents(rel, src)
}

func sortComponents(c []Component) {
	sort.Slice(c, func(i, j int) bool {
		if c[i].Path != c[j].Path {
			return c[i].Path < c[j].Path
		}
		return c[i].Name < c[j].Name
	})
}

// LoadIndex reads the cached index for the repo's current HEAD. A missing
// file, or one of another schema or retriever version, is fs.ErrNotExist.
func LoadIndex(repoDir string) (Index, error) {
	loc, err := locateIndex(repoDir)
	if err != nil {
		return Index{}, err
	}
	return loadAt(loc.indexPath())
}

func loadAt(p string) (Index, error) {
	b, err := ReadRegular(p, maxIndexFileBytes)
	if err != nil {
		return Index{}, err
	}
	var idx Index
	if err := json.Unmarshal(b, &idx); err != nil {
		return Index{}, fmt.Errorf("constraints: index %s: %w", filepath.Base(p), err)
	}
	if idx.SchemaVersion != IndexSchemaVersion || idx.RetrieverVersion != RetrieverVersion {
		return Index{}, fmt.Errorf("constraints: index %s is version %d/%s: %w", filepath.Base(p), idx.SchemaVersion, idx.RetrieverVersion, fs.ErrNotExist)
	}
	return idx, nil
}

// IndexCached reports whether a usable index for the repo's HEAD exists.
func IndexCached(repoDir string) bool {
	_, err := LoadIndex(repoDir)
	return err == nil
}

func writeIndex(p string, idx Index) error {
	b, err := json.Marshal(idx)
	if err != nil {
		return fmt.Errorf("constraints: marshal index: %w", err)
	}
	if err := atomicWriteFile(p, b, 0o600); err != nil {
		return fmt.Errorf("constraints: write index: %w", err)
	}
	return nil
}

// RebuildIndex builds the repo's index for HEAD, caches it and evicts old
// ones, all under the repo's index lock. A held lock means another builder
// is running: it returns ErrIndexBusy without building.
func RebuildIndex(repoDir string) (Index, string, error) {
	loc, err := locateIndex(repoDir)
	if err != nil {
		return Index{}, "", err
	}
	if err := os.MkdirAll(loc.dir, 0o700); err != nil {
		return Index{}, "", fmt.Errorf("constraints: create %s: %w", loc.dir, err)
	}
	lk := flock.New(loc.lockPath())
	ok, err := lk.TryLock()
	if err != nil {
		return Index{}, "", fmt.Errorf("constraints: index lock: %w", err)
	}
	if !ok {
		return Index{}, "", ErrIndexBusy
	}
	defer lk.Unlock()

	idx, err := buildAt(loc)
	if err != nil {
		return Index{}, "", err
	}
	if err := writeIndex(loc.indexPath(), idx); err != nil {
		return Index{}, "", err
	}
	if err := evictIndexes(loc); err != nil {
		logf("component index: evict: %v", err)
	}
	return idx, loc.indexPath(), nil
}

// evictIndexes keeps only this repo's index files whose commit is the HEAD
// of one of its worktrees, at most maxIndexesPerRepo of them: the current
// HEAD's first, then the most recently written. Other repos' files are never
// touched. The caller holds the lock.
func evictIndexes(loc indexLoc) error {
	out, err := runGit(loc.root, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	heads := map[string]bool{loc.commit: true}
	for _, line := range strings.Split(string(out), "\n") {
		if sha, ok := strings.CutPrefix(strings.TrimSpace(line), "HEAD "); ok {
			heads[sha] = true
		}
	}
	files, err := filepath.Glob(filepath.Join(loc.dir, loc.key+"-*.json"))
	if err != nil {
		return err
	}
	type kept struct {
		path  string
		mtime time.Time
	}
	var keep []kept
	var errs []error
	for _, f := range files {
		commit := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), loc.key+"-"), ".json")
		if !heads[commit] {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		var mt time.Time
		if info, err := os.Stat(f); err == nil {
			mt = info.ModTime()
		}
		if f == loc.indexPath() {
			mt = time.Now().Add(time.Hour) // always first
		}
		keep = append(keep, kept{f, mt})
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].mtime.After(keep[j].mtime) })
	for i := maxIndexesPerRepo; i < len(keep); i++ {
		if err := os.Remove(keep[i].path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RefreshIndex re-parses the given files (absolute, or relative to repoDir)
// and rewrites the cached index for HEAD under the repo's lock. With no
// cached index it does nothing and reports false: the next build covers the
// files. It waits briefly for a running builder, then returns ErrIndexBusy.
func RefreshIndex(repoDir string, files ...string) (bool, error) {
	loc, err := locateIndex(repoDir)
	if err != nil {
		return false, err
	}
	rels := make([]string, 0, len(files))
	for _, f := range files {
		rel, err := RepoRelative(loc.root, repoDir, f)
		if err != nil {
			return false, err
		}
		rels = append(rels, rel)
	}
	if _, err := os.Stat(loc.indexPath()); err != nil {
		return false, nil
	}
	lk := flock.New(loc.lockPath())
	ctx, cancel := context.WithTimeout(context.Background(), refreshLockWait)
	defer cancel()
	if ok, err := lk.TryLockContext(ctx, 10*time.Millisecond); err != nil || !ok {
		return false, ErrIndexBusy
	}
	defer lk.Unlock()

	idx, err := loadAt(loc.indexPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	changed := map[string]bool{}
	for _, r := range rels {
		changed[r] = true
	}
	comps := idx.Components[:0:0]
	for _, c := range idx.Components {
		if !changed[c.Path] {
			comps = append(comps, c)
		}
	}
	for _, r := range rels {
		comps = append(comps, parseFile(loc.root, r)...)
	}
	sortComponents(comps)
	idx.Components = comps
	idx.BuiltAt = time.Now().UTC().Round(0)
	if err := writeIndex(loc.indexPath(), idx); err != nil {
		return false, err
	}
	return true, nil
}

// RepoRelative turns f (absolute, or relative to base) into a slash path
// relative to root (as RepoRoot returns it), refusing anything outside it.
func RepoRelative(root, base, f string) (string, error) {
	p := f
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	p = filepath.Clean(p)
	// Resolve symlinks through the deepest existing ancestor so /tmp and
	// /private/tmp compare equal even for a file that no longer exists.
	dir, rest := p, ""
	for {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			p = filepath.Join(r, rest)
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("constraints: %s is outside the repo %s", f, root)
	}
	return filepath.ToSlash(rel), nil
}

// IsComponentSource reports whether a root-relative path is a .tsx or .jsx
// file the index covers.
func IsComponentSource(rel string) bool {
	switch strings.ToLower(path.Ext(filepath.ToSlash(rel))) {
	case ".tsx", ".jsx":
		return true
	}
	return false
}

// --- lexical parsing --------------------------------------------------------

var (
	reFuncDecl  = regexp.MustCompile(`(?m)^[ \t]*(export[ \t]+)?(default[ \t]+)?(async[ \t]+)?function[ \t]+([A-Z][A-Za-z0-9_]*)`)
	reConstDecl = regexp.MustCompile(`(?m)^[ \t]*(export[ \t]+)?(?:const|let|var)[ \t]+([A-Z][A-Za-z0-9_]*)[ \t]*(?::[^=\n]*)?=[ \t]*`)
	reClassDecl = regexp.MustCompile(`(?m)^[ \t]*(export[ \t]+)?(default[ \t]+)?class[ \t]+([A-Z][A-Za-z0-9_]*)`)
	// A const is a component only when its value is a function, a wrapped
	// function, a styled element or JSX.
	reComponentRHS = regexp.MustCompile(`^(async\b|\(|function\b|[A-Za-z_$][\w$]*[ \t]*=>|(React\.)?(forwardRef|memo)\b|styled\b|<)`)
	reExportList   = regexp.MustCompile(`\bexport[ \t]*\{([^}]*)\}([ \t]*from\b)?`)
	reExportDef    = regexp.MustCompile(`(?m)\bexport[ \t]+default[ \t]+([A-Z][A-Za-z0-9_]*)[ \t]*;?[ \t]*$`)
	reMemberKey    = regexp.MustCompile(`^(?:readonly\s+)?(["']?)([A-Za-z_$][\w$-]*)(["']?)\s*\??\s*[:(]`)
	reBindingKey   = regexp.MustCompile(`^([A-Za-z_$][\w$]*)\s*(?:[:=]|$)`)
	reIdent        = regexp.MustCompile(`^[A-Za-z_$][\w$]*`)
)

type decl struct {
	name     string
	end      int // offset just past the declaration head
	exported bool
}

// parseComponents finds the exported PascalCase components of one file. A
// component's props are the members of its <Name>Props interface or type,
// of a *Props type its first parameter is annotated with, and the keys its
// first parameter destructures. Every component of the file carries the
// file's JSX tags.
func parseComponents(rel string, src []byte) []Component {
	code, blank := lexSource(src)

	var decls []decl
	for _, m := range reFuncDecl.FindAllSubmatchIndex(blank, -1) {
		decls = append(decls, decl{string(blank[m[8]:m[9]]), m[1], m[2] >= 0})
	}
	for _, m := range reConstDecl.FindAllSubmatchIndex(blank, -1) {
		if reComponentRHS.Match(blank[m[1]:]) {
			decls = append(decls, decl{string(blank[m[4]:m[5]]), m[1], m[2] >= 0})
		}
	}
	for _, m := range reClassDecl.FindAllSubmatchIndex(blank, -1) {
		decls = append(decls, decl{string(blank[m[6]:m[7]]), m[1], m[2] >= 0})
	}

	exported := map[string]bool{}
	for _, m := range reExportList.FindAllSubmatch(blank, -1) {
		if len(m[2]) > 0 {
			continue // a re-export: indexed at its own file
		}
		for _, item := range strings.Split(string(m[1]), ",") {
			if f := strings.Fields(item); len(f) > 0 {
				exported[f[0]] = true
			}
		}
	}
	for _, m := range reExportDef.FindAllSubmatch(blank, -1) {
		exported[string(m[1])] = true
	}

	tags := jsxTags(blank)
	seen := map[string]bool{}
	var out []Component
	for _, d := range decls {
		if seen[d.name] || !(d.exported || exported[d.name]) || !isPascal(d.name) {
			continue
		}
		seen[d.name] = true
		props := map[string]bool{}
		for _, p := range typeMembers(code, blank, d.name+"Props") {
			props[p] = true
		}
		keys, annotated := paramProps(code, blank, d.end)
		for _, k := range keys {
			props[k] = true
		}
		if annotated != "" && annotated != d.name+"Props" && strings.HasSuffix(annotated, "Props") {
			for _, p := range typeMembers(code, blank, annotated) {
				props[p] = true
			}
		}
		out = append(out, Component{Name: d.name, Path: rel, Props: sortedKeys(props), Tags: tags})
	}
	return out
}

// isPascal: an upper-case first letter and at least one lower-case letter,
// so SCREAMING_CASE constants are not components.
func isPascal(s string) bool {
	return s != "" && s[0] >= 'A' && s[0] <= 'Z' && strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz")
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// lexSource returns two views of src with identical offsets: code has
// comments blanked, blank additionally has string and template contents
// blanked, so neither a comment nor a string can fake a declaration or tag.
// Newlines are kept. A ' or " string ends at a newline, which bounds the
// damage of an apostrophe in JSX text to its line.
func lexSource(src []byte) (code, blank []byte) {
	code = append([]byte(nil), src...)
	blank = append([]byte(nil), src...)
	wipe := func(b []byte, i int) {
		if b[i] != '\n' {
			b[i] = ' '
		}
	}
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for ; i < len(src) && src[i] != '\n'; i++ {
				wipe(code, i)
				wipe(blank, i)
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := bytes.Index(src[i+2:], []byte("*/"))
			stop := len(src)
			if end >= 0 {
				stop = i + 2 + end + 2
			}
			for ; i < stop; i++ {
				wipe(code, i)
				wipe(blank, i)
			}
			i--
		case c == '"' || c == '\'' || c == '`':
			j := i + 1
			for ; j < len(src); j++ {
				if src[j] == '\\' {
					wipe(blank, j)
					j++
					if j < len(src) {
						wipe(blank, j)
					}
					continue
				}
				if src[j] == c || (c != '`' && src[j] == '\n') {
					break
				}
				wipe(blank, j)
			}
			i = j
		}
	}
	return code, blank
}

// jsxTags lists the distinct tags opened in the file: a '<' not preceded by
// an identifier, '.', ')' or ']' (which would make it a generic or a
// comparison), followed by a name and then whitespace, '/' or '>'.
func jsxTags(blank []byte) []string {
	set := map[string]bool{}
	for i := 0; i < len(blank); i++ {
		if blank[i] != '<' {
			continue
		}
		if i > 0 {
			if p := blank[i-1]; isIdentByte(p) || p == '.' || p == ')' || p == ']' {
				continue
			}
		}
		j := i + 1
		for j < len(blank) && (isIdentByte(blank[j]) || blank[j] == '.') {
			j++
		}
		if j == i+1 || j >= len(blank) || !isLetter(blank[i+1]) || blank[j-1] == '.' {
			continue
		}
		switch blank[j] {
		case ' ', '\t', '\n', '\r', '/', '>':
			set[string(blank[i+1:j])] = true
		}
	}
	tags := sortedKeys(set)
	if len(tags) > maxTagsPerComponent {
		tags = tags[:maxTagsPerComponent]
	}
	return tags
}

func isIdentByte(b byte) bool {
	return isLetter(b) || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// typeMembers returns the top-level member names of `interface <name> {…}`
// or of every object literal in `type <name> = …`.
func typeMembers(code, blank []byte, name string) []string {
	q := regexp.QuoteMeta(name)
	if m := regexp.MustCompile(`\binterface[ \t]+` + q + `\b[^{;]*\{`).FindIndex(blank); m != nil {
		return objectKeys(code, blank, m[1]-1, reMemberKey)
	}
	m := regexp.MustCompile(`\btype[ \t]+` + q + `\b[ \t]*(?:<[^=]*>)?[ \t]*=`).FindIndex(blank)
	if m == nil {
		return nil
	}
	var keys []string
	depth := 0
	for i := m[1]; i < len(blank); i++ {
		switch c := blank[i]; c {
		case '{':
			if depth == 0 {
				keys = append(keys, objectKeys(code, blank, i, reMemberKey)...)
				i = matchClose(blank, i)
				continue
			}
			depth++
		case '(', '[', '<':
			depth++
		case ')', ']', '>', '}':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				return keys
			}
		case '\n':
			if depth == 0 {
				rest := bytes.TrimLeft(blank[i+1:], " \t\r\n")
				if len(rest) == 0 || !bytes.ContainsAny(rest[:1], "&|{") {
					return keys
				}
			}
		}
	}
	return keys
}

// paramProps reads the first parameter after a declaration head: the keys
// it destructures and the type name it is annotated with, if any. It looks
// through wrappers such as memo(…), forwardRef<…>((…)) and function(…).
func paramProps(code, blank []byte, from int) (keys []string, annotated string) {
	i := from
	limit := min(len(blank), from+400)
	for range 4 {
		open := bytes.IndexByte(blank[i:limit], '(')
		if open < 0 {
			return nil, ""
		}
		i += open + 1
		j := skipSpace(blank, i)
		if j >= len(blank) {
			return nil, ""
		}
		switch {
		case blank[j] == '(':
			i = j
			continue
		case bytes.HasPrefix(blank[j:], []byte("function")):
			i = j + len("function")
			continue
		case blank[j] == '{':
			keys = objectKeys(code, blank, j, reBindingKey)
			end := matchClose(blank, j) + 1
			return keys, annotationAfter(blank, end)
		default:
			if id := reIdent.Find(blank[j:]); id != nil {
				return nil, annotationAfter(blank, j+len(id))
			}
			return nil, ""
		}
	}
	return nil, ""
}

func annotationAfter(blank []byte, i int) string {
	i = skipSpace(blank, i)
	if i < len(blank) && blank[i] == '?' {
		i++
	}
	if i >= len(blank) || blank[i] != ':' {
		return ""
	}
	i = skipSpace(blank, i+1)
	if i > len(blank) {
		return ""
	}
	return string(reIdent.Find(blank[i:]))
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// matchClose returns the offset of the brace closing the one at open, or
// the last offset when it is unbalanced.
func matchClose(blank []byte, open int) int {
	depth := 0
	for i := open; i < len(blank); i++ {
		switch blank[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(blank) - 1
}

// objectKeys splits the brace block at open into entries at its top level
// (on ',', ';' or a newline) and returns the key each entry starts with.
// Depth is tracked on blank; keys are read from code so a quoted key such
// as "aria-label" keeps its text. Spread and index-signature entries are
// skipped.
func objectKeys(code, blank []byte, open int, key *regexp.Regexp) []string {
	end := matchClose(blank, open)
	var keys []string
	depth, start := 0, open+1
	flush := func(stop int) {
		entry := bytes.TrimSpace(code[start:stop])
		if m := key.FindSubmatch(entry); m != nil {
			k := m[len(m)-1]
			if key == reMemberKey {
				if string(m[1]) != string(m[3]) {
					return
				}
				k = m[2]
			}
			keys = append(keys, string(k))
		}
	}
	for i := open + 1; i < end; i++ {
		switch blank[i] {
		case '{', '(', '[', '<':
			depth++
		case '}', ')', ']':
			if depth > 0 {
				depth--
			}
		case '>':
			// "=>" is not a closing angle bracket.
			if depth > 0 && blank[i-1] != '=' {
				depth--
			}
		case ',', ';', '\n':
			if depth == 0 {
				flush(i)
				start = i + 1
			}
		}
	}
	flush(end)
	return keys
}

// WorktreeBranch returns only an attached local branch from the selected checkout.
// symbolic-ref also handles an unborn branch and linked worktrees.
func WorktreeBranch(ctx context.Context, root string) string {
	if !filepath.IsAbs(root) {
		return ""
	}
	out, err := runGitContext(ctx, root, "symbolic-ref", "--quiet", "HEAD")
	name, local := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/heads/")
	if err != nil || !local {
		return ""
	}
	return name
}
