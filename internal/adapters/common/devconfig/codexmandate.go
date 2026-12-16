package devconfig

import (
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// codexRequirementKeys are the top-level requirements that constrain a Codex
// session on their own.
var codexRequirementKeys = []string{
	"allowed_approval_policies",
	"allowed_sandbox_modes",
}

// CodexMandated reports whether a Codex requirements.toml constrains the
// session as an OpenBox mandate. It is the one rule both doctor's managed
// row and the session posture read, so the two can never disagree.
func CodexMandated(raw []byte) bool {
	keys := TopLevelTOMLKeys(raw)
	for _, k := range codexRequirementKeys {
		if keys[k] {
			return true
		}
	}
	return codexManagedHooksMandate(raw)
}

// codexManagedHooksMandate reports whether requirements.toml declares a
// managed `hook codex` handler under [hooks]: Codex runs managed handlers
// without hook trust, and no user or project config can remove them. It does
// not require allow_managed_hooks_only: OpenBox never sets it, so the
// developer's own hooks keep running beside OpenBox's (decision 7).
func codexManagedHooksMandate(raw []byte) bool {
	var doc struct {
		Hooks map[string]any `toml:"hooks"`
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return false
	}
	for _, groups := range doc.Hooks {
		list, _ := groups.([]any) // managed_dir and windows_managed_dir are strings
		for _, g := range list {
			group, _ := g.(map[string]any)
			handlers, _ := group["hooks"].([]any)
			for _, h := range handlers {
				handler, _ := h.(map[string]any)
				if cmd, _ := handler["command"].(string); strings.Contains(cmd, "hook "+"codex") {
					return true
				}
			}
		}
	}
	return false
}
