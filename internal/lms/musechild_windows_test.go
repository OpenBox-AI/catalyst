package lms

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMuseCheckerRunInWindowsTempWithoutInheritedEnvironment(t *testing.T) {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := os.MkdirTemp(filepath.Join(local, "Temp"), checkerProfilePrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) })
	work := filepath.Join(profile, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP", "USERPROFILE"} {
		t.Setenv(key, "")
	}
	const launcher = 4242
	prev := launchedBySelf
	t.Cleanup(func() { launchedBySelf = prev })
	launchedBySelf = func(pid int) bool { return pid == launcher }
	if MuseCheckerRun(work) {
		t.Fatal("a profile without a launcher record was accepted")
	}
	mark := filepath.Join(profile, checkerLauncherFile)
	if err := os.WriteFile(mark, []byte(strconv.Itoa(launcher)), 0600); err != nil {
		t.Fatal(err)
	}
	if !MuseCheckerRun(work) {
		t.Fatal("a verified checker was not recognized with its hook environment cleared")
	}
}
