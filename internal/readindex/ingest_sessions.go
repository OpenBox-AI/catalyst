package readindex

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// ingestSessions keeps one row per usable session state file, holding its raw
// envelope. A file is re-read only when its size or mtime changed.
func (d *DB) ingestSessions(dirs map[string]string) error {
	tools := make([]string, 0, len(dirs))
	for t := range dirs {
		tools = append(tools, t)
	}
	sort.Strings(tools)
	var errs []error
	for _, tool := range tools {
		if err := d.ingestSessionDir(tool, dirs[tool]); err != nil {
			errs = append(errs, fmt.Errorf("readindex: sessions %s: %w", tool, err))
		}
	}
	return errors.Join(errs...)
}

func (d *DB) ingestSessionDir(tool, dir string) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	stored := map[string][2]int64{}
	rows, err := d.sql.Query(`SELECT file, size, mtime_ns FROM sessions WHERE tool=? AND backup_id=''`, tool)
	if err != nil {
		return err
	}
	for rows.Next() {
		var f string
		var sz, mt int64
		if err := rows.Scan(&f, &sz, &mt); err != nil {
			rows.Close()
			return err
		}
		stored[f] = [2]int64{sz, mt}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	present := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !sessionstate.IsStateFile(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // vanished between the listing and now
		}
		present[name] = true
		if s, ok := stored[name]; ok && s == [2]int64{info.Size(), info.ModTime().UnixNano()} {
			continue
		}
		b, err := devconfig.ReadRegular(filepath.Join(dir, name), sessionstate.MaxFileBytes)
		entry, ok := sessionstate.Entry{}, false
		if err == nil {
			entry, ok = sessionstate.DecodeEntry(name, b)
		}
		if !ok || entry.Scope.Provider != tool {
			delete(present, name)
			continue
		}
		if _, err := d.sql.Exec(`INSERT OR REPLACE INTO sessions(tool, file, updated_at_ns, size, mtime_ns, envelope) VALUES(?, ?, ?, ?, ?, ?)`,
			tool, name, entry.UpdatedAt.UnixNano(), info.Size(), info.ModTime().UnixNano(), b); err != nil {
			return err
		}
	}
	for f := range stored {
		if !present[f] {
			if _, err := d.sql.Exec(`DELETE FROM sessions WHERE tool=? AND file=? AND backup_id=''`, tool, f); err != nil {
				return err
			}
		}
	}
	return nil
}

// CurrentSessions combines archived history with the current authoritative
// files in dir. A validated live file shadows its exact archived identity.
func (d *DB) CurrentSessions(tool, dir string) ([]SessionRow, error) {
	var archived []SessionRow
	err := scanRows(d.sql, `SELECT file, envelope, backup_id FROM sessions WHERE tool=? AND backup_id<>'' ORDER BY updated_at_ns DESC, file`, func(r *sql.Rows) error {
		row, err := scanSessionRow(r)
		if err == nil {
			archived = append(archived, row)
		}
		return err
	}, tool)
	if err != nil || dir == "" {
		return archived, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return archived, nil
	}
	if err != nil {
		return nil, err
	}
	type stored struct {
		size, mtime, updated int64
		envelope             []byte
	}
	known := map[string]stored{}
	if err := scanRows(d.sql, `SELECT file, size, mtime_ns, updated_at_ns, envelope FROM sessions WHERE tool=? AND backup_id=''`, func(r *sql.Rows) error {
		var f string
		var s stored
		if err := r.Scan(&f, &s.size, &s.mtime, &s.updated, &s.envelope); err != nil {
			return err
		}
		known[f] = s
		return nil
	}, tool); err != nil {
		return nil, err
	}
	archives := make(map[string]SessionRow, len(archived))
	for _, row := range archived {
		archives[row.File] = row
	}
	type current struct {
		row     SessionRow
		updated int64
	}
	var rows []current
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !sessionstate.IsStateFile(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		_, clashes := archives[name]
		if s, ok := known[name]; !clashes && ok && s.size == info.Size() && s.mtime == info.ModTime().UnixNano() {
			rows = append(rows, current{SessionRow{File: name, Envelope: s.envelope}, s.updated})
			continue
		}
		raw, err := devconfig.ReadRegularNoFollow(filepath.Join(dir, name), sessionstate.MaxFileBytes)
		if err != nil {
			continue
		}
		row := SessionRow{File: name, Envelope: raw}
		entry, ok := row.Decode(tool)
		if !ok {
			continue
		}
		if clashes {
			if _, valid := constraints.StateFromEntry(entry); !valid {
				continue
			}
			delete(archives, name)
		}
		rows = append(rows, current{row, entry.UpdatedAt.UnixNano()})
	}
	for _, row := range archives {
		if entry, ok := row.Decode(tool); ok {
			rows = append(rows, current{row, entry.UpdatedAt.UnixNano()})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].updated != rows[j].updated {
			return rows[i].updated > rows[j].updated
		}
		return rows[i].row.File < rows[j].row.File
	})
	out := make([]SessionRow, len(rows))
	for i, r := range rows {
		out[i] = r.row
	}
	return out, nil
}
