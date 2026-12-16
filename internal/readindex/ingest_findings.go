package readindex

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

const findingsPrefix = "findings/"

// ingestFindings indexes every findings/<session_ref>.jsonl. Lines are
// validated exactly as store.ReadAll validates them. A vanished file keeps its
// rows (they age out through the rollups); only its cursor goes.
func (d *DB) ingestFindings(dir string, sealed map[string]bool) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		entries = nil
	} else if err != nil {
		return fmt.Errorf("readindex: findings: %w", err)
	}
	known, err := d.cursorsWithPrefix(findingsPrefix)
	if err != nil {
		return err
	}
	bases, err := d.retiredBases(findingsPrefix)
	if err != nil {
		return err
	}
	present := map[string]bool{}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		ref := strings.TrimSuffix(name, ".jsonl")
		if !store.ValidSessionRef(ref) {
			continue
		}
		source := findingsPrefix + name
		present[source] = true
		cur, have := known[source]
		if e.Type().IsRegular() {
			fi, err := e.Info()
			if err != nil {
				continue // vanished since the listing
			}
			if unchanged(fi, cur, have) {
				continue
			}
		}
		lf := lineFile{
			source: source,
			path:   filepath.Join(dir, name),
			base:   bases[source],
			clear: func(tx *sql.Tx, from int64) error {
				_, err := tx.Exec(`DELETE FROM findings WHERE file=? AND offset>=?`, name, from)
				return err
			},
			row: func(tx *sql.Tx, off int64, line []byte) error {
				line = bytes.TrimSuffix(line, []byte("\r"))
				if len(line) > store.MaxLine {
					return nil // store.ReadAll fails on such a line instead
				}
				rec, ok := store.ParseLine(line, ref)
				if !ok || sealed[dayKey(rec.TS)] {
					return nil
				}
				id, _ := rec.Safety["finding_id"].(string)
				outcome, _ := rec.Safety["outcome"].(string)
				category, _ := rec.Safety["category"].(string)
				_, err := tx.Exec(`INSERT OR IGNORE INTO findings(file, offset, ts_ns, session_ref, finding_id, origin, outcome, line, category) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					name, off, rec.TS.UnixNano(), ref, id, rec.Origin, outcome, encodeLine(line), category)
				return err
			},
		}
		if err := d.ingestFile(lf, cur, have); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("readindex: findings %s: %w", name, err))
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

// findingCategoryColumn is the findings table's category column.
const findingCategoryColumn = `category TEXT NOT NULL DEFAULT ''`

// addFindingCategory gives a findings table from before the category column
// the column, filled from each row's line as the ingest fills it. A line
// that no longer parses keeps no category; no reader returns it either.
func addFindingCategory(tx *sql.Tx) error {
	var has int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('findings') WHERE name='category'`).Scan(&has); err != nil || has > 0 {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE findings ADD COLUMN ` + findingCategoryColumn); err != nil {
		return err
	}
	type row struct {
		rowid int64
		ref   string
		blob  []byte
	}
	var rows []row
	if err := scanRows(tx, `SELECT rowid, session_ref, line FROM findings`, func(r *sql.Rows) error {
		var x row
		if err := r.Scan(&x.rowid, &x.ref, &x.blob); err != nil {
			return err
		}
		rows = append(rows, x)
		return nil
	}); err != nil {
		return err
	}
	update, err := tx.Prepare(`UPDATE findings SET category=? WHERE rowid=?`)
	if err != nil {
		return err
	}
	defer update.Close()
	for _, x := range rows {
		rec, ok := store.ParseLine(storedLine(x.blob), x.ref)
		if !ok {
			continue
		}
		if category, _ := rec.Safety["category"].(string); category != "" {
			if _, err := update.Exec(category, x.rowid); err != nil {
				return err
			}
		}
	}
	return nil
}
