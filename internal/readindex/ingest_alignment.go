package readindex

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

const alignmentPrefix = "alignment/"

func (d *DB) ingestAlignment(dir string, now time.Time, window time.Duration) error {
	if dir == "" {
		return nil
	}
	names, err := intervention.ListFiles(dir, now, window)
	if err != nil {
		return fmt.Errorf("readindex: alignment: %w", err)
	}
	known, err := d.cursorsWithPrefix(alignmentPrefix)
	if err != nil {
		return err
	}
	bases, err := d.retiredBases(alignmentPrefix)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		source := alignmentPrefix + name
		cur, have := known[source]
		delete(known, source)
		lf := lineFile{
			source: source,
			path:   filepath.Join(dir, name),
			base:   bases[source],
			clear:  clearAlignment(name),
			row: func(tx *sql.Tx, off int64, line []byte) error {
				e, ok := intervention.DecodeLine(line)
				if !ok || intervention.FileName(e.At) != name {
					return nil
				}
				// Persist only the typed metadata. Unknown JSON fields from
				// a malformed or locally edited shard are never indexed.
				safe, err := json.Marshal(e)
				if err != nil {
					return err
				}
				_, err = tx.Exec(`INSERT OR IGNORE INTO alignment(file,offset,ts_ns,line) VALUES(?,?,?,?)`, name, off, tsKey(e.At), encodeLine(safe))
				return err
			},
		}
		if fi, err := os.Lstat(lf.path); err == nil {
			if !fi.Mode().IsRegular() {
				// Not read, but what was stored from it stays.
				if err := d.dropSource(source, nil); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			if unchanged(fi, cur, have) {
				continue
			}
			// These files never rotate in place or get compressed. A new
			// inode or a non-growing rewrite needs to replace old rows.
			have = have && cur.inode == inodeOf(fi) && fi.Size() > cur.size
		}
		if err := d.ingestFile(lf, cur, have); errors.Is(err, fs.ErrNotExist) {
			if err := d.dropSource(source, nil); err != nil {
				errs = append(errs, err)
			}
		} else if err != nil {
			errs = append(errs, fmt.Errorf("readindex: alignment %s: %w", name, err))
		}
	}
	// A shard swept or out of the listing window keeps its rows: retention
	// removes them by day.
	for source := range known {
		if err := d.dropSource(source, nil); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func clearAlignment(name string) func(*sql.Tx, int64) error {
	return func(tx *sql.Tx, from int64) error {
		_, err := tx.Exec(`DELETE FROM alignment WHERE file=? AND offset>=?`, name, from)
		return err
	}
}

// Alignment returns the same bounded and deduplicated history as the file
// reader under the same window. An earlier copy of an ID can suppress a
// redelivery inside since.
func (d *DB) Alignment(since, now time.Time, window time.Duration) ([]intervention.Entry, error) {
	if !d.alignmentReady.Load() {
		return nil, errors.New("readindex: alignment files have not been indexed")
	}
	var entries []intervention.Entry
	err := scanRows(d.sql, `SELECT line FROM alignment WHERE ts_ns >= ? AND ts_ns <= ? ORDER BY file, offset`, func(r *sql.Rows) error {
		var blob []byte
		if err := r.Scan(&blob); err != nil {
			return err
		}
		if e, ok := intervention.DecodeLine(storedLine(blob)); ok {
			entries = append(entries, e)
		}
		return nil
	}, tsKey(intervention.WindowStart(now, window)), tsKey(now))
	return intervention.InWindow(entries, since, now, window), err
}
