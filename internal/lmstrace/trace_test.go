package lmstrace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTraceOptInRedactionAndDetailBound(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	dir := filepath.Join(home, "trace", "lms")
	r := trace.Record{SessionID: "s", Stage: "lms.request", Summary: `goal="rotate token=VerySecretPassword123"`,
		Detail: map[string]any{"prompt": "password=VerySecretPassword123"}}
	Emit(r)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("disabled tracing created a journal")
	}
	b, _ := json.Marshal(Config{Enabled: true, Directory: dir})
	if err := os.WriteFile(filepath.Join(home, ConfigName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	Emit(r)
	recs, skipped, err := trace.Read(filepath.Dir(dir), nil)
	if err != nil || skipped != 0 || len(recs) != 1 {
		t.Fatalf("records=%d skipped=%d err=%v", len(recs), skipped, err)
	}
	b, _ = json.Marshal(recs)
	if strings.Contains(string(b), "VerySecretPassword123") || !strings.Contains(string(b), "REDACTED") {
		t.Fatalf("redaction failed: %s", b)
	}
	large := SafeDetail(map[string]any{"prompt": strings.Repeat("語", MaxDetailBytes)})
	if large["truncated"] != true || large["sha256"] == "" || len(large["head"].(string)) > 16<<10 {
		t.Fatalf("invalid truncation marker: %v", large["bytes"])
	}
	for _, name := range mustGlob(t, dir) {
		fi, _ := os.Stat(name)
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode=%v", fi.Mode())
		}
	}
}

func mustGlob(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "trace-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// testRetain is the product default window the rotation test pins.
const testRetain = 7 * 24 * time.Hour

func TestJournalRotationRetentionAndConcurrentLines(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := 0; i < MaxFiles; i++ {
		name := filepath.Join(dir, fmt.Sprintf("trace-%020d-%06d.jsonl", now.Add(time.Duration(i-MaxFiles)*time.Second).UnixNano(), 1))
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.Truncate(MaxFileBytes); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	if err := appendRecord(dir, []byte("{\"stage\":\"lms.new\"}\n"), now, testRetain); err != nil {
		t.Fatal(err)
	}
	files := mustGlob(t, dir)
	if len(files) != MaxFiles {
		t.Fatalf("rotation retained %d files", len(files))
	}
	for _, name := range files {
		old := now.Add(-8 * 24 * time.Hour)
		_ = os.Chtimes(name, old, old)
	}
	if err := appendRecord(dir, []byte("{\"stage\":\"lms.current\"}\n"), now.Add(time.Second), testRetain); err != nil {
		t.Fatal(err)
	}
	if len(mustGlob(t, dir)) != 1 {
		t.Fatal("old files survived retention")
	}
	// Eight writers contend for the journal lock. appendRecord gives up on a
	// lock wait past its bound by design (tracing never stalls a model call),
	// and under a loaded -race run a writer can legitimately hit that bound.
	// A writer that does retries the same line, so the assertion stays the
	// concurrency one: every line lands exactly once and none is torn.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				for {
					err := appendRecord(dir, []byte("{\"stage\":\"lms.concurrent\"}\n"), time.Now().Add(2*time.Second), testRetain)
					if err == nil {
						break
					}
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	recs, skipped, err := trace.Read(dir, nil)
	if err != nil || skipped != 0 || len(recs) != 41 {
		t.Fatalf("concurrent records=%d skipped=%d err=%v", len(recs), skipped, err)
	}
}

func TestJournalRetentionFollowsConfiguredWindow(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		retain time.Duration
		kept   bool
	}{{7 * 24 * time.Hour, false}, {30 * 24 * time.Hour, true}} {
		dir := t.TempDir()
		started := now.Add(-10 * 24 * time.Hour)
		old := filepath.Join(dir, fmt.Sprintf("trace-%020d-%06d.jsonl", started.UnixNano(), 1))
		if err := os.WriteFile(old, []byte("{\"stage\":\"lms.old\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(old, started, started); err != nil {
			t.Fatal(err)
		}
		if err := appendRecord(dir, []byte("{\"stage\":\"lms.new\"}\n"), now, tc.retain); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(old)
		if kept := err == nil; kept != tc.kept {
			t.Errorf("%v window: a 10-day-old journal file kept=%v, want %v", tc.retain, kept, tc.kept)
		}
	}
}
