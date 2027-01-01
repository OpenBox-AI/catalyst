package claudecode

import (
	"os"
	"path/filepath"
	"regexp"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

var claudeSessionID = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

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
	for id, paths := range transcriptPaths(root, ids) {
		for _, path := range paths {
			f, _, err := devconfig.OpenRegularInRoot(root, path)
			if err != nil {
				continue
			}
			ok := personWrote(f, id)
			f.Close()
			if ok {
				found[id] = true
				break
			}
		}
	}
	return found
}
