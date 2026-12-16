package lms

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestClientTraceCorrelatesWithProtocolRequest(t *testing.T) {
	c := driftFixture(t, Claude)
	home := os.Getenv("OPENBOX_HOME")
	dir := filepath.Join(home, "trace", "lms")
	b, _ := json.Marshal(lmstrace.Config{Enabled: true, Directory: dir})
	if err := os.WriteFile(filepath.Join(home, lmstrace.ConfigName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), testSession("session-42"), OpDrift, DriftPayload{Goal: "inspect branch", Signals: []string{"file_count"}}); err != nil {
		t.Fatal(err)
	}

	recs, skipped, err := trace.Read(filepath.Dir(dir), nil)
	if err != nil || skipped != 0 || len(recs) != 2 {
		t.Fatalf("records=%d skipped=%d err=%v", len(recs), skipped, err)
	}
	for _, r := range recs {
		if r.SessionID != "session-42" || r.RequestID == "" || r.RequestID != recs[0].RequestID {
			t.Fatalf("wrong correlation: %+v", r)
		}
	}
	if recs[1].Outcome != "ok" {
		t.Fatalf("wrong result: %+v", recs[1])
	}
}
