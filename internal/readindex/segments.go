package readindex

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// An append-only sink configured as <dir>/<stem><ext> (the enforcement log,
// the advisories) is written as dated segments beside that path:
// <stem>-<YYYY-MM-DD><ext>, then <stem>-<YYYY-MM-DD>.1<ext>, .2 and so on (no
// leading zeros), exactly as hookflow.SegmentPath names them; any other name
// is not a segment. The undated file is a legacy segment written by older
// versions, read first.

type segment struct {
	name string
	// day is the UTC day a dated segment is written on; empty otherwise.
	day string
	// seq sorts segments in reading order: legacy files first, then dated
	// segments by day and number.
	seq string
}

// listSegments lists the segments of the sink configured at path. A missing
// directory lists none.
func listSegments(path string) (dir string, segs []segment, err error) {
	dir = filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return dir, nil, nil
	}
	if err != nil {
		return dir, nil, err
	}
	// A matching name that is not a regular file is listed so its ingest
	// fails and holds back folding, as an unreadable sink must.
	for _, e := range entries {
		name := e.Name()
		if name == base {
			segs = append(segs, segment{name: name, seq: "0"})
			continue
		}
		rest, ok := strings.CutPrefix(name, stem+"-")
		if !ok {
			continue
		}
		if rest, ok = strings.CutSuffix(rest, ext); !ok || rest == "" {
			continue
		}
		if day, n, ok := datedSegment(rest); ok {
			segs = append(segs, segment{name: name, day: day, seq: fmt.Sprintf("1%s.%09d", day, n)})
		}
	}
	return dir, segs, nil
}

// datedSegment parses "<YYYY-MM-DD>" or "<YYYY-MM-DD>.<n>" with n >= 1.
func datedSegment(rest string) (day string, n int, ok bool) {
	if len(rest) < len(time.DateOnly) {
		return "", 0, false
	}
	day, num := rest[:len(time.DateOnly)], rest[len(time.DateOnly):]
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return "", 0, false
	}
	if num == "" {
		return day, 0, true
	}
	digits, ok := strings.CutPrefix(num, ".")
	if !ok {
		return "", 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n < 1 || strconv.Itoa(n) != digits {
		return "", 0, false
	}
	return day, n, true
}

// segmentRow stores one complete line of seg found at off.
type segmentRow func(tx *sql.Tx, seg segment, off int64, line []byte) error

// ingestSegments ingests every segment of the sink at path into table, whose
// rows are keyed by (segment, offset). A segment that is gone keeps its rows:
// only its cursor goes.
func (d *DB) ingestSegments(path, prefix, table string, row segmentRow) error {
	if path == "" {
		return nil
	}
	dir, segs, err := listSegments(path)
	if err != nil {
		return fmt.Errorf("readindex: %s: %w", table, err)
	}
	known, err := d.cursorsWithPrefix(prefix)
	if err != nil {
		return err
	}
	bases, err := d.retiredBases(prefix)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	var errs []error
	for _, seg := range segs {
		source := prefix + seg.name
		lf := lineFile{
			source: source,
			path:   filepath.Join(dir, seg.name),
			base:   bases[source],
			clear: func(tx *sql.Tx, from int64) error {
				_, err := tx.Exec(`DELETE FROM `+table+` WHERE segment=? AND offset>=?`, seg.name, from)
				return err
			},
			row: func(tx *sql.Tx, off int64, line []byte) error { return row(tx, seg, off, line) },
		}
		cur, have := known[source]
		fi, err := os.Stat(lf.path) // follows a symlink, as reading does
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		present[source] = true
		if err == nil && unchanged(fi, cur, have) {
			continue
		}
		err = d.ingestFile(lf, cur, have)
		if errors.Is(err, fs.ErrNotExist) {
			delete(present, source)
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("readindex: %s %s: %w", table, seg.name, err))
		}
	}
	for s := range known {
		if !present[s] {
			if err := d.dropSource(s, nil); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
