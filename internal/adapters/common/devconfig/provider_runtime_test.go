package devconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

func TestBundledRuntimeVerifiesPinnedProviderContents(t *testing.T) {
	home := t.TempDir()
	const entry = "codex/bin/codex"
	target := providerruntime.Target("darwin", "arm64")
	dir := filepath.Join(home, providerruntime.Directory, target, "codex", "1.2.3")
	exe := filepath.Join(dir, filepath.FromSlash(entry))
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("provider-binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	dependency := filepath.Join(dir, "codex", "resource")
	if err := os.WriteFile(dependency, []byte("provider-resource"), 0o600); err != nil {
		t.Fatal(err)
	}
	binaryHash := sha256.Sum256([]byte("provider-binary"))
	resourceHash := sha256.Sum256([]byte("provider-resource"))
	record := providerruntime.Record{
		Entrypoint: entry,
		Version:    "1.2.3",
		Files:      map[string]string{entry: hex.EncodeToString(binaryHash[:]), "codex/resource": hex.EncodeToString(resourceHash[:])},
	}
	resolve := func() (string, error) {
		return verifyProviderRuntime(home, target, "codex", record, true)
	}
	expanded, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolve(); err != nil || got != expanded {
		t.Fatalf("runtime path = %q, %v", got, err)
	}
	if _, err := verifyProviderRuntime(home, target, "muse", record, true); err == nil {
		t.Fatal("accepted a missing installation")
	} else if _, absent := errors.AsType[ProviderNotInstalledError](err); !absent {
		t.Fatalf("missing installation: %v", err)
	}
	extra := filepath.Join(dir, "codex", "extra")
	if err := os.WriteFile(extra, []byte("unlisted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(); err == nil {
		t.Fatal("accepted unlisted provider file")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dependency, []byte("changed-resource"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = resolve()
	if _, absent := errors.AsType[ProviderNotInstalledError](err); err == nil || absent {
		t.Fatalf("damaged runtime must report a verification failure: %v", err)
	}
}

func TestPinnedRuntimeDoesNotFallBackToPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvHome, dir)
	t.Setenv("PATH", dir)
	name := "muse"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("external CLI"), 0o700); err != nil {
		t.Fatal(err)
	}
	if rt, err := ResolveProviderRuntime("", "muse"); err != nil || rt.Source != RuntimeExternal || rt.Path != exe {
		t.Fatalf("external runtime = %+v, %v", rt, err)
	}
	old := ProviderRuntimeManifestSHA256
	t.Cleanup(func() { ProviderRuntimeManifestSHA256 = old })
	ProviderRuntimeManifestSHA256 = "bundled"
	if _, err := ResolveProviderRuntime("", "muse"); err == nil {
		t.Fatal("a missing bundled runtime fell back to PATH")
	}
}

func TestWorkersPreferSavedInstallAndVerifyDownloadOnFallback(t *testing.T) {
	for _, target := range installTargets {
		m, _ := manifestFor(t, target)
		for _, name := range []string{"claude", "codex", "muse"} {
			t.Run(target+"/"+name, func(t *testing.T) {
				home := isolateInstallSearch(t)
				root := os.Getenv(EnvHome)
				f := newFakeSigner(t)
				rec := m.Providers[name]
				download := f.file(filepath.Join(root, providerruntime.Directory, target, name, rec.Version, rec.Entrypoint), false, false, "")
				data, err := os.ReadFile(download)
				if err != nil {
					t.Fatal(err)
				}
				hash := sha256.Sum256(data)
				rec.Files = map[string]string{rec.Entrypoint: hex.EncodeToString(hash[:])}
				bin := filepath.Join(home, "tools")
				t.Setenv("PATH", bin)
				real := f.file(filepath.Join(bin, name+filepath.Ext(rec.Entrypoint)), true, true, rec.Version)
				check := func(path, source string) {
					t.Helper()
					got, err := savedOrDownloadedRuntime(root, target, name, rec, true)
					if err != nil || got != (ProviderRuntime{Path: path, Source: source, Version: rec.Version}) {
						t.Fatalf("runtime = %+v, %v, want %s at %s", got, err, source, path)
					}
				}
				check(download, RuntimeBundled)
				if len(f.checked) != 0 {
					t.Fatal("worker searched PATH")
				}
				if err := saveInstall(name, real); err != nil {
					t.Fatal(err)
				}
				check(real, RuntimeExternalVerified)
				if err := os.Remove(real); err != nil {
					t.Fatal(err)
				}
				check(download, RuntimeBundled)
				bad := f.file(filepath.Join(home, "unsigned", filepath.Base(real)), true, false, "")
				if err := saveInstall(name, bad); err != nil {
					t.Fatal(err)
				}
				check(download, RuntimeBundled)
				if err := os.WriteFile(download, []byte("damaged"), 0o700); err != nil {
					t.Fatal(err)
				}
				if _, err := savedOrDownloadedRuntime(root, target, name, rec, true); err == nil {
					t.Fatal("worker accepted a damaged download after rejecting an unsigned install")
				}
			})
		}
	}
}
