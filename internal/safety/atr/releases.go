package atr

import atrcorpus "github.com/openbox-ai/openbox-shift-left/third_party/atr"

// The releases are resolved by PanGuard's pnpm lock at 83b16f80. The native
// hook uses the same ProxyEvaluator as the MCP wrapper.
const (
	RuntimeTag     = "v4.2.1"
	SkillAuditTag  = "v4.3.0"
	GeneralScanTag = "v3.5.8"
)

// LoadRuntime loads the corpus used by PanGuard's native hook and MCP proxy.
func LoadRuntime() (*Corpus, error) { return loadRelease(RuntimeTag) }

// LoadManual loads the corpus used by PanGuard's skill auditor.
func LoadManual() (*Corpus, error) { return loadRelease(SkillAuditTag) }

// LoadGeneralScan loads the corpus used by PanGuard's general path scan.
func LoadGeneralScan() (*Corpus, error) { return loadRelease(GeneralScanTag) }

func loadRelease(tag string) (*Corpus, error) {
	fsys, err := atrcorpus.Release(tag)
	if err != nil {
		return nil, err
	}
	return loadCorpus(fsys, "rules", tag, nil)
}
