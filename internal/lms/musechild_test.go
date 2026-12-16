package lms

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func checkerProfileWithLauncher(t *testing.T, launcher string) (profile, work string) {
	t.Helper()
	profile, err := os.MkdirTemp("", checkerProfilePrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) })
	work = filepath.Join(profile, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if launcher != "" {
		if err := os.WriteFile(filepath.Join(profile, checkerLauncherFile), []byte(launcher), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return profile, work
}

// A Muse hook is a checker run's only with the launcher proof; the folder
// name alone never drops a hook.
func TestMuseCheckerRunRequiresLauncherProof(t *testing.T) {
	const launcher = 4242
	prev := launchedBySelf
	t.Cleanup(func() { launchedBySelf = prev })
	launchedBySelf = func(pid int) bool { return pid == launcher }

	profile, work := checkerProfileWithLauncher(t, strconv.Itoa(launcher))
	_, noMarker := checkerProfileWithLauncher(t, "")
	_, stranger := checkerProfileWithLauncher(t, "777")
	_, garbage := checkerProfileWithLauncher(t, "not a pid")
	nested := filepath.Join(t.TempDir(), checkerProfilePrefix+"nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, checkerLauncherFile), []byte(strconv.Itoa(launcher)), 0600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		profile:           true,
		work:              true,
		noMarker:          false,
		stranger:          false, // the named launcher is not this hook's ancestor
		garbage:           false,
		nested:            false, // not directly under a temp root
		t.TempDir():       false,
		"":                false,
		"work":            false, // relative
		work + "/missing": false,
		os.TempDir():      false,
	} {
		if got := MuseCheckerRun(path); got != want {
			t.Errorf("MuseCheckerRun(%q) = %v, want %v", path, got, want)
		}
	}
	// macOS spells the temp root both /var/... and /private/var/....
	if runtime.GOOS == "darwin" && strings.HasPrefix(work, "/var/") && !MuseCheckerRun("/private"+work) {
		t.Error("the /private spelling of the profile was not recognized")
	}
	// Muse may hand its hook the TMPDIR the checker gave it: the profile.
	t.Setenv("TMPDIR", profile)
	if !MuseCheckerRun(work) {
		t.Error("profile not recognized with TMPDIR inside it")
	}
}

// Neither this process nor its direct parent counts as the launcher: a
// provider process must separate the hook from the OpenBox that started it,
// and the launcher must run the same binary.
func TestAncestorRunsSelfRejectsSelfAndParent(t *testing.T) {
	if ancestorRunsSelf(os.Getpid()) || ancestorRunsSelf(os.Getppid()) {
		t.Fatal("self or direct parent accepted as the launcher")
	}
}
