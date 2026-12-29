package devconfig

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccountHomeIgnoresTheEnvironment(t *testing.T) {
	want, err := recordedHome()
	if err != nil {
		t.Skipf("this account has no recorded home: %v", err)
	}
	elsewhere := t.TempDir()
	t.Setenv("HOME", elsewhere)
	t.Setenv("USERPROFILE", elsewhere)
	if got, err := recordedHome(); err != nil || got != want || got == elsewhere {
		t.Fatalf("recordedHome = %q, %v; want %q", got, err, want)
	}
}

func TestEnrolled(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		want             bool
	}{
		{"nothing", "", "", false},
		{"personal", "codex/dev.json", `{"mode":"standalone","agent_id":"local"}`, false},
		{"addresses only", "codex/dev.json", `{"base_url":"https://core.example.com"}`, false},
		{"registered tool", "codex/dev.json", `{"agent_id":"a"}`, true},
		{"organization login only", "dev.json", `{"organization":"acme"}`, false},
		{"unreadable", "muse/dev.json", `{`, true},
		{"earlier identity", "claude-code/dev.json", `{"developer_did":"did:aip:x"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.path != "" {
				writeJSON(t, filepath.Join(home, filepath.FromSlash(tc.path)), tc.body)
			}
			if got := Enrolled(home); got != tc.want {
				t.Fatalf("Enrolled = %v, want %v", got, tc.want)
			}
		})
	}
}

// Any binary but the administrator-owned engine keeps the environment it was
// given: a developer's own CLI, a lane daemon, a test.
func TestPinLeavesEveryOtherBinaryAlone(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	t.Cleanup(SetManagedRootForTest(root))
	home := filepath.Join(root, "account", ".openbox")
	writeJSON(t, filepath.Join(home, "codex", "dev.json"), `{"agent_id":"a"}`)
	t.Setenv("HOME", filepath.Dir(home))
	t.Setenv("USERPROFILE", filepath.Dir(home))
	t.Setenv(EnvHome, "/moved")
	t.Setenv(EnvHaltDir, "/halts")
	if PinManagedEnvironment("") || os.Getenv(EnvHome) != "/moved" || os.Getenv(EnvHaltDir) != "/halts" {
		t.Fatal("a binary that is not the engine was pinned")
	}

	prev := executable
	executable = func() (string, error) { return AdminEnginePath(), nil }
	t.Cleanup(func() {
		executable, accountPin.configBase, accountPin.suppliedHome, accountPin.suppliedConfigDir = prev, "", "", ""
	})
	if !PinManagedEnvironment("") || os.Getenv(EnvHome) != home || os.Getenv(EnvHaltDir) != "" {
		t.Fatalf("the engine kept the environment: home %q", os.Getenv(EnvHome))
	}
	if SuppliedHome() != "/moved" || os.Getenv("HOME") != filepath.Dir(home) {
		t.Fatal("the shell's own home variables were lost")
	}
}

// A personal install has no enrollment, but the engine keeps its home and
// state folders all the same.
func TestPinKeepsAPersonalInstall(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"personal", `{"mode":"standalone","agent_id":"local-a"}`, true},
		{"no install", "", false},
		{"addresses only", `{"base_url":"https://core.example.com"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			root := t.TempDir()
			t.Cleanup(SetManagedRootForTest(root))
			home := filepath.Join(root, "account", ".openbox")
			if tc.body != "" {
				writeJSON(t, filepath.Join(home, "codex", "dev.json"), tc.body)
			}
			t.Setenv("HOME", filepath.Dir(home))
			t.Setenv("USERPROFILE", filepath.Dir(home))
			t.Setenv(EnvHome, "/moved")
			t.Setenv(EnvHaltDir, "/halts")
			prev := executable
			executable = func() (string, error) { return AdminEnginePath(), nil }
			t.Cleanup(func() {
				executable, accountPin.configBase, accountPin.suppliedHome, accountPin.suppliedConfigDir = prev, "", "", ""
			})
			if got := PinManagedEnvironment(""); got != tc.want {
				t.Fatalf("pinned = %v, want %v", got, tc.want)
			}
			wantHome, wantHalts := "/moved", "/halts"
			if tc.want {
				wantHome, wantHalts = home, ""
			}
			if os.Getenv(EnvHome) != wantHome || os.Getenv(EnvHaltDir) != wantHalts {
				t.Fatalf("home %q, halts %q; want %q, %q", os.Getenv(EnvHome), os.Getenv(EnvHaltDir), wantHome, wantHalts)
			}
		})
	}
}

// With no home to look in, nothing shows the account is not enrolled, so a
// managed hook that finds no identity must deny.
func TestAnUnknownAccountHomeCountsAsGoverned(t *testing.T) {
	isolateConfig(t)
	prev := recordedHomeFn
	recordedHomeFn = func() (string, error) { return "", errors.New("directory server away") }
	t.Cleanup(func() { recordedHomeFn = prev })
	if !OrganizationGoverns() {
		t.Fatal("an account that cannot be looked up counts as free of any organization")
	}
}

func TestConfigFolderRecord(t *testing.T) {
	home, own := t.TempDir(), t.TempDir()
	t.Setenv(EnvHome, home)
	record := filepath.Join(home, configFolderRecord)
	if err := recordConfigFolder(own, "/standard"); err != nil {
		t.Fatal(err)
	}
	if got := recordedConfigFolder(home); got != own {
		t.Fatalf("recorded folder = %q, want %q", got, own)
	}
	for _, bad := range []string{"relative", filepath.Join(own, "missing"), ""} {
		if err := os.WriteFile(record, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := recordedConfigFolder(home); got != "" {
			t.Errorf("record %q was followed to %q", bad, got)
		}
	}
	if err := recordConfigFolder("/standard", "/standard"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("a record for the standard folder was kept")
	}
}

func TestDoctorNamesProxyCertificatesAndConfigFolder(t *testing.T) {
	isolateConfig(t)
	root := t.TempDir()
	t.Cleanup(SetManagedRootForTest(filepath.Join(root, "system")))
	prev := accountHome
	accountHome = filepath.Join(root, "account")
	t.Cleanup(func() { accountHome = prev })
	writeJSON(t, filepath.Join(accountHome, ".openbox", "codex", "dev.json"), `{"agent_id":"a"}`)
	t.Setenv("HTTPS_PROXY", "http://user:synthetic-value@proxy.example.com")
	t.Setenv("SSL_CERT_FILE", "/project/ca.pem")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	text := strings.Join(LooseningSources(), "\n")
	for _, want := range []string{"ignored by managed hooks, because this account is enrolled", "SSL_CERT_FILE", "followed by managed hooks: HTTPS_PROXY", "XDG_CONFIG_HOME names another config folder"} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "synthetic-value") {
		t.Error("doctor shows the proxy's password")
	}
	writeJSON(t, filepath.Join(accountHome, ".openbox", "codex", "dev.json"), `{"mode":"standalone","agent_id":"local-a"}`)
	text = strings.Join(LooseningSources(), "\n")
	for _, want := range []string{"ignored by managed hooks, because this account has a personal install", "SSL_CERT_FILE", "XDG_CONFIG_HOME names another config folder"} {
		if !strings.Contains(text, want) {
			t.Errorf("doctor on a personal install lacks %q:\n%s", want, text)
		}
	}
}
