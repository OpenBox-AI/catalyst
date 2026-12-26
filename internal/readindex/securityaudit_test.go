package readindex

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
)

func TestSecurityAuditMigrationAndRebuild(t *testing.T) {
	f := newFixture(t)
	f.src.AuditDir = f.storeDir
	appendN(t, f.storeDir, "session", 0, 1, testNow)
	f.ingest(t)
	mustExec(t, f.db, `DROP TABLE security_audits;UPDATE meta SET value='20' WHERE key='schema_version'`)
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f.db = db
	if backups, _ := filepath.Glob(Path(f.home) + ".bak-*"); len(backups) == 0 {
		t.Fatal("upgrade skipped backup")
	}
	if n := count(t, db, `SELECT COUNT(*) FROM findings`); n != 1 {
		t.Fatal("upgrade lost existing findings")
	}
	a := decision.Audit{At: testNow.Add(-time.Minute), DecisionID: rand.Text(), RowID: "hook-review", RuleID: "ATR-2026-00403", Action: decision.Hold, Jev: "safe"}
	quiet := decision.Audit{At: testNow, DecisionID: rand.Text(), RowID: "atr-observed", Action: decision.RecordOnly, Jev: "risk"}
	second, _ := json.Marshal(quiet)
	data, _ := json.Marshal(a)
	path := filepath.Join(f.storeDir, decision.AuditFile)
	appendFile(t, path, string(data)+"\n"+string(data)+"\n"+string(second)+"\n")
	f.ingest(t)
	f.ingest(t)
	check := func() {
		t.Helper()
		report, err := db.AuditSummary(testNow)
		if err != nil || report.TotalItems != 2 || report.Items[0] != quiet || report.Items[1] != a {
			t.Fatalf("indexed review %+v %v", report, err)
		}
	}
	check()
	mustExec(t, db, `DELETE FROM security_audits; DELETE FROM cursors WHERE source='security-audits.jsonl'`)
	f.ingest(t)
	check()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	check()
	if _, err := db.Ingest(f.src, testNow.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM security_audits`); n != 0 {
		t.Fatal("expired review retained")
	}
}

func TestSecurityAuditNotTransferred(t *testing.T) {
	f := newFixture(t)
	f.src.AuditDir = f.storeDir
	a := decision.Audit{At: testNow, DecisionID: rand.Text(), RowID: "clean", Action: decision.Allow, Jev: "safe"}
	expired := a
	expired.DecisionID = rand.Text()
	line, _ := json.Marshal(expired)
	path := filepath.Join(f.storeDir, decision.AuditFile)
	appendFile(t, path, string(line)+"\n")
	f.ingest(t)
	a.At = testNow.Add(8 * 24 * time.Hour)
	line, _ = json.Marshal(a)
	appendFile(t, path, string(line)+"\n")
	if _, err := f.db.Ingest(f.src, a.At); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM security_audits`); n != 1 {
		t.Fatal("audit never indexed")
	}
	if err := f.db.SealTransferHistory(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM security_audits`); n != 0 {
		t.Fatal("local audit included in transfer")
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(Path(f.home))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(staged, []byte(a.DecisionID)) || bytes.Contains(staged, []byte(expired.DecisionID)) {
		t.Fatal("audit ID survived in the staged SQLite file")
	}
}
