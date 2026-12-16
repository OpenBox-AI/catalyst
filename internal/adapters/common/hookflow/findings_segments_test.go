package hookflow

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

func devEvent(id string) client.DevEvent { return client.DevEvent{EventID: id} }

func evalWith(verdict, policyID string) client.Evaluation {
	return client.Evaluation{Verdict: client.Verdict(verdict), PolicyID: policyID}
}

// A cursor written before segments existed is a bare offset into the undated
// file: the surface resumes there and then reads on into the dated segments.
func TestSurfaceFindingsResumesALegacyCursorIntoSegments(t *testing.T) {
	adv, cur := findingsEnv(t, true)
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 1<<20)
	seedAdvisories(t, adv, AdvisoryRecord{Verdict: "BLOCK", PolicyID: "old"})
	fi, _ := os.Stat(adv)
	if err := os.WriteFile(cur, []byte(strconv.FormatInt(fi.Size(), 10)), 0o600); err != nil {
		t.Fatal(err)
	}
	(&Advisory{Path: adv}).Record(devEvent("e1"), evalWith("CONSTRAIN", "new"))

	var out bytes.Buffer
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	got := out.String()
	if !strings.Contains(got, "1 finding(s)") || !strings.Contains(got, "policy new") || strings.Contains(got, "policy old") {
		t.Fatalf("surface = %q, want only the segment's finding", got)
	}
	c := readCursor(cur, filepath.Base(adv))
	seg := filepath.Join(filepath.Dir(adv), "advisories-2026-11-20.jsonl")
	sfi, _ := os.Stat(seg)
	if c.Segment != filepath.Base(seg) || c.Offset != sfi.Size() {
		t.Fatalf("cursor = %+v, want %s at %d", c, filepath.Base(seg), sfi.Size())
	}

	out.Reset()
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if out.Len() != 0 {
		t.Fatalf("a consumed finding surfaced again: %q", out.String())
	}
}

// Findings spread across a size rollover all surface once, in one summary.
func TestSurfaceFindingsReadsAcrossARollover(t *testing.T) {
	adv, _ := findingsEnv(t, true)
	withSegmentSeams(t, time.Date(2026, 11, 20, 1, 0, 0, 0, time.UTC), 64)
	a := &Advisory{Path: adv}
	for i := range 3 {
		a.Record(devEvent("e"+strconv.Itoa(i)), evalWith("BLOCK", "p"+strconv.Itoa(i)))
	}
	if n := len(Segments(adv)); n != 3 {
		t.Fatalf("segments = %d, want 3", n)
	}
	var out bytes.Buffer
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if !strings.Contains(out.String(), "3 finding(s)") {
		t.Fatalf("surface = %q", out.String())
	}
	out.Reset()
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if out.Len() != 0 {
		t.Fatalf("second surface = %q", out.String())
	}
}

// The ingester deletes a closed segment: a cursor naming it resumes at the
// next segment instead of starting over.
func TestSurfaceFindingsSkipsADeletedSegment(t *testing.T) {
	adv, cur := findingsEnv(t, true)
	dir := filepath.Dir(adv)
	day1 := time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)
	withSegmentSeams(t, day1, 1<<20)
	a := &Advisory{Path: adv}
	a.Record(devEvent("e1"), evalWith("BLOCK", "first"))
	var out bytes.Buffer
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if !strings.Contains(out.String(), "policy first") {
		t.Fatalf("first surface = %q", out.String())
	}

	segmentNow = func() time.Time { return day1.Add(24 * time.Hour) }
	a.Record(devEvent("e2"), evalWith("BLOCK", "second"))
	if err := os.Remove(filepath.Join(dir, "advisories-2026-11-19.jsonl")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if got := out.String(); !strings.Contains(got, "1 finding(s)") || !strings.Contains(got, "policy second") {
		t.Fatalf("after deletion surface = %q", got)
	}
	if c := readCursor(cur, filepath.Base(adv)); c.Segment != "advisories-2026-11-20.jsonl" {
		t.Fatalf("cursor = %+v", c)
	}
}

// A segment whose last line is still being written holds the cursor: the
// next segment is not read until that line completes.
func TestSurfaceFindingsWaitsOnAPartialLine(t *testing.T) {
	adv, cur := findingsEnv(t, true)
	dir := filepath.Dir(adv)
	first := filepath.Join(dir, "advisories-2026-11-20.jsonl")
	seedAdvisories(t, first, AdvisoryRecord{Verdict: "BLOCK", PolicyID: "a"})
	f, err := os.OpenFile(first, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"verdict":"BLO`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	seedAdvisories(t, filepath.Join(dir, "advisories-2026-11-20.1.jsonl"), AdvisoryRecord{Verdict: "BLOCK", PolicyID: "b"})

	var out bytes.Buffer
	SurfaceFindings("test-provider", "PostToolUse", &out, nopLogger())
	if got := out.String(); !strings.Contains(got, "1 finding(s)") || !strings.Contains(got, "policy a") {
		t.Fatalf("surface = %q", got)
	}
	if c := readCursor(cur, filepath.Base(adv)); c.Segment != filepath.Base(first) {
		t.Fatalf("cursor left the partial segment: %+v", c)
	}
}
