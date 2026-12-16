//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// versionedEngine is a stand-in engine that answers `version --json` with
// version on channel; tag makes two stand-ins of one version differ in bytes.
func versionedEngine(version, channel, tag string) string {
	return "#!/bin/sh\n# " + tag + "\nprintf '%s\\n' '" + versionDoc(version, channel) + "'\n"
}

// installedEngineForTest puts body at the administrator-owned engine, as an
// earlier install would have.
func installedEngineForTest(t *testing.T, body string) string {
	t.Helper()
	path := devconfig.AdminEnginePath()
	writeEngineFile(t, path, body)
	return path
}

// sourceEngineForTest writes the engine a plan names as its source.
func sourceEngineForTest(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bin", "openbox")
	writeEngineFile(t, path, body)
	return path
}

// writeDowngradeFlagForTest writes the administrator's downgrade flag.
func writeDowngradeFlagForTest(t *testing.T, version string) string {
	t.Helper()
	flag := devconfig.AdminEngineDowngradeFlagPath()
	writeManagedForTest(t, flag, []byte(version+"\n"))
	return flag
}

// engineFolderHoldsOnly fails unless the engine's folder holds only names:
// a refused copy, and every version run's scratch folder, is gone.
func engineFolderHoldsOnly(t *testing.T, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(devconfig.AdminEnginePath()))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(names, ",") {
		t.Errorf("the engine folder holds %v, want %v", got, names)
	}
}

// An install never puts an older engine in place of a newer one: the copy is
// refused, the installed engine stays byte for byte, and nothing is left
// beside it. An administrator's flag naming a different version allows
// nothing and stays.
func TestAnOlderEngineIsNotInstalledOverANewerOne(t *testing.T) {
	cases := map[string]struct{ installed, next string }{
		"older release":                     {versionedEngine("1.5.0", "release", "a"), versionedEngine("1.2.0", "release", "b")},
		"pre-release of the installed":      {versionedEngine("1.5.0", "release", "a"), versionedEngine("1.5.0-rc.1", "release", "b")},
		"development build of a lower core": {versionedEngine("1.5.0", "release", "a"), versionedEngine("0.1.0-dev", "development", "b")},
		"new engine reports no version":     {versionedEngine("1.5.0", "release", "a"), "#!/bin/sh\nexit 0\n"},
		"new engine reports no semver":      {versionedEngine("1.5.0", "release", "a"), versionedEngine("abc1234", "development", "b")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			isolateManaged(t)
			admin := installedEngineForTest(t, c.installed)
			flag := writeDowngradeFlagForTest(t, "1.4.0")

			err := applyEngine(sourceEngineForTest(t, c.next))
			if err == nil || !strings.Contains(err.Error(), "older") || !strings.Contains(err.Error(), flag) {
				t.Fatalf("install_engine = %v, want a refusal naming the downgrade flag", err)
			}
			if got := string(readFileForTest(t, admin)); got != c.installed {
				t.Errorf("the installed engine changed to %q", got)
			}
			if _, err := os.Stat(flag); err != nil {
				t.Errorf("a flag naming another version was used up: %v", err)
			}
			engineFolderHoldsOnly(t, "openbox")
		})
	}
}

// With the administrator's flag naming exactly the older version, the
// install puts it in place and removes the flag, so it allows one downgrade.
func TestTheDowngradeFlagAllowsThatOneVersion(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	installedEngineForTest(t, versionedEngine("1.5.0", "release", "a"))
	older := versionedEngine("1.2.0", "release", "b")
	source := sourceEngineForTest(t, older)
	flag := writeDowngradeFlagForTest(t, "1.2.0")

	var detail string
	ap := activation.AdminPlan{UID: os.Getuid(), Purpose: activation.AdminPurposeInstallHooks,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}}}
	if err := applyHooksPlan(ap, func(r activation.AdminOpResult) { detail = r.Detail }); err != nil {
		t.Fatalf("install_engine with the flag: %v", err)
	}
	if got := string(readFileForTest(t, devconfig.AdminEnginePath())); got != older {
		t.Errorf("the engine is %q, want the allowed older one", got)
	}
	if _, err := os.Lstat(flag); !os.IsNotExist(err) {
		t.Errorf("the downgrade flag is still there: %v", err)
	}
	if !strings.Contains(detail, "downgraded from 1.5.0 to 1.2.0") {
		t.Errorf("the result does not say it downgraded: %q", detail)
	}
	engineFolderHoldsOnly(t, "openbox")

	// Used up: the same downgrade again is refused.
	installedEngineForTest(t, versionedEngine("1.5.0", "release", "a"))
	if err := applyEngine(source); err == nil {
		t.Fatal("the flag allowed a second downgrade")
	}
}

// A newer or equal version installs, and a flag it does not need stays.
func TestANewerOrEqualEngineInstalls(t *testing.T) {
	cases := map[string]string{
		"newer release":                  versionedEngine("1.6.0", "release", "b"),
		"equal release":                  versionedEngine("1.5.0", "release", "b"),
		"development build of that core": versionedEngine("v1.5.0-2-gabc1234-dirty", "development", "b"),
	}
	for name, next := range cases {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			isolateManaged(t)
			installedEngineForTest(t, versionedEngine("1.5.0", "release", "a"))
			flag := writeDowngradeFlagForTest(t, "1.2.0")
			if err := applyEngine(sourceEngineForTest(t, next)); err != nil {
				t.Fatalf("install_engine: %v", err)
			}
			if got := string(readFileForTest(t, devconfig.AdminEnginePath())); got != next {
				t.Errorf("the engine is %q", got)
			}
			if _, err := os.Stat(flag); err != nil {
				t.Errorf("a flag the install did not use was removed: %v", err)
			}
			engineFolderHoldsOnly(t, "openbox")
		})
	}
}

// An installed engine whose version cannot be read never blocks a repair,
// even by an engine that reports an old version or none.
func TestAnInstalledEngineWithNoReadableVersionDoesNotBlock(t *testing.T) {
	cases := map[string]string{
		"exits without output":     "#!/bin/sh\nexit 0\n",
		"fails":                    "#!/bin/sh\necho broken >&2\nexit 3\n",
		"prints no document":       "#!/bin/sh\necho 'openbox 9.9.9'\n",
		"reports no semver":        versionedEngine("abc1234", "development", "a"),
		"is no program it can run": "\x7fELF garbage that is no program\n",
	}
	for name, installed := range cases {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			isolateManaged(t)
			installedEngineForTest(t, installed)
			next := versionedEngine("0.0.1", "release", "b")
			if err := applyEngine(sourceEngineForTest(t, next)); err != nil {
				t.Fatalf("install_engine over an engine that %s: %v", name, err)
			}
			if got := string(readFileForTest(t, devconfig.AdminEnginePath())); got != next {
				t.Errorf("the engine is %q", got)
			}
			engineFolderHoldsOnly(t, "openbox")
		})
	}
}

// An installed engine stopped while it reports its version (as the
// developer's account can stop a process running as it) fails the install
// instead of counting as unreadable, and leaves the engine in place.
func TestAnInstalledEngineStoppedWhileReportingBlocks(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	installed := "#!/bin/sh\nkill -9 $$\n"
	admin := installedEngineForTest(t, installed)
	err := applyEngine(sourceEngineForTest(t, versionedEngine("1.0.0", "release", "b")))
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("install_engine = %v, want a refusal for the stopped version run", err)
	}
	if got := string(readFileForTest(t, admin)); got != installed {
		t.Errorf("the installed engine changed to %q", got)
	}
	engineFolderHoldsOnly(t, "openbox")
}

// The version run gets nothing of this process's environment: an engine
// reporting what it was given sees only its scratch home and fixed PATH.
func TestTheEngineVersionRunHasItsOwnEnvironment(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	t.Setenv("OPENBOX_LEAK_CHECK", "leaked")
	dir := t.TempDir()
	report := filepath.Join(dir, "env")
	engine := filepath.Join(dir, "openbox")
	writeEngineFile(t, engine, "#!/bin/sh\nenv > '"+report+"'\nprintf '%s\\n' '"+versionDoc("1.0.0", "release")+"'\n")
	v, err := readEngineVersion(engine, activation.AdminPlan{UID: os.Getuid()})
	if err != nil || v.raw != "1.0.0" || !v.release {
		t.Fatalf("readEngineVersion = %+v, %v", v, err)
	}
	env := string(readFileForTest(t, report))
	if strings.Contains(env, "OPENBOX_LEAK_CHECK") || !strings.Contains(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin") ||
		!strings.Contains(env, "OPENBOX_TRACE_DIR=") {
		t.Errorf("the version run's environment:\n%s", env)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("the version run left its scratch folder: %v", entries)
	}
}
