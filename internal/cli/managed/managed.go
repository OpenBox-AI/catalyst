// Package managed REPORTS the provider-level configuration that turns OpenBox
// governance from a per-developer opt-in into an org mandate. It no longer
// installs it: deploying a root-owned file is an administrator's job, done with
// whatever the fleet already uses, and the artefacts to deploy are static under
// deployments/managed/. What is left is the read half, which `openbox doctor`
// reports from -- including whether the machine's own hooks can run at all,
// which makes this a safety report rather than an informational line.
package managed

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Provider is a coding tool whose managed configuration we can read.
type Provider string

const (
	ProviderClaudeCode Provider = "claude-code"
	ProviderCodex      Provider = "codex"
)

func claudeCodeDir() (dir, warning string) {
	if mf := devconfig.ManagedHooksFileHere(string(ProviderClaudeCode)); mf.HasLane() {
		return filepath.Dir(mf.Path), ""
	}
	return "", fmt.Sprintf("claude-code: no known managed-settings path for %s", runtime.GOOS)
}

func codexDir() (dir, warning string) {
	if mf := devconfig.ManagedHooksFileHere(string(ProviderCodex)); mf.HasLane() {
		return filepath.Dir(mf.Path), ""
	}
	return "", fmt.Sprintf("codex: no known managed-config path for %s", runtime.GOOS)
}

// ProviderState reports whether a provider's managed configuration is deployed
// on this machine, for `openbox doctor` and for posture.provider_managed.
func ProviderState(p Provider) string {
	var dir, file string
	switch p {
	case ProviderClaudeCode:
		dir, _ = claudeCodeDir()
		file = "managed-settings.json"
	case ProviderCodex:
		dir, _ = codexDir()
		file = filepath.Base(devconfig.ManagedHooksFileHere(string(ProviderCodex)).Path)
	default:
		return "unknown (no template for this provider)"
	}
	if dir == "" {
		return "unknown (no managed path known for this OS)"
	}
	path := filepath.Join(dir, file)
	if raw, err := os.ReadFile(path); err == nil {
		if mandates(p, raw) {
			return "managed (" + path + ")"
		}
		return "present but imposes no OpenBox mandate (" + path + ")"
	}
	return "not managed (no " + path + ")"
}

func mandates(p Provider, raw []byte) bool {
	if p == ProviderCodex {
		return devconfig.CodexMandated(raw)
	}
	return strings.Contains(string(raw), "hook "+string(p))
}
