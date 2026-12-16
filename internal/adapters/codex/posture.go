package codex

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// adapterVersion identifies this adapter build in the recorded posture.
const adapterVersion = "codex/1"

func effectivePosture() devconfig.Posture {
	p := devconfig.EffectivePosture()
	p.Adapter = adapterVersion
	p.AdapterVersion = adapterVersion
	p.ProviderVersion = providerVersion()
	p.ProviderManaged = providerManaged()
	return p
}

func providerVersion() string { return devconfig.ProviderVersion("CODEX_BIN", "codex") }

// providerManaged reports whether this provider's own managed configuration is
// deployed and actually constrains the session.
func providerManaged() string {
	return devconfig.ProviderManaged([]string{devconfig.ManagedHooksFileHere("codex").Path}, codexMandated)
}

func codexMandated(raw []byte) bool { return devconfig.CodexMandated(raw) }
