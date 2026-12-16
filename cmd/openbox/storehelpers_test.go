package main

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// testStore opens the local store under home as a read verb does at now,
// ingesting first, and closes it when the test ends.
func testStore(t *testing.T, home string, now time.Time) *readindex.DB {
	t.Helper()
	db, _, err := openIndex(home, now, readindex.ForceIngest)
	if err != nil {
		t.Fatalf("open the local store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
