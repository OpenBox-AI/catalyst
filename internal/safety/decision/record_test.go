package decision

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func journalFixture() Record {
	in := Input{Lane: "catalyst", Preset: "recommended", Modes: map[string]Mode{"threat": {Mode: "enforce", Locked: true}}, Findings: []Finding{{Source: "atr", Class: "blocking", RuleID: "ATR-2026-01608", Check: "threat"}}}
	return NewRecord(in, Evaluate(in))
}

func TestJournalPrunesAndReplays(t *testing.T) {
	dir := t.TempDir()
	old := journalFixture()
	old.At = time.Now().Add(-2 * maxAge)
	if err := WriteRecord(dir, old); err != nil {
		t.Fatal(err)
	}
	r := journalFixture()
	if err := WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err := json.Unmarshal(raw, &saved); err != nil || saved.ID != r.ID || saved.Validate() != nil || saved.Action != Hold {
		t.Fatalf("saved %v: %v", saved, err)
	}
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("unsafe journal mode: %v, %v", info, err)
	}
	if err := os.WriteFile(path, bytes.Repeat(raw, maxJournal/len(raw)+2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, r.Input, r.Verdict); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() > maxJournal {
		t.Fatalf("unbounded journal: %v, %v", info, err)
	}
}

func TestRecordValidityAndLimits(t *testing.T) {
	for _, id := range []string{"proof.credential/read-private-key", "ATR-2026-01608", "secret_in_prompt"} {
		if !ValidRuleID(id) {
			t.Errorf("rejected rule %q", id)
		}
	}
	for _, id := range []string{"ATR-1", "proof.test/file path", strings.Repeat("a", 65)} {
		if ValidRuleID(id) {
			t.Errorf("accepted rule %q", id)
		}
	}
	r := journalFixture()
	r.Findings[0].Evidence = []string{"sensitive raw value"}
	if _, err := r.line(); err == nil {
		t.Error("accepted free-form evidence")
	}
	r = journalFixture()
	r.Action = Allow
	if _, err := r.line(); err == nil {
		t.Error("accepted a mismatched verdict")
	}
	r = journalFixture()
	for range 2000 {
		r.Findings = append(r.Findings, Finding{Source: "atr", Class: "observed", Check: "threat"})
	}
	b, err := r.line()
	if err != nil || len(b) >= maxLine {
		t.Fatalf("record size %d: %v", len(b), err)
	}
	var got Record
	if json.Unmarshal(b, &got) != nil || !got.Truncated || got.Validate() != nil || got.Action != Hold {
		t.Errorf("truncated verdict could not replay: %+v", got.Verdict)
	}
}

func TestJournalRecoversFromAnOverlongLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	r := journalFixture()
	if err := WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damaged := append(append(bytes.Repeat([]byte("x"), 2*maxLine+10), '\n'), kept...)
	if err := os.WriteFile(path, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(dir, journalFixture()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(got, kept) || bytes.Count(got, []byte("\n")) != 2 {
		t.Fatalf("journal did not recover: %d bytes, %v", len(got), err)
	}
}
