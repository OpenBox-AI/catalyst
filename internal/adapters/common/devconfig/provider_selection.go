package devconfig

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

// A saved selection names the developer's install that a user action chose,
// so workers and hooks, whose PATH differs from the app's, run the same file
// without searching for one. Only user actions write it (SelectInstalledProvider).
type selectedInstall struct {
	Path string `json:"path"`
}

func selectionPath(name string) (string, error) {
	switch name {
	case "claude", "codex", "muse":
	default:
		return "", errors.New("unknown agent")
	}
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "provider-cli-"+name+".json"), nil
}

func savedInstall(name string) string {
	path, err := selectionPath(name)
	if err != nil {
		return ""
	}
	raw, err := ReadRegularNoFollow(path, 16<<10)
	var s selectedInstall
	if err != nil || json.Unmarshal(raw, &s) != nil || !filepath.IsAbs(s.Path) {
		return ""
	}
	// Muse's launcher replaces its payload on update; follow it to the
	// release now recorded beside it.
	if base := filepath.Base(s.Path); name == "muse" && strings.HasPrefix(base, "muse-bin-") {
		exe := ""
		if strings.HasSuffix(strings.ToLower(base), ".exe") {
			exe = ".exe"
		}
		if current := museEntry(filepath.Dir(s.Path), exe); current != "" {
			return filepath.Join(filepath.Dir(s.Path), current)
		}
	}
	return s.Path
}

func saveInstall(name, path string) error {
	if savedInstall(name) == path {
		return nil
	}
	file, err := selectionPath(name)
	if err != nil {
		return err
	}
	if _, err := ensureHome(); err != nil {
		return err
	}
	data, err := json.Marshal(selectedInstall{Path: path})
	if err != nil {
		return err
	}
	return atomicfile.Write(file, data, 0o600)
}

// SelectInstalledProvider is what a user action (connecting an account,
// checking a model, finishing setup, starting a session) uses. OpenBox's own
// copy wins when present. Otherwise the developer's install is found and
// verified, and recorded so every later process runs that same file.
func SelectInstalledProvider(name string) (ProviderRuntime, error) {
	rt, err := BundledProviderRuntime(name)
	if _, absent := errors.AsType[ProviderNotInstalledError](err); !absent {
		return rt, err
	}
	c := CheckInstalledProvider(name)
	if !c.Verified {
		return ProviderRuntime{}, err
	}
	if err := saveInstall(name, c.Path); err != nil {
		return ProviderRuntime{}, err
	}
	return ProviderRuntime{Path: c.Executable, Source: RuntimeExternalVerified, Version: c.Version}, nil
}

// PreferredProviderRuntime previews what SelectInstalledProvider would choose,
// without recording anything. Setup prerequisites use it.
func PreferredProviderRuntime(name string) (ProviderRuntime, error) {
	rt, err := BundledProviderRuntime(name)
	if _, absent := errors.AsType[ProviderNotInstalledError](err); !absent {
		return rt, err
	}
	if c := CheckInstalledProvider(name); c.Verified {
		return ProviderRuntime{Path: c.Executable, Source: RuntimeExternalVerified, Version: c.Version}, nil
	}
	return ProviderRuntime{}, err
}

// savedProviderRuntime is the saved install, checked again (from the verdict
// cache while the file is unchanged).
func savedProviderRuntime(target, name string, rec providerruntime.Record) (ProviderRuntime, bool, string) {
	path := savedInstall(name)
	if path == "" {
		return ProviderRuntime{}, false, ""
	}
	c := checkInstalled(target, name, rec, path)
	if !c.Verified {
		return ProviderRuntime{}, false, c.Reason
	}
	return ProviderRuntime{Path: c.Executable, Source: RuntimeExternalVerified, Version: c.Version}, true, ""
}

// verdictKey is everything a signature verdict depends on. Any change to the
// file, the pinned publisher or the manifest (which carries the version floor)
// asks for a new check.
type verdictKey struct {
	Agent      string `json:"agent"`
	Executable string `json:"executable"`
	Size       int64  `json:"size"`
	Modified   int64  `json:"modified"`
	Pin        string `json:"pin"`
	Manifest   string `json:"manifest"`
}

type verdict struct {
	verdictKey
	Verified bool   `json:"verified"`
	Version  string `json:"version,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// maxVerdicts bounds the cache; the oldest verdicts are dropped first.
const maxVerdicts = 24

func verdictsPath() (string, error) {
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "provider-cli-verdicts.json"), nil
}

func readVerdicts() []verdict {
	path, err := verdictsPath()
	if err != nil {
		return nil
	}
	raw, err := ReadRegularNoFollow(path, 256<<10)
	var all []verdict
	if err != nil || json.Unmarshal(raw, &all) != nil {
		return nil
	}
	return all
}

func loadVerdict(key verdictKey) (verdict, bool) {
	for _, v := range readVerdicts() {
		if v.verdictKey == key {
			return v, true
		}
	}
	return verdict{}, false
}

// storeVerdict is best effort: a lost write costs one more check later.
func storeVerdict(v verdict) {
	path, err := verdictsPath()
	if err != nil {
		return
	}
	if _, err := ensureHome(); err != nil {
		return
	}
	all := slices.DeleteFunc(readVerdicts(), func(old verdict) bool {
		return old.Agent == v.Agent && old.Executable == v.Executable
	})
	all = append(all, v)
	if len(all) > maxVerdicts {
		all = all[len(all)-maxVerdicts:]
	}
	if data, err := json.Marshal(all); err == nil {
		_ = atomicfile.Write(path, data, 0o600)
	}
}
