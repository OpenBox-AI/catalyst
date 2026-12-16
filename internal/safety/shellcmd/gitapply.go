package shellcmd

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// GitApplyDiffPaths reports the paths the git apply call p.Calls[i] can
// change when its only input is the output of a git diff, run in the same
// directory, that is limited by explicit pathspecs (git diff -- README.md |
// git apply -R). Such a patch holds changes to the pathspecs' files and
// nothing else, so the apply edits at most those paths: each one is returned
// resolved against the run directory. ok is false for every other shape,
// which leaves the patch's files unknown: a patch file, a patch from cat,
// curl or a variable, a git diff with no pathspec or with a pathspec git
// reads as a pattern (a glob or :(magic)), a diff of blobs (rev:path), a
// diff option that changes the patch's file names or text (--relative,
// --no-prefix, --src-prefix, --ext-diff, --textconv), an apply option that
// rewrites them (-p, --directory), a git option that moves either side to
// another repository (-C, --git-dir), a wrapper or environment prefix, or a
// diff whose output is mixed with anything else on its way into the pipe.
//
// The command must not change what git reads before either side runs: any
// other call in it that is not read-only (git config, a write to a config
// or attributes file) and any assignment of a git, home or search-path
// variable (export GIT_DIR=…) leave the files unknown. Configuration and
// attributes already on disk are the caller's to read: they can rename the
// patch's files or replace its text.
//
// A returned path may name a directory, which a pathspec covers with
// everything under it: the caller decides what it may treat as one file.
func GitApplyDiffPaths(p Parsed, i int) ([]string, bool) {
	if p.Unavailable || i < 0 || i >= len(p.Calls) {
		return nil, false
	}
	c := p.Calls[i]
	if !plainGitCall(c, "apply") || len(c.Operands) != 1 || readsRedirectedInput(c) {
		return nil, false
	}
	for f := range c.Flags {
		name, _, _ := strings.Cut(f, "=")
		if !applyKeepsNames[name] && !strings.HasPrefix(f, "git:") {
			return nil, false
		}
	}
	d := c.PipeFrom
	if d == nil || !plainGitCall(*d, "diff") || d.Captured || len(d.Redirects) > 0 || d.Cwd != c.Cwd || d.PipeFrom != nil {
		return nil, false
	}
	for j := range p.Calls {
		if j != i && &p.Calls[j] != d && CallEffect(p.Calls[j]).Kind != EffectReadsOnly {
			return nil, false
		}
	}
	if slices.ContainsFunc(p.Assigned, gitEnvironment) {
		return nil, false
	}
	var paths []string
	pathspecs := false
	for i := d.opIdx[0] + 1; i < len(d.Argv); i++ {
		w := d.Argv[i]
		switch {
		case pathspecs:
			if w == "" || strings.HasPrefix(w, ":") || strings.ContainsAny(w, `*?[]\`) {
				return nil, false
			}
			if !filepath.IsAbs(w) {
				w = filepath.Join(d.Cwd, w)
			}
			paths = append(paths, filepath.Clean(w))
		case w == "--":
			pathspecs = true
		case strings.HasPrefix(w, "-") && !diffKeepsNames[w] && !diffContext.MatchString(w):
			return nil, false
		case strings.Contains(w, ":"):
			// rev:path names a blob, whose diff is named by its own path,
			// not limited by the pathspecs.
			return nil, false
		}
	}
	return paths, len(paths) > 0
}

var (
	// applyKeepsNames are the git apply flags that apply a patch's files by
	// the names it gives them, or only some of them (--include, --exclude).
	applyKeepsNames = map[string]bool{
		"reverse": true, "index": true, "3": true, "3way": true, "verbose": true, "v": true, "q": true, "quiet": true,
		"include": true, "exclude": true, "recount": true, "reject": true, "allow-empty": true,
		"whitespace": true, "ignore-whitespace": true, "ignore-space-change": true,
	}
	// diffKeepsNames are the git diff options that leave the patch naming
	// its files with git's standard a/ and b/ prefixes.
	diffKeepsNames = map[string]bool{
		"--cached": true, "--staged": true, "--merge-base": true, "-R": true, "--binary": true, "--full-index": true,
		"--no-color": true, "--no-ext-diff": true, "--no-renames": true, "--minimal": true, "--patch": true, "-p": true, "-u": true,
	}
	diffContext = regexp.MustCompile(`^(?:-U[0-9]+|--unified=[0-9]+)$`)
)

// gitEnvironment reports a variable that changes which repository,
// configuration or program git uses: any GIT_ variable, the home and
// XDG configuration directories its global configuration is read from, and
// the search path that finds git itself.
func gitEnvironment(name string) bool {
	return strings.HasPrefix(name, "GIT_") || name == "HOME" || name == "XDG_CONFIG_HOME" || name == "PATH"
}

// plainGitCall reports a literal git call of the subcommand, with no wrapper
// and no global option other than one that only decides whether output is
// paged: one that runs in the call's own repository.
func plainGitCall(c Call, sub string) bool {
	if c.Name != "git" || !c.Literal || len(c.Wrappers) > 0 || c.InputScript || c.Cwd == "" ||
		len(c.Operands) == 0 || c.Operands[0] != sub || len(c.opIdx) == 0 {
		return false
	}
	for f := range c.Flags {
		if g, ok := strings.CutPrefix(f, "git:"); ok && g != "no-pager" && g != "paginate" {
			return false
		}
	}
	return true
}

// readsRedirectedInput reports a call whose standard input a redirect
// replaces: a file, a here-document, a here-string or a duplicated
// descriptor.
func readsRedirectedInput(c Call) bool {
	for _, r := range c.Redirects {
		if strings.HasPrefix(r.Op, "<") || r.Fd == "0" {
			return true
		}
	}
	return false
}
