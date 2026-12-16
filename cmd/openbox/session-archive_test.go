package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

func TestImportedSessionBrowseAndMutationRefusal(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "restored-session")
	scope := goalScopeOf(t, "restored-session")
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "keep the accepted rule", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ref := sessionRefPrefix + scope.Key()
	now := time.Now().UTC()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	traceDir := filepath.Join(t.TempDir(), "trace")
	if err := os.Mkdir(traceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_TRACE_DIR", traceDir)
	row := (historyRow{ref: ref, invocation: "restored-action", tool: "Read", input: `{"file_path":"/repo/restorable-history-marker.go"}`, execution: "succeeded"}).record()
	row.TS = now
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(traceDir, "trace-a.jsonl"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := db.IngestTransfer(indexSources(home), now); err != nil || !ran {
		t.Fatalf("stage ingest ran=%t, err=%v", ran, err)
	}
	if count, err := db.ArchiveSessions(context.Background(), "fixture-backup"); err != nil || count != 1 {
		t.Fatalf("stage archive count=%d, err=%v", count, err)
	}
	if err := db.SealTransferHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	dir, err := constraints.SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(traceDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		command []string
		want    []string
	}{
		{[]string{"session", "show", "--session-ref", ref, "--json", "--no-ingest"}, []string{`"archived":true`, `"backup_id":"fixture-backup"`, "rework the OpenBox login page", "follow the OpenBox design system", "keep the accepted rule", `"authority":"accepted"`, scope.Checkout}},
		{[]string{"session", "list", "--json", "--all", "--no-ingest"}, []string{`"archived":true`, ref, "restored-session"}},
		{[]string{"timeline", "--json", "--session-ref", ref, "--no-ingest"}, []string{`"archived":true`, "Read"}},
		{[]string{"timeline", "--json", "--session-ref", ref, "--raw-fresh"}, []string{`"archived":true`, "restorable-history-marker"}},
	}
	for _, tt := range tests {
		a, out, errb := testApp(nil)
		if code := a.run(tt.command); code != exitOK {
			t.Fatalf("%v: exit %d: %s", tt.command, code, errb.String())
		}
		if tt.command[0] == "timeline" {
			validateJSON(t, timelineSchema(t), out.String())
		}
		for _, want := range tt.want {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("%v missing %q: %s", tt.command, want, out.String())
			}
		}
	}
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"text":"restorable-history-marker"}`)
	if code := a.run([]string{"search", "--query-stdin", "--json", "--no-ingest"}); code != exitOK ||
		!strings.Contains(out.String(), `"archived":true`) || !strings.Contains(out.String(), ref) {
		t.Fatalf("search exit %d: %s %s", code, out.String(), errb.String())
	}
	validateJSON(t, historySchema(t, "#/$defs/result"), out.String())
	for _, command := range [][]string{
		{"session", "goal", "set", "--session", "restored-session", "new goal"},
		{"session", "answer", "--session-ref", ref, "Q-1", "continue"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(command); code == exitOK || !strings.Contains(errb.String(), "archived session is read-only") {
			t.Fatalf("%v exit %d: %s", command, code, errb.String())
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("mutation touched live state: %v %v", entries, err)
	}
	live := scope
	live.AgentID = "destination-agent"
	live.Checkout = t.TempDir()
	if _, err := constraints.Update(live, func(s *constraints.State) error {
		constraints.AddConstraint(s, "destination rule", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "goal", "set", "--session", "restored-session", "new goal"}); code == exitOK ||
		!strings.Contains(errb.String(), "also names archived history") {
		t.Fatalf("native ID collision exit %d: %s", code, errb.String())
	}

}
