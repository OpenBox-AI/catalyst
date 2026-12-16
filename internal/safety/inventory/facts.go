package inventory

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// FactsFile is the transport lane's drift facts in the safety directory: one
// line per MCP tool definition that was seen, changed or removed.
const FactsFile = "drift-facts.jsonl"

// maxFactsRead bounds one merge's read of one facts file; the lane rotates
// the file at 8 MiB.
const maxFactsRead = 16 << 20

// fact is one drift-facts line (schema v1). Only the fields the inventory
// keeps are decoded.
type fact struct {
	V           int               `json:"v"`
	TS          time.Time         `json:"ts"`
	Kind        string            `json:"kind"`
	Provider    string            `json:"provider"`
	ProjectRoot string            `json:"project_root"`
	Server      string            `json:"server"`
	Tool        string            `json:"tool"`
	Digest      string            `json:"digest"`
	Fields      map[string]string `json:"fields"`
	Def         json.RawMessage   `json:"def"`
}

// MergeFacts reads the facts written since the last merge and applies them:
// a tool seen for the first time is trusted, a trusted tool whose digest
// differs is drifted, a removed tool is marked removed (logged, never held).
// Built-in tools (no server) and facts of hookless sessions are skipped.
// It reports whether anything was read.
func (inv *Inventory) MergeFacts(dir string, now time.Time) (bool, error) {
	cur := filepath.Join(dir, FactsFile)
	head, err := firstLineDigest(cur)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	read := false
	offset := inv.Facts.Offset
	if inv.Facts.Head != head {
		// The file was rotated (or replaced) since the last merge: finish the
		// rotated copy when it is the file the cursor was in, then read the
		// new one from its start.
		if inv.Facts.Head != "" {
			if oldHead, err := firstLineDigest(cur + ".1"); err == nil && oldHead == inv.Facts.Head {
				n, err := inv.mergeFrom(cur+".1", inv.Facts.Offset, now)
				if err != nil {
					return false, err
				}
				read = read || n > 0
			}
		}
		offset = 0
	}
	if head == "" {
		inv.Facts = Cursor{}
		return read, nil
	}
	n, err := inv.mergeFrom(cur, offset, now)
	if err != nil {
		return false, err
	}
	inv.Facts = Cursor{Head: head, Offset: offset + n}
	return read || n > 0, nil
}

// mergeFrom applies the whole lines of path from offset and returns the
// number of bytes consumed.
func (inv *Inventory) mergeFrom(path string, offset int64, now time.Time) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("inventory: facts: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("inventory: facts: %w", err)
	}
	if offset > info.Size() {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, fmt.Errorf("inventory: facts: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFactsRead))
	if err != nil {
		return 0, fmt.Errorf("inventory: facts: %w", err)
	}
	end := bytes.LastIndexByte(raw, '\n')
	if end < 0 {
		return 0, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(raw[:end+1]))
	sc.Buffer(nil, maxFactsRead)
	for sc.Scan() {
		var ft fact
		if json.Unmarshal(sc.Bytes(), &ft) != nil || ft.V != 1 {
			continue
		}
		inv.apply(ft, now)
	}
	return int64(end + 1), nil
}

func (inv *Inventory) apply(ft fact, now time.Time) {
	if ft.Server == "" || ft.Tool == "" || ft.Digest == "" || (ft.Provider != "claude-code" && ft.Provider != "codex") {
		return
	}
	s := inv.server(ft.Provider, ft.ProjectRoot, ft.Server)
	t := s.Tools[ft.Tool]
	switch ft.Kind {
	case "seen", "changed":
		if t == nil {
			s.Tools[ft.Tool] = &Tool{Trust: trustFirst(ft.Digest, now), Fields: ft.Fields, TrustedFields: ft.Fields,
				Def: ft.Def, TrustedDef: ft.Def}
			return
		}
		t.see(ft.Digest)
		t.Fields, t.Def, t.RemovedAt = ft.Fields, ft.Def, nil
	case "removed":
		if t == nil {
			return
		}
		at := ft.TS
		if at.IsZero() {
			at = now
		}
		at = at.UTC()
		t.State, t.RemovedAt = StateRemoved, &at
	}
}

// firstLineDigest is the digest of a file's first whole line, "" when it has
// none yet.
func firstLineDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(io.LimitReader(f, maxFactsRead))
	line, err := r.ReadBytes('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return "", nil // no whole line yet
		}
		return "", fmt.Errorf("inventory: facts: %w", err)
	}
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:]), nil
}
