package hookflow

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

var localHookPath = regexp.MustCompile(`^\.?[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

func inactiveGitHooks(r *os.Root, folder, verb string) bool {
	info, err := r.Lstat(folder)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil || !info.IsDir() {
		return false
	}
	hooks, err := r.Open(folder)
	if err != nil {
		return false
	}
	defer hooks.Close()
	names, err := hooks.Readdirnames(65)
	if (err != nil && err != io.EOF) || len(names) > 64 {
		return false
	}
	for _, name := range names {
		// Commit and push hooks do not run on direct index updates.
		// Unknown hooks (including index and reference hooks) stay under review.
		if strings.HasSuffix(name, ".sample") || name == "pre-push" || verb != "commit" && (name == "pre-commit" || name == "prepare-commit-msg" || name == "commit-msg" || name == "post-commit") {
			continue
		}
		return false
	}
	return true
}

// Check repository identity without running a pager, a filter or a hook. Git
// itself runs only to report its configuration, after the local checks pass.
// Worktree indirections and overrides stay unresolved.
func directGitCheckout(root, dir, verb string) bool {
	return directGitCheckoutWithWrites(root, dir, verb, nil)
}
func directGitCheckoutWithWrites(root, dir, verb string, writes stageWrites) bool {
	if runtime.GOOS == "windows" || !filepath.IsAbs(root) || !filepath.IsAbs(dir) {
		return false
	}
	// Git treats cat as disabling the pager.
	if pager := os.Getenv("GIT_PAGER"); pager != "" && pager != "cat" {
		return false
	}
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_EXEC_PATH", "GIT_GLOB_PATHSPECS", "GIT_ICASE_PATHSPECS", "GIT_EXTERNAL_DIFF", "GIT_CONFIG", "GIT_ATTR_SOURCE", "GIT_LITERAL_PATHSPECS", "GIT_NOGLOB_PATHSPECS"} {
		if os.Getenv(k) != "" {
			return false
		}
	}
	if t, ok := placeTarget(root, dir, false); !ok || !t.dir {
		return false
	}
	repo, at := findGitRepo(dir)
	if at != dir || repo.top != root || repo.gitDir != filepath.Join(root, ".git") || repo.commonDir != repo.gitDir {
		return false
	}
	if _, dirOK, ok := fileIdentity(root, ".git"); !ok || !dirOK {
		return false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer r.Close()
	b, err := devconfig.ReadRegularInRoot(r, ".git/config", 16384)
	if err != nil {
		return false
	}
	folder := ".git/hooks"
	section := ""
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.Contains(line, "\\") {
			return false
		}
		if strings.HasPrefix(line, "[") {
			section = strings.ToLower(line)
			if section != "[user]" && section != "[commit]" && section != "[core]" && !strings.HasPrefix(line, "[remote \"") && !strings.HasPrefix(line, "[branch \"") {
				return false
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return false
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "name", "email":
			if section != "[user]" {
				return false
			}
		case "gpgsign":
			if section != "[commit]" || value != "false" {
				return false
			}
		case "hookspath":
			if section != "[core]" || !filepath.IsLocal(value) || !localHookPath.MatchString(value) || filepath.Clean(value) != value || strings.Contains(value, "..") {
				return false
			}
			if _, isDir, ok := fileIdentity(root, value); !ok || !isDir {
				return false
			}
			folder = value
		case "repositoryformatversion", "filemode", "logallrefupdates", "ignorecase", "precomposeunicode", "symlinks", "url", "fetch", "remote", "merge":
		case "bare":
			if value != "false" {
				return false
			}
		default:
			return false
		}
	}
	for name := range writes {
		rel, err := filepath.Rel(root, name)
		if err != nil || !filepath.IsLocal(rel) || strings.HasPrefix(strings.ToLower(rel)+"/", strings.ToLower(folder)+"/") {
			return false
		}
	}
	return inactiveGitHooks(r, folder, verb) && onlyCheckoutHooks(root, folder, verb)
}

// gitProgramKeys are the settings that make Git run a program during a query,
// a direct index update or a commit, or use another working tree.
const gitProgramKeys = `^(core\.(hookspath|fsmonitor|worktree)|hook\..+|commit\.gpgsign|log\.showsignature|diff\.external|diff\..+\.(command|textconv)|filter\..+\.(clean|smudge|process))$`

// lfsFilter is what Git LFS itself configures. It runs no other program.
var lfsFilter = regexp.MustCompile(`^git-lfs (?:clean|smudge|filter-process)(?: --skip)?(?: -- %f)?$`)

// gitConfiguredHooks reads every configuration scope: system, user, included
// files and the checkout. ok is false when a setting makes Git run a program
// for verb, or when Git cannot report its configuration.
func gitConfiguredHooks(dir, verb string) (folder string, ok bool) {
	entries, err := gitConfigEntries(dir, gitProgramKeys)
	if err != nil {
		return "", false
	}
	folder = ".git/hooks"
	for _, e := range entries {
		switch {
		case e.key == "core.hookspath":
			folder = e.value // the last value wins
		case e.key == "core.fsmonitor":
			if e.value != "true" && e.value != "false" {
				return "", false
			}
		case e.key == "commit.gpgsign":
			if verb == "commit" && e.value != "false" {
				return "", false
			}
		case e.key == "log.showsignature":
			if e.value != "false" {
				return "", false
			}
		case strings.HasPrefix(e.key, "filter.lfs.") && lfsFilter.MatchString(e.value):
		default:
			return "", false
		}
	}
	return folder, true
}

// onlyCheckoutHooks reports whether Git takes its hooks from folder and runs
// no other configured program for verb.
func onlyCheckoutHooks(root, folder, verb string) bool {
	used, ok := gitConfiguredHooks(root, verb)
	return ok && used == folder
}

// gitQueryRunsNoProgram reports that a Git query in dir runs no program that
// the environment or the configuration names.
func gitQueryRunsNoProgram(dir string) bool {
	if os.Getenv("GIT_EXTERNAL_DIFF") != "" {
		return false
	}
	_, ok := gitConfiguredHooks(dir, "")
	return ok
}
