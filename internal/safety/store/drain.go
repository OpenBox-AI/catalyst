package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gofrs/flock"
)

// Drain limits.
const (
	// maxDrainBytes caps what one drain reads from a findings file.
	maxDrainBytes = 4 << 20
	// maxEmitted bounds the device-wide emitted set; the oldest keys go first.
	maxEmitted = 10000
)

// emittedFile is the device-wide set of dedupe keys already emitted.
func emittedFile(dir string) string { return filepath.Join(FindingsDir(dir), "emitted.json") }

func cursorPath(file string) string { return file + ".cursor" }

// Drain emits the records appended to findings/<sessionRef>.jsonl since the
// last drain, each dedupe_key once on the device whichever process drains it.
// It never waits on the session's lock: when another process holds it, Drain
// reads nothing and reports skipped. A record emit rejects stops the drain
// there, and the next drain starts with it. One drain reads at most 4 MiB.
func Drain(dir, sessionRef string, emit func(Record) error) (n int, skipped bool, err error) {
	return drain(dir, sessionRef, "", emit)
}

// DrainHook hands an enrolled hook the records it produced and those of the
// hookless producers (OriginScanner, OriginProxy) in its session's file. Its
// independent cursor and emitted set let a changed enrollment share a device
// safely: each enrollment emits each dedupe key once.
func DrainHook(dir, sessionRef, origin string, emit func(Record) error) (int, bool, error) {
	if !hex64.MatchString(origin) {
		return 0, false, fmt.Errorf("store: invalid hook origin")
	}
	return drain(dir, sessionRef, origin, emit)
}

func drain(dir, sessionRef, origin string, emit func(Record) error) (n int, skipped bool, err error) {
	if !ValidSessionRef(sessionRef) {
		return 0, false, fmt.Errorf("store: session_ref %q is not canonical", sessionRef)
	}
	file := FindingsFile(dir, sessionRef)
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	l := flock.New(lockPath(file), flock.SetPermissions(0o600))
	ok, err := l.TryLock()
	if err != nil {
		return 0, false, fmt.Errorf("store: lock %s: %w", file, err)
	}
	if !ok {
		return 0, true, nil
	}
	defer func() { _ = l.Unlock() }()

	statePath, cursor := emittedFile(dir), cursorPath(file)
	if origin != "" {
		statePath += "." + origin
		cursor += "." + origin
	}
	unlockEmitted, err := lockFile(statePath+".lock", lockWait)
	if err != nil {
		return 0, false, err
	}
	defer unlockEmitted()
	emitted, err := loadEmitted(statePath)
	if err != nil {
		return 0, false, err
	}

	offset := readCursor(cursor)
	f, err := os.Open(file)
	if err != nil {
		return 0, false, fmt.Errorf("store: open %s: %w", file, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() < offset {
		offset = 0 // the file was replaced or truncated
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, false, fmt.Errorf("store: seek %s: %w", file, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDrainBytes))
	if err != nil {
		return 0, false, fmt.Errorf("store: read %s: %w", file, err)
	}
	consumed := int64(0)
	changed := false
	var emitErr error
	for {
		nl := bytes.IndexByte(data[consumed:], '\n')
		if nl < 0 {
			break // a partial last line waits for its writer
		}
		line := data[consumed : consumed+int64(nl)]
		rec, valid := parseLine(line, sessionRef)
		if valid && drainsTo(rec.Origin, origin) && !emitted.has(rec.DedupeKey) {
			if emitErr = emit(rec); emitErr != nil {
				break
			}
			emitted.add(rec.DedupeKey)
			changed = true
			n++
		}
		consumed += int64(nl) + 1
	}
	if changed {
		if err := emitted.save(statePath); err != nil {
			return n, false, err
		}
	}
	if consumed > 0 {
		if err := writeCursor(cursor, offset+consumed); err != nil {
			return n, false, err
		}
	}
	return n, false, emitErr
}

func readCursor(path string) int64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func writeCursor(path string, v int64) error {
	return writeAtomic(path, []byte(strconv.FormatInt(v, 10)+"\n"))
}

// writeAtomic replaces path through a temporary file and a rename (0600).
func writeAtomic(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("store: write %s: %w", path, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("store: chmod %s: %w", path, err)
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("store: write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: close %s: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("store: rename %s: %w", path, err)
	}
	return nil
}

// emittedSet is an insertion-ordered set of dedupe keys.
type emittedSet struct {
	Keys  []string `json:"keys"`
	index map[string]bool
}

func loadEmitted(path string) (*emittedSet, error) {
	s := &emittedSet{index: map[string]bool{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read emitted set: %w", err)
	}
	if err := json.Unmarshal(raw, s); err != nil {
		// A corrupt set is rebuilt empty: at worst a finding is emitted twice,
		// which the server dedupes on finding_id.
		s.Keys = nil
	}
	for _, k := range s.Keys {
		s.index[k] = true
	}
	return s, nil
}

func (s *emittedSet) has(k string) bool { return s.index[k] }

func (s *emittedSet) add(k string) {
	s.Keys = append(s.Keys, k)
	s.index[k] = true
	if over := len(s.Keys) - maxEmitted; over > 0 {
		for _, old := range s.Keys[:over] {
			delete(s.index, old)
		}
		s.Keys = append([]string(nil), s.Keys[over:]...)
	}
}

func (s *emittedSet) save(path string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("store: encode emitted set: %w", err)
	}
	return writeAtomic(path, b)
}
