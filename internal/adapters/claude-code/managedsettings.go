package claudecode

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// managedSettingsPaths are where Claude Code reads enterprise managed
// settings on each system, from the one place OpenBox names them.
var managedSettingsPaths = []string{
	devconfig.ManagedHooksFileFor("claude-code", "linux").Path,
	devconfig.ManagedHooksFileFor("claude-code", "darwin").Path,
	devconfig.ManagedHooksFileFor("claude-code", "windows").Path,
}

// managedSettingsFact records the host's hook protection with constraint
// evidence: true only when managed settings disable bypass-permissions mode
// and register OpenBox's managed hook with a blocking failure mode, because
// without them the agent's own settings can override a hook deny. It does
// not require allowManagedHooksOnly: OpenBox's managed hooks run whatever the
// developer's own hooks do, so OpenBox never sets it (decision 7). It is
// client-reported evidence, not a condition for enforcing active authored
// rules.
func managedSettingsFact() *bool {
	locked := false
	for _, p := range managedSettingsPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var m struct {
			Permissions struct {
				DisableBypassPermissionsMode string `json:"disableBypassPermissionsMode"`
			} `json:"permissions"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		body := string(raw)
		locked = m.Permissions.DisableBypassPermissionsMode == "disable" &&
			strings.Contains(body, "hook claude-code") && strings.Contains(body, `"onFailure"`) &&
			strings.Contains(strings.ReplaceAll(body, " ", ""), `"onFailure":"block"`)
		break
	}
	return &locked
}
