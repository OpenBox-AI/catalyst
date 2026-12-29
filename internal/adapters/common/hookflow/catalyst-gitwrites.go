package hookflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

// gitRunWriteEvidence tells the judge why a rule limited to some commands is
// checked against a write: the write itself runs nothing, but a later git
// command (a push, a commit, a plain diff) may run what it adds.
const gitRunWriteEvidence = "This write changes git's configuration, a git hook or a git attribute driver: a later git command, such as a push, a commit or a diff, may run a command this write adds."

const (
	// gitRunTimeout bounds the one git config read per repository.
	gitRunTimeout = time.Second
	// maxGitRunRepos bounds the repositories a call's writes are read
	// against; a call that writes into more is taken as changing what git
	// runs.
	maxGitRunRepos = 4
	// maxHookEntries bounds the entries of one hook folder whose symlink
	// targets are followed.
	maxHookEntries = 64
	// maxGitFileBytes bounds a .git or commondir indirection file.
	maxGitFileBytes = 4 << 10
	// gitRunConfigKeys are the configuration keys that name more files git
	// runs or reads configuration and attributes from.
	gitRunConfigKeys = `^(core\.hookspath|core\.attributesfile|include\.path|includeif\..+\.path)$`
)

// attributeDriver matches a gitattributes line that selects a filter, diff
// or merge driver by name: the driver's command is configuration git runs.
// A set, unset or unspecified attribute (diff, -diff, !diff) selects git's
// own handling and runs nothing.
var attributeDriver = regexp.MustCompile(`(?i)(^|\s)(filter|diff|merge)=\S`)

// hookManagerFiles are the files a hook manager's installed git hook reads
// the commands it runs from (pre-commit's repo: local entries, lefthook's
// commands). A write to them changes what a commit or a push runs.
var hookManagerFiles = map[string]bool{
	".pre-commit-config.yaml": true, "lefthook.yml": true, ".lefthook.yml": true,
	"lefthook-local.yml": true, ".lefthook-local.yml": true,
}

// hookManagerDirs are folders whose files a hook manager's installed hook
// runs as hooks, whether or not core.hooksPath names them (husky's runner in
// .husky/_ sources the hook scripts beside it).
var hookManagerDirs = map[string]bool{".husky": true}

// gitRunPaths is what a write may change of what git runs, beyond the files
// gitRunName recognises by name: the configured hook folders, the files
// hooks are symlinks to, every configuration file git reads (the global
// ones, include and includeIf targets) and the attribute files beside
// .gitattributes.
type gitRunPaths struct {
	dirs  []string
	files map[string]bool
	attrs map[string]bool
}

// writesGitRun reports whether any of a call's file changes may change what
// a later git command runs: a write to a git directory's config, hooks or
// info/attributes (a linked worktree's common directory included), to the
// .git entry that points a worktree at its git directory, to a configured
// hook folder or a file a hook links to, to a hook manager's commands, to a
// global or included configuration file, or one that adds a filter, diff
// or merge driver to an attributes file. A change whose destination is not
// known may be any of these, so it counts.
//
// What a hook or a configured helper runs in turn (a script a hook calls by
// name) is not followed: a write to such a script is judged only when the
// script is itself one of these files.
func writesGitRun(changes []constraints.FileChange, cwd string) bool {
	var paths []string
	attrs := map[string]constraints.FileChange{}
	for _, c := range changes {
		if c.Path == "" {
			return true
		}
		for _, p := range []string{c.Path, c.CanonicalPath, c.OldPath, c.OldCanonicalPath} {
			if p == "" {
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			p = filepath.Clean(p)
			if gitRunName(p) {
				return true
			}
			if strings.EqualFold(filepath.Base(p), ".gitattributes") && attributesMayRun(c) {
				return true
			}
			paths = append(paths, p)
			attrs[p] = c
		}
	}
	if len(paths) == 0 {
		return false
	}
	folders := []string{cwd}
	for _, p := range paths {
		folders = append(folders, filepath.Dir(p))
	}
	known, ok := readGitRunPaths(folders)
	if !ok {
		return true
	}
	for _, p := range paths {
		if known.covers(p) {
			return true
		}
		if known.attrs[foldPath(p)] && attributesMayRun(attrs[p]) {
			return true
		}
	}
	return false
}

// attributesMayRun reports an attributes-file change that may select a
// driver: added lines naming one, or content OpenBox did not read in full.
// A deletion selects none.
func attributesMayRun(c constraints.FileChange) bool {
	if c.Op == constraints.OpDelete {
		return false
	}
	if c.Coverage != constraints.CoverageFull {
		return true
	}
	for _, line := range c.Added {
		if attributeDriver.MatchString(line) {
			return true
		}
	}
	return false
}

// gitRunName reports a path that changes what git runs by its name alone:
// the .git entry itself (a linked worktree's pointer to its git directory),
// a git directory's config, config.worktree or commondir, anything in its
// hooks folder, and its info/attributes, in the repository's own .git and in
// the per-worktree and per-module git directories below it; a hook
// manager's hook folder or command file.
func gitRunName(p string) bool {
	parts := strings.Split(filepath.ToSlash(p), "/")
	for i, part := range parts {
		switch {
		case strings.EqualFold(part, ".git"):
			if i == len(parts)-1 || gitDirRunFile(parts[i+1:]) {
				return true
			}
		case hookManagerDirs[strings.ToLower(part)] && i < len(parts)-1:
			return true
		}
	}
	return hookManagerFiles[strings.ToLower(parts[len(parts)-1])]
}

// gitDirRunFile reports a path, relative to a git directory, that git reads
// what to run from: its configuration, its hooks, its attributes and the
// commondir pointer of a linked worktree's git directory.
func gitDirRunFile(rel []string) bool {
	if len(rel) == 0 {
		return false
	}
	for _, part := range rel {
		if strings.EqualFold(part, "hooks") {
			return true
		}
	}
	switch strings.ToLower(rel[len(rel)-1]) {
	case "config", "config.worktree", "commondir":
		return true
	case "attributes":
		return len(rel) >= 2 && strings.EqualFold(rel[len(rel)-2], "info")
	}
	return false
}

func (g gitRunPaths) covers(p string) bool {
	f := foldPath(p)
	if g.files[f] {
		return true
	}
	for _, d := range g.dirs {
		if f == d || strings.HasPrefix(f, d+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (g *gitRunPaths) addDir(dir string) {
	for _, d := range []string{dir, constraints.Canonical(dir)} {
		g.dirs = append(g.dirs, foldPath(d))
	}
}

func (g *gitRunPaths) addFile(set map[string]bool, file string) {
	set[foldPath(file)] = true
	set[foldPath(constraints.Canonical(file))] = true
}

// foldPath is a cleaned path as this platform's default file system compares
// it: case-insensitively on macOS and Windows.
func foldPath(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// gitRepo is the repository a path sits in: its working-tree root, its git
// directory and the common directory a linked worktree shares.
type gitRepo struct {
	top, gitDir, commonDir string
}

// readGitRunPaths reads, for the repositories the folders sit in, the hook
// folders and configuration and attribute files git runs or reads beyond
// the ones gitRunName knows by name. It reports false when the folders span
// more repositories than it reads.
func readGitRunPaths(folders []string) (gitRunPaths, bool) {
	g := gitRunPaths{files: map[string]bool{}, attrs: map[string]bool{}}
	home, _ := os.UserHomeDir()
	if v := os.Getenv("GIT_CONFIG_GLOBAL"); v != "" {
		g.addFile(g.files, expandHome(v, home))
	}
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	if home != "" {
		g.addFile(g.files, filepath.Join(home, ".gitconfig"))
	}
	if xdg != "" {
		g.addFile(g.files, filepath.Join(xdg, "git", "config"))
		g.addFile(g.attrs, filepath.Join(xdg, "git", "attributes"))
	}
	seen := map[string]bool{}
	for _, folder := range folders {
		repo, dir := findGitRepo(folder)
		key := repo.top + "\x00" + dir
		if seen[key] {
			continue
		}
		if len(seen) == maxGitRunRepos {
			return g, false
		}
		seen[key] = true
		g.readRepo(repo, dir, home)
	}
	return g, true
}

// readRepo adds one repository's git directories, hook folders (with the
// files their hooks link to) and the configuration it names. dir is where
// git is asked: the working-tree root, or the nearest existing folder when
// the path is in no repository.
func (g *gitRunPaths) readRepo(repo gitRepo, dir, home string) {
	base := dir
	if repo.top != "" {
		base = repo.top
	}
	hooks := []string{}
	if repo.gitDir != "" {
		// A git directory not named .git (a separate git directory) is
		// matched by place rather than by gitRunName.
		for _, gd := range []string{repo.gitDir, repo.commonDir} {
			for _, f := range []string{"config", "config.worktree", "commondir", filepath.Join("info", "attributes")} {
				g.addFile(g.files, filepath.Join(gd, f))
			}
			hooks = append(hooks, filepath.Join(gd, "hooks"))
		}
	}
	entries, err := gitConfigEntries(dir, gitRunConfigKeys)
	if err != nil {
		// The configuration could not be read: the repository's own
		// hooks path, read from its config file, is covered all the same.
		if repo.commonDir != "" {
			if v := configHooksPath(filepath.Join(repo.commonDir, "config")); v != "" {
				hooks = append(hooks, resolveConfigPath(v, base, home))
			}
		}
	}
	for _, e := range entries {
		switch {
		case e.key == "core.hookspath":
			hooks = append(hooks, resolveConfigPath(e.value, base, home))
		case e.key == "core.attributesfile":
			g.addFile(g.attrs, resolveConfigPath(e.value, base, home))
		default:
			from := dir
			if e.origin != "" {
				from = filepath.Dir(resolveConfigPath(e.origin, dir, home))
			}
			g.addFile(g.files, resolveConfigPath(e.value, from, home))
		}
	}
	for _, h := range hooks {
		g.addDir(h)
		// husky's runner folder (.husky/_) sources the hooks beside it.
		if filepath.Base(h) == "_" {
			g.addDir(filepath.Dir(h))
		}
		g.addHookTargets(h)
	}
}

// addHookTargets adds the files a hook folder's symlinked hooks point at: a
// write there changes the hook as surely as a write to the hook.
func (g *gitRunPaths) addHookTargets(dir string) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	entries, _ := f.ReadDir(maxHookEntries)
	for _, e := range entries {
		if e.Type()&os.ModeSymlink == 0 {
			continue
		}
		if target, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name())); err == nil {
			g.addFile(g.files, target)
		}
	}
}

type gitConfigEntry struct{ origin, key, value string }

// gitConfigEntries reads the matching keys as git in dir reads them (every scope,
// includes followed), with each value's origin file. No match is not an
// error. It runs no program the repository names: config reads no index,
// and fsmonitor is off all the same.
func gitConfigEntries(dir, keys string) ([]gitConfigEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitRunTimeout)
	defer cancel()
	cmd := gitexec.CommandContext(ctx, "config", "--includes", "--show-origin", "-z", "--get-regexp", keys)
	cmd.Dir = dir
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(out) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// -z with --show-origin prints the origin, then key and value split by
	// a newline, each ended by NUL.
	fields := strings.Split(string(out), "\x00")
	if len(fields)%2 != 1 || fields[len(fields)-1] != "" {
		return nil, errors.New("unexpected git config output")
	}
	var entries []gitConfigEntry
	for i := 0; i+1 < len(fields); i += 2 {
		key, value, _ := strings.Cut(fields[i+1], "\n")
		origin, isFile := strings.CutPrefix(fields[i], "file:")
		if !isFile {
			origin = ""
		}
		entries = append(entries, gitConfigEntry{origin: origin, key: strings.ToLower(key), value: value})
	}
	return entries, nil
}

// configHooksPath reads core.hooksPath from one config file without git: a
// fallback when git cannot answer. It reads the plain [core] form only.
func configHooksPath(file string) string {
	b, err := readBounded(file, 256<<10)
	if err != nil {
		return ""
	}
	inCore := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inCore = strings.EqualFold(strings.Trim(line, "[] \t"), "core")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if inCore && ok && strings.EqualFold(strings.TrimSpace(key), "hookspath") {
			return strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return ""
}

// findGitRepo finds the repository a folder sits in by walking up from it,
// or its nearest existing parent, to a .git entry, following a .git file and
// a commondir file to the git and common directories. dir is that nearest
// existing folder.
func findGitRepo(folder string) (repo gitRepo, dir string) {
	dir = filepath.Clean(folder)
	for {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return gitRepo{}, dir
		}
		dir = parent
	}
	for d := dir; ; {
		entry := filepath.Join(d, ".git")
		if fi, err := os.Stat(entry); err == nil {
			repo.top = d
			repo.gitDir = entry
			if !fi.IsDir() {
				repo.gitDir = indirection(entry, "gitdir:", d)
			}
			repo.commonDir = repo.gitDir
			if repo.gitDir != "" {
				if c := indirection(filepath.Join(repo.gitDir, "commondir"), "", repo.gitDir); c != "" {
					repo.commonDir = c
				}
			}
			return repo, dir
		}
		parent := filepath.Dir(d)
		if parent == d {
			return gitRepo{}, dir
		}
		d = parent
	}
}

// indirection reads a .git or commondir file: a path after prefix,
// relative to base. It is "" when the file cannot be read.
func indirection(file, prefix, base string) string {
	b, err := readBounded(file, maxGitFileBytes)
	if err != nil {
		return ""
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), prefix)
	v = strings.TrimSpace(v)
	if !ok || v == "" {
		return ""
	}
	if !filepath.IsAbs(v) {
		v = filepath.Join(base, v)
	}
	return filepath.Clean(v)
}

func readBounded(file string, limit int64) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(f, limit)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// resolveConfigPath is a path value from git configuration as git takes it:
// ~/ is the home folder, and a relative path is relative to base.
func resolveConfigPath(v, base, home string) string {
	v = expandHome(v, home)
	if !filepath.IsAbs(v) {
		v = filepath.Join(base, v)
	}
	return filepath.Clean(v)
}

func expandHome(v, home string) string {
	if home != "" && (v == "~" || strings.HasPrefix(v, "~/")) {
		return filepath.Join(home, strings.TrimPrefix(v, "~"))
	}
	return v
}
