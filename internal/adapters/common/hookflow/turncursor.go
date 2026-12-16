package hookflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// TurnCursor is the cross-process state that makes per-turn usage extraction
// count each turn exactly once.
//   - The record carries an offset AND a turn index, because the index is what
//     the activity_id is derived from, so the two must advance together or the
//     id and the window disagree;
//   - The key is (session, agent), not just session.
//   - INV-2: the record holds an integer offset, an integer index, and nothing
//     else.
type TurnCursor struct {
	Dir string // cursor root; per-session subdirs live under it
}

// TurnPos is how far a transcript has been consumed for one (session, agent)
// window: the byte offset of the first unread byte, and the index the next
// turn will take. Offset and Index are deliberately one record rather than two
// files.
type TurnPos struct {
	Offset int64 `json:"offset"`
	Index  int   `json:"index"`
}

// Read returns the recorded position for a (session, agent) window.
func (c TurnCursor) Read(sessionID, agentID string) TurnPos {
	if c.Dir == "" {
		return TurnPos{}
	}
	raw, err := os.ReadFile(c.RecordPath(sessionID, agentID))
	if err != nil {
		return TurnPos{}
	}
	var p TurnPos
	if err := json.Unmarshal(raw, &p); err != nil {
		return TurnPos{}
	}
	if p.Offset < 0 || p.Index < 0 {
		return TurnPos{}
	}
	return p
}

// Write records the new position atomically (temp file + rename) so a
// concurrent reader never sees a half-written record.
func (c TurnCursor) Write(sessionID, agentID string, p TurnPos) error {
	if c.Dir == "" {
		return nil
	}
	dir := c.SessionDir(sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return atomicWriteFile(c.RecordPath(sessionID, agentID), raw, 0o600)
}

// ClearSession removes a session's whole cursor subdir, sweeping the main
// thread's cursor and every subagent's in one call.
func (c TurnCursor) ClearSession(sessionID string) {
	if c.Dir == "" {
		return
	}
	os.RemoveAll(c.SessionDir(sessionID))
}

func (c TurnCursor) SessionDir(sessionID string) string {
	return filepath.Join(c.Dir, sanitizeSessionID(sessionID))
}

// MarkPrivateTurn records that a turn's prompt was withheld as private, so
// text the agent later shows in that turn is withheld from the local
// timeline too. The marker is an empty file named by a hash of the turn id,
// so it holds no content, and ClearSession sweeps it with the cursors.
func (c TurnCursor) MarkPrivateTurn(sessionID, promptID string) error {
	if c.Dir == "" || promptID == "" {
		return nil
	}
	if err := os.MkdirAll(c.SessionDir(sessionID), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(c.privateTurnPath(sessionID, promptID), nil, 0o600)
}

// PrivateTurn reports whether MarkPrivateTurn recorded the turn.
func (c TurnCursor) PrivateTurn(sessionID, promptID string) bool {
	if c.Dir == "" || promptID == "" {
		return false
	}
	_, err := os.Stat(c.privateTurnPath(sessionID, promptID))
	return err == nil
}

func (c TurnCursor) privateTurnPath(sessionID, promptID string) string {
	sum := sha256.Sum256([]byte(promptID))
	return filepath.Join(c.SessionDir(sessionID), "private-"+hex.EncodeToString(sum[:16]))
}

// RecordPath is the cursor file for one (session, agent) window.
func (c TurnCursor) RecordPath(sessionID, agentID string) string {
	return filepath.Join(c.SessionDir(sessionID), cursorKey(agentID))
}

// cursorKey the main thread gets a fixed name; a subagent gets its sanitized
// id, prefixed so it can never collide with the main thread's name whatever
// the provider mints.
func cursorKey(agentID string) string {
	if strings.TrimSpace(agentID) == "" {
		return "main.json"
	}
	return "agent-" + sanitizeSessionID(agentID) + ".json"
}
