package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

func versionJSON(t *testing.T) versionInfo {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"version", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	var v versionInfo
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("version --json = %q: %v", out, err)
	}
	return v
}

// A test binary is a development build with no helper team or release block
// list key linked; the release workflow refuses exactly that.
func TestVersionJSONReportsADevelopmentBuild(t *testing.T) {
	v := versionJSON(t)
	if v.Version != version || v.BuildChannel != "development" || v.HelperTeamID || v.BlockList != "development" {
		t.Fatalf("version --json = %+v", v)
	}
}

func TestVersionJSONReportsTheReleaseLinkFlags(t *testing.T) {
	prevChannel, prevTeam := devconfig.BuildChannel, confirm.TeamID
	t.Cleanup(func() { devconfig.BuildChannel, confirm.TeamID = prevChannel, prevTeam })
	devconfig.BuildChannel, confirm.TeamID = devconfig.ReleaseChannel, "ABCDE12345"
	if v := versionJSON(t); v.BuildChannel != "release" || !v.HelperTeamID {
		t.Fatalf("version --json = %+v", v)
	}
	confirm.TeamID = "not-a-team"
	if v := versionJSON(t); v.HelperTeamID {
		t.Fatalf("a malformed team id reads as linked: %+v", v)
	}
}

func TestVersionRejectsUnknownFlags(t *testing.T) {
	a, _, _ := testApp(nil)
	if code := a.run([]string{"version", "--yaml"}); code == exitOK {
		t.Fatal("version --yaml succeeded")
	}
}

func TestVersionReportsSessionProtectionCompatibility(t *testing.T) {
	a, out, errb := testApp(nil)
	if code := a.run([]string{"version", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["session_protection_version"] != float64(1) {
		t.Fatalf("session protection compatibility = %v, want 1", doc["session_protection_version"])
	}
}

func TestVersionReportsStoreCompatibility(t *testing.T) {
	schema, oldest, contract := readindex.StoreCompatibility()
	if got := versionJSON(t).LocalStore; got != (storeCompatibility{schema, oldest, contract}) {
		t.Fatalf("local_store = %+v", got)
	}
}

func TestVersionReplacementPreflight(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell executable fixtures")
	}
	for _, tc := range []struct {
		name, document string
		allow          bool
	}{
		{"legacy", `{"schema_version":1,"version":"1.0.0"}`, true},
		{"capable", `{"schema_version":1,"version":"1.0.0","session_protection_version":1}`, true},
		{"future", `{"schema_version":1,"version":"1.0.0","session_protection_version":2}`, false},
		{"malformed capability", `{"schema_version":1,"version":"1.0.0","session_protection_version":"1"}`, false},
		{"null capability", `{"schema_version":1,"version":"1.0.0","session_protection_version":null}`, false},
		{"unversioned document", `{"version":"1.0.0"}`, false},
		{"invalid json", `{broken`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "openbox")
			body := "#!/bin/sh\n[ \"$1 $2\" = 'version --json' ] || exit 3\nprintf '%s\\n' '" + tc.document + "'\n"
			if err := os.WriteFile(path, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			if err := checkReplacementOf(context.Background(), path); (err == nil) != tc.allow {
				t.Fatalf("allow=%v, error=%v", tc.allow, err)
			}
			a, _, errb := testApp(nil)
			code := a.run([]string{"version", "--check-replacement-of", path})
			if (code == exitOK) != tc.allow {
				t.Fatalf("preflight exit=%d stderr=%s", code, errb)
			}
			if got, _ := os.ReadFile(path); string(got) != body {
				t.Fatal("preflight modified installed binary")
			}
		})
	}
}

func TestVersionReplacementPreflightMissingAndTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openbox")
	if err := checkReplacementOf(context.Background(), path); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Symlink(path+"-missing", path); err != nil {
		t.Fatal(err)
	}
	if err := checkReplacementOf(context.Background(), path); err == nil {
		t.Fatal("dangling installed symlink was treated as first install")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := checkReplacementOf(ctx, path); err == nil {
		t.Fatal("timed-out installed CLI authorized replacement")
	}
}

func TestVersionProbeOutputRemainsBoundedDuringCopy(t *testing.T) {
	var out versionProbeOutput
	// exec copies from a pipe; hiding WriterTo exercises the same io.Copy
	// dispatch and ensures an embedded ReaderFrom cannot bypass the cap.
	reader := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", 128<<10))}
	if _, err := io.Copy(&out, reader); err == nil || len(out.Bytes()) > 64<<10 {
		t.Fatalf("unbounded version output: bytes=%d err=%v", len(out.Bytes()), err)
	}
}

func TestInstallerRefusesLegacyCandidateBeforeReplacingCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash installer")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	work := t.TempDir()
	bin, src, installDir := filepath.Join(work, "tools"), filepath.Join(work, "src"), filepath.Join(work, "installed")
	for _, dir := range []string{bin, src, installDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(src, "go.mod"), "module fixture\n")
	write(filepath.Join(bin, "git"), "#!/bin/sh\nprintf '1.0.0\\n'\n")
	write(filepath.Join(bin, "uname"), "#!/bin/sh\ncase \"$1\" in -s) echo Linux;; *) echo x86_64;; esac\n")
	write(filepath.Join(bin, "go"), "#!/bin/sh\nif [ \"$1\" = env ]; then echo go1.27.0; exit; fi\nwhile [ \"$#\" -gt 0 ]; do if [ \"$1\" = -o ]; then shift; cp \"$TEST_CANDIDATE\" \"$1\"; exit; fi; shift; done\nexit 2\n")
	candidate := filepath.Join(work, "candidate")
	write(candidate, "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = version ] && { echo 'openbox 1.0.0'; exit; }; exit 2\n")
	dest := filepath.Join(installDir, "openbox")
	write(dest, "installed-cli-must-remain")
	cmd := exec.Command(bash, "../../install.sh")
	cmd.Env = []string{"HOME=" + work, "PATH=" + bin + ":/usr/bin:/bin", "OPENBOX_SRC=" + src, "OPENBOX_INSTALL_DIR=" + installDir, "OPENBOX_SKIP_TESTS=1", "TEST_CANDIDATE=" + candidate}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "session protection") {
		t.Fatalf("legacy replacement was not refused: err=%v output=%s", err, out)
	}
	if got, _ := os.ReadFile(dest); string(got) != "installed-cli-must-remain" {
		t.Fatal("installer replaced existing CLI before compatible preflight")
	}
}
