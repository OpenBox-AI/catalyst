package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

// lockWait bounds how long a writer waits for a findings file lock.
const lockWait = 2 * time.Second

// FindingsFile is findings/<sessionRef>.jsonl.
func FindingsFile(dir, sessionRef string) string {
	return filepath.Join(FindingsDir(dir), sessionRef+".jsonl")
}

func lockPath(file string) string { return file + ".lock" }

// Append writes one record to findings/<sessionRef>.jsonl (0600) under the
// file's lock. sessionRef must be canonical and equal the record's.
func Append(dir, sessionRef string, rec Record) error {
	return AppendAll(dir, sessionRef, []Record{rec})
}

// AppendAll writes records under one lock, keeping one record per (rule,
// fingerprint) per request: a repeat within the batch is dropped. A record
// out of shape (or of another session) is skipped and named in the returned
// error; the valid records of the same batch are still written.
func AppendAll(dir, sessionRef string, recs []Record) error {
	_, err := appendRecords(dir, sessionRef, recs, false)
	return err
}

// AppendUnique is AppendAll that also drops a record whose dedupe_key the
// session's file already holds (or an earlier record of the batch does), so
// two writers that see the same finding, the hook and the transport lane,
// record it once on the device.
func AppendUnique(dir, sessionRef string, recs []Record) error {
	_, err := AppendUniqueCount(dir, sessionRef, recs)
	return err
}

// AppendUniqueCount also returns the number of records appended.
func AppendUniqueCount(dir, sessionRef string, recs []Record) (int, error) {
	return appendRecords(dir, sessionRef, recs, true)
}

// encodedRecord is one record line and its dedupe key.
type encodedRecord struct {
	key  string
	line []byte
}

func appendRecords(dir, sessionRef string, recs []Record, unique bool) (int, error) {
	if !ValidSessionRef(sessionRef) {
		return 0, fmt.Errorf("store: session_ref %q is not canonical", sessionRef)
	}
	var lines []encodedRecord
	var rejected []error
	seen := map[string]bool{}
	for _, rec := range recs {
		if rec.SessionRef != sessionRef {
			rejected = append(rejected, fmt.Errorf("store: record session_ref %q in the file of %q", rec.SessionRef, sessionRef))
			continue
		}
		if err := rec.Validate(); err != nil {
			rejected = append(rejected, err)
			continue
		}
		key := rec.RequestID + "|" + fmt.Sprint(rec.Safety["rule_id"]) + "|" + fmt.Sprint(rec.Safety["fingerprint"])
		if seen[key] {
			continue
		}
		seen[key] = true
		line, err := json.Marshal(rec)
		if err != nil {
			return 0, fmt.Errorf("store: encode record: %w", err)
		}
		lines = append(lines, encodedRecord{key: rec.DedupeKey, line: append(line, '\n')})
	}
	if len(lines) == 0 {
		return 0, errors.Join(rejected...)
	}
	n, err := appendLines(dir, sessionRef, lines, unique)
	if err != nil {
		return n, err
	}
	return n, errors.Join(rejected...)
}

// appendLines appends encoded record lines to the session's findings file
// under its lock; unique drops a line whose dedupe key the file or an
// earlier line already holds.
func appendLines(dir, sessionRef string, lines []encodedRecord, unique bool) (int, error) {
	if err := ensureDir(dir); err != nil {
		return 0, err
	}
	if err := ensureDir(FindingsDir(dir)); err != nil {
		return 0, err
	}
	file := FindingsFile(dir, sessionRef)
	unlock, err := lockFile(lockPath(file), lockWait)
	if err != nil {
		return 0, err
	}
	defer unlock()
	var existing []byte
	if unique {
		existing, err = os.ReadFile(file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("store: read %s: %w", file, err)
		}
	}
	var buf bytes.Buffer
	n := 0
	keys := map[string]bool{}
	for _, l := range lines {
		if unique {
			if keys[l.key] || bytes.Contains(existing, []byte(`"dedupe_key":"`+l.key+`"`)) {
				continue
			}
			keys[l.key] = true
		}
		buf.Write(l.line)
		n++
	}
	if buf.Len() == 0 {
		return 0, nil
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 0, fmt.Errorf("store: open %s: %w", file, err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return 0, fmt.Errorf("store: append %s: %w", file, err)
	}
	return n, f.Close()
}

// lockFile takes an exclusive lock, waiting up to wait.
func lockFile(path string, wait time.Duration) (func(), error) {
	l := flock.New(path, flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !ok {
		return nil, fmt.Errorf("store: lock %s: %v", path, firstErr(err, "timed out"))
	}
	return func() { _ = l.Unlock() }, nil
}

func firstErr(err error, fallback string) string {
	if err != nil {
		return err.Error()
	}
	return fallback
}
