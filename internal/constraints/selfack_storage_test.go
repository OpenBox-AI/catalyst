package constraints

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestSelfAckStorageDeveloperActions(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	for _, cmd := range []string{"openbox storage status --json", "openbox storage preview keep 0123456789ab", "env -i openbox storage apply finish 0123456789ab token", "openbox storage config --cleanup off", "openbox storage empty --all", "openbox storage restore --all", "openbox storage collect --provider muse --session s", "openbox storage purge"} {
		input, _ := json.Marshal(map[string]string{"command": cmd})
		if blocked, why := SelfAckViolation("Bash", input, "", home); blocked == (cmd == "openbox storage status --json") {
			t.Errorf("%s: %v", cmd, why)
		}
	}
}
