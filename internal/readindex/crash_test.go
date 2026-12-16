package readindex

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A pass that dies between storing a row and committing its file must leave
// the store as it was before that file, so the next pass stores every line
// exactly once.
func TestIngestKilledMidFileLosesAndDuplicatesNothing(t *testing.T) {
	for _, victim := range []string{"findings", "enforcements", "trace"} {
		t.Run(victim, func(t *testing.T) {
			f := newFixture(t)
			f.src.AdvisoryPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "advisories.jsonl")
			at := testNow.Add(-time.Hour)
			day := at.Format(time.DateOnly)
			appendN(t, f.storeDir, "s1", 0, 40, at)
			var enf, tr, adv strings.Builder
			for i := range 30 {
				enf.WriteString(enforcementLine(at.Add(time.Duration(i)*time.Second), i) + "\n")
				tr.WriteString(traceLine(at.Add(time.Duration(i)*time.Second), "s1", fmt.Sprintf("hook.%d", i)) + "\n")
				adv.WriteString(advisoryLine(at.Add(time.Duration(i)*time.Second), i) + "\n")
			}
			appendFile(t, filepath.Join(filepath.Dir(f.src.EnforcementPath), "enforcements-"+day+".jsonl"), enf.String())
			appendFile(t, filepath.Join(f.src.TraceDir, "trace-"+day+".jsonl"), tr.String())
			appendFile(t, filepath.Join(filepath.Dir(f.src.AdvisoryPath), "advisories-"+day+".jsonl"), adv.String())

			// The first pass dies after the victim's tenth row.
			rows := 0
			afterRow = func(source string) {
				if strings.HasPrefix(source, victim+"/") {
					if rows++; rows == 10 {
						panic("killed")
					}
				}
			}
			t.Cleanup(func() { afterRow = nil })
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the pass was not killed")
					}
				}()
				_, _ = f.db.Ingest(f.src, testNow)
			}()
			afterRow = nil
			f.db.Close()

			// Restart.
			db, err := Open(f.home)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			f.db = db
			f.ingest(t)
			f.ingest(t)
			for table, want := range map[string]int{"findings": 40, "enforcements": 30, "trace": 30, "advisories": 30} {
				if n := count(t, db, `SELECT COUNT(*) FROM `+table); n != want {
					t.Fatalf("%s rows = %d, want %d", table, n, want)
				}
			}
			if n := count(t, db, `SELECT COUNT(*) FROM (SELECT line_sha256 FROM trace GROUP BY line_sha256 HAVING COUNT(*) > 1)`); n != 0 {
				t.Fatalf("%d trace lines stored twice", n)
			}
		})
	}
}
