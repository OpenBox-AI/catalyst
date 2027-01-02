package readindex

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

func TestAlignmentInterventionsIndex(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	src := Sources{AlignmentDir: intervention.Dir(home), RetentionDays: 7}
	window := 7 * 24 * time.Hour
	seed := intervention.Entry{
		ID: "block-1", SessionID: "session-1", Provider: "codex", Cause: "drift",
		Outcome: intervention.Blocked, Policy: "block", At: now.Add(-time.Minute),
		ActionKey: strings.Repeat("a", 64), GoalRevision: 1,
	}
	expired := seed
	expired.ID, expired.At = "expired", intervention.WindowStart(now, window).Add(-time.Nanosecond)
	for _, e := range []intervention.Entry{seed, expired, seed} {
		if err := intervention.Append(home, e); err != nil {
			t.Fatal(err)
		}
	}
	db, ready, err := Refresh(home, src, now)
	if err != nil || !ready {
		t.Fatalf("refresh: ready=%t, err=%v", ready, err)
	}
	defer db.Close()
	compare := func(now time.Time, want int) {
		t.Helper()
		indexed, err := db.Alignment(since, now, window)
		if err != nil {
			t.Fatal(err)
		}
		fallback, err := intervention.Read(home, since, now, window)
		if err != nil || len(indexed) != want || !slices.Equal(indexed, fallback) {
			t.Fatalf("indexed=%+v, fallback=%+v, err=%v", indexed, fallback, err)
		}
	}
	compare(now, 1)
	reply := seed
	reply.ID, reply.Outcome, reply.Form, reply.At = "resolved-1", intervention.Resolved, "once", now
	if err := intervention.Append(home, reply); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Ingest(src, now); err != nil {
		t.Fatal(err)
	}
	compare(now, 2)
	// An externally damaged shard can retain its first line. Re-index the
	// replacement and keep only normalized typed fields in the database.
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	shard := filepath.Join(src.AlignmentDir, intervention.FileName(now))
	withUnknown := strings.TrimSuffix(string(raw), "}") + `,"prompt":"not metadata"}`
	if err := os.WriteFile(shard+".new", []byte(string(raw)+"\n{malformed}\n"+withUnknown+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(shard+".new", shard); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Ingest(src, now); err != nil {
		t.Fatal(err)
	}
	compare(now, 1)
	if n := count(t, db, `SELECT COUNT(*) FROM alignment WHERE instr(line, 'not metadata') != 0`); n != 0 {
		t.Fatal("indexed an unknown field from a shard")
	}

	badSrc := Sources{AlignmentDir: shard}
	if _, err := db.Ingest(badSrc, now); err == nil {
		t.Fatal("read an alignment directory from a regular file")
	}
	if _, err := db.Alignment(since, now, window); err == nil {
		t.Fatal("served stale alignment rows after a source error")
	}

	later := now.Add(window + time.Hour)
	if err := intervention.Sweep(home, later, window); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Ingest(src, later); err != nil {
		t.Fatal(err)
	}
	compare(later, 0)
	if got := count(t, db, "SELECT COUNT(*) FROM alignment"); got != 0 {
		t.Fatalf("index retained %d expired intervention rows", got)
	}
}

func TestAlignmentInterventionsMigration(t *testing.T) {
	home := t.TempDir()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `DROP TABLE alignment`)
	mustExec(t, db, `ALTER TABLE rollup_rules DROP COLUMN useful_block`)
	mustExec(t, db, `INSERT INTO rollup_rules(utc_day,kind,rule,blocked,allowed_once,allowed_always,false_alarm,real_attack,category,last_ts_ns)
		VALUES('2026-11-11','safety','r',1,0,0,0,0,'',1)`)
	mustExec(t, db, `UPDATE meta SET value='3' WHERE key='schema_version'`)
	mustExec(t, db, `INSERT INTO meta(key,value) VALUES('ingested_once','1')`)
	mustExec(t, db, `INSERT INTO findings(file,offset,ts_ns,session_ref,finding_id,origin,outcome,line) VALUES('a.jsonl',0,1,'a','f','','blocked',x'7b7d')`)
	mustExec(t, db, `INSERT INTO cursors(source,inode,size,mtime_ns,offset,head_hash) VALUES('findings/a.jsonl',1,1,1,1,'head')`)
	db.Close()

	// A store from before the alignment table has no upgrade: its raw rows
	// are the only copy (their journals are deleted), so it is refused and
	// left as it is rather than rebuilt from files that are gone.
	if db, err := Open(home); err == nil {
		db.Close()
		t.Fatal("a store without an upgrade path was opened")
	}
	if baks, _ := filepath.Glob(Path(home) + ".bak-*"); len(baks) != 0 {
		t.Fatalf("a refused store was backed up: %v", baks)
	}
	raw, err := sql.Open("sqlite", storeURI(t, Path(home))+"mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	db = &DB{sql: raw}
	if count(t, db, "SELECT COUNT(*) FROM findings") != 1 || count(t, db, "SELECT COUNT(*) FROM cursors") != 1 || count(t, db, "SELECT COUNT(*) FROM rollup_rules") != 1 {
		t.Fatal("the refused store lost rows")
	}
}

func TestAlignmentInterventionsDamagedShardParity(t *testing.T) {
	home := t.TempDir()
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	src := Sources{AlignmentDir: intervention.Dir(home), RetentionDays: 7}
	window := 7 * 24 * time.Hour
	seed := intervention.Entry{ID: "original", SessionID: "session", Provider: "codex", Cause: "drift", Outcome: intervention.Blocked, At: now}
	shard := filepath.Join(src.AlignmentDir, intervention.FileName(now))
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	compare := func(want int) {
		t.Helper()
		if _, err := db.Ingest(src, now); err != nil {
			t.Fatal(err)
		}
		indexed, err := db.Alignment(time.Time{}, now, window)
		if err != nil {
			t.Fatal(err)
		}
		fallback, err := intervention.Read(home, time.Time{}, now, window)
		if err != nil || len(indexed) != want || !slices.Equal(indexed, fallback) {
			t.Errorf("indexed=%+v, fallback=%+v, err=%v", indexed, fallback, err)
		}
	}
	t.Run("same inode partial line", func(t *testing.T) {
		if err := intervention.Append(home, seed); err != nil {
			t.Fatal(err)
		}
		compare(1)
		if err := os.WriteFile(shard, []byte("{torn"), 0o600); err != nil {
			t.Fatal(err)
		}
		compare(0)
	})
	t.Run("empty replacement inode", func(t *testing.T) {
		if err := intervention.Append(home, seed); err != nil {
			t.Fatal(err)
		}
		compare(1)
		if err := os.WriteFile(shard+".new", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(shard+".new", shard); err != nil {
			t.Fatal(err)
		}
		compare(0)
	})
	t.Run("maximum payload length", func(t *testing.T) {
		raw, err := json.Marshal(seed)
		if err != nil {
			t.Fatal(err)
		}
		line := string(raw) + strings.Repeat(" ", 2048-len(raw)) + "\n"
		if err := os.WriteFile(shard, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		compare(1)
	})
}
