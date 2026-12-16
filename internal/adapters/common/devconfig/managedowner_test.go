package devconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// managedLocationLayers puts the managed location under a test root and
// clears the development override, so the managed file is read as a hook
// reads it on a shipped install.
func managedLocationLayers(t *testing.T, body string) string {
	t.Helper()
	isolateConfig(t)
	t.Cleanup(SetManagedRootForTest(t.TempDir()))
	t.Setenv(EnvManagedConfig, "")
	os.Unsetenv(EnvManagedConfig)
	path := ManagedConfigPath()
	writeJSON(t, path, body)
	return path
}

// meAsAdmin lets this test's own account stand in for root, as a file the
// administrator wrote would have.
func meAsAdmin(t *testing.T) {
	t.Helper()
	me := strconv.Itoa(os.Getuid())
	t.Cleanup(SetAdminOwnerForTest(func(owner string) bool { return owner == "0" || owner == me }))
}

// The reviewer's probe: a managed file at the managed location that the
// developer owns (the agent could have written it) is ignored, and doctor
// says so; the same file administrator-owned is the org's mandate.
func TestManagedFileTheUserOwnsIsIgnored(t *testing.T) {
	path := managedLocationLayers(t, `{"secret_detection":false,"locked":["secret_detection"]}`)
	if !ResolveSecretDetection() {
		t.Fatal("a user-owned managed file turned secret detection off")
	}
	st := Managed()
	if st.Present || st.Refused == "" {
		t.Fatalf("Managed() = %+v, want the file refused", st)
	}
	if _, err := ReadManagedFile(path); !errors.Is(err, ErrManagedNotAdmin) {
		t.Fatalf("ReadManagedFile = %v, want ErrManagedNotAdmin", err)
	}
	found := false
	for _, l := range LooseningSources() {
		found = found || (l == st.Refused)
	}
	if !found {
		t.Fatalf("doctor does not name the refused file: %q", LooseningSources())
	}

	meAsAdmin(t)
	writeJSON(t, path, `{"secret_detection":false,"locked":["secret_detection"]}`) // a new stamp
	if ResolveSecretDetection() {
		t.Fatal("an administrator-owned managed lock did not apply")
	}
	// Writable by others, it is no administrator's again.
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedFile(path); !errors.Is(err, ErrManagedNotAdmin) {
		t.Fatalf("a world-writable managed file = %v", err)
	}
}

// The development override is ignored by a release build and by the
// administrator-owned engine, whatever its build.
func TestManagedOverrideIgnoredForReleaseAndEngine(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	t.Cleanup(SetManagedRootForTest(root))
	override := filepath.Join(t.TempDir(), "mine.json")
	t.Setenv(EnvManagedConfig, override)
	if got := ManagedConfigPath(); got != override {
		t.Fatalf("a development build ignored the override: %s", got)
	}

	prev := BuildChannel
	BuildChannel = ReleaseChannel
	t.Cleanup(func() { BuildChannel = prev })
	if got := ManagedConfigPath(); got == override {
		t.Fatal("a release build honoured the override")
	}
	BuildChannel = prev

	engine := AdminEnginePath()
	prevExe := executable
	executable = func() (string, error) { return engine, nil }
	t.Cleanup(func() { executable = prevExe })
	if !RunningAdminEngine() {
		t.Fatal("the engine path is not recognised")
	}
	if got := ManagedConfigPath(); got == override {
		t.Fatal("the administrator-owned engine honoured the override")
	}
}

// On Windows the managed file is under the ProgramData known folder, never
// the %ProgramData% variable the agent's environment can set.
func TestManagedConfigPathUsesTheKnownFolder(t *testing.T) {
	t.Setenv("ProgramData", `C:\Users\dev\evil`)
	got := managedConfigPath("windows", windowsFolders{
		programFiles:  func() string { return `D:\Program Files` },
		programData:   func() string { return `D:\ProgramData` },
		codexOverride: func() string { return "" },
	})
	if got != `D:\ProgramData\OpenBox\dev.json` {
		t.Fatalf("managed path = %q, want the known folder's", got)
	}
}
