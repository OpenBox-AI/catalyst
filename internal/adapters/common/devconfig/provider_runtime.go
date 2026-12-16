package devconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

// ProviderRuntimeManifestSHA256 pins the current platform's embedded download
// manifest. The Desktop build sets it. Standalone builds leave it empty.
var ProviderRuntimeManifestSHA256 string

type ProviderRuntime struct {
	Path    string
	Source  string
	Version string
}

// ProviderNotInstalledError distinguishes an absent CLI from a damaged installation.
type ProviderNotInstalledError string

func (e ProviderNotInstalledError) Error() string { return string(e) }

const (
	RuntimeBundled  = "bundled"
	RuntimeExternal = "external"
)

func ProviderRuntimeManifest() (providerruntime.Manifest, error) {
	if !HasBundledProviderRuntimes() {
		return providerruntime.Manifest{}, errors.New("agent downloads are available in OpenBox Desktop")
	}
	return providerruntime.Load(providerruntime.Target(runtime.GOOS, runtime.GOARCH), ProviderRuntimeManifestSHA256)
}

// HasBundledProviderRuntimes reports whether the CLI is pinned to managed downloads.
// Callers must not fall back to unverified external tools.
func HasBundledProviderRuntimes() bool { return ProviderRuntimeManifestSHA256 != "" }

// BundledProviderRuntime verifies an installed runtime before it is used:
// OpenBox's own download, else the developer's install that a user action
// selected and that still passes the pinned signer and version checks.
// Standalone builds have no pinned downloads and return a zero runtime.
func BundledProviderRuntime(name string) (ProviderRuntime, error) {
	return bundledProviderRuntime(name, true)
}

// BundledProviderRuntimeMetadata reads the pinned manifest and checks the
// entrypoint's presence, or reads a selected install's cached verdict. It
// does not authorize running OpenBox's copy.
func BundledProviderRuntimeMetadata(name string) (ProviderRuntime, error) {
	return bundledProviderRuntime(name, false)
}

func bundledProviderRuntime(name string, verifyFiles bool) (ProviderRuntime, error) {
	if !HasBundledProviderRuntimes() {
		return ProviderRuntime{}, nil
	}
	manifest, err := ProviderRuntimeManifest()
	if err != nil {
		return ProviderRuntime{}, err
	}
	rec, ok := manifest.Providers[name]
	if !ok {
		return ProviderRuntime{}, errors.New("unknown agent download")
	}
	home, err := Home()
	if err != nil {
		return ProviderRuntime{}, err
	}
	path, err := verifyProviderRuntime(home, manifest.Target, name, rec, verifyFiles)
	if _, absent := errors.AsType[ProviderNotInstalledError](err); absent {
		// Without OpenBox's copy, the install a user action chose (see
		// SelectInstalledProvider) stands in for it while it still passes
		// the signer and version checks. A damaged copy is not replaced.
		if rt, ok, reason := savedProviderRuntime(manifest.Target, name, rec); ok {
			return rt, nil
		} else if reason != "" {
			return ProviderRuntime{}, ProviderNotInstalledError("the installed " + name + " OpenBox was using can no longer be used: " + reason)
		}
	}
	if err != nil {
		return ProviderRuntime{}, err
	}
	return ProviderRuntime{Path: path, Source: RuntimeBundled, Version: rec.Version}, nil
}

func verifyProviderRuntime(home, target, name string, rec providerruntime.Record, verifyFiles bool) (string, error) {
	path, err := providerruntime.Resolve(home, target, name, rec, verifyFiles)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ProviderNotInstalledError(fmt.Sprintf("download %s in OpenBox Desktop", name))
	}
	return path, err
}

// ProviderExecutable checks an absolute, named program without running it.
func ProviderExecutable(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && (runtime.GOOS == "windows" || fi.Mode().Perm()&0111 != 0)
}

// ResolveProviderRuntime selects the pinned runtime in a packaged build, where
// override variables such as CLAUDE_BIN are never read, otherwise the external
// CLI, including the usual login-shell bin directories.
func ResolveProviderRuntime(binEnv, name string) (ProviderRuntime, error) {
	if HasBundledProviderRuntimes() {
		return BundledProviderRuntime(name)
	}
	bin := name
	if binEnv != "" && os.Getenv(binEnv) != "" {
		bin = os.Getenv(binEnv)
	}
	if path, err := exec.LookPath(bin); err == nil && filepath.IsAbs(path) {
		return ProviderRuntime{Path: path, Source: RuntimeExternal}, nil
	}
	if filepath.Base(bin) == bin {
		home, _ := os.UserHomeDir()
		dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
		if home != "" {
			dirs = append([]string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin")}, dirs...)
		}
		if runtime.GOOS == "windows" && filepath.Ext(bin) == "" {
			bin += ".exe"
		}
		for _, dir := range dirs {
			if path := filepath.Join(dir, bin); ProviderExecutable(path) {
				return ProviderRuntime{Path: path, Source: RuntimeExternal}, nil
			}
		}
	}
	return ProviderRuntime{}, ProviderNotInstalledError(fmt.Sprintf("install %s and add it to PATH", name))
}
