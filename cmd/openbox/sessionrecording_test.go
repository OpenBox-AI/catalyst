package main

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type modelCaptureCount int

func (n *modelCaptureCount) Emit(context.Context, gateway.Captured) { (*n)++ }

func TestSessionListHidesConfirmedSuggestions(t *testing.T) {
	template, err := os.ReadFile("../../internal/adapters/codex/next_message_prompt.txt")
	if err != nil {
		t.Fatal(err)
	}
	prompt := strings.TrimSpace(string(template))
	isolateHome(t)
	dir := t.TempDir()
	// The checkout is an identity only; random temporary paths may be redacted.
	const checkout = "/project"
	t.Setenv("OPENBOX_TRACE_DIR", dir)
	var inputs []trace.Record
	hook := func(id, event, source, rollout, text string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"session_id": id, "cwd": checkout, "hook_event_name": event,
			"source": source, "transcript_path": rollout, "prompt": text})
		if err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, trace.Record{Provider: "codex", SessionID: id, Stage: trace.StageHookIn,
			EventType: event, Detail: map[string]any{"stdin": string(raw)}})
	}
	for _, id := range []string{"pending", "extracted", "unqueued", "startup", "saved-fork", "ordinary", "mixed", "no-trace", "manual"} {
		scope := constraints.Scope{Provider: "codex", AgentID: "agent", SessionID: id, Checkout: checkout}
		text := prompt
		if id == "ordinary" {
			text = "Help with login."
		}
		if id == "unqueued" {
			_, err = constraints.Update(scope, func(s *constraints.State) error { s.DesktopTurn = "turn"; return nil })
		} else {
			var rev int
			rev, err = constraints.QueueIntent(scope, "turn", text, text, constraints.IntentSourcePrompt, false)
			if id == "extracted" && !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Predict the next message"}) {
				t.Fatal("fixture extraction failed")
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		if id == "manual" {
			if _, err := constraints.Update(scope, func(s *constraints.State) error { constraints.SetGoal(s, "My task"); return nil }); err != nil {
				t.Fatal(err)
			}
		}
		if id == "no-trace" {
			continue
		}
		source, rollout := "fork", ""
		if id == "startup" {
			source = "startup"
		}
		if id == "saved-fork" {
			rollout = "/project/rollout.jsonl"
		}
		hook(id, "SessionStart", source, rollout, "")
		hook(id, "UserPromptSubmit", "", rollout, text)
		if id == "mixed" {
			hook(id, "UserPromptSubmit", "", rollout, "My own follow-up")
		}
		hook(id, "SessionEnd", "", rollout, "")
	}
	writeTraceDay(t, dir, time.Now(), inputs)
	// The first list ingests into a fresh store; the second reads it warm.
	for read := range 2 {
		a, out, errb := testApp(map[string]string{"OPENBOX_TRACE_DIR": dir})
		if code := a.run([]string{"session", "list", "--json", "--all"}); code != exitOK {
			t.Fatalf("session list: %s", errb)
		}
		var result struct {
			Sessions []sessionListEntry
			Page     pageInfo
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, entry := range result.Sessions {
			got = append(got, entry.SessionID)
		}
		slices.Sort(got)
		want := []string{"manual", "mixed", "no-trace", "ordinary", "saved-fork", "startup"}
		if !slices.Equal(got, want) || result.Page.Total != len(want) {
			t.Fatalf("read %d: sessions %v, page total %d, want %v", read, got, result.Page.Total, want)
		}
	}

	// The old suggestion filter only changed presentation. Workspace must
	// retain all nine records without constructing rows from recording pins.
	store, err := sessionstate.StoreFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PinRecording("excluded", sessionstate.ExcludeSession); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(map[string]string{"OPENBOX_TRACE_DIR": dir})
	if code := a.run([]string{"session", "list", "--json", "--all", "--workspace-view", "all"}); code != exitOK {
		t.Fatal(errb)
	}
	var result struct{ Sessions []sessionListEntry }
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, entry := range result.Sessions {
		ids = append(ids, entry.SessionID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"extracted", "manual", "mixed", "no-trace", "ordinary", "pending", "saved-fork", "startup", "unqueued"}) {
		t.Fatalf("retained sessions = %v", ids)
	}
}

func TestCodexHomeModelRecording(t *testing.T) {
	isolateHomeOnly(t)
	dir := t.TempDir()
	defer trace.SetDefault(&trace.Writer{Dir: dir})()
	st, err := sessionstate.StoreFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	hidden := codexRecord.Attrs["conversation.id"]
	if _, err := st.PinRecording(hidden, sessionstate.ExcludeSession); err != nil {
		t.Fatal(err)
	}
	delivered := &deliveredEvents{}
	router := newTelemetryRouter(routedEmitters(delivered, provider.Codex, provider.ClaudeCode))
	if err := router.Emit(context.Background(), codexRecord); err != nil {
		t.Fatal(err)
	}
	const forkID = "suggestion-fork"
	fork := codexRecord
	fork.Attrs = maps.Clone(codexRecord.Attrs)
	fork.Attrs["conversation.id"] = forkID
	if _, err := st.PinRecording(forkID, sessionstate.ForkRecording(json.RawMessage(`{"Cwd":"/project"}`))); err != nil {
		t.Fatal(err)
	}
	if err := router.Emit(context.Background(), fork); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ResolveForkRecording(forkID, sessionstate.SuggestionSession); err != nil {
		t.Fatal(err)
	}
	if err := router.Emit(context.Background(), fork); err != nil {
		t.Fatal(err)
	}
	if n := len(delivered.asMaps(t)); n != 0 {
		t.Fatalf("telemetry delivered %d events for the excluded session", n)
	}
	if err := router.Emit(context.Background(), ccRecord); err != nil {
		t.Fatal(err)
	}
	if n := len(delivered.asMaps(t)); n != 2 {
		t.Fatalf("expected the other provider's model-call pair, got %d", n)
	}
	project := codexRecord
	project.Attrs = maps.Clone(codexRecord.Attrs)
	project.Attrs["conversation.id"] = "project-session"
	if err := router.Emit(context.Background(), project); err != nil {
		t.Fatal(err)
	}
	if n := len(delivered.asMaps(t)); n != 4 {
		t.Fatalf("expected the project session's model-call pair, got %d total events", n)
	}
	var captures modelCaptureCount
	em := sessionRecordingEmitter{&captures}
	for _, id := range []string{hidden, forkID, "project-session"} {
		url := "https://api.openai.com/v1/responses"
		headers := map[string]string{sessionkey.CarrierHeader(sessionkey.Codex): id, "Originator": "codex"}
		em.Emit(context.Background(), gateway.Captured{HTTPURL: url, RequestHeaders: headers})
		traceRawCapture(gateway.RawCapture{URL: url, RequestHeaders: headers, RequestBody: "sample"})
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCapture && r.Outcome == "raw" })
	if err != nil || captures != 1 || len(rows) != 1 || rows[0].SessionID != "project-session" {
		t.Fatalf("relay captured %d calls and %d raw traces, err=%v", captures, len(rows), err)
	}
}

func TestCodexHomeGitTrailer(t *testing.T) {
	isolateHomeOnly(t)
	st, err := sessionstate.StoreFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	const id = "0195c7e4-2222-7000-8000-00000000abcd"
	if _, err := st.PinRecording(id, sessionstate.ExcludeSession); err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msg, []byte("update\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(obgit.EnvCodexThreadID, id)
	a, _, _ := testApp(map[string]string{obgit.EnvCodexThreadID: id})
	if code := a.runHook([]string{"git", "prepare-commit-msg", msg}); code != 0 {
		t.Fatalf("git hook returned %d", code)
	}
	got, err := os.ReadFile(msg)
	if err != nil || strings.Contains(string(got), "OpenBox-Session") {
		t.Fatalf("unexpected commit message %q, err=%v", got, err)
	}
}
