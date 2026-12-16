package readindex

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func TestTransferHistoryKeepsEvidenceAcrossDestinationJournalRollover(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	trace := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	finding := filepath.Join(f.src.FindingsDir, "test-session.jsonl")
	appendFile(t, trace, timelineLine(t, timelineTestScope, "old-action", "old evidence"))
	appendN(t, f.storeDir, "test-session", 0, 1, testNow)
	appendFile(t, f.src.EnforcementPath, enforcementLine(testNow, 1)+"\n")
	f.ingest(t)

	before, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(before.Rows) != 1 {
		t.Fatalf("source snapshot: %+v %v", before, err)
	}
	if err := CheckTransferStore(ctx, Path(f.home)); err == nil {
		t.Fatal("unsealed journal history was accepted for restore")
	}
	if err := f.db.SealTransferHistory(ctx); err != nil {
		t.Fatal(err)
	}
	if err := CheckTransferStore(ctx, Path(f.home)); err != nil {
		t.Fatalf("sealed journal history was refused: %v", err)
	}
	for _, file := range []string{trace, f.src.EnforcementPath, finding} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	appendFile(t, trace, timelineLine(t, timelineTestScope, "new-action", "new evidence"))
	appendN(t, f.storeDir, "test-session", 1, 1, testNow)
	appendFile(t, f.src.EnforcementPath, enforcementLine(testNow, 2)+"\n")
	f.ingest(t)

	if _, err := f.db.ReadSnapshot(ctx, timelineTestScope, before.Encoded); TimelineErrorCode(err) != "snapshot_expired" {
		t.Fatalf("source snapshot token should expire: %v", err)
	}
	after, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil || len(after.Rows) != 2 {
		t.Fatalf("destination snapshot: %+v %v", after, err)
	}
	found := false
	for _, row := range after.Rows {
		found = found || row.EvidenceID == before.Rows[0].EvidenceID
	}
	if !found {
		t.Fatal("evidence ID changed during rollover")
	}
	for _, file := range []string{trace, f.src.EnforcementPath, finding} {
		if err := os.Truncate(file, 0); err != nil {
			t.Fatal(err)
		}
	}
	f.ingest(t)
	for _, table := range []string{"trace", "findings", "enforcements"} {
		if got := count(t, f.db, "SELECT COUNT(*) FROM "+table); got != 1 {
			t.Fatalf("%s archive was lost or stale destination rows survived: count=%d", table, got)
		}
	}
}

func TestTransferStoreRejectsUntrustedSchema(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	path := Path(f.home)
	if err := CheckTransferStore(ctx, path); err != nil {
		t.Fatalf("supported store: %v", err)
	}
	if err := finops.CreateTransferValidationSchema(ctx, f.db.sql); err != nil {
		t.Fatal(err)
	}
	if err := CheckTransferStore(ctx, path); err != nil {
		t.Fatalf("supported store with FinOps: %v", err)
	}
	if _, err := f.db.sql.Exec(`CREATE TRIGGER unexpected AFTER UPDATE ON meta BEGIN SELECT 1; END`); err != nil {
		t.Fatal(err)
	}
	if err := CheckTransferStore(ctx, path); err == nil {
		t.Fatal("archive schema accepted an unexpected trigger")
	}
}

func TestTransferStoreAcceptsUpgradedSessionCatalog(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.sql.Exec(`ALTER TABLE sessions DROP COLUMN backup_id; UPDATE meta SET value='15' WHERE key='schema_version'`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckTransferStore(ctx, Path(home)); err == nil {
		t.Fatal("archive accepted a pre-transfer database schema")
	}
	db, err = Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := CheckTransferStore(ctx, Path(home)); err != nil {
		t.Fatalf("upgraded store: %v", err)
	}
}
