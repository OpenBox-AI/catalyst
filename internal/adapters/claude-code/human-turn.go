package claudecode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// transcriptPaths finds sessions by their IDs in any project folder. Claude
// files a session under the folder it runs in, which for a linked worktree is
// not the checkout that OpenBox records. A copied project folder leaves more
// than one transcript for an ID, and each row names its session, so any counts.
func transcriptPaths(root *os.Root, ids map[string]string) map[string][]string {
	found := make(map[string][]string)
	folders, _ := fs.ReadDir(root.FS(), "projects")
	for _, folder := range folders {
		if !folder.IsDir() {
			continue
		}
		files, _ := fs.ReadDir(root.FS(), "projects/"+folder.Name())
		for _, file := range files {
			id, ok := strings.CutSuffix(file.Name(), ".jsonl")
			if _, listed := ids[id]; ok && listed && claudeSessionID.MatchString(id) {
				found[id] = append(found[id], filepath.Join("projects", folder.Name(), file.Name()))
			}
		}
	}
	return found
}

// maxTranscriptRow bounds one row. Pasted images make rows of several megabytes.
const maxTranscriptRow = 32 << 20

var humanTurn = []byte(`"turnOrigin":"human"`)

// interactiveClients are the Claude clients a person types in. Print mode and
// the SDKs name themselves otherwise.
var interactiveClients = map[string]bool{"cli": true, "claude-desktop": true, "claude-vscode": true}

// scanned is how far one transcript was read. Transcripts only grow, so a
// service that lists chats again and again reads just the new rows.
type scanned struct {
	at    int64  // where the last complete row ended
	last  []byte // the bytes before it, which tell a rewritten file
	human bool
}

var transcripts struct {
	sync.Mutex
	read map[string]scanned // by file name
}

// personWrote reports whether the transcript has a turn a person wrote.
func personWrote(f *os.File, id string) bool {
	transcripts.Lock()
	defer transcripts.Unlock()
	was := transcripts.read[f.Name()]
	last := make([]byte, len(was.last))
	if _, err := f.ReadAt(last, was.at-int64(len(last))); err != nil || !bytes.Equal(last, was.last) {
		was = scanned{}
	}
	if was.human {
		return true
	}
	if _, err := f.Seek(was.at, io.SeekStart); err != nil {
		return false
	}
	human, n := findHumanTurn(f, id)
	now := scanned{at: was.at + n, human: human}
	now.last = make([]byte, min(now.at, 256))
	if _, err := f.ReadAt(now.last, now.at-int64(len(now.last))); err != nil {
		return human
	}
	if transcripts.read == nil {
		transcripts.read = map[string]scanned{}
	}
	transcripts.read[f.Name()] = now
	return human
}

// findHumanTurn reads up to the first turn a person wrote, else to the end, and
// returns the length of the complete rows it read. A person can write the first
// message late: hook output, a fork's copied turns or an agent's brief may fill
// megabytes before it. Only rows with the marker are decoded.
func findHumanTurn(f io.Reader, id string) (found bool, read int64) {
	r := bufio.NewReaderSize(f, 256<<10)
	var row []byte
	var size int64
	tooLong := false
	for {
		part, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			return false, read // a row without its end is still being written
		}
		size += int64(len(part))
		if tooLong = tooLong || size > maxTranscriptRow; !tooLong {
			row = append(row, part...)
		}
		if err != nil {
			continue
		}
		read += size
		if !tooLong && bytes.Contains(row, humanTurn) && isHumanTurn(row, id) {
			return true, read
		}
		row, size, tooLong = row[:0], 0, false
	}
}

// isHumanTurn ignores message bodies. Both human fields are needed: Desktop
// also emits synthetic turns and print mode may report external.
func isHumanTurn(line []byte, id string) bool {
	var row struct {
		Type, SessionID, Entrypoint, UserType, TurnOrigin, AgentID string
		IsSidechain                                                *bool
		IsMeta                                                     bool
		Origin                                                     struct{ Kind string }
	}
	return json.Unmarshal(line, &row) == nil && row.Type == "user" &&
		row.SessionID == id && row.UserType == "external" && interactiveClients[row.Entrypoint] &&
		row.IsSidechain != nil && !*row.IsSidechain && !row.IsMeta && row.AgentID == "" &&
		row.TurnOrigin == "human" && row.Origin.Kind == "human"
}
