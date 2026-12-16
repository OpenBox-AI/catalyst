package trace

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func withPartBytes(t *testing.T, n int64) {
	t.Helper()
	old := partBytes
	partBytes = n
	t.Cleanup(func() { partBytes = old })
}

func TestEmitStartsNextPartWhenCurrentIsFull(t *testing.T) {
	withPartBytes(t, 200)
	dir := t.TempDir()
	day := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	w := &Writer{Dir: dir, Now: func() time.Time { return day }, Proc: "openbox"}
	for range 6 {
		w.Emit(Record{Stage: StageProcStart, Detail: map[string]any{"pad": "0123456789012345678901234567890123456789"}})
	}
	if w.dropped != 0 {
		t.Fatalf("dropped %d records", w.dropped)
	}
	base, err := os.Stat(filepath.Join(dir, "trace-2026-11-17.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	part, err := os.Stat(filepath.Join(dir, "trace-2026-11-17.p001.jsonl"))
	if err != nil {
		t.Fatalf("no second part: %v", err)
	}
	if base.Size() < 200 || part.Size() == 0 {
		t.Fatalf("base %d bytes, part %d bytes", base.Size(), part.Size())
	}
	recs, _, err := Read(dir, nil)
	if err != nil || len(recs) != 6 {
		t.Fatalf("read %d records across parts: %v", len(recs), err)
	}
}

func TestFileDateRecognisesParts(t *testing.T) {
	for name, want := range map[string]string{
		"trace-2026-11-17.jsonl":         "2026-11-17",
		"trace-2026-11-17.jsonl.gz":      "2026-11-17",
		"trace-2026-11-17.p001.jsonl":    "2026-11-17",
		"trace-2026-11-17.p042.jsonl.gz": "2026-11-17",
		"trace-2026-11-17.p1.jsonl":      "",
		"trace-2026-11-17.jsonl.gz.tmp":  "",
	} {
		got, ok := FileDate(name)
		if got != want || ok != (want != "") {
			t.Errorf("FileDate(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
}

func TestSweepPrunesEveryPartOfADayAndLeavesKeptDaysPlain(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"trace-2026-11-01.jsonl", "trace-2026-11-01.p001.jsonl",
		"trace-2026-11-16.jsonl", "trace-2026-11-16.p001.jsonl",
		"trace-2026-11-17.jsonl", "trace-2026-11-17.p001.jsonl",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := &Writer{Dir: dir, Now: func() time.Time { return time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC) }}
	if err := w.Sweep(7); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"trace-2026-11-01.jsonl": false, "trace-2026-11-01.p001.jsonl": false,
		"trace-2026-11-16.jsonl": true, "trace-2026-11-16.p001.jsonl": true,
		"trace-2026-11-16.jsonl.gz": false, "trace-2026-11-16.p001.jsonl.gz": false,
		"trace-2026-11-17.jsonl": true, "trace-2026-11-17.p001.jsonl": true,
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s present=%v, want %v", name, err == nil, want)
		}
	}
}
