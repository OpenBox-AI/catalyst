// Package sessionstate is the single owner of local session-state
// persistence: one locked, atomically written file per logical session,
// named by the SHA-256 of that session's complete scope, under
// <IdentityDirFor(provider)>/sessions. It knows nothing about goals or
// constraints. internal/constraints decides what a session remembers and
// stores it here as one opaque JSON document; nothing else writes these
// files.
package sessionstate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// UnregisteredAgent is the agent component of a scope whose tool has no
// OpenBox agent yet. It keeps such a session's memory apart from the one it
// gets once an agent is registered, instead of borrowing it.
const UnregisteredAgent = "unregistered"

// Scope is one logical session: the governed tool, the OpenBox agent that
// tool runs as, the canonical local checkout the session works in, and the
// tool's own session id. A resumed run of the same session keeps its scope;
// a run id is fencing metadata and is never part of it.
type Scope struct {
	Provider  string `json:"provider"`
	AgentID   string `json:"agent_id"`
	Checkout  string `json:"checkout"`
	SessionID string `json:"session_id"`
	// RuleDecisionsOnly keeps the state needed to answer authored rules in
	// an unrecorded session out of the Sessions list and read index.
	RuleDecisionsOnly bool `json:"rule_decisions_only,omitempty"`
}

// Validate rejects a scope that cannot name exactly one session.
func (s Scope) Validate() error {
	return s.validate(filepath.IsAbs(s.Checkout) && filepath.Clean(s.Checkout) == s.Checkout)
}

func (s Scope) validate(cleanAbsolute bool) error {
	if !boundedToken(s.Provider, 64) {
		return errors.New("sessionstate: provider must be a short nonempty name")
	}
	if strings.HasPrefix(s.AgentID, "did:") {
		return errors.New("sessionstate: use the OpenBox agent id, not the derived attribution DID")
	}
	for _, v := range []string{s.AgentID, s.SessionID} {
		if strings.TrimSpace(v) == "" || len(v) > 256 || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("sessionstate: agent and session ids must be nonempty and bounded")
		}
	}
	if !cleanAbsolute ||
		len(s.Checkout) > 4096 || strings.ContainsAny(s.Checkout, "\x00\r\n") {
		return errors.New("sessionstate: checkout must be a clean absolute path")
	}
	return nil
}

// Key is the state file's name stem: the hex SHA-256 of the scope's JSON,
// whose field order the struct fixes. Every component is in it, so two
// checkouts, agents or tools never share a file even for one session id.
func (s Scope) Key() string {
	b, _ := json.Marshal(s) // a struct of strings cannot fail to marshal
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CanonicalCheckout is the checkout a session in dir works in: dir with
// symlinks resolved, then the nearest ancestor holding a .git entry (a
// directory, or the file a linked worktree has). A directory outside any
// repository is its own checkout. The caller passes the session's stable
// project directory, not a per-command working directory, so an agent that
// changes directory does not leave its session's constraints behind.
func CanonicalCheckout(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("sessionstate: checkout directory must be absolute")
	}
	root, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("sessionstate: checkout path is not a directory")
	}
	for p := root; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p, nil
		}
		if filepath.Dir(p) == p {
			return root, nil
		}
	}
}

func boundedToken(v string, max int) bool {
	if v == "" || len(v) > max {
		return false
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}
