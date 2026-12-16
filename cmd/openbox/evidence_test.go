package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func evidenceCLI(t *testing.T, verb string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	a.stdin = strings.NewReader(string(raw))
	code := a.run([]string{"evidence", verb, "--json"})
	var result map[string]any
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("invalid evidence document %d %s %s", code, out, errb)
	}
	return code, result
}
func TestEvidencePreserveSurvivesSourceRemoval(t *testing.T) {
	dir := seedTimelineCLI(t)
	code, page, _ := timelineCLI(t, "")
	if code != exitOK {
		t.Fatal(page)
	}
	activity := page["items"].([]any)[0].(map[string]any)["activity_id"]
	code, saved := evidenceCLI(t, "preserve", map[string]any{"session_ref": timelineTestRef, "snapshot": page["snapshot"], "activity_id": activity})
	if code != exitOK {
		t.Fatal(saved)
	}
	evidenceGolden(t, saved)
	bundle := saved["bundle"].(map[string]any)
	id := bundle["id"]
	if err := os.Remove(filepath.Join(dir, "2026-11-14.jsonl")); err != nil {
		t.Fatal(err)
	}
	code, read := evidenceCLI(t, "show", map[string]any{"session_ref": timelineTestRef, "id": id})
	if code != exitOK || read["bundle"].(map[string]any)["source_id"] != activity {
		t.Fatal(read)
	}
	code, list := evidenceCLI(t, "list", map[string]any{"session_ref": timelineTestRef})
	globalCode, globalList := evidenceCLI(t, "list", map[string]any{})
	if globalCode != exitOK || len(globalList["items"].([]any)) != 1 {
		t.Fatal(globalList)
	}
	if code != exitOK || len(list["items"].([]any)) != 1 || list["budget_bytes"] != float64(1<<30) {
		t.Fatal(list)
	}
	code, bad := evidenceCLI(t, "show", map[string]any{"session_ref": "sref1_" + strings.Repeat("b", 64), "id": id})
	if code == exitOK {
		t.Fatal("cross session", bad)
	}
	code, deleted := evidenceCLI(t, "delete", map[string]any{"session_ref": timelineTestRef, "id": id})
	if code != exitOK || deleted["deleted"] != true {
		t.Fatal(deleted)
	}
	code, _ = evidenceCLI(t, "show", map[string]any{"session_ref": timelineTestRef, "id": id})
	if code == exitOK {
		t.Fatal("deleted evidence returned")
	}
}

func TestEvidencePreservationDoesNotConfuseProcessSuccessWithCompleteCapture(t *testing.T) {
	for _, state := range []string{"capture_disabled", "captured"} {
		t.Run(state, func(t *testing.T) {
			dir := seedTimelineCLI(t)
			r := trace.ActivityRecord("tool", "hook", timelineNow())
			r.TS = timelineNow()
			r.Provider = "codex"
			r.SessionRef = timelineTestRef
			r.Activity.Tool = "Write"
			r.Activity.Execution = "succeeded"
			r.HookInvocationID = "complete-process"
			cut := true
			redacted := false
			value := "partial output"
			field := trace.ContentField{State: state}
			if state == "captured" {
				field.Value = &value
				field.Truncated = &cut
				field.Redacted = &redacted
			}
			r.Activity.Content = map[string]trace.ContentAvailability{"output": field.Availability()}
			r.Detail = map[string]any{"content": map[string]trace.ContentField{"output": field}}
			writeTimelineCLI(t, dir, r, false)
			code, page, _ := timelineCLI(t, "")
			if code != exitOK {
				t.Fatal(page)
			}
			activity := page["items"].([]any)[0].(map[string]any)["activity_id"]
			code, saved := evidenceCLI(t, "preserve", map[string]any{"session_ref": timelineTestRef, "snapshot": page["snapshot"], "activity_id": activity})
			if code != exitOK {
				t.Fatal(saved)
			}
			bundle := saved["bundle"].(map[string]any)
			if bundle["completeness"] != "partial" || len(bundle["missing_parts"].([]any)) == 0 {
				t.Fatal("capture gap described as complete", bundle["completeness"])
			}
		})
	}
}

func evidenceGolden(t *testing.T, doc map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(doc)
	var normalized map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		t.Fatal(err)
	}
	bundle := normalized["bundle"].(map[string]any)
	bundle["id"] = "ar1_" + strings.Repeat("a", 64) + "_" + strings.Repeat("b", 48)
	bundle["saved_at"] = "2026-11-16T00:00:00Z"
	raw, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(todayTestdata, "evidence", "saved.json.golden")
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(expected, raw) {
		t.Fatal("preserved evidence golden changed")
	}
}

func TestEvidenceRejectsMalformedInputBeforeStorage(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field":     `{"path":"/private"}`,
		"second object":     `{} {}`,
		"invalid utf8":      string([]byte{'{', '"', 0xff, '"', ':', '0', '}'}),
		"oversized":         strings.Repeat(" ", 8193),
		"native session":    `{"session_ref":"native-session"}`,
		"wrong verb fields": `{"id":"unexpected"}`,
	} {
		t.Run(name, func(t *testing.T) {
			a, out, _ := testApp(nil)
			a.stdin = strings.NewReader(body)
			if code := a.run([]string{"evidence", "list", "--json"}); code == exitOK {
				t.Fatal("malformed evidence input accepted")
			}
			if !strings.Contains(out.String(), `"code":"invalid_request"`) {
				t.Fatalf("unexpected rejection: %s", out)
			}
		})
	}
}

func TestEvidenceAgentCannotChangeRetention(t *testing.T) {
	for _, verb := range []string{"preserve", "delete"} {
		t.Run(verb, func(t *testing.T) {
			body := map[string]string{"session_ref": timelineTestRef}
			if verb == "preserve" {
				body["snapshot"], body["activity_id"] = "snapshot", "activity"
			} else {
				body["id"] = "ar1_" + strings.Repeat("a", 64) + "_" + strings.Repeat("b", 48)
			}
			raw, _ := json.Marshal(body)
			a, out, _ := testApp(nil)
			a.getenv = func(key string) string {
				if key == "CLAUDECODE" {
					return "1"
				}
				return ""
			}
			a.stdin = bytes.NewReader(raw)
			if code := a.run([]string{"evidence", verb, "--json"}); code == exitOK || !strings.Contains(out.String(), `"code":"governed_session"`) {
				t.Fatalf("agent retention mutation was not refused: %s", out)
			}
		})
	}
}

func TestEvidencePreservationRedactsHistoricalStrings(t *testing.T) {
	dir := seedTimelineCLI(t)
	// This generated canary is synthetic and cannot authenticate to a service.
	canary := "ghp_" + strings.Repeat("X", 36)
	if _, _, changed := decision.NewRedactor().RedactText(canary); !changed {
		t.Fatal("synthetic redaction fixture is not recognized")
	}
	r := trace.ActivityRecord("goal", "hook", timelineNow())
	r.TS, r.Provider, r.SessionRef = timelineNow(), "codex", timelineTestRef
	r.HookInvocationID = "historical-goal"
	r.Summary, r.Err = "saved goal "+canary, "error "+canary
	field := trace.ContentField{State: "captured", Value: &canary}
	r.Activity.Content = map[string]trace.ContentAvailability{"goal": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"goal": field}, "nested": []any{map[string]string{"value": canary}}, "raw": json.RawMessage(`{"value":"` + canary + `"}`)}
	writeTimelineCLI(t, dir, r, false)
	code, page, _ := timelineCLI(t, "")
	if code != exitOK {
		t.Fatal(page)
	}
	activity := page["items"].([]any)[0].(map[string]any)["activity_id"]
	code, saved := evidenceCLI(t, "preserve", map[string]any{"session_ref": timelineTestRef, "snapshot": page["snapshot"], "activity_id": activity})
	if code != exitOK {
		t.Fatal(saved)
	}
	raw, _ := json.Marshal(saved)
	if bytes.Contains(raw, []byte(canary)) {
		t.Fatal("historical secret canary was retained in saved evidence")
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(home, "preserved-evidence", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatal("saved bundle missing")
	}
	onDisk, err := os.ReadFile(files[0])
	if err != nil || bytes.Contains(onDisk, []byte(canary)) {
		t.Fatal("serialized archive retained the historical canary")
	}
}

func TestEvidencePreservationBoundsProjectedBodies(t *testing.T) {
	dir := seedTimelineCLI(t)
	// Scale the byte budget and fixture together so the size boundary is
	// exercised before the independent wall-clock budget, including under race.
	previousBudget := preservationPartBytes
	preservationPartBytes = 128 << 10
	t.Cleanup(func() { preservationPartBytes = previousBudget })
	encodedBytes := 0
	for i := 0; i < 2; i++ {
		r := trace.ActivityRecord("tool", "hook", timelineNow())
		r.TS, r.Provider, r.SessionRef = timelineNow(), "codex", timelineTestRef
		r.Correlation = &trace.Correlation{ToolCallID: "projection-call", ThreadID: "thread", TurnID: "turn"}
		r.HookInvocationID = fmt.Sprintf("projection-%d", i)
		r.Activity.Tool = "Bash"
		r.Activity.Content = map[string]trace.ContentAvailability{}
		fields := map[string]trace.ContentField{}
		for _, name := range []string{"input", "output", "reason", "goal", "review", "files", "statement"} {
			value := fmt.Sprint(i) + strings.Repeat("source-content ", 500)
			field := trace.ContentField{State: "captured", Value: &value}
			fields[name], r.Activity.Content[name] = field, field.Availability()
		}
		r.Detail = map[string]any{"content": fields}
		encoded, _ := json.Marshal(r)
		encodedBytes += len(encoded)
		writeTimelineCLI(t, dir, r, i > 0)
	}
	if encodedBytes >= preservationPartBytes {
		t.Fatal("fixture must reach projection budget independently")
	}
	code, page, _ := timelineCLI(t, "")
	if code != exitOK {
		t.Fatal(page)
	}
	code, result := evidenceCLI(t, "preserve", map[string]any{"session_ref": timelineTestRef, "snapshot": page["snapshot"], "activity_id": page["items"].([]any)[0].(map[string]any)["activity_id"]})
	if code == exitOK || result["code"] != "evidence_too_large" {
		t.Fatalf("oversized projection was not refused: exit=%d code=%v message=%v", code, result["code"], result["message"])
	}
}

func TestEvidencePreservationReadsActivityOnceAndRejectsOversize(t *testing.T) {
	previousBudget := preservationPartBytes
	preservationPartBytes = 128 << 10
	t.Cleanup(func() { preservationPartBytes = previousBudget })
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprint(large), func(t *testing.T) {
			dir := seedTimelineCLI(t)
			count, size := 3, 8<<10
			if large {
				count, size = 20, 16<<10
			}
			for i := 0; i < count; i++ {
				r := trace.ActivityRecord("tool", "hook", timelineNow())
				r.TS, r.Provider, r.SessionRef = timelineNow(), "codex", timelineTestRef
				r.Correlation = &trace.Correlation{ToolCallID: "same-call", ThreadID: "thread", TurnID: "turn"}
				r.HookInvocationID = fmt.Sprintf("invocation-%d", i)
				r.Activity.Tool = "Bash"
				r.Detail = map[string]any{"large": strings.Repeat("x", size)}
				writeTimelineCLI(t, dir, r, i > 0)
			}
			code, page, _ := timelineCLI(t, "")
			if code != exitOK {
				t.Fatal(page)
			}
			home, err := devconfig.Home()
			if err != nil {
				t.Fatal(err)
			}
			db, err := readindex.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			stats := &readindex.TimelineReadStats{}
			ctx := readindex.WithTimelineReadStats(context.Background(), stats)
			in := evidenceInput{SessionRef: timelineTestRef, Snapshot: page["snapshot"].(string), ActivityID: page["items"].([]any)[0].(map[string]any)["activity_id"].(string)}
			payload, err := preserveActivity(ctx, db, dir, in)
			if large {
				if err == nil || len(payload.Data) != 0 {
					t.Fatal("oversized activity was accumulated instead of refused")
				}
				if stats.DecompressedBytes.Load() > int64(19*size) {
					t.Fatal("resolver read the whole oversized activity")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			// The activity's lines come whole from the store: no trace file
			// is opened, let alone rescanned.
			if stats.Files.Load() != 0 {
				t.Fatalf("preservation opened %d trace file(s) instead of reading the store", stats.Files.Load())
			}
		})
	}
}
