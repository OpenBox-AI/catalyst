package hookflow

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// The component index, as the hook sees it: SessionStart starts a detached
// `openbox lms index` build when the repo's HEAD has no cached index, and a
// PostToolUse that wrote a component file folds that one file into the
// cached index. Both are no-ops unless local_constraints is on, and neither
// writes to the hook's stdout.

// Seams: tests replace the index child's binary and its start.
var (
	indexSelfOverride string
	indexStart        = (*exec.Cmd).Start
)

// componentsGlob is where a written file must sit for a PostToolUse refresh.
const componentsGlob = "**/components/**"

// WarmIndex starts `openbox lms index --repo <root>` detached when cwd is in
// a git repo whose HEAD has no cached component index. It never waits for
// the child; a second child for the same repo exits on the index lock.
func WarmIndex(logger *log.Logger, tool, cwd string) {
	if !localConstraintsOn() || cwd == "" {
		return
	}
	root, err := constraints.RepoRoot(cwd)
	if err != nil {
		return // not a repo: nothing to index
	}
	if constraints.IndexCached(root) {
		return
	}
	self, ok := selfBinary(logger, indexSelfOverride, "component index")
	if !ok {
		return
	}
	cmd := exec.Command(self, "lms", "index", "--repo", root)
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	if dir, err := constraints.SessionsDir(tool); err == nil {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			if lf := (Spool{Dir: dir}).openCappedLog(filepath.Join(dir, LMSChildLogName), maxFlusherLogBytes); lf != nil {
				defer lf.Close()
				cmd.Stdout, cmd.Stderr = lf, lf
			}
		}
	}
	cmd.SysProcAttr = detachAttr()
	if err := indexStart(cmd); err != nil {
		logger.Printf("component index: start build (retried at the next SessionStart): %v", err)
		return
	}
	if cmd.Process != nil {
		go func() { _ = cmd.Wait() }()
	}
}

// MaybeRefreshIndex re-parses path into the repo's cached component index
// after a successful file write (tool Write, Edit, MultiEdit or apply_patch)
// of a .tsx or .jsx file under a components/ directory. A relative path is
// taken from cwd. Anything else, a repo with no cached index yet, or
// local_constraints off is a no-op returning nil. A refresh that loses the
// race to a running builder returns constraints.ErrIndexBusy.
func MaybeRefreshIndex(cwd, tool, path string) error {
	if !localConstraintsOn() || path == "" {
		return nil
	}
	switch tool {
	case "Write", "Edit", "MultiEdit", "apply_patch":
	default:
		return nil
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	root, err := constraints.RepoRoot(filepath.Dir(abs))
	if err != nil {
		return nil // not in a repo: nothing is indexed
	}
	rel, err := constraints.RepoRelative(root, cwd, abs)
	if err != nil || !constraints.IsComponentSource(rel) || !constraints.Match(componentsGlob, rel) {
		return nil
	}
	_, err = constraints.RefreshIndex(root, rel)
	return err
}
