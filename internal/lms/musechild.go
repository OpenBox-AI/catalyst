package lms

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// checkerProfilePrefix names every temp profile a checker run executes in
// (executeCLI's MkdirTemp and the queue's profileDir).
const checkerProfilePrefix = "openbox-inference-"

// checkerLauncherFile, written into a Muse checker's profile, holds the pid of
// the OpenBox process that started the run.
const checkerLauncherFile = "checker-launcher"

// launchedBySelf reports whether pid is an ancestor of this process, above its
// parent, running the same OpenBox binary; a seam for tests.
var launchedBySelf = ancestorRunsSelf

// MuseCheckerRun reports whether a Muse hook working in path was fired by a
// checker run this OpenBox started. Muse clears its hooks' environment, so
// InferenceChild's inherited marker never reaches them. The proof is the same
// as InferenceChild's without the environment: path lies in a checker profile
// directly under a temp root, the profile names its launcher, and that
// launcher is an ancestor of this hook running the same OpenBox binary. A
// directory name alone never qualifies, so a session started in a look-alike
// folder stays governed.
func MuseCheckerRun(path string) bool {
	root, ok := checkerProfileRoot(path)
	if !ok {
		return false
	}
	raw, err := devconfig.ReadRegular(filepath.Join(root, checkerLauncherFile), 32)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	return err == nil && pid > 1 && launchedBySelf(pid)
}

// checkerProfileRoot returns the openbox-inference-* directory directly under
// a temp root that holds path. Both sides are resolved, so /var and
// /private/var name the same place on macOS.
func checkerProfileRoot(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	for dir := resolved; ; {
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		if strings.HasPrefix(filepath.Base(dir), checkerProfilePrefix) && tempRoot(parent) {
			return dir, true
		}
		dir = parent
	}
}

// tempRoot reports whether dir (already resolved) is a directory temp
// profiles are created in, even when the hook's own TMPDIR is unset (Muse's
// cleared environment) or is the profile itself (the checker sets it so).
func tempRoot(dir string) bool {
	candidates := []string{os.TempDir()}
	if t := os.TempDir(); strings.HasPrefix(filepath.Base(t), checkerProfilePrefix) {
		candidates = append(candidates, filepath.Dir(t))
	}
	if runtime.GOOS != "windows" {
		candidates = append(candidates, "/tmp", "/var/tmp")
	}
	for _, c := range candidates {
		if r, err := filepath.EvalSymlinks(c); err == nil && r == dir {
			return true
		}
	}
	return platformCheckerTempRoot(dir)
}
