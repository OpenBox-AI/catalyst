package readindex

import (
	"compress/gzip"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestStoreSizeOnARealCopy measures the store against real history: set
// OPENBOX_SIZE_STORE to a copy of a developer's openbox.db (it holds
// plaintext history; the test only reads it, through VACUUM INTO). The copy
// is upgraded, its dictionaries trained and every row re-encoded, as ingest
// passes would, then vacuumed so free pages do not count. The denominator is
// the gzip of the trace journals the rows came from, rebuilt byte for byte
// from the rows (the journals themselves are deleted once ingested): one
// gzip stream per journal, as the rotated files are. It fails past
// OPENBOX_SIZE_MAX_RATIO (default 2) and prints the per-table breakdown:
//
//	OPENBOX_SIZE_STORE=/path/to/copy/openbox.db go test -count=1 -run TestStoreSizeOnARealCopy -v -timeout 30m ./internal/readindex/
func TestStoreSizeOnARealCopy(t *testing.T) {
	src := os.Getenv("OPENBOX_SIZE_STORE")
	if src == "" {
		t.Skip("set OPENBOX_SIZE_STORE to a copy of an openbox.db to measure it")
	}
	maxRatio := 2.0
	if v := os.Getenv("OPENBOX_SIZE_MAX_RATIO"); v != "" {
		var err error
		if maxRatio, err = strconv.ParseFloat(v, 64); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	dst := Path(home)
	ro, err := sql.Open("sqlite", "file:"+src+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ro.Exec(`VACUUM INTO '` + strings.ReplaceAll(dst, "'", "''") + `'`); err != nil {
		ro.Close()
		t.Fatal(err)
	}
	ro.Close()
	before := tableBytes(t, dst)

	start := time.Now()
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	upgraded := time.Since(start)
	if err := db.continueHookBackfillAll(); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := db.trainDicts(); err != nil {
		t.Fatal(err)
	}
	trained := time.Since(start)
	start = time.Now()
	passes := 0
	for {
		done, err := db.recode(time.Now().Add(recodeBudget))
		if err != nil {
			t.Fatal(err)
		}
		passes++
		if done {
			break
		}
	}
	recoded := time.Since(start)
	if _, err := db.sql.Exec(`VACUUM`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	stored, err := StoreBytes(home)
	if err != nil {
		t.Fatal(err)
	}
	after := tableBytes(t, dst)
	journals := journalGzipBytes(t, db)

	var report strings.Builder
	fmt.Fprintf(&report, "upgrade %v, dictionary training %v, re-encode %v in %d passes of %v\n", upgraded.Round(time.Millisecond), trained.Round(time.Millisecond), recoded.Round(time.Millisecond), passes, recodeBudget)
	fmt.Fprintf(&report, "trace journals gzip=%d store=%d store/gzip=%.2f (before: %d, %.2f)\n", journals, stored, float64(stored)/float64(journals), before.total, float64(before.total)/float64(journals))
	fmt.Fprintf(&report, "%-32s %14s %14s\n", "table or index", "before", "after")
	for _, name := range before.names(after) {
		fmt.Fprintf(&report, "%-32s %14d %14d\n", name, before.bytes[name], after.bytes[name])
	}
	fmt.Fprintf(&report, "%-32s %14d %14d\n", "total pages", before.total, after.total)
	t.Log("\n" + report.String())
	if out := os.Getenv("OPENBOX_SIZE_REPORT_FILE"); out != "" {
		if err := os.WriteFile(out, []byte(report.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if ratio := float64(stored) / float64(journals); ratio > maxRatio {
		t.Fatalf("the store holds its trace journals in %.2f× their gzip size, over %.2f×", ratio, maxRatio)
	}
}

// continueHookBackfillAll runs the hook index backfill to the end, as the
// ingest passes after an upgrade would.
func (d *DB) continueHookBackfillAll() error {
	for {
		done, err := d.backfillHookRecords(time.Now().Add(time.Second))
		if err != nil || done {
			return err
		}
	}
}

type pageBytes struct {
	bytes map[string]int64
	total int64
}

// names lists every table or index of p or q, largest in q first.
func (p pageBytes) names(q pageBytes) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]int64{q.bytes, p.bytes} {
		for name := range m {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	size := func(n string) int64 { return max(q.bytes[n], p.bytes[n]) }
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && size(out[j]) > size(out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// tableBytes is the pages each table and index of the database at path
// takes, from dbstat.
func tableBytes(t *testing.T, path string) pageBytes {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := pageBytes{bytes: map[string]int64{}}
	if err := scanRows(db, `SELECT name, SUM(pgsize) FROM dbstat GROUP BY name`, func(r *sql.Rows) error {
		var name string
		var n int64
		if err := r.Scan(&name, &n); err != nil {
			return err
		}
		p.bytes[name] = n
		p.total += n
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

type countingWriter struct{ n int64 }

func (c *countingWriter) Write(b []byte) (int, error) { c.n += int64(len(b)); return len(b), nil }

// journalGzipBytes rebuilds each trace journal from its rows and sums their
// gzip sizes.
func journalGzipBytes(t *testing.T, d *DB) int64 {
	t.Helper()
	var keys []string
	if err := scanRows(d.sql, `SELECT DISTINCT file_key FROM trace ORDER BY file_key`, func(r *sql.Rows) error {
		var k string
		keys = append(keys, k)
		return r.Scan(&keys[len(keys)-1])
	}); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, key := range keys {
		var blobs [][]byte
		if err := scanRows(d.sql, `SELECT line FROM trace WHERE file_key=? ORDER BY offset`, func(r *sql.Rows) error {
			var b []byte
			blobs = append(blobs, b)
			return r.Scan(&blobs[len(blobs)-1])
		}, key); err != nil {
			t.Fatal(err)
		}
		var cw countingWriter
		zw := gzip.NewWriter(&cw)
		for _, b := range blobs {
			line, err := decodeStored(context.Background(), d.sql, b)
			if err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			zw.Write(line)
			io.WriteString(zw, "\n")
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		total += cw.n
	}
	return total
}
