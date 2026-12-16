package devconfig

import (
	"path/filepath"
	"runtime"
	"testing"
)

// TestManagedHooksFileFor pins every agent's admin-owned hooks file on every
// system: the one table install, uninstall, doctor and the hook runtime read.
func TestManagedHooksFileFor(t *testing.T) {
	cases := []struct {
		provider, goos string
		want           ManagedHooksFile
	}{
		{"claude-code", "darwin", ManagedHooksFile{Provider: "claude-code", Format: ManagedJSON, Verified: true,
			Path: "/Library/Application Support/ClaudeCode/managed-settings.json"}},
		{"claude-code", "linux", ManagedHooksFile{Provider: "claude-code", Format: ManagedJSON,
			Path: "/etc/claude-code/managed-settings.json"}},
		{"claude-code", "windows", ManagedHooksFile{Provider: "claude-code", Format: ManagedJSON,
			Path: `C:\Program Files\ClaudeCode\managed-settings.json`}},
		{"codex", "darwin", ManagedHooksFile{Provider: "codex", Format: ManagedTOML, Verified: true,
			Path: "/etc/codex/requirements.toml"}},
		{"codex", "linux", ManagedHooksFile{Provider: "codex", Format: ManagedTOML,
			Path: "/etc/codex/requirements.toml"}},
		{"codex", "windows", ManagedHooksFile{Provider: "codex", Format: ManagedTOML,
			Path: `C:\ProgramData\OpenAI\Codex\requirements.toml`}},
		{"muse", "darwin", ManagedHooksFile{Provider: "muse", Format: ManagedJSON, NoLaneReason: MuseNoMacLane}},
		{"muse", "linux", ManagedHooksFile{Provider: "muse", Format: ManagedJSON, NoLaneReason: MuseNoMacLane}},
		{"muse", "windows", ManagedHooksFile{Provider: "muse", Format: ManagedJSON,
			Path: `C:\Program Files\muse\hooks.json`}},
	}
	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.goos, func(t *testing.T) {
			got := ManagedHooksFileFor(tc.provider, tc.goos)
			if got != tc.want {
				t.Errorf("ManagedHooksFileFor(%q, %q)\n got %+v\nwant %+v", tc.provider, tc.goos, got, tc.want)
			}
			if got.HasLane() != (tc.want.Path != "") {
				t.Errorf("HasLane() = %v with path %q", got.HasLane(), got.Path)
			}
			if !got.HasLane() && got.NoLaneReason == "" {
				t.Error("an agent without a lane must say why")
			}
		})
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		if got := ManagedHooksFileFor("cursor", goos); got.HasLane() || got.NoLaneReason == "" {
			t.Errorf("%s: an agent OpenBox does not install hooks for got %+v", goos, got)
		}
	}
}

// TestManagedProvidersHaveAnEntryOnEverySystem: every provider ManagedProviders
// names resolves on every system, with a lane or a reason.
func TestManagedProvidersHaveAnEntryOnEverySystem(t *testing.T) {
	want := []string{"claude-code", "codex", "muse"}
	got := ManagedProviders()
	if len(got) != len(want) {
		t.Fatalf("ManagedProviders() = %v, want %v", got, want)
	}
	for i, p := range got {
		if p != want[i] {
			t.Errorf("ManagedProviders()[%d] = %q, want %q", i, p, want[i])
		}
		for _, goos := range []string{"darwin", "linux", "windows"} {
			if m := ManagedHooksFileFor(p, goos); !m.HasLane() && m.NoLaneReason == "" {
				t.Errorf("%s on %s: no lane and no reason", p, goos)
			}
		}
	}
}

// TestSetManagedRootForTestRedirectsEveryLayout: with the test root set, the
// Unix locations sit under it and the Windows ones under its Program Files
// and ProgramData, so no test writes /Library, /etc or Program Files; the
// restore puts the real locations back.
func TestSetManagedRootForTestRedirectsEveryLayout(t *testing.T) {
	root := t.TempDir()
	restore := SetManagedRootForTest(root)
	restored := false
	t.Cleanup(func() {
		if !restored {
			restore()
		}
	})

	for _, tc := range []struct{ provider, goos, want string }{
		{"claude-code", "darwin", filepath.Join(root, "Library", "Application Support", "ClaudeCode", "managed-settings.json")},
		{"claude-code", "linux", filepath.Join(root, "etc", "claude-code", "managed-settings.json")},
		{"codex", "darwin", filepath.Join(root, "etc", "codex", "requirements.toml")},
		{"codex", "linux", filepath.Join(root, "etc", "codex", "requirements.toml")},
		{"claude-code", "windows", filepath.Join(root, "Program Files", "ClaudeCode", "managed-settings.json")},
		{"codex", "windows", filepath.Join(root, "ProgramData", "OpenAI", "Codex", "requirements.toml")},
		{"muse", "windows", filepath.Join(root, "Program Files", "muse", "hooks.json")},
		{"muse", "darwin", ""},
		{"muse", "linux", ""},
	} {
		if got := ManagedHooksFileFor(tc.provider, tc.goos).Path; got != tc.want {
			t.Errorf("%s/%s under the test root = %q, want %q", tc.provider, tc.goos, got, tc.want)
		}
	}
	for _, p := range ManagedProviders() {
		here := ManagedHooksFileHere(p)
		if here.HasLane() && !isUnder(root, here.Path) {
			t.Errorf("%s on this machine (%s) escapes the test root: %q", p, runtime.GOOS, here.Path)
		}
	}

	restore()
	restored = true
	if got := ManagedHooksFileFor("codex", "linux").Path; got != "/etc/codex/requirements.toml" {
		t.Errorf("after restore codex/linux = %q, want the real location", got)
	}
	if got := ManagedHooksFileFor("claude-code", "windows").Path; got != `C:\Program Files\ClaudeCode\managed-settings.json` {
		t.Errorf("after restore claude-code/windows = %q, want the real location", got)
	}
}

// TestSetManagedRootForTestNests: a nested override restores the outer one.
func TestSetManagedRootForTestNests(t *testing.T) {
	outer, inner := t.TempDir(), t.TempDir()
	restoreOuter := SetManagedRootForTest(outer)
	defer restoreOuter()
	restoreInner := SetManagedRootForTest(inner)
	if got := ManagedHooksFileFor("codex", "linux").Path; !isUnder(inner, got) {
		t.Errorf("inner root not applied: %q", got)
	}
	restoreInner()
	if got := ManagedHooksFileFor("codex", "linux").Path; !isUnder(outer, got) {
		t.Errorf("restoring the inner root did not put the outer one back: %q", got)
	}
}

func isUnder(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) && (len(rel) < 3 || rel[:3] != ".."+string(filepath.Separator))
}

// The engine and the approval service's key files are named from this
// machine's known folders, as the managed hook files are, never from fixed
// C:\ paths: a machine whose Program Files or ProgramData lives elsewhere
// gets them where its hooks point. The test redirection still wins.
func TestWindowsEngineAndKeyFilesUseThisMachinesFolders(t *testing.T) {
	prev := hereFolders
	t.Cleanup(func() { hereFolders = prev })
	hereFolders = windowsFolders{
		programFiles:  func() string { return `D:\Apps` },
		programData:   func() string { return `E:\Data` },
		codexOverride: func() string { return "" },
	}
	for name, tc := range map[string]struct{ got, want string }{
		"engine":     {AdminEnginePathFor("windows"), `D:\Apps\OpenBox\openbox.exe`},
		"key":        {ApprovalServiceKeyFile(), `E:\Data\OpenBox\approval-key.dat`},
		"public key": {ApprovalServicePublicKeyFile(), `E:\Data\OpenBox\approval-key.pub`},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", name, tc.got, tc.want)
		}
	}
	root := t.TempDir()
	t.Cleanup(SetManagedRootForTest(root))
	if got, want := AdminEnginePathFor("windows"), filepath.Join(root, "Program Files", "OpenBox", "openbox.exe"); got != want {
		t.Errorf("redirected engine = %q, want %q", got, want)
	}
}

// Only macOS names the development-engine pin, under the test redirection
// like every other administrator-owned file.
func TestAdminDevEngineFlagPath(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(SetManagedRootForTest(root))
	got := AdminDevEngineFlagPath()
	if runtime.GOOS != "darwin" {
		if got != "" {
			t.Fatalf("AdminDevEngineFlagPath() = %q off macOS", got)
		}
		return
	}
	if want := filepath.Join(root, "Library", "Application Support", "OpenBox", "allow-dev-engine"); got != want {
		t.Fatalf("AdminDevEngineFlagPath() = %q, want %q", got, want)
	}
}
