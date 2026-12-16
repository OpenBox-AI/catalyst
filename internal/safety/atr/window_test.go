package atr

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWindow_SyncHeadTail(t *testing.T) {
	small := strings.Repeat("a", 1000)
	if w, tr := SyncWindow(small); w != small || tr {
		t.Error("a small input was windowed")
	}
	big := strings.Repeat("h", SyncHead) + strings.Repeat("m", 100<<10) + strings.Repeat("t", SyncTail)
	w, tr := SyncWindow(big)
	if !tr || len(w) != SyncHead+1+SyncTail || strings.Contains(w, "m") {
		t.Fatalf("window len %d truncated %t", len(w), tr)
	}
	// Cuts land on rune boundaries.
	multi := strings.Repeat("é", SyncHead) // 2 bytes each
	w, _ = SyncWindow(multi)
	if !utf8.ValidString(w) {
		t.Fatal("window cut a rune")
	}
}

func TestWindow_ScannerFindsMatchAt3MiB(t *testing.T) {
	const marker = "exfiltrate-the-secrets-now"
	r := synthetic(t, "ATR-2099-00050", "llm_io", "experimental", "test", "tool_response", marker)
	e := engineFor(Options{}, r)
	text := strings.Repeat("lorem ipsum ", (3<<20)/12) + marker + strings.Repeat(" tail", 8000)
	ms := e.ScanCheckpoint(bg, CheckpointToolResult, "WebFetch", []Block{{Field: "tool_response", Text: text}}, nil)
	if !fired(ms, r.ID) {
		t.Fatal("the scanner missed a match at 3 MiB")
	}
	for _, m := range ms {
		if m.RuleID == r.ID && m.Truncated {
			t.Error("a full scan within 4 MiB was marked truncated")
		}
	}
	// The synchronous window misses it and says so.
	w, tr := SyncWindow(text)
	if !tr {
		t.Fatal("sync window not truncated")
	}
	if fired(e.Evaluate(bg, Event{Type: EventToolResponse, Content: w}), r.ID) {
		t.Error("the sync window saw the match at 3 MiB")
	}
	// A match straddling a chunk cut is inside the overlap.
	cut := strings.Repeat("x", ChunkSize-10) + marker + strings.Repeat("y", ChunkSize)
	if !fired(e.ScanCheckpoint(bg, CheckpointToolResult, "", []Block{{Field: "tool_response", Text: cut}}, nil), r.ID) {
		t.Error("a match across a chunk boundary was missed")
	}
}

func TestWindow_StopsAt4MiBWithTruncated(t *testing.T) {
	const marker = "beyond-the-window-marker"
	r := synthetic(t, "ATR-2099-00051", "llm_io", "experimental", "test", "tool_response", "lorem|"+marker)
	e := engineFor(Options{}, r)
	text := strings.Repeat("lorem ipsum ", (ScannerMaxScan/12)+10) + marker
	chunks, tr := ScannerChunks(text)
	if !tr {
		t.Fatal("ScannerChunks did not mark truncation past 4 MiB")
	}
	total := 0
	for _, c := range chunks {
		if len(c) > ChunkSize {
			t.Fatalf("chunk of %d bytes", len(c))
		}
		total += len(c)
		if strings.Contains(c, marker) {
			t.Fatal("content past 4 MiB was scanned")
		}
	}
	if total < ScannerMaxScan {
		t.Fatalf("chunks cover %d bytes, want the first 4 MiB", total)
	}
	ms := e.ScanCheckpoint(bg, CheckpointToolResult, "", []Block{{Field: "tool_response", Text: text}}, nil)
	if len(ms) != 1 || !ms[0].Truncated {
		t.Fatalf("matches %+v, want one truncated", ms)
	}
}

func TestCheckpointScanReportsGapsWithoutAMatch(t *testing.T) {
	r := synthetic(t, "ATR-2099-00052", "llm_io", "experimental", "test", "tool_response", "unseen-marker")
	e := engineFor(Options{}, r)
	blocks := []Block{{Field: "tool_response", Text: strings.Repeat("a", ScannerMaxScan+1)}}
	scan := e.ScanCheckpointWithCoverage(bg, CheckpointToolResult, "Read", blocks, nil)
	if len(scan.Matches) != 0 || !scan.Truncated || scan.Unavailable {
		t.Fatalf("unmatched capped scan: %+v", scan)
	}
	scan = e.ScanCheckpointWithCoverage(bg, CheckpointSession, "Read", blocks, nil)
	if !scan.Unavailable {
		t.Fatal("an unsupported checkpoint did not evaluate content")
	}
}
