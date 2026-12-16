package readindex

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestListSegmentsMatchesExactlyTheWriterNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "custom")
	base := filepath.Join(dir, "audit.jsonl") // a custom OPENBOX_ENFORCEMENT_FILE
	for _, name := range []string{
		"audit.jsonl", "audit-2026-11-10.jsonl", "audit-2026-11-10.1.jsonl", "audit-2026-11-10.10.jsonl", "audit-2026-11-10.2.jsonl", "audit-2026-11-09.jsonl",
		// Not segments.
		"audit-2026-11-10.01.jsonl", "audit-2026-11-10.0.jsonl", "audit-2026-13-01.jsonl", "audit-x.jsonl", "audit-2026-11-10.jsonl.gz", "enforcements-2026-11-10.jsonl",
	} {
		appendFile(t, filepath.Join(dir, name), "{}\n")
	}
	_, segs, err := listSegments(base)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(segs, func(a, b segment) int {
		if a.seq < b.seq {
			return -1
		}
		return 1
	})
	var got []string
	for _, s := range segs {
		got = append(got, s.name)
	}
	want := []string{"audit.jsonl", "audit-2026-11-09.jsonl", "audit-2026-11-10.jsonl", "audit-2026-11-10.1.jsonl", "audit-2026-11-10.2.jsonl", "audit-2026-11-10.10.jsonl"}
	if !slices.Equal(got, want) {
		t.Fatalf("segments in reading order = %v, want %v", got, want)
	}
}

func TestSegmentsBesideACustomPathAreIngested(t *testing.T) {
	f := newFixture(t)
	f.src.EnforcementPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "lane", "audit.jsonl")
	at := testNow.Add(-time.Hour)
	appendFile(t, f.src.EnforcementPath, enforcementLine(at, 0)+"\n")
	appendFile(t, filepath.Join(filepath.Dir(f.src.EnforcementPath), "audit-"+at.Format(time.DateOnly)+".jsonl"), enforcementLine(at, 1)+"\n")
	appendFile(t, filepath.Join(filepath.Dir(f.src.EnforcementPath), "audit-"+at.Format(time.DateOnly)+".1.jsonl"), enforcementLine(at, 2)+"\n")
	f.ingest(t)
	lines, err := f.db.EnforcementLinesSince(time.Time{})
	if err != nil || len(lines) != 3 {
		t.Fatalf("lines = %d, %v", len(lines), err)
	}
	for i, l := range lines {
		if want := enforcementLine(at, i); string(l) != want {
			t.Fatalf("line %d = %s, want %s (legacy first, then by day and number)", i, l, want)
		}
	}
	if _, err := os.Stat(f.src.EnforcementPath); err != nil {
		t.Fatal(err)
	}
}
