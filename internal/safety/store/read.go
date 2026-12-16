package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxLine bounds one record line when reading.
const maxLine = 64 << 10

// ReadAll returns every well-formed record at or after since from every
// findings file, oldest first. A malformed line, or a record whose session_ref
// differs from its file's name, is skipped: a forged file is accepted only for
// its own session.
func ReadAll(dir string, since time.Time) ([]Record, error) {
	entries, err := os.ReadDir(FindingsDir(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: read findings: %w", err)
	}
	var out []Record
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		ref := strings.TrimSuffix(name, ".jsonl")
		if !ValidSessionRef(ref) {
			continue
		}
		recs, err := readFile(filepath.Join(FindingsDir(dir), name), ref, since)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS.Before(out[j].TS) })
	return out, nil
}

func readFile(path, ref string, since time.Time) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4096), maxLine)
	for sc.Scan() {
		rec, ok := parseLine(sc.Bytes(), ref)
		if ok && !rec.TS.Before(since) {
			out = append(out, rec)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("store: read %s: %w", path, err)
	}
	return out, nil
}

// ParseLine is the validation ReadAll applies to each line of the findings
// file named sessionRef: the record decodes, validates, and names that file.
func ParseLine(line []byte, sessionRef string) (Record, bool) { return parseLine(line, sessionRef) }

// MaxLine is the longest record line ReadAll accepts.
const MaxLine = maxLine

// parseLine decodes and validates one record of the file named ref.
func parseLine(line []byte, ref string) (Record, bool) {
	var rec Record
	if err := json.Unmarshal(line, &rec); err != nil {
		return Record{}, false
	}
	if rec.SessionRef != ref || rec.Validate() != nil {
		return Record{}, false
	}
	return rec, true
}
