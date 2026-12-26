package muse

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// ExternalConversations matches the separate project/session record Muse 1.5.5
// appends after a TUI submission. Headless exec has the same main journal
// surface but does not write this pair. Never decode or retain the input text.
func ExternalConversations(ids map[string]string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	root := sessionLogRoot()
	if root == "" || !filepath.IsAbs(root) {
		return nil
	}
	dir, err := os.OpenRoot(filepath.Dir(root))
	if err != nil {
		return nil
	}
	defer dir.Close()
	f, current, err := devconfig.OpenRegularInRoot(dir, "tui-history.jsonl")
	if err != nil {
		return nil
	}
	defer f.Close()

	// Bound each refresh to a single recent window. Ignore any partial pair
	// at the start, unterminated append at the end, or overlong record.
	const maxHistoryBytes = 8 << 20
	start := max(int64(0), current.Size()-maxHistoryBytes)
	r := bufio.NewReaderSize(io.NewSectionReader(f, start, current.Size()-start), 256<<10)
	matches := make(map[string]bool)
	skip := start > 0
	input := false
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			skip = true
			input = false
			continue
		}
		if err != nil {
			break
		}
		if skip {
			skip = false
			continue
		}
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '"' {
			input = json.Valid(line)
			continue
		}
		if !input {
			continue
		}
		input = false
		var marker map[string]string
		if len(line) > 4096 || json.Unmarshal(line, &marker) != nil || len(marker) != 2 {
			continue
		}
		id, project := marker["session"], marker["project"]
		if !filepath.IsAbs(project) || ids[id] != project {
			continue
		}
		if parsed, err := uuid.Parse(id); err == nil && parsed != uuid.Nil && parsed.String() == id {
			matches[id] = true
		}
	}
	return matches
}
