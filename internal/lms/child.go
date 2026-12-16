package lms

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const inferenceChildEnv = "OPENBOX_INFERENCE_CHILD"

// providerSessionEnv marks only the child and gives it a private temp directory.
func providerSessionEnv(env []string, profile string) []string {
	return append(env, "TMPDIR="+profile, "TEMP="+profile, "TMP="+profile,
		inferenceChildEnv+"="+strconv.Itoa(os.Getpid())+":"+profile)
}

// InferenceChild reports whether a hook is running inside a provider session
// launched by OpenBox. A copied environment or prompt text cannot establish
// that relationship. The hook may run in a different working directory.
func InferenceChild() bool {
	mark := os.Getenv(inferenceChildEnv)
	if mark == "" {
		return false
	}
	pidText, profile, ok := strings.Cut(mark, ":")
	launcher, err := strconv.Atoi(pidText)
	if !ok || err != nil || launcher <= 1 || !filepath.IsAbs(profile) {
		return false
	}
	// TMPDIR (TEMP on Windows) is set independently by the launcher. Use
	// SameFile so /var and /private/var on macOS identify the same directory.
	if !strings.HasPrefix(filepath.Base(profile), "openbox-inference-") {
		return false
	}
	temp, err := os.Stat(os.TempDir())
	if err != nil {
		return false
	}
	expected, err := os.Stat(profile)
	if err != nil || !expected.IsDir() || !os.SameFile(temp, expected) {
		return false
	}
	return ancestorRunsSelf(launcher)
}

// ancestorRunsSelf reports whether launcher is an ancestor of this process
// with at least one process (the provider or its wrapper) between them, and
// runs the same OpenBox binary. Never trust an environment value or a file
// alone.
func ancestorRunsSelf(launcher int) bool {
	for pid, depth := os.Getppid(), 0; pid > 1 && depth < 64; depth++ {
		if pid == launcher && depth > 0 {
			// Claude's installer can place a separate copy of the same binary
			// at the hook path. Either install can have launched this helper.
			self, err := os.Executable()
			if err != nil {
				return false
			}
			same, err := devconfig.SameFileContents(self, processExecutable(pid))
			return err == nil && same
		}
		pid = processParent(pid)
	}
	return false
}
