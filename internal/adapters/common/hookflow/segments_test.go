package hookflow

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// withSegmentSeams pins the writer's clock and size limit for one test.
func withSegmentSeams(t *testing.T, now time.Time, limit int64) {
	t.Helper()
	prevNow, prevLimit := segmentNow, segmentMaxBytes
	segmentNow = func() time.Time { return now }
	segmentMaxBytes = limit
	t.Cleanup(func() { segmentNow, segmentMaxBytes = prevNow, prevLimit })
}

func writeSized(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
}

func baseNames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

func TestSegmentPathNamesTheUTCDay(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "enforcements.jsonl")
	// 23:30 on the 19th in Saigon (UTC+7) is 16:30 UTC on the 19th; 06:00 on
	// the 20th in Saigon is 23:00 UTC on the 19th.
	saigon := time.FixedZone("ICT", 7*3600)
	for _, at := range []time.Time{
		time.Date(2026, 11, 19, 23, 30, 0, 0, saigon),
		time.Date(2026, 11, 20, 6, 0, 0, 0, saigon),
	} {
		got, err := SegmentPath(base, at)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dir, "enforcements-2026-11-19.jsonl"); got != want {
			t.Fatalf("SegmentPath(%v) = %s, want %s", at, got, want)
		}
	}
	got, _ := SegmentPath(base, time.Date(2026, 11, 20, 7, 0, 0, 0, saigon))
	if want := filepath.Join(dir, "enforcements-2026-11-20.jsonl"); got != want {
		t.Fatalf("SegmentPath at 00:00 UTC = %s, want %s", got, want)
	}
}

func TestSegmentPathRollsOverBySize(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "advisories.jsonl")
	day := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	withSegmentSeams(t, day, 100)

	at := func(want string) {
		t.Helper()
		got, err := SegmentPath(base, day)
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(got) != want {
			t.Fatalf("SegmentPath = %s, want %s", filepath.Base(got), want)
		}
	}
	at("advisories-2026-11-20.jsonl")
	writeSized(t, filepath.Join(dir, "advisories-2026-11-20.jsonl"), 99)
	at("advisories-2026-11-20.jsonl")
	writeSized(t, filepath.Join(dir, "advisories-2026-11-20.jsonl"), 100)
	at("advisories-2026-11-20.1.jsonl")
	writeSized(t, filepath.Join(dir, "advisories-2026-11-20.1.jsonl"), 150)
	at("advisories-2026-11-20.2.jsonl")
	writeSized(t, filepath.Join(dir, "advisories-2026-11-20.2.jsonl"), 10)
	at("advisories-2026-11-20.2.jsonl")

	// A new day starts at the undotted segment again, and the legacy file is
	// never the target, however small it is.
	writeSized(t, base, 1)
	next := day.Add(24 * time.Hour)
	got, _ := SegmentPath(base, next)
	if filepath.Base(got) != "advisories-2026-11-21.jsonl" {
		t.Fatalf("next day = %s", got)
	}
}

func TestSegmentPathWithoutExtension(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "enf")
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	withSegmentSeams(t, day, 10)
	got, _ := SegmentPath(base, day)
	if filepath.Base(got) != "enf-2026-11-20" {
		t.Fatalf("got %s", got)
	}
	writeSized(t, got, 10)
	got, _ = SegmentPath(base, day)
	if filepath.Base(got) != "enf-2026-11-20.1" {
		t.Fatalf("got %s", got)
	}
	if segs := baseNames(Segments(base)); fmt.Sprint(segs) != "[enf-2026-11-20]" {
		t.Fatalf("Segments = %v", segs)
	}
}

func TestSegmentsOrdersLegacyThenDayThenNumber(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "enforcements.jsonl")
	for _, name := range []string{
		"enforcements-2026-11-20.10.jsonl",
		"enforcements-2026-11-20.2.jsonl",
		"enforcements-2026-11-20.jsonl",
		"enforcements-2026-11-19.1.jsonl",
		"enforcements-2026-11-19.jsonl",
		"enforcements.jsonl",
		"enforcements-2025-12-31.jsonl",
		// Not segments of this base.
		"enforcements-2026-11-20.01.jsonl",
		"enforcements-2026-11-20.0.jsonl",
		"enforcements-2026-13-01.jsonl",
		"enforcements-2026-11-20.jsonl.tmp",
		"enforcements-old.jsonl",
		"enforcements-2026-11-20.1.json",
		"advisories-2026-11-20.jsonl",
		"other.jsonl",
	} {
		writeSized(t, filepath.Join(dir, name), 1)
	}
	if err := os.Mkdir(filepath.Join(dir, "enforcements-2026-11-21.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := Segments(base)
	want := []string{
		"enforcements.jsonl",
		"enforcements-2025-12-31.jsonl",
		"enforcements-2026-11-19.jsonl",
		"enforcements-2026-11-19.1.jsonl",
		"enforcements-2026-11-20.jsonl",
		"enforcements-2026-11-20.2.jsonl",
		"enforcements-2026-11-20.10.jsonl",
	}
	if fmt.Sprint(baseNames(got)) != fmt.Sprint(want) {
		t.Fatalf("Segments = %v\nwant       %v", baseNames(got), want)
	}
	for _, p := range got {
		if filepath.Dir(p) != dir {
			t.Fatalf("segment %s is not beside %s", p, base)
		}
	}
}

func TestSegmentsOfAMissingDirectoryIsEmpty(t *testing.T) {
	if got := Segments(filepath.Join(t.TempDir(), "absent", "enforcements.jsonl")); len(got) != 0 {
		t.Fatalf("Segments = %v", got)
	}
}

func TestReadSegmentsConcatenatesInOrder(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "advisories.jsonl")
	if err := os.WriteFile(base, []byte("legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "advisories-2026-11-20.1.jsonl"), []byte("c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "advisories-2026-11-20.jsonl"), []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSegments(base)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "legacy\nb\nc\n" {
		t.Fatalf("ReadSegments = %q", got)
	}
	if got, err := ReadSegments(filepath.Join(dir, "none.jsonl")); err != nil || len(got) != 0 {
		t.Fatalf("ReadSegments(none) = %q, %v", got, err)
	}
}

func TestAppendSegmentCreatesTheDirectoryAndLeavesLegacyAlone(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "nested", "advisories.jsonl")
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 1<<20)
	if err := AppendSegment(base, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("the undated path was written: %v", err)
	}
	seg := filepath.Join(dir, "nested", "advisories-2026-11-20.jsonl")
	raw, err := os.ReadFile(seg)
	if err != nil || string(raw) != "{\"a\":1}\n" {
		t.Fatalf("segment = %q, %v", raw, err)
	}
	fi, err := os.Stat(seg)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("segment mode = %v", fi.Mode().Perm())
	}
}

// Concurrent appenders never lose or duplicate a line across a rollover.
func TestAppendSegmentConcurrentGoroutinesAcrossRollover(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "enforcements.jsonl")
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 4096)
	const writers, each = 20, 50
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if err := AppendSegment(base, fmt.Appendf(nil, `{"w":%d,"i":%d}`, w, i)); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	assertEveryLineOnce(t, base, writers, each)
}

// assertEveryLineOnce reads every segment of base and checks each writer's
// lines arrive exactly once, whole, and that the size limit was crossed.
func assertEveryLineOnce(t *testing.T, base string, writers, each int) {
	t.Helper()
	segs := Segments(base)
	if len(segs) < 3 {
		t.Fatalf("expected the appenders to roll over at least twice, segments = %v", baseNames(segs))
	}
	seen := map[string]int{}
	for _, s := range segs {
		f, err := os.Open(s)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			seen[sc.Text()]++
		}
		f.Close()
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != writers*each {
		t.Fatalf("distinct lines = %d, want %d", len(seen), writers*each)
	}
	for w := range writers {
		for i := range each {
			line := fmt.Sprintf(`{"w":%d,"i":%d}`, w, i)
			if seen[line] != 1 {
				t.Fatalf("line %s seen %d times", line, seen[line])
			}
		}
	}
}

const segmentHelperEnv = "OPENBOX_SEGMENT_APPEND_HELPER"

// TestSegmentAppendHelperProcess is the child half of the subprocess test: it
// appends its writer's lines and exits.
func TestSegmentAppendHelperProcess(t *testing.T) {
	spec := os.Getenv(segmentHelperEnv)
	if spec == "" {
		t.Skip("subprocess helper")
	}
	var base string
	var w, each int
	var limit int64
	if _, err := fmt.Sscanf(spec, "%d %d %d", &w, &each, &limit); err != nil {
		t.Fatal(err)
	}
	base = os.Getenv(devconfig.EnvEnforcementFile)
	segmentMaxBytes = limit
	segmentNow = func() time.Time { return time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC) }
	for i := range each {
		if err := AppendSegment(base, fmt.Appendf(nil, `{"w":%d,"i":%d}`, w, i)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAppendSegmentConcurrentProcessesAcrossRollover(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns subprocesses")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	base := filepath.Join(t.TempDir(), "enforcements.jsonl")
	const procs, each, limit = 4, 200, 2048
	var wg sync.WaitGroup
	outs := make([][]byte, procs)
	errs := make([]error, procs)
	for p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(exe, "-test.run=^TestSegmentAppendHelperProcess$", "-test.count=1")
			cmd.Env = append(os.Environ(),
				segmentHelperEnv+"="+strconv.Itoa(p)+" "+strconv.Itoa(each)+" "+strconv.Itoa(limit),
				devconfig.EnvEnforcementFile+"="+base)
			outs[p], errs[p] = cmd.CombinedOutput()
		}()
	}
	wg.Wait()
	for p := range procs {
		if errs[p] != nil {
			t.Fatalf("writer %d: %v\n%s", p, errs[p], outs[p])
		}
	}
	assertEveryLineOnce(t, base, procs, each)
}

// With OPENBOX_ENFORCEMENT_FILE set, the enforcement log's segments sit beside
// that path under its stem, and the path itself is never written.
func TestRecordEnforcementSegmentsBesideTheConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lane-audit.log.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, path)
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 200)
	dec := EvaluationDecision(client.Evaluation{Verdict: client.VerdictBlock, PolicyID: "p-1"})
	for range 4 {
		RecordEnforcement(discard(), "s1", "Bash", dec, ApplyResult{Decision: "deny", Emitted: true})
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the configured path itself was written: %v", err)
	}
	segs := baseNames(Segments(path))
	if len(segs) < 2 || segs[0] != "lane-audit.log-2026-11-20.jsonl" || segs[1] != "lane-audit.log-2026-11-20.1.jsonl" {
		t.Fatalf("segments = %v", segs)
	}
	raw, err := ReadSegments(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(raw, []byte("\n")); n != 4 {
		t.Fatalf("lines = %d, want 4:\n%s", n, raw)
	}
}

func TestAdvisoryRecordWritesADatedSegment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "advisories.jsonl")
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 1<<20)
	a := &Advisory{Path: path}
	a.Record(client.DevEvent{EventID: "e1"}, client.Evaluation{Verdict: client.VerdictBlock})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the undated path was written: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "advisories-2026-11-20.jsonl"))
	if err != nil || !bytes.Contains(raw, []byte(`"event_id":"e1"`)) {
		t.Fatalf("segment = %q, %v", raw, err)
	}
}
