package devconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

var installTargets = []string{
	providerruntime.Target("darwin", "arm64"), providerruntime.Target("darwin", "amd64"),
	providerruntime.Target("windows", "arm64"), providerruntime.Target("windows", "amd64"),
}

func manifestFor(t *testing.T, target string) (providerruntime.Manifest, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "providerruntime", "manifests", target+".json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin := hex.EncodeToString(sum[:])
	m, err := providerruntime.Load(target, pin)
	if err != nil {
		t.Fatal(err)
	}
	return m, pin
}

// fakeSigner stands in for codesign and Authenticode. It records every file
// checked and every file run, and fails the test if an unverified one runs.
type fakeSigner struct {
	t        *testing.T
	native   map[string]bool
	signed   map[string]bool
	versions map[string]string
	checked  []string
	ran      []string
}

func newFakeSigner(t *testing.T) *fakeSigner {
	f := &fakeSigner{t: t, native: map[string]bool{}, signed: map[string]bool{}, versions: map[string]string{}}
	verify, read := verifyInstalledSignature, readInstalledVersion
	t.Cleanup(func() { verifyInstalledSignature, readInstalledVersion = verify, read })
	verifyInstalledSignature = func(_ context.Context, path, _ string, _ providerruntime.Record) error {
		f.checked = append(f.checked, path)
		switch {
		case !f.native[path]:
			return providerruntime.ErrNotNativeExecutable
		case !f.signed[path]:
			return providerruntime.ErrWrongSigner
		}
		return nil
	}
	readInstalledVersion = func(_ context.Context, path string) string {
		f.ran = append(f.ran, path)
		if !f.native[path] || !f.signed[path] {
			f.t.Errorf("ran %s, which did not pass the signature check", path)
		}
		return f.versions[path]
	}
	return f
}

// file writes an executable and returns its real path.
func (f *fakeSigner) file(path string, native, signed bool, version string) string {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.native[real], f.signed[real], f.versions[real] = native, signed, version
	return real
}

func isolateInstallSearch(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	previous := chatGPTCodexPath
	t.Cleanup(func() { chatGPTCodexPath = previous })
	chatGPTCodexPath = filepath.Join(realOr(home), providerruntime.ChatGPTCodexPath)
	t.Setenv(EnvHome, filepath.Join(home, ".openbox"))
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("NVM_DIR", "")
	t.Setenv("NPM_CONFIG_PREFIX", "")
	return home
}

func TestInstalledAgentsAreFoundAndVerifiedOnEveryTarget(t *testing.T) {
	for _, target := range installTargets {
		m, _ := manifestFor(t, target)
		windows := strings.Contains(target, "-windows-")
		exe := ""
		if windows {
			exe = ".exe"
		}
		platform := map[string]string{
			"aarch64-apple-darwin": "darwin-arm64", "x86_64-apple-darwin": "darwin-x64",
			"aarch64-pc-windows-msvc": "win32-arm64", "x86_64-pc-windows-msvc": "win32-x64",
		}[target]
		for _, name := range []string{"claude", "codex", "muse"} {
			t.Run(target+"/"+name, func(t *testing.T) {
				isolateInstallSearch(t)
				f := newFakeSigner(t)
				rec := m.Providers[name]
				root := t.TempDir()
				bin := filepath.Join(root, "bin")
				modules := filepath.Join(root, "lib", "node_modules")
				if windows {
					modules = filepath.Join(bin, "node_modules")
				}
				var want string
				switch name {
				case "claude":
					// A native decoy by another signer comes first on PATH.
					f.file(filepath.Join(bin, "claude"+exe), true, false, "9.9.9")
					want = f.file(filepath.Join(modules, "@anthropic-ai", "claude-code", "bin", "claude"+exe), true, true, rec.Version)
				case "codex":
					f.file(filepath.Join(bin, "codex"+exe), false, false, "")
					want = f.file(filepath.Join(modules, "@openai", "codex", "node_modules", "@openai", "codex-"+platform,
						"vendor", target, "codex", "codex"+exe), true, true, rec.Version)
				case "muse":
					f.file(filepath.Join(bin, "muse"+exe), false, false, "")
					if err := os.WriteFile(filepath.Join(bin, ".muse-version"), []byte(rec.Version+"\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					want = f.file(filepath.Join(bin, "muse-bin-"+rec.Version+exe), true, true, rec.Version)
				}
				c := findInstalled(target, name, rec, []string{bin})
				if !c.Verified || c.Executable != want || c.Version != rec.Version {
					t.Fatalf("found %+v, want verified %s", c, want)
				}
				if !slices.Equal(f.ran, []string{want}) {
					t.Fatalf("ran %v, want only %s", f.ran, want)
				}
			})
		}
	}
}

func TestUnverifiedInstallsAreReportedWithoutRunningThem(t *testing.T) {
	isolateInstallSearch(t)
	target := installTargets[0]
	m, _ := manifestFor(t, target)
	rec := m.Providers["claude"]
	bin := t.TempDir()
	for _, tc := range []struct {
		native, signed  bool
		version, reason string
	}{
		{false, false, "", "launcher script"},
		{true, false, "", "not signed by " + rec.Source.MacOSTeam},
		{true, true, "0.0.1", "older than the verified " + rec.Version},
		{true, true, "", "version could not be read"},
	} {
		f := newFakeSigner(t)
		f.file(filepath.Join(bin, "claude"), tc.native, tc.signed, tc.version)
		c := findInstalled(target, "claude", rec, []string{bin})
		if c.Verified || !strings.Contains(c.Reason, tc.reason) {
			t.Fatalf("%+v: verdict %+v", tc, c)
		}
		if !tc.signed && (len(f.ran) != 0 || c.Version != "") {
			t.Fatalf("an unverified install was run or reported a version: %v %+v", f.ran, c)
		}
		if err := os.Remove(filepath.Join(bin, "claude")); err != nil {
			t.Fatal(err)
		}
	}
	if c := findInstalled(target, "claude", rec, []string{bin}); c.Verified || c.Path != "" {
		t.Fatalf("nothing installed: %+v", c)
	}
}

func TestInstallsThatBelongToOtherAppsAreIgnored(t *testing.T) {
	home := isolateInstallSearch(t)
	target := installTargets[0]
	m, _ := manifestFor(t, target)
	rec := m.Providers["claude"]
	f := newFakeSigner(t)
	dirs := []string{
		filepath.Join(t.TempDir(), "Claude.app", "Contents", "MacOS"),
		filepath.Join(home, ".openbox", "bin"),
	}
	if runtime.GOOS != "windows" {
		shared := filepath.Join(t.TempDir(), "shared")
		if err := os.Mkdir(shared, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(shared, 0o777); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, shared)
	}
	for _, dir := range dirs {
		f.file(filepath.Join(dir, "claude"), true, true, rec.Version)
		if c := findInstalled(target, "claude", rec, []string{dir}); c.Verified || c.Reason != "it belongs to another app" {
			t.Fatalf("%s: %+v", dir, c)
		}
	}
	if len(f.checked) != 0 {
		t.Fatalf("checked the signature of excluded files: %v", f.checked)
	}
}

func TestSignatureVerdictsAreKeptUntilTheFileChanges(t *testing.T) {
	isolateInstallSearch(t)
	target := installTargets[0]
	m, _ := manifestFor(t, target)
	rec := m.Providers["claude"]
	f := newFakeSigner(t)
	bin := t.TempDir()
	good := f.file(filepath.Join(bin, "claude"), true, true, rec.Version)
	bad := f.file(filepath.Join(t.TempDir(), "claude"), true, false, "")
	for range 3 {
		if c := checkInstalled(target, "claude", rec, good); !c.Verified {
			t.Fatalf("verdict %+v", c)
		}
		if c := checkInstalled(target, "claude", rec, bad); c.Verified {
			t.Fatalf("verdict %+v", c)
		}
	}
	if len(f.checked) != 2 || len(f.ran) != 1 {
		t.Fatalf("checked %v and ran %v; each file should be checked once", f.checked, f.ran)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(good, later, later); err != nil {
		t.Fatal(err)
	}
	checkInstalled(target, "claude", rec, good)
	if len(f.checked) != 3 {
		t.Fatalf("a changed file was not checked again: %v", f.checked)
	}
	other := rec
	other.Source.MacOSTeam = "ABCDE12345"
	checkInstalled(target, "claude", other, good)
	if len(f.checked) != 4 {
		t.Fatalf("a different publisher pin reused the verdict: %v", f.checked)
	}
}

func TestSelectedInstallIsWhatWorkersRun(t *testing.T) {
	target := providerruntime.Target(runtime.GOOS, runtime.GOARCH)
	if target == "" {
		t.Skip("no desktop runtime manifest for this target")
	}
	home := isolateInstallSearch(t)
	m, pin := manifestFor(t, target)
	old := ProviderRuntimeManifestSHA256
	ProviderRuntimeManifestSHA256 = pin
	t.Cleanup(func() { ProviderRuntimeManifestSHA256 = old })
	rec := m.Providers["claude"]
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	f := newFakeSigner(t)
	bin := filepath.Join(home, ".local", "bin")
	real := f.file(filepath.Join(home, ".local", "share", "claude", "versions", rec.Version), true, true, rec.Version)
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "claude"+exe)
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("PATH", "")

	if rt, err := PreferredProviderRuntime("claude"); err != nil || rt.Path != real || rt.Source != RuntimeExternalVerified {
		t.Fatalf("preview = %+v, %v", rt, err)
	}
	if path, _ := selectionPath("claude"); fileExistsForTest(path) {
		t.Fatal("a preview recorded a selection")
	}
	if _, err := BundledProviderRuntime("claude"); err == nil {
		t.Fatal("a worker found an install nobody selected")
	}
	rt, err := SelectInstalledProvider("claude")
	if err != nil || rt.Path != real || rt.Source != RuntimeExternalVerified || rt.Version != rec.Version || !rt.Pinned() {
		t.Fatalf("selected %+v, %v", rt, err)
	}

	// A worker has another PATH and an override variable; it runs the
	// selected file and reuses the verdict instead of checking it again.
	checks := len(f.checked)
	t.Setenv("PATH", t.TempDir())
	decoy := f.file(filepath.Join(t.TempDir(), "claude"+exe), true, true, "9.9.9")
	t.Setenv("CLAUDE_BIN", decoy)
	for _, resolve := range []func() (ProviderRuntime, error){
		func() (ProviderRuntime, error) { return BundledProviderRuntime("claude") },
		func() (ProviderRuntime, error) { return BundledProviderRuntimeMetadata("claude") },
		func() (ProviderRuntime, error) { return ResolveProviderRuntime("CLAUDE_BIN", "claude") },
	} {
		if got, err := resolve(); err != nil || got != rt {
			t.Fatalf("worker runtime = %+v, %v; want %+v", got, err, rt)
		}
	}
	if len(f.checked) != checks {
		t.Fatalf("workers checked the signature again: %v", f.checked[checks:])
	}

	// An update to an unverified file stops it being used.
	update := f.file(filepath.Join(home, ".local", "share", "claude", "versions", "9.0.0"), true, false, "")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(update, link); err != nil {
		t.Fatal(err)
	}
	_, err = BundledProviderRuntime("claude")
	if _, absent := errors.AsType[ProviderNotInstalledError](err); !absent || !strings.Contains(err.Error(), "can no longer be used") {
		t.Fatalf("unverified update: %v", err)
	}
}

func TestOverrideVariablesAreIgnoredInDesktopBuilds(t *testing.T) {
	target := providerruntime.Target(runtime.GOOS, runtime.GOARCH)
	if target == "" {
		t.Skip("no desktop runtime manifest for this target")
	}
	isolateInstallSearch(t)
	_, pin := manifestFor(t, target)
	old := ProviderRuntimeManifestSHA256
	ProviderRuntimeManifestSHA256 = pin
	t.Cleanup(func() { ProviderRuntimeManifestSHA256 = old })
	f := newFakeSigner(t)
	for _, tc := range []struct{ env, name string }{{"CLAUDE_BIN", "claude"}, {"CODEX_BIN", "codex"}} {
		t.Setenv(tc.env, f.file(filepath.Join(t.TempDir(), tc.name), true, true, "99.0.0"))
		if rt, err := ResolveProviderRuntime(tc.env, tc.name); err == nil {
			t.Fatalf("%s was used: %+v", tc.env, rt)
		}
	}
	if len(f.checked) != 0 {
		t.Fatalf("override files were inspected: %v", f.checked)
	}
}

func TestMuseSelectionFollowsTheLaunchersCurrentRelease(t *testing.T) {
	home := isolateInstallSearch(t)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(version string) {
		if err := os.WriteFile(filepath.Join(bin, ".muse-version"), []byte(version), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("1.4.28-R10562.1")
	if err := saveInstall("muse", filepath.Join(bin, "muse-bin-1.4.28-R10562.1")); err != nil {
		t.Fatal(err)
	}
	write("1.4.30-R11000.2")
	if got := savedInstall("muse"); got != filepath.Join(bin, "muse-bin-1.4.30-R11000.2") {
		t.Fatalf("saved muse = %s", got)
	}
	write("../../evil")
	if got := savedInstall("muse"); got != filepath.Join(bin, "muse-bin-1.4.28-R10562.1") {
		t.Fatalf("a malformed release named a file: %s", got)
	}
}

func TestReadingAVersionPassesOnlyAMinimalEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	script := filepath.Join(dir, "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n/usr/bin/env > '"+envFile+"'\necho 'agent 2.1.400 (Claude Code)'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "secret")
	t.Setenv("OPENAI_BASE_URL", "https://example.invalid")
	t.Setenv("PATH", "/developer/tools")
	if got := readVerifiedVersion(context.Background(), script); got != "2.1.400" {
		t.Fatalf("version = %q", got)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	env := string(raw)
	for _, leaked := range []string{"ANTHROPIC_API_KEY", "OPENAI_BASE_URL", "PATH="} {
		if strings.Contains(env, leaked) {
			t.Fatalf("passed %s to the agent:\n%s", leaked, env)
		}
	}
	if !strings.Contains(env, "DISABLE_AUTOUPDATER=1") {
		t.Fatalf("auto-update was not disabled:\n%s", env)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		have, want string
		ok         bool
	}{
		{"2.1.326", "2.1.326", true},
		{"2.1.339", "2.1.326", true},
		{"2.1.30", "2.1.326", false},
		{"0.172.0", "0.172.0", true},
		{"0.180.1", "0.172.0", true},
		{"0.171.9", "0.172.0", false},
		{"1.4.25-R9361.1", "1.4.25-R9361.1", true},
		{"1.4.28-R10562.1", "1.4.25-R9361.1", true},
		{"1.4.25-R9999.1", "1.4.25-R9361.1", false},
		{"1.4.24-R9999.1", "1.4.25-R9361.1", false},
		{"2.1.400-beta", "2.1.326", true},
		{"2.1.326-beta", "2.1.326", false},
		{"", "2.1.326", false},
	} {
		if got := VersionAtLeast(tc.have, tc.want); got != tc.ok {
			t.Errorf("VersionAtLeast(%q, %q) = %v", tc.have, tc.want, got)
		}
	}
}

func fileExistsForTest(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestChatGPTCodexDiscoveryWithoutPATH(t *testing.T) {
	const official = "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"
	for _, target := range installTargets {
		for _, name := range []string{"codex", "claude", "muse"} {
			want := name == "codex" && strings.HasSuffix(target, "-apple-darwin")
			if got := slices.Contains(installedCandidates(name, target, nil), official); got != want {
				t.Errorf("%s/%s: ChatGPT discovery = %v, want %v", target, name, got, want)
			}
		}
	}
}

func TestChatGPTCodexMustBeVerifiedAtItsExactLocation(t *testing.T) {
	for _, target := range installTargets[:2] {
		t.Run(target, func(t *testing.T) {
			home := isolateInstallSearch(t)
			m, _ := manifestFor(t, target)
			rec := m.Providers["codex"]
			f := newFakeSigner(t)
			want := f.file(chatGPTCodexPath, true, true, "0.180.0-alpha.5.1")
			if c := findInstalled(target, "codex", rec, nil); !c.Verified || c.Executable != want {
				t.Fatalf("without PATH: %+v", c)
			}
			bin := filepath.Join(home, "bin")
			first := f.file(filepath.Join(bin, "codex"), true, true, rec.Version)
			if c := findInstalled(target, "codex", rec, []string{bin}); !c.Verified || c.Executable != first {
				t.Fatalf("standalone install should win: %+v", c)
			}
			other := f.file(filepath.Join(home, "Other.app", "Contents", "MacOS", "codex"), true, true, rec.Version)
			for _, tc := range []struct{ name, target, path string }{
				{"codex", target, other},
				{"claude", target, want},
				{"muse", target, want},
				{"codex", installTargets[2], want},
			} {
				if c := checkInstalled(tc.target, tc.name, m.Providers[tc.name], tc.path); c.Verified || c.Reason != "it belongs to another app" {
					t.Fatalf("unexpected app exception for %+v: %+v", tc, c)
				}
			}
			if runtime.GOOS != "windows" {
				if err := os.Chmod(filepath.Dir(want), 0o777); err != nil {
					t.Fatal(err)
				}
				if c := checkInstalled(target, "codex", rec, want); c.Verified || c.Reason != "it belongs to another app" {
					t.Fatalf("world-writable folder: %+v", c)
				}
			}
		})
	}
}

func TestChatGPTCodexRejectsUnsignedAndRedirectedFiles(t *testing.T) {
	home := isolateInstallSearch(t)
	target := installTargets[0]
	m, _ := manifestFor(t, target)
	rec := m.Providers["codex"]
	f := newFakeSigner(t)
	path := f.file(chatGPTCodexPath, true, false, rec.Version)
	if c := findInstalled(target, "codex", rec, nil); c.Verified || !strings.Contains(c.Reason, rec.Source.MacOSTeam) || len(f.ran) != 0 {
		t.Fatalf("unsigned CLI: %+v, ran %v", c, f.ran)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	other := f.file(filepath.Join(home, "bin", "codex"), true, true, rec.Version)
	if err := os.Symlink(other, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if c := findInstalled(target, "codex", rec, nil); c.Verified || c.Reason != "it belongs to another app" || len(f.ran) != 0 {
		t.Fatalf("redirected CLI: %+v, ran %v", c, f.ran)
	}
}
