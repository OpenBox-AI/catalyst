package readindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// BackupStore writes a standalone point-in-time copy of the existing store
// to a new staged file. The source is never opened through the migration or
// ingest path, and SQLite's online backup preserves implicit row IDs.
func BackupStore(ctx context.Context, home, output string) (resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	path := Path(home)
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() {
		return timelineError("index_unavailable", err)
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() < 100 {
		return timelineError("index_unavailable", err)
	}
	sealed, err := sealvfs.FileURI(path)
	if err != nil {
		return timelineError("index_unavailable", err)
	}
	src, err := sql.Open("sqlite", sealed+"mode=ro&_pragma=busy_timeout(200)&_pragma=query_only(ON)")
	if err != nil {
		return timelineError("index_unavailable", err)
	}
	defer src.Close()
	conn, err := src.Conn(ctx)
	if err != nil {
		return timelineError("index_unavailable", err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return timelineError("index_unavailable", err)
	}
	defer tx.Rollback()
	// Establish the snapshot before the first backup step. An external
	// writer can commit while pages are copied without restarting the copy.
	var schemaVersion int
	if err := tx.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&schemaVersion); err != nil {
		return timelineError("index_unavailable", err)
	}

	sidecars := []string{output + "-journal", output + "-wal", output + "-shm"}
	for _, sidecar := range sidecars {
		if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("staged backup sidecar already exists or is inaccessible")
		}
	}
	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			_ = os.Remove(output)
			for _, sidecar := range sidecars {
				_ = os.Remove(sidecar)
			}
		}
	}()
	if err := f.Close(); err != nil {
		return err
	}
	uri := devconfig.SQLiteFileURI(output) + "?mode=rw"
	if err := conn.Raw(func(raw any) error {
		backupper, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite driver does not support online backup")
		}
		backup, err := backupper.NewBackup(uri + "&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)")
		if err != nil {
			return err
		}
		copyErr := copyStorePages(ctx, backup)
		return errors.Join(copyErr, backup.Finish())
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// SQLite can transfer the WAL-format header from the source. Put the
	// staged copy in rollback mode so it opens without WAL or SHM files.
	if err := standaloneBackup(ctx, uri); err != nil {
		return err
	}
	for _, sidecar := range sidecars {
		if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("staged backup sidecar was not removed")
		}
	}
	return nil
}

func copyStorePages(ctx context.Context, backup *sqlite.Backup) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := backup.Step(128)
		if err != nil {
			var sqliteErr *sqlite.Error
			if !errors.As(err, &sqliteErr) {
				return err
			}
			switch sqliteErr.Code() & 0xff {
			case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(20 * time.Millisecond):
					continue
				}
			default:
				return err
			}
		}
		if !more {
			return ctx.Err()
		}
	}
}

func standaloneBackup(ctx context.Context, uri string) error {
	db, err := sql.Open("sqlite", uri+"&_pragma=busy_timeout(200)&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	var mode string
	err = db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode)
	closeErr := db.Close()
	if err == nil && mode != "delete" {
		err = errors.New("staged backup is not in standalone journal mode")
	}
	return errors.Join(err, closeErr)
}
