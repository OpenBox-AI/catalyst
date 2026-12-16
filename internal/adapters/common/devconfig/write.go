package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// Update is what one `openbox init` run supplies for the dev config. That
// distinction is the whole point: re-running `init` to repair hooks must not
// be able to turn enforcement off, and the only honest way to know it was not
// asked for is to record that the flag was never passed.
type Update struct {
	// BaseURL coordinates.
	BaseURL    string
	AgentID    string
	BackendURL string
	// Organization is the org alias `auth` logged in to; empty leaves it.
	Organization string
	// IdentityMethod, when it equals IdentityMethodKeycloakWorkload, marks this
	// write as a v3 registration: WriteConfig sets it and clears any legacy
	// developer_did on disk, since a v3 identity has no DID to keep. Empty
	// leaves cfg.IdentityMethod alone, same as every other string field here.
	IdentityMethod string

	// ContentCapture posture and preferences. Nil ⇒ leave whatever is on disk (or
	// the product default on a first install); non-nil ⇒ this run chose it
	// explicitly, including a deliberate downgrade.
	ContentCapture *bool
	Tier2          *bool
	Findings       *bool
	// LocalConstraints: nil leaves the key alone, like the posture fields.
	LocalConstraints *LocalConstraintsConfig

	// Mode is ModeCloud or ModeStandalone; empty leaves it alone. A
	// standalone install keeps its local DID in its own identity file, never
	// here: a stored developer_did only ever marks a legacy store.
	Mode string
	// Telemetry: nil leaves the key alone, like the posture fields.
	Telemetry *bool
	// The remaining settings a developer can change from the desktop app;
	// nil leaves each alone.
	SecretDetection *bool
	Finops          *bool
	RealtimeFlush   *bool
	Multiplayer     *bool
	OrgConstraints  *bool
	ApprovalHoldMS  *int
	// OrgSigningPubKey and OrgSigningKeyID pin the org's bundle signing key;
	// empty leaves the pin alone. Only PinOrgSigningKey sets them.
	OrgSigningPubKey string
	OrgSigningKeyID  string
	// Seals sets, by key, the seal of a sealable value (devseals.go); ""
	// removes a key's seal. Keys not named keep theirs.
	Seals map[string]string
}

// WriteConfig merges u over the config already at path and writes the result.
func WriteConfig(path string, u Update) error {
	// That is the right direction for a repair command: `init` must still work
	// against a corrupted config.
	cfg, loadErr := Load(path)
	if errors.Is(loadErr, ErrLocalConstraintsConfig) {
		return loadErr // require the new object; never erase the rest of a config
	}
	mergeUpdate(&cfg, u)

	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("dev config: marshal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("dev config: create dir: %w", err)
	}
	// Atomic: hooks read dev.json on every tool call, and the desktop app can
	// change a setting while they do.
	if err := atomicfile.Write(path, append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("dev config: write %s: %w", path, err)
	}
	// atomicfile does not promise the mode; dev.json holds coordinates and
	// posture that only the owner should read.
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("dev config: chmod %s: %w", path, err)
	}
	return nil
}

func setString(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func setBool(dst *bool, v *bool) {
	if v != nil {
		*dst = *v
	}
}

func setBoolPtr(dst **bool, v *bool) {
	if v != nil {
		*dst = v
	}
}

// mergeUpdate merges u over c.
func mergeUpdate(c *DevConfig, u Update) {
	setString(&c.BaseURL, u.BaseURL)
	setString(&c.AgentID, u.AgentID)
	setString(&c.BackendURL, u.BackendURL)
	setString(&c.Organization, u.Organization)
	setString(&c.IdentityMethod, u.IdentityMethod)
	setString(&c.Mode, u.Mode)
	setString(&c.OrgSigningPubKey, u.OrgSigningPubKey)
	setString(&c.OrgSigningKeyID, u.OrgSigningKeyID)
	if u.IdentityMethod == IdentityMethodKeycloakWorkload {
		// setString cannot clear a field (WriteEnvFile's map merge has the same
		// shape); a re-init over a legacy store would otherwise keep its DID
		// forever, since a v3 identity never supplies one to overwrite it with.
		c.DID = ""
	}

	setBoolPtr(&c.ContentCapture, u.ContentCapture)
	setBoolPtr(&c.Tier2, u.Tier2)
	setBoolPtr(&c.Findings, u.Findings)
	setBoolPtr(&c.Telemetry, u.Telemetry)
	setBoolPtr(&c.SecretDetection, u.SecretDetection)
	setBoolPtr(&c.Finops, u.Finops)
	setBoolPtr(&c.RealtimeFlush, u.RealtimeFlush)
	setBoolPtr(&c.Multiplayer, u.Multiplayer)
	setBoolPtr(&c.OrgConstraints, u.OrgConstraints)
	if u.ApprovalHoldMS != nil {
		c.ApprovalHoldMS = *u.ApprovalHoldMS
	}
	if u.LocalConstraints != nil {
		c.LocalConstraints = u.LocalConstraints
	}
	if len(u.Seals) > 0 {
		c.Seals = maps.Clone(c.Seals)
	}
	for k, sig := range u.Seals {
		if sig == "" {
			delete(c.Seals, k)
			continue
		}
		if c.Seals == nil {
			c.Seals = map[string]string{}
		}
		c.Seals[k] = sig
	}
	if len(c.Seals) == 0 {
		c.Seals = nil
	}
}
