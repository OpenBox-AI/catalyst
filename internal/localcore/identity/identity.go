// Package identity owns the standalone install's local identity: a developer
// DID and an agent id minted on this machine, so the hooks have stable
// coordinates to key local state on without an OpenBox account or a
// registered agent. Nothing here talks to a server.
package identity

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

const (
	// DIDPrefix marks a locally minted developer DID. It is deliberately not
	// the registered-agent scheme, so nothing that maps events for the wire
	// can mistake a local identity for a registered one.
	DIDPrefix = "did:local:"
	// AgentIDPrefix marks a locally minted agent id.
	AgentIDPrefix = "local-"

	dirName  = "standalone"
	fileName = "identity.json"
)

// Identity is the persisted local identity.
type Identity struct {
	DeveloperDID string    `json:"developer_did"`
	AgentID      string    `json:"agent_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// Equal reports whether two identities name the same developer and agent and
// were created at the same instant.
func (id Identity) Equal(o Identity) bool {
	return id.DeveloperDID == o.DeveloperDID && id.AgentID == o.AgentID && id.CreatedAt.Equal(o.CreatedAt)
}

// Path is where the identity lives under an OpenBox home (~/.openbox).
func Path(home string) string { return filepath.Join(home, dirName, fileName) }

// Ensure loads the identity under home, creating it on first use. home is the
// OpenBox home directory and must be absolute. A file that exists but does
// not hold a valid local identity is an error and is left untouched: minting a
// replacement would silently orphan every local record keyed on the old one.
func Ensure(home string) (Identity, error) {
	if home == "" || !filepath.IsAbs(home) {
		return Identity{}, fmt.Errorf("local identity: home must be an absolute path (got %q)", home)
	}
	p := Path(home)
	raw, err := os.ReadFile(p)
	switch {
	case err == nil:
		return parse(p, raw)
	case !errors.Is(err, os.ErrNotExist):
		return Identity{}, fmt.Errorf("local identity: read %s: %w", p, err)
	}

	id := Identity{
		DeveloperDID: DIDPrefix + uuid.NewString(),
		AgentID:      AgentIDPrefix + uuid.NewString(),
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
	}
	out, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return Identity{}, fmt.Errorf("local identity: marshal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return Identity{}, fmt.Errorf("local identity: create %s: %w", filepath.Dir(p), err)
	}
	if err := atomicfile.Write(p, append(out, '\n'), 0o600); err != nil {
		return Identity{}, fmt.Errorf("local identity: write %s: %w", p, err)
	}
	// The atomic writer does not promise the mode it was handed; this does.
	if err := os.Chmod(p, 0o600); err != nil {
		return Identity{}, fmt.Errorf("local identity: chmod %s: %w", p, err)
	}
	return id, nil
}

// Load reads the identity under home without ever creating it: the hook
// path calls it, and only `openbox init --standalone` may mint an identity.
// A missing file is an error wrapping os.ErrNotExist.
func Load(home string) (Identity, error) {
	if home == "" || !filepath.IsAbs(home) {
		return Identity{}, fmt.Errorf("local identity: home must be an absolute path (got %q)", home)
	}
	p := Path(home)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Identity{}, fmt.Errorf("local identity: %s is missing; run `openbox init --provider <tool> --standalone`: %w", p, err)
		}
		return Identity{}, fmt.Errorf("local identity: read %s: %w", p, err)
	}
	return parse(p, raw)
}

func parse(path string, raw []byte) (Identity, error) {
	var id Identity
	if err := json.Unmarshal(raw, &id); err != nil {
		return Identity{}, fmt.Errorf("local identity: parse %s: %w", path, err)
	}
	if !strings.HasPrefix(id.DeveloperDID, DIDPrefix) || len(id.DeveloperDID) == len(DIDPrefix) {
		return Identity{}, fmt.Errorf("local identity: %s holds no %s developer_did; move it aside to mint a new identity", path, DIDPrefix)
	}
	if id.AgentID == "" {
		return Identity{}, fmt.Errorf("local identity: %s holds no agent_id; move it aside to mint a new identity", path)
	}
	return id, nil
}
