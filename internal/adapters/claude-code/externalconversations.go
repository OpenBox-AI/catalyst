package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

var (
	claudeSessionID        = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
	claudeProjectSeparator = regexp.MustCompile(`[^a-zA-Z0-9]`)
)

// ExternalConversations checks only the named sessions in Claude's project
// store. Unavailable or ambiguous evidence leaves the session unconfirmed.
func ExternalConversations(ids map[string]string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	home, _ := os.UserHomeDir()
	dir, _ := devconfig.ClaudeConfigPaths(home, os.Getenv)
	if !filepath.IsAbs(dir) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	found := make(map[string]bool)
	buf := make([]byte, 64<<10)
	for id, project := range ids {
		if !claudeSessionID.MatchString(id) || !filepath.IsAbs(project) {
			continue
		}
		slug := claudeProjectSeparator.ReplaceAllString(project, "-")
		path := filepath.Join("projects", slug, id+".jsonl")
		f, info, err := devconfig.OpenRegularInRoot(root, path)
		if err != nil {
			continue
		}
		ok := hasHumanTurn(f, info.Size(), id, project, buf)
		f.Close()
		if ok {
			found[id] = true
		}
	}
	return found
}

// A fork may begin with copied turns under a different session ID. Check
// the tail for a later interactive takeover without scanning the full file.
func hasHumanTurn(f *os.File, size int64, id, project string, buf []byte) bool {
	window := int64(len(buf))
	for _, offset := range []int64{0, size - window} {
		data := buf[:min(size, window)]
		if _, err := f.ReadAt(data, offset); err != nil {
			return false
		}
		if offset > 0 {
			_, data, _ = bytes.Cut(data, []byte{'\n'})
		}
		if offset+window < size {
			// The window may end inside an unfinished record.
			data = data[:bytes.LastIndexByte(data, '\n')+1]
		}
		for line := range bytes.SplitSeq(data, []byte{'\n'}) {
			if !bytes.Contains(line, []byte(`"turnOrigin"`)) {
				continue
			}
			// Ignore message bodies. Both human fields are needed: Desktop
			// also emits synthetic turns and print mode may report external.
			var row struct {
				Type, SessionID, Cwd, Entrypoint, UserType, TurnOrigin, AgentID string
				IsSidechain                                                     *bool
				IsMeta                                                          bool
				Origin                                                          struct{ Kind string }
			}
			if json.Unmarshal(line, &row) == nil && row.Type == "user" &&
				row.SessionID == id && row.Cwd == project && row.UserType == "external" &&
				(row.Entrypoint == "cli" || row.Entrypoint == "claude-desktop") &&
				row.IsSidechain != nil && !*row.IsSidechain && !row.IsMeta && row.AgentID == "" &&
				row.TurnOrigin == "human" && row.Origin.Kind == "human" {
				return true
			}
		}
		if size <= window {
			break
		}
	}
	return false
}
