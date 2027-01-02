package finops

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Opening an existing store takes no write lock, so a FinOps read is not
// queued behind the read index holding a write transaction.
func TestOpeningAnExistingStoreTakesNoWriteLock(t *testing.T) {
	s, _ := enabledStore(t)
	if err := os.MkdirAll(filepath.Dir(s.storePath), 0700); err != nil {
		t.Fatal(err)
	}
	// The store as the read index creates it: incremental auto-vacuum, WAL.
	writer, err := sql.Open("sqlite", storeURI(t, s.storePath)+"_pragma=busy_timeout(5000)&_pragma=auto_vacuum(INCREMENTAL)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.SetMaxOpenConns(1)
	if _, err := writer.Exec(`CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	tx, err := writer.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO meta VALUES('held','1')`); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	db, err := s.openDB(false)
	if err != nil {
		t.Fatalf("open while another writer holds the lock: %v (after %v)", err, time.Since(start))
	}
	defer db.Close()
	if took := time.Since(start); took > time.Second {
		t.Fatalf("open waited %v for the writer", took)
	}
}
