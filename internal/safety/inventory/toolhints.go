package inventory

import "encoding/json"

// Hints are the behaviour hints an MCP tool's definition declares (its
// annotations object): what the server says, never verified.
type Hints struct {
	ReadOnlyKnown bool
	ReadOnly      bool
	Destructive   bool
	OpenWorld     bool
}

// ToolHints is the hints in the latest definition seen of provider's
// server tool, looked up under each project root in turn ("" is the user
// scope). ok is false when no definition with an annotations object was
// seen: then nothing is known, which is not the same as every hint false.
func (inv *Inventory) ToolHints(provider, server, tool string, roots ...string) (Hints, bool) {
	if inv == nil {
		return Hints{}, false
	}
	for _, root := range append(roots, "") {
		s := inv.Servers[ServerKey(provider, root, server)]
		if s == nil {
			continue
		}
		t := s.Tools[tool]
		if t == nil {
			continue
		}
		// An active scoped entry shadows less specific entries even if
		// the current definition is untrusted, removed or incomplete.
		if len(t.Def) == 0 || t.State != StateTrusted ||
			(s.Identity != nil && s.Identity.State != StateTrusted) {
			return Hints{}, false
		}
		var def struct {
			Annotations *struct {
				ReadOnly    *bool `json:"readOnlyHint"`
				Destructive bool  `json:"destructiveHint"`
				OpenWorld   bool  `json:"openWorldHint"`
			} `json:"annotations"`
		}
		if json.Unmarshal(t.Def, &def) != nil || def.Annotations == nil {
			return Hints{}, false
		}
		a := def.Annotations
		return Hints{ReadOnlyKnown: a.ReadOnly != nil, ReadOnly: a.ReadOnly != nil && *a.ReadOnly, Destructive: a.Destructive, OpenWorld: a.OpenWorld}, true
	}
	return Hints{}, false
}
