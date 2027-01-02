package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// deliveredOrigins are the turnOrigin values Claude Code records for a prompt
// that the app or another agent wrote: the brief that opens a side session and
// side-session events, another session's message, a task notification and an
// automatic continuation. Any other value says nothing against the developer.
var deliveredOrigins = map[string]bool{
	"host_synthetic": true, "peer": true, "task_notification": true, "auto_continuation": true,
}

const (
	// maxPromptTail is how far back from its end a transcript is searched.
	// The prompt is recent, and pasted images make rows of several megabytes.
	maxPromptTail = 16 << 20
	promptRowPoll = 200 * time.Millisecond
)

// promptRowMaxAge is how long a prompt's row is waited for. A variable so
// that a test need not wait for it.
var promptRowMaxAge = 30 * time.Second

// DeliveredPrompt reports that Claude Code's transcript names someone other
// than the developer as the author of the prompt with this id and this text,
// as it waits for extraction. The transcript is saved after the prompt hooks
// return, up to 20 seconds later in a new session, so it waits for the
// prompt's row within ctx. A missing origin is no evidence, and neither is a
// transcript that cannot be found: a session may keep none.
//
// A transcript that is there and never gets a row of this prompt's turn, in
// the whole time a row can take, says that Claude Code did not send the
// prompt: a program called the hook with it. That counts as delivered. It
// stops a forged prompt with an id of its own. It does not stop one that
// borrows the id of the turn that is running, or a program that also writes
// the row: the agent's account can write this file.
//
// A message that arrives while the agent works has the id of the running turn
// and an author of its own. When no row has its text, the turn's opening row
// decides.
func DeliveredPrompt(ctx context.Context, session, id, text string) bool {
	if id == "" || !claudeSessionID.MatchString(session) {
		return false
	}
	home, _ := os.UserHomeDir()
	dir, _ := devconfig.ClaudeConfigPaths(home, os.Getenv)
	if !filepath.IsAbs(dir) {
		return false
	}
	wait := promptRowMaxAge
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	tick := time.NewTicker(promptRowPoll)
	defer tick.Stop()
	s := originSearch{session: session, id: id, text: text, redactor: decision.NewRedactor()}
	for {
		if origin, found := s.next(dir); found {
			return deliveredOrigins[origin]
		}
		select {
		case <-ctx.Done():
			// Only the full wait says the row is not coming: a caller
			// that gave up sooner learned nothing.
			if s.seen && !s.opened && time.Since(started) >= wait {
				return true
			}
			return deliveredOrigins[s.opening]
		case <-tick.C:
		}
	}
}

// originSearch looks for the author of one prompt in a transcript that is
// still being written.
type originSearch struct {
	session, id, text string
	redactor          *decision.Redactor
	read              int64  // where the last complete row ended
	seen              bool   // the transcript was found and read
	opened            bool   // the turn's first row was read
	opening           string // and this is its origin
}

// next reads the rows added since the last call, and reports the prompt's
// origin once a row settles it.
func (s *originSearch) next(dir string) (origin string, found bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false
	}
	defer root.Close()
	paths, err := fs.Glob(root.FS(), "projects/*/"+s.session+".jsonl")
	if err != nil || len(paths) != 1 {
		return "", false
	}
	f, info, err := devconfig.OpenRegularInRoot(root, filepath.FromSlash(paths[0]))
	if err != nil {
		return "", false
	}
	defer f.Close()
	s.seen = true
	s.read = max(s.read, info.Size()-maxPromptTail)
	if _, err := f.Seek(s.read, io.SeekStart); err != nil {
		return "", false
	}
	rows := bufio.NewReader(io.LimitReader(f, maxPromptTail))
	for {
		line, err := rows.ReadBytes('\n')
		if err != nil {
			return "", false
		}
		s.read += int64(len(line))
		if origin, found := s.row(line); found {
			return origin, true
		}
	}
}

// row reads one transcript row. A message that arrived while the agent worked
// is saved as a queued_command attachment, which names its author but not its
// turn, so it counts only after the turn's first row.
func (s *originSearch) row(line []byte) (origin string, found bool) {
	if !bytes.Contains(line, []byte(s.id)) && (!s.opened || !bytes.Contains(line, []byte("queued_command"))) {
		return "", false
	}
	var row struct {
		Type, SessionID, PromptID, TurnOrigin, AgentID string
		IsSidechain                                    bool
		Message                                        struct{ Content json.RawMessage }
		Attachment                                     struct {
			Type   string
			Prompt json.RawMessage
			Origin struct{ Kind string }
		}
	}
	if json.Unmarshal(line, &row) != nil || row.SessionID != s.session || row.IsSidechain || row.AgentID != "" {
		return "", false
	}
	switch {
	case row.Type == "user" && row.PromptID == s.id:
		if s.wrote(row.Message.Content) {
			return row.TurnOrigin, true
		}
		if !s.opened {
			s.opened, s.opening = true, row.TurnOrigin
			// Claude Code saves a slash command in another form, so a turn
			// the developer opened is not searched for its text.
			if strings.HasPrefix(s.text, "/") && !deliveredOrigins[s.opening] {
				return s.opening, true
			}
		}
	case s.opened && row.Type == "attachment" && row.Attachment.Type == "queued_command" && s.wrote(row.Attachment.Prompt):
		return strings.ReplaceAll(row.Attachment.Origin.Kind, "-", "_"), true
	}
	return "", false
}

// wrote reports whether a row's content is the prompt searched for, which was
// redacted and may have the plan it selected after it.
func (s *originSearch) wrote(content json.RawMessage) bool {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(content, &blocks) != nil {
			return false
		}
		var texts []string
		for _, b := range blocks {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
		text = strings.Join(texts, "\n")
	}
	if text = hookflow.TypedPrompt(text); text == "" {
		return false
	}
	text = hookflow.TruncateBytes(hookflow.RedactText(s.redactor, text), constraints.MaxPendingBytes)
	return s.text == text || strings.HasPrefix(s.text, text+"\n\n"+constraints.SelectedPlanPreamble)
}
