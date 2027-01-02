package readindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// An archived row uses a distinct key in the existing catalog. Its original
// filename and envelope still establish its exact identity. A verified live
// mirror can take precedence without deleting the archived record.
const archivedSessionPrefix = "archive:"

func upgradeArchivedSessions(tx *sql.Tx) error {
	var hasColumn bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name='backup_id')`).Scan(&hasColumn); err != nil {
		return wrap(err)
	}
	if hasColumn {
		return nil
	}
	_, err := tx.Exec(`ALTER TABLE sessions ADD COLUMN backup_id TEXT NOT NULL DEFAULT ''`)
	return wrap(err)
}

// ValidateTransferSessionFiles verifies the private source copies before the
// normal mirroring pass, which otherwise skips unreadable state. The owner
// defines which files are session states and which are local sidecars.
func ValidateTransferSessionFiles(ctx context.Context, dirs map[string]string) error {
	for _, tool := range provider.Supported() {
		dir := dirs[tool]
		if dir == "" {
			continue
		}
		files, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("readindex: staged %s sessions: %w", tool, err)
		}
		for _, file := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := file.Name()
			if !sessionstate.IsStateFile(name) {
				continue
			}
			raw, err := devconfig.ReadRegularNoFollow(filepath.Join(dir, name), sessionstate.MaxFileBytes)
			if err != nil {
				return fmt.Errorf("readindex: cannot read staged %s session envelope: %w", tool, err)
			}
			entry, ok := sessionstate.DecodeEntry(name, raw)
			if !ok || entry.Scope.Provider != tool || entry.UpdatedAt.IsZero() {
				return fmt.Errorf("readindex: invalid staged %s session envelope", tool)
			}
			if _, valid := constraints.StateFromEntry(entry); !valid {
				return fmt.Errorf("readindex: invalid staged %s session state", tool)
			}
		}
	}
	return ctx.Err()
}

// ArchiveSessions converts the session catalog on a private staged store.
// It never writes authoritative live state files or restores pending decisions.
func (d *DB) ArchiveSessions(ctx context.Context, backupID string) (int, error) {
	if !validArchiveBackupID(backupID) {
		return 0, errors.New("readindex: invalid session backup identity")
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if _, err := validateSessionCatalog(ctx, tx, true); err != nil {
		return 0, err
	}
	// The independently verified live state with the identical exact scope
	// supplies the current snapshot. Keep existing provenance when the
	// catalog already holds precisely the same envelope.
	if _, err := tx.ExecContext(ctx, `INSERT INTO sessions(tool, file, updated_at_ns, size, mtime_ns, envelope, backup_id)
		SELECT tool, ?1 || file, updated_at_ns, size, mtime_ns, envelope, ?2 FROM sessions WHERE backup_id=''
		ON CONFLICT(tool, file) DO UPDATE SET updated_at_ns=excluded.updated_at_ns, size=excluded.size,
			mtime_ns=excluded.mtime_ns, envelope=excluded.envelope, backup_id=excluded.backup_id
		WHERE sessions.envelope <> excluded.envelope`, archivedSessionPrefix, backupID); err != nil {
		return 0, wrap(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE backup_id=''`); err != nil {
		return 0, wrap(err)
	}
	count, err := validateSessionCatalog(ctx, tx, false)
	if err != nil {
		return 0, err
	}
	return count, wrap(tx.Commit())
}

type sessionCatalogReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ValidateArchivedSessions validates a staged restore's complete catalog.
func (d *DB) ValidateArchivedSessions(ctx context.Context) (int, error) {
	return validateSessionCatalog(ctx, d.sql, false)
}

func validateSessionCatalog(ctx context.Context, db sessionCatalogReader, liveOK bool) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT tool, file, updated_at_ns, envelope, backup_id FROM sessions`)
	if err != nil {
		return 0, wrap(err)
	}
	defer rows.Close()
	supported := provider.Supported()
	var count int
	for rows.Next() {
		var tool, key, backupID string
		var updated int64
		var raw []byte
		if err := rows.Scan(&tool, &key, &updated, &raw, &backupID); err != nil {
			return 0, wrap(err)
		}
		file, archived := strings.CutPrefix(key, archivedSessionPrefix)
		if archived != (backupID != "") || (archived && !validArchiveBackupID(backupID)) || (!archived && !liveOK) {
			return 0, errors.New("readindex: inconsistent archived session catalog")
		}
		entry, ok := sessionstate.DecodeArchivedEntry(file, raw)
		if !ok || !slices.Contains(supported, tool) || entry.Scope.Provider != tool || entry.UpdatedAt.UnixNano() != updated {
			return 0, errors.New("readindex: invalid archived session envelope")
		}
		if _, ok := constraints.StateFromEntry(entry); !ok {
			return 0, errors.New("readindex: invalid archived session state")
		}
		count++
	}
	return count, wrap(rows.Err())
}

func validArchiveBackupID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

// ArchivedSessionsBefore previews how many restored session envelopes the
// next retention pass will expire under the caller's UTC window.
func (d *DB) ArchivedSessionsBefore(ctx context.Context, start time.Time) (int, error) {
	var count int
	err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE backup_id<>'' AND updated_at_ns < ?`, start.UnixNano()).Scan(&count)
	return count, wrap(err)
}

// OpenArchiveCatalog opens a current existing store without migration or
// ingest. The live raw diagnostic and mutation error path can consult it
// without taking ownership of ordinary index maintenance.
func OpenArchiveCatalog(ctx context.Context, home string) (*DB, error) {
	return openReadOnly(ctx, home, "archive catalog", 200)
}

// openReadOnly opens the existing store under home on a read-only,
// query-only connection: no migration, no ingest and no write of any kind.
// A store at another schema version is refused, never upgraded. what names
// the reader in its errors; busyMS bounds the wait on a busy store.
func openReadOnly(ctx context.Context, home, what string, busyMS int) (*DB, error) {
	path := Path(home)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("readindex: " + what + " is not a regular file")
	}
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		return nil, err
	}
	src, err := sql.Open("sqlite", uri+"mode=ro&_pragma=busy_timeout("+strconv.Itoa(busyMS)+")&_pragma=query_only(ON)")
	if err != nil {
		return nil, err
	}
	// One connection: a trace walk decodes a row's bodies with a query of
	// its own after the batch's result set closes (EachTrace).
	src.SetMaxOpenConns(1)
	var version string
	err = src.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&version)
	if err != nil || version != strconv.Itoa(schemaVersion) {
		src.Close()
		return nil, errors.New("readindex: " + what + " schema is unavailable")
	}
	db := &DB{sql: src, dir: filepath.Dir(path), path: path}
	db.loadReadiness()
	return db, nil
}

// SessionArchive finds import provenance for an exact session reference.
// The provider is used to verify whether an independent live file exists.
func (d *DB) SessionArchive(ctx context.Context, ref string) (tool, id string, err error) {
	if !timelineSessionRef.MatchString(ref) {
		return "", "", nil
	}
	err = d.sql.QueryRowContext(ctx, `SELECT tool, backup_id FROM sessions WHERE file=? AND backup_id<>''`,
		archivedSessionPrefix+strings.TrimPrefix(ref, "sref1_")+".json").Scan(&tool, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return tool, id, wrap(err)
}

// Decode reads a session envelope under its original identity. Historical
// paths are data, and this method opens no paths.
func (s SessionRow) Decode(tool string) (sessionstate.Entry, bool) {
	var entry sessionstate.Entry
	var ok bool
	if s.BackupID == "" {
		entry, ok = sessionstate.DecodeEntry(s.File, s.Envelope)
	} else {
		entry, ok = sessionstate.DecodeArchivedEntry(s.File, s.Envelope)
	}
	return entry, ok && entry.Scope.Provider == tool
}

func scanSessionRow(r *sql.Rows) (SessionRow, error) {
	var s SessionRow
	if err := r.Scan(&s.File, &s.Envelope, &s.BackupID); err != nil {
		return SessionRow{}, err
	}
	if s.BackupID != "" {
		file, ok := strings.CutPrefix(s.File, archivedSessionPrefix)
		if !ok {
			return SessionRow{}, errors.New("readindex: invalid archived session key")
		}
		s.File = file
	}
	return s, nil
}
