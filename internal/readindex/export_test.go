package readindex

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExportDatabaseWALAndConcurrentWrite(t *testing.T) {
	f := newFixture(t)
	if _, err := f.db.sql.Exec(`PRAGMA wal_autocheckpoint=0; CREATE TABLE export_fixture (message TEXT); PRAGMA wal_checkpoint(TRUNCATE); INSERT INTO export_fixture(rowid,message) VALUES(19,'committed in WAL')`); err != nil {
		t.Fatal(err)
	}
	if stat, err := os.Stat(f.db.path + "-wal"); err != nil || stat.Size() == 0 {
		t.Fatalf("fixture did not write WAL: %v", err)
	}
	tx, err := f.db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO export_fixture(rowid,message) VALUES(71,'uncommitted')`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "openbox copy #1.db")
	if err := BackupStore(context.Background(), f.home, dst); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(dst) {
		t.Fatalf("export companion files = %v (err %v)", files, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var source int
	const schemaStatement = `SELECT group_concat(sql,char(10)) FROM (SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type, name)`
	var sourceSchema, sourceMode string
	if err := f.db.sql.QueryRow(schemaStatement).Scan(&sourceSchema); err != nil {
		t.Fatal(err)
	}
	if err := f.db.sql.QueryRow(`PRAGMA journal_mode`).Scan(&sourceMode); err != nil || sourceMode != "wal" {
		t.Fatalf("source journal mode %q err=%v", sourceMode, err)
	}
	if err := f.db.sql.QueryRow(`SELECT COUNT(*) FROM export_fixture`).Scan(&source); err != nil || source != 2 {
		t.Fatalf("source count %d err=%v", source, err)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.db.path, f.db.path+".disconnected"); err != nil {
		t.Fatal(err)
	}
	copyDB, err := sql.Open("sqlite", dst)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var integrity, mode, message, copiedSchema string
	if err := copyDB.QueryRow(schemaStatement).Scan(&copiedSchema); err != nil || sourceSchema != copiedSchema {
		t.Fatalf("copy schema differs from source: %v", err)
	}
	var rowid, count int
	if err := copyDB.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity %q err=%v", integrity, err)
	}
	if err := copyDB.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("standalone mode %q err=%v", mode, err)
	}
	if err := copyDB.QueryRow(`SELECT rowid,message,count(*) FROM export_fixture`).Scan(&rowid, &message, &count); err != nil || rowid != 19 || message != "committed in WAL" || count != 1 {
		t.Fatalf("snapshot rowid=%d message=%q count=%d err=%v", rowid, message, count, err)
	}
}

func TestExportDatabaseMissingAndCanceled(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.db")
	if err := BackupStore(context.Background(), dir, dst); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatalf("missing store err=%v", err)
	}
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := BackupStore(ctx, f.home, dst); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup err=%v", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failure left a destination: %v", err)
	}
}

func TestExportDatabaseBusySourceLeavesNoStage(t *testing.T) {
	home := t.TempDir()
	path := Path(home)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `CREATE TABLE export_fixture(message TEXT); BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	defer c.ExecContext(context.Background(), "ROLLBACK")
	dest := filepath.Join(t.TempDir(), "out.db")
	if err := BackupStore(ctx, home, dest); TimelineErrorCode(err) != "index_unavailable" {
		t.Fatalf("exclusive lock error = %v", err)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("busy backup left a destination: %v", err)
	}
}
