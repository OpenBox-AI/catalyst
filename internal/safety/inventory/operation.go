package inventory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// RunsIn checks an explicit absolute launch directory. An absent directory
// cannot establish that the server inherited the calling agent's cwd.
func (id ServerIdentity) RunsIn(dir string) bool {
	return id.Transport == TransportLocal && filepath.IsAbs(dir) && id.Fields["cwd"] == digestValue(dir)
}

// OperationDigest matches the configured launch identity to the inventory
// and requires an unchanged operation definition. Never start the server or
// consult its descriptions. The scan projection omits these trust records.
func (id ServerIdentity) OperationDigest(dir string, limit int64, provider, root, server, operation string) string {
	raw, err := devconfig.ReadRegularNoFollow(Path(dir), limit)
	if err != nil || id.ConfigPath == "" || len(id.Fields) == 0 {
		return ""
	}
	var data struct {
		V       int                        `json:"v"`
		Servers map[string]json.RawMessage `json:"servers"`
	}
	if json.Unmarshal(raw, &data) != nil || data.V != Version {
		return ""
	}
	record, ok := data.Servers[ServerKey(provider, root, server)]
	if !ok {
		root = ""
		record = data.Servers[ServerKey(provider, root, server)]
	}
	var s Server
	if json.Unmarshal(record, &s) != nil || s.Provider != provider || s.ProjectRoot != root || s.Name != server || s.Identity == nil {
		return ""
	}
	identity := s.Identity
	if identity.ConfigPath != id.ConfigPath || identity.State != StateTrusted || identity.Fingerprint != id.Fingerprint() || identity.TrustedFingerprint != identity.Fingerprint {
		return ""
	}
	tool := s.Tools[operation]
	if tool == nil || tool.State != StateTrusted || tool.RemovedAt != nil || tool.Fingerprint == "" || tool.Fingerprint != tool.TrustedFingerprint {
		return ""
	}
	var def struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(tool.Def, &def) != nil || def.Name != "mcp__"+server+"__"+operation {
		return ""
	}
	sum := sha256.Sum256(tool.Def)
	if hex.EncodeToString(sum[:]) != tool.Fingerprint {
		return ""
	}
	return digestValue([]string{provider, root, server, operation, id.ConfigPath, identity.Fingerprint, tool.Fingerprint})
}
