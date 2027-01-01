package providers

import (
	claudecode "github.com/openbox-ai/openbox-shift-left/internal/adapters/claude-code"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

// ScanArtifacts resolves exact provider config files and approved text
// surfaces without reading them. The gaps apply to eligible providers.
func ScanArtifacts(name provider.Name, home string, getenv func(string) string, roots []string, goos string) ([]systemscan.ArtifactDescriptor, []string, error) {
	var descriptors []systemscan.ArtifactDescriptor
	var gaps []string
	switch name {
	case provider.ClaudeCode:
		descriptors, gaps = claudecode.ScanArtifactDescriptors(home, getenv, roots, goos)
	case provider.Codex:
		descriptors, gaps = codex.ScanArtifactDescriptors(home, getenv, roots)
	case provider.Muse:
		descriptors, gaps = muse.ScanArtifactDescriptors(home, getenv, roots)
	default:
		return nil, nil, provider.ErrUnknown
	}
	return descriptors, gaps, nil
}
