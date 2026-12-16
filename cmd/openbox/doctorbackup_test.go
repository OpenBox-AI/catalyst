package main

import (
	"os"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func doctorBackupFixture(t *testing.T) (store, traceDir string) {
	t.Helper()
	home := isolateHomeUnbound(t)
	traceDir = withTraceDir(t)
	store = devconfig.StoreDir(home)
	for _, dir := range []string{store, traceDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return store, traceDir
}

func TestDoctorShowsExcludedFolders(t *testing.T) {
	store, traceDir := doctorBackupFixture(t)
	tm := withTMUtil(t)
	tm.excluded[store], tm.excluded[traceDir] = true, true
	a, out := backupApp(t, nil)

	a.reportBackupExclusion()

	for _, dir := range []string{store, traceDir} {
		if !strings.Contains(out.String(), dir+": excluded from Time Machine") {
			t.Errorf("doctor did not show %s as excluded:\n%s", dir, out)
		}
	}
}

func TestDoctorShowsAFolderThatIsNotExcluded(t *testing.T) {
	store, traceDir := doctorBackupFixture(t)
	tm := withTMUtil(t)
	tm.excluded[traceDir] = true
	a, out := backupApp(t, nil)
	c := &doctorCollector{seen: map[string]int{}}
	a.doctor = c

	a.reportBackupExclusion()

	if !strings.Contains(out.String(), store+": NOT excluded from Time Machine") ||
		!strings.Contains(out.String(), "openbox init") {
		t.Errorf("doctor did not show %s as included, with the fix:\n%s", store, out)
	}
	warned := false
	for _, f := range c.findings {
		if strings.Contains(f.Summary, store) && f.Severity == "warn" {
			warned = true
		}
	}
	if !warned {
		t.Errorf("an included store is not a warning finding: %+v", c.findings)
	}
}

func TestDoctorSaysANotYetCreatedFolderIsNotThereYet(t *testing.T) {
	store, _ := doctorBackupFixture(t)
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	tm := withTMUtil(t)
	a, out := backupApp(t, nil)

	a.reportBackupExclusion()

	if tm.called("isexcluded", store) {
		t.Errorf("doctor asked tmutil about a folder that does not exist: %v", tm.calls)
	}
	if !strings.Contains(out.String(), store+": not created yet") {
		t.Errorf("doctor output:\n%s", out)
	}
}

// A host without Time Machine: no tmutil, and the developer is told what to
// exclude in their own backup tool.
func TestDoctorOffMacOSNamesTheFoldersToSkip(t *testing.T) {
	store, traceDir := doctorBackupFixture(t)
	a, out := backupApp(t, nil)

	a.reportBackupExclusion() // the package default refuses tmutil, so reaching it panics

	s := out.String()
	if !strings.Contains(s, "backup tool") || !strings.Contains(s, store) || !strings.Contains(s, traceDir) {
		t.Errorf("doctor did not name the folders a backup tool should skip:\n%s", s)
	}
}
