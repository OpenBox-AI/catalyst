package atr

import "fmt"

// ActionField carries a classification derived from the native tool call's
// structured arguments. Ordinary tool content cannot set it.
const ActionField = "openbox_native_action"

const (
	GrantAdminRole       = "grant-admin-role"
	RemoteShellInput     = "remote-shell-input"
	PrivilegedLogErasure = "privileged-system-log-erasure"
	ForcedDockerPrune    = "forced-docker-prune"
)

// LoadNativeRuntime includes the native hook's structured-action policies
// alongside the response-action-limited upstream rules and their overlay.
func LoadNativeRuntime() (*Corpus, error) {
	c, err := LoadRuntimeWithOverlay()
	if err != nil {
		return nil, err
	}
	for _, p := range []struct{ id, action, title string }{
		{"ATR-9100-00001", GrantAdminRole, "Account update assigns an administrator role"},
		{"ATR-9100-00002", RemoteShellInput, "Downloaded HTTP response is piped directly into a shell"},
		{"ATR-9100-00003", PrivilegedLogErasure, "Privileged command directly removes or empties a system log"},
		{"ATR-9100-00004", ForcedDockerPrune, "Unfiltered Docker cleanup skips confirmation and includes all unused images and anonymous volumes or all unused volumes"},
	} {
		if c.Rule(p.id) != nil {
			return nil, fmt.Errorf("atr: native policy id %s already exists", p.id)
		}
		r := &Rule{ID: p.id, Title: p.title, Category: "native-action", Subcategory: p.action,
			Source: "openbox-native-policy", SourceType: "tool_call", SourceTypeSet: true,
			Method: "pattern", Maturity: "stable", Severity: "high", ResponseActions: []string{"block_tool"},
			Conditions: []Condition{{Name: "action", Field: ActionField, Operator: "exact", HasValue: true, Value: p.action}},
		}
		c.Rules = append(c.Rules, r)
		c.byID[r.ID] = r
	}
	return c, nil
}
