package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The quick reads (status, today) repeat two slow checks on every run: asking
// each AI tool's own CLI whether it is signed in, and hashing the hook engine
// against the stable CLI. Their answers live briefly under the OpenBox home.
// doctor and `lms status` always check fresh.
const recentProviderCheckTTL = time.Minute

var (
	checkCacheNow    = time.Now
	sameFileContents = devconfig.SameFileContents
)

func checkCachePath(name string) (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "cache", name), nil
}

func readCheckCache(name string, v any) bool {
	p, err := checkCachePath(name)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(p)
	return err == nil && json.Unmarshal(b, v) == nil
}

// writeCheckCache is best effort: a cache that cannot be written only costs
// the next read a fresh check. It never creates the OpenBox home itself: a
// read on a machine without one, or after uninstall, must leave none behind.
func writeCheckCache(name string, v any) {
	p, err := checkCachePath(name)
	if err != nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	if err := os.Mkdir(filepath.Dir(p), 0o700); err != nil && !os.IsExist(err) {
		return
	}
	_ = atomicfile.Write(p, b, 0o600)
}

type providerCheck struct {
	// Older caches included warnings for providers that were never installed.
	Schema    int                  `json:"schema"`
	At        time.Time            `json:"at"`
	Settings  string               `json:"settings"`
	Providers []lms.ProviderStatus `json:"providers"`
}

const providerCheckSchema = 3

// inferenceSettingsKey changes whenever inference.json does, so a changed
// model selection is never answered from the cache.
func inferenceSettingsKey() string {
	home, err := devconfig.Home()
	if err != nil {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(home, "inference.json"))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// providers is this run's provider check: fresh (doctor) or reused for a
// minute (status), made once per run whichever readers ask for it.
func (a *app) providers(fresh bool) []lms.ProviderStatus {
	if ps, ok := a.providerChecks[fresh]; ok {
		return ps
	}
	ps := recentModelProviders
	if fresh {
		ps = installedModelProviders
	}
	if a.providerChecks == nil {
		a.providerChecks = map[bool][]lms.ProviderStatus{}
	}
	a.providerChecks[fresh] = ps()
	return a.providerChecks[fresh]
}

// Reuse readiness for a minute while the settings, installed executables and
// their sign-in files are unchanged. Bundled runtimes are verified on each read.
func recentModelProviders() []lms.ProviderStatus {
	if devconfig.HasBundledProviderRuntimes() {
		return installedModelProviders()
	}
	now, key := checkCacheNow(), inferenceSettingsKey()+"|"+providerFilesKey()
	var c providerCheck
	if readCheckCache(modelProvidersCache, &c) && c.Schema == providerCheckSchema && c.Settings == key &&
		!now.Before(c.At) && now.Sub(c.At) < recentProviderCheckTTL {
		return c.Providers
	}
	ps := installedModelProviders()
	writeCheckCache(modelProvidersCache, providerCheck{Schema: providerCheckSchema, At: now, Settings: key, Providers: ps})
	return ps
}

const modelProvidersCache = "model-providers.json"

func providerFilesKey() string {
	var parts []string
	for _, p := range lms.ProviderCheckFiles() {
		parts = append(parts, p, fileVersion(p))
	}
	return strings.Join(parts, "\x00")
}

// forgetRecentModelProviders drops the reused answer, after a sign-in.
func forgetRecentModelProviders() {
	if p, err := checkCachePath(modelProvidersCache); err == nil {
		_ = os.Remove(p)
	}
}

// fileVersion names one version of a file: a rewrite changes its size or
// modification time.
func fileVersion(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s|%d|%d", filepath.Clean(path), fi.Size(), fi.ModTime().UnixNano())
}

// cachedSameContents is devconfig.SameFileContents, remembered per pair of
// file versions.
func cachedSameContents(a, b string) bool {
	va, vb := fileVersion(a), fileVersion(b)
	if va == "" || vb == "" {
		same, _ := sameFileContents(a, b)
		return same
	}
	key := va + "\x00" + vb
	known := map[string]bool{}
	readCheckCache("same-contents.json", &known)
	if same, ok := known[key]; ok {
		return same
	}
	same, err := sameFileContents(a, b)
	if err != nil {
		return false
	}
	// Only the pairs in use now are kept, so the file never grows.
	fresh := map[string]bool{key: same}
	for k, v := range known {
		if len(fresh) >= 8 {
			break
		}
		fresh[k] = v
	}
	writeCheckCache("same-contents.json", fresh)
	return same
}
