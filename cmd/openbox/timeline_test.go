package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const timelineTestRef = "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func seedTimelineCLI(t *testing.T) string {
	t.Helper()
	isolateHome(t)
	// Keep the fixed trace and golden dates inside the real retention window.
	previousNow := timelineNow
	timelineNow = func() time.Time { return time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { timelineNow = previousNow })
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "trace")
	t.Setenv("OPENBOX_TRACE_DIR", dir)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	r := trace.ActivityRecord("tool", "hook", time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC))
	r.TS = r.OccurredAt
	r.Provider, r.SessionRef, r.SessionID = "codex", timelineTestRef, "shared-native"
	r.HookInvocationID = "invocation"
	r.Correlation = &trace.Correlation{ToolCallID: "call", ThreadID: "thread", TurnID: "turn"}
	r.Activity.Tool, r.Activity.Execution = "Bash", "result_received"
	field := trace.CaptureField(strings.Repeat("prefix", 2000)+"private-search-tail", true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"input": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": field}}
	writeTimelineCLI(t, dir, r, false)
	return dir
}

func writeTimelineCLI(t *testing.T, dir string, r trace.Record, appendRow bool) {
	t.Helper()
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if appendRow {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(filepath.Join(dir, "2026-11-14.jsonl"), flags, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = json.NewEncoder(f).Encode(r); err != nil {
		t.Fatal(err)
	}
}

func timelineCLI(t *testing.T, input string, args ...string) (int, map[string]any, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	a.stdin = strings.NewReader(input)
	code := a.run(append([]string{"timeline", "--json", "--session-ref", timelineTestRef}, args...))
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("invalid document (%d): %s / %s", code, out, errb)
	}
	if strings.Count(out.String(), `"schema_version"`) != 1 {
		t.Fatal("version injection duplicated")
	}
	return code, doc, out.String() + errb.String()
}

func TestTimelineCLIRetentionBoundary(t *testing.T) {
	seedTimelineCLI(t)
	now := time.Date(2026, 11, 20, 23, 59, 59, 0, time.UTC)
	timelineNow = func() time.Time { return now }
	code, retained, _ := timelineCLI(t, "")
	if code != exitOK || len(retained["items"].([]any)) != 1 {
		t.Fatalf("last retained UTC day: %d %v", code, retained)
	}
	now = now.Add(time.Second)
	code, expired, _ := timelineCLI(t, "")
	if code != exitOK || len(expired["items"].([]any)) != 0 {
		t.Fatalf("expired UTC day: %d %v", code, expired)
	}
}

func TestTimelineCLIListDetailAndFrozenSnapshot(t *testing.T) {
	dir := seedTimelineCLI(t)
	code, first, _ := timelineCLI(t, "")
	if code != exitOK || first["mode"] != "list" {
		t.Fatalf("list: %v", first)
	}
	items := first["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items: %v", items)
	}
	item := items[0].(map[string]any)
	if item["execution"] != "result_received" || item["preview_truncated"] != true {
		t.Fatal("result or preview lost")
	}
	snapshot := first["snapshot"].(string)
	id := item["activity_id"].(string)
	code, detail, _ := timelineCLI(t, "", "--snapshot", snapshot, "--activity-id", id)
	if code != exitOK || detail["mode"] != "activity" {
		t.Fatalf("detail: %v", detail)
	}
	eid := detail["evidence"].([]any)[0].(string)
	code, evidence, _ := timelineCLI(t, "", "--snapshot", snapshot, "--evidence-id", eid, "--bodies")
	if code != exitOK || evidence["mode"] != "evidence" {
		t.Fatalf("evidence: %v", evidence)
	}
	r := trace.ActivityRecord("prompt", "hook", timelineNow())
	r.TS, r.Provider, r.SessionRef = timelineNow(), "codex", timelineTestRef
	writeTimelineCLI(t, dir, r, true)
	code, check, _ := timelineCLI(t, "", "--check-snapshot", snapshot)
	if code != exitOK || check["valid"] != true || check["has_new_evidence"] != true {
		t.Fatalf("check: %v", check)
	}
	_, old, _ := timelineCLI(t, "", "--snapshot", snapshot)
	if len(old["items"].([]any)) != 1 || old["snapshot"] != snapshot {
		t.Fatal("frozen view advanced")
	}
	_, raw, _ := timelineCLI(t, "", "--snapshot", snapshot, "--raw")
	if len(raw["rows"].([]any)) != 1 {
		t.Fatal("raw snapshot advanced")
	}
	_, fresh, _ := timelineCLI(t, "", "--raw-fresh", "--bodies")
	if len(fresh["rows"].([]any)) != 2 || fresh["snapshot"] != nil {
		t.Fatal("fresh mode contract")
	}
}

func TestTimelineCLIValidationAndSearchPrivacy(t *testing.T) {
	dir := seedTimelineCLI(t)
	for _, args := range [][]string{
		{"--raw"}, {"--activity-id", "a1_" + strings.Repeat("a", 64)}, {"--raw-fresh", "--snapshot", "bad"},
		{"--raw-fresh", "--kind", "tool"}, {"--raw-fresh", "--page", "0"}, {"--kind", "invalid"},
		{"--query", "private-search-tail"}, {"private-search-tail"}, {"--bodies"}, {"--json=false"},
		{"--kind", "tool", "--kind", "model"}, {"--check-snapshot", "bad", "--bodies"},
	} {
		code, doc, output := timelineCLI(t, "", args...)
		if code != exitUsage || doc["code"] != "invalid_query" || strings.Contains(output, "private-search-tail") {
			t.Fatalf("args %v: %d %v", args, code, doc)
		}
	}
	code, doc, _ := timelineCLI(t, `{"query":"private-search-tail"}`, "--query-stdin")
	if code != exitOK || len(doc["items"].([]any)) != 1 {
		t.Fatal("full input search failed")
	}
	for _, input := range []string{`{"query":"x","other":1}`, `{"query":"` + strings.Repeat("x", 257) + `"}`, `null`, "{\"query\":\"\xff\"}"} {
		code, doc, _ = timelineCLI(t, input, "--query-stdin")
		if code != exitUsage || doc["code"] != "invalid_query" {
			t.Fatal("invalid search accepted")
		}
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 {
		t.Fatal("read-only timeline emitted process traces")
	}
}

func TestTimelineCLIUnavailableAndAbsentHome(t *testing.T) {
	seedTimelineCLI(t)
	breakStore(t)
	code, doc, _ := timelineCLI(t, "")
	if code == exitOK || doc["code"] != "index_unavailable" {
		t.Fatal("a store that cannot open appeared empty")
	}
	// The explicit file-only diagnostic reads the trace files themselves.
	code, doc, _ = timelineCLI(t, "", "--raw-fresh")
	if code != exitOK || doc["mode"] != "raw_fresh" {
		t.Fatal("explicit raw diagnostics failed")
	}
	absent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("OPENBOX_HOME", absent)
	code, doc, _ = timelineCLI(t, "")
	if code == exitOK || doc["code"] != "index_unavailable" {
		t.Fatal("absent index appeared ready")
	}
	if _, err := os.Stat(absent); !os.IsNotExist(err) {
		t.Fatal("read recreated home")
	}
}

func TestTimelineCLIScopeAndSnapshotErrors(t *testing.T) {
	dir := seedTimelineCLI(t)
	_, first, _ := timelineCLI(t, "")
	snapshot := first["snapshot"].(string)
	id := first["items"].([]any)[0].(map[string]any)["activity_id"].(string)
	for _, args := range [][]string{{"--snapshot", snapshot}, {"--snapshot", snapshot, "--activity-id", id}, {"--snapshot", snapshot, "--raw"}, {"--check-snapshot", snapshot}} {
		a, out, _ := testApp(nil)
		a.getenv = os.Getenv
		code := a.run(append([]string{"timeline", "--json", "--session-ref", "sref1_" + strings.Repeat("b", 64)}, args...))
		var doc map[string]any
		_ = json.Unmarshal(out.Bytes(), &doc)
		if code != exitUsage || doc["code"] != "invalid_snapshot" {
			t.Fatalf("scope leak: %d %v", code, doc)
		}
	}
	r := trace.ActivityRecord("prompt", "hook", timelineNow())
	r.TS = timelineNow()
	r.SessionRef = timelineTestRef
	r.Provider = "codex"
	writeTimelineCLI(t, dir, r, false)
	_, check, _ := timelineCLI(t, "", "--check-snapshot", snapshot)
	if check["expired"] != true || check["valid"] != false {
		t.Fatalf("replacement not expired: %v", check)
	}
	code, doc, _ := timelineCLI(t, "", "--snapshot", snapshot, "--activity-id", id)
	if code != exitError || doc["code"] != "snapshot_expired" {
		t.Fatal("expired detail substituted")
	}
}

func TestTimelineJSONDocumentBudgetPreservesReferences(t *testing.T) {
	seedTimelineCLI(t)
	rows := []readindex.EvidenceRow{}
	for i := range 10 {
		r := trace.ActivityRecord("tool", "hook", timelineNow())
		r.TS = timelineNow()
		r.Detail = map[string]any{"input": strings.Repeat("\x01", trace.MaxBodyBytes)}
		rows = append(rows, readindex.EvidenceRow{EvidenceID: strings.Repeat(string(rune('a'+i)), 64), Record: r})
	}
	a, out, _ := testApp(nil)
	doc := map[string]any{"rows": timelineEvidenceRows(rows, trace.MaxBodyBytes)}
	if code := a.writeTimelineDocument(doc); code != exitOK || out.Len() > timelineDocumentLimit+1 {
		t.Fatal("document budget failed")
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	items := got["rows"].([]any)
	if len(items) != len(rows) {
		t.Fatal("budget silently dropped evidence")
	}
	for i, item := range items {
		row := item.(map[string]any)
		if row["evidence_id"] != rows[i].EvidenceID || row["representation"].(map[string]any)["truncated"] != true {
			t.Fatal("representation/id changed")
		}
	}
	a, out, _ = testApp(nil)
	if code := a.writeTimelineDocument(map[string]any{"evidence": strings.Repeat("metadata", timelineDocumentLimit)}); code != exitError {
		t.Fatal("oversized metadata accepted")
	}
	if !strings.Contains(out.String(), `"code":"query_budget_exceeded"`) || strings.Contains(out.String(), "metadata") {
		t.Fatal("partial output escaped")
	}
}

func TestTimelineEvidenceTrimmingPreservesStructuralFields(t *testing.T) {
	record := map[string]any{"detail": map[string]any{
		"content":  map[string]any{"input": map[string]any{"state": "captured", "value": "body text", "bytes": 9, "redacted": false, "truncated": false}},
		"identity": "native-id", "sha256": "source-digest", "stdout": "body output",
	}}
	if !clipTimelineRecord(record, 0) {
		t.Fatal("body was not clipped")
	}
	detail := record["detail"].(map[string]any)
	field := detail["content"].(map[string]any)["input"].(map[string]any)
	if detail["identity"] != "native-id" || detail["sha256"] != "source-digest" || field["state"] != "captured" || field["bytes"] != 9 || field["value"] != "" {
		t.Fatal("representation clipping changed source facts")
	}
}

func TestTimelineCLIRawPagesPreserveExactScopeAndMembership(t *testing.T) {
	dir := seedTimelineCLI(t)
	at := time.Date(2026, 11, 14, 1, 0, 0, 0, time.UTC)
	for i := range 52 {
		r := trace.ActivityRecord("tool", "hook", at.Add(time.Duration(i)*time.Second))
		r.TS, r.SessionRef, r.Provider, r.SessionID = r.OccurredAt, timelineTestRef, "codex", "shared-native"
		r.Correlation = &trace.Correlation{ToolCallID: fmt.Sprintf("call-%d", i)}
		writeTimelineCLI(t, dir, r, i > 0)
		other := r
		other.Provider, other.SessionRef = "claude-code", "sref1_"+strings.Repeat("b", 64)
		writeTimelineCLI(t, dir, other, true)
	}
	_, list, _ := timelineCLI(t, "")
	if list["page"].(map[string]any)["total"] != float64(52) {
		t.Fatal("cross-provider scope leaked")
	}
	snapshot := list["snapshot"].(string)
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 3; page++ {
		args := []string{"--snapshot", snapshot, "--raw"}
		if cursor != "" {
			args = append(args, "--cursor", cursor)
		}
		code, doc, _ := timelineCLI(t, "", args...)
		if code != exitOK {
			t.Fatal(doc)
		}
		for _, value := range doc["rows"].([]any) {
			row := value.(map[string]any)
			id := row["evidence_id"].(string)
			if seen[id] || row["record"].(map[string]any)["provider"] != "codex" {
				t.Fatal("duplicate or cross-provider evidence")
			}
			seen[id] = true
		}
		cursor = doc["page"].(map[string]any)["next_cursor"].(string)
	}
	if len(seen) != 52 || cursor != "" {
		t.Fatal("raw pagination lost evidence")
	}
}

func TestTimelineCLITurnsSummarizeMeasuredTurns(t *testing.T) {
	dir := seedTimelineCLI(t)
	r := trace.ActivityRecord("prompt", "hook", time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC))
	r.TS = r.OccurredAt
	r.Provider, r.SessionRef, r.SessionID = "codex", timelineTestRef, "shared-native"
	r.HookInvocationID = "prompt-invocation"
	r.Correlation = &trace.Correlation{ThreadID: "thread", TurnID: "turn"}
	field := trace.CaptureField("Group the receipt by prompt", true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"prompt": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"prompt": field}}
	writeTimelineCLI(t, dir, r, true)

	code, doc, _ := timelineCLI(t, `{"turn_ids":["turn","expired"]}`, "--turns-stdin")
	if code != exitOK || doc["mode"] != "turns" || doc["snapshot"] == "" {
		t.Fatalf("turns: %d %v", code, doc)
	}
	turns := doc["turns"].([]any)
	if len(turns) != 1 {
		t.Fatalf("turns: %v", turns)
	}
	turn := turns[0].(map[string]any)
	prompt := turn["prompt"].(map[string]any)
	tools := turn["tools"].([]any)
	if turn["turn_id"] != "turn" || prompt["state"] != "captured" || prompt["value"] != "Group the receipt by prompt" || len(tools) != 1 || tools[0].(map[string]any)["name"] != "Bash" {
		t.Fatalf("turn summary: %v", turn)
	}
	if missing := doc["missing"].([]any); len(missing) != 1 || missing[0] != "expired" {
		t.Fatalf("missing: %v", doc["missing"])
	}

	for _, input := range []string{`{"turn_ids":[]}`, `{"turn_ids":["a"],"x":1}`, `{"turn_ids":"a"}`, `null`, `{"turn_ids":["a\nb"]}`} {
		code, doc, _ = timelineCLI(t, input, "--turns-stdin")
		if code != exitUsage || doc["code"] != "invalid_query" {
			t.Fatalf("input %s accepted: %d %v", input, code, doc)
		}
	}
	for _, args := range [][]string{{"--turns-stdin", "--kind", "tool"}, {"--turns-stdin", "--query-stdin"}, {"--turns-stdin", "--raw-fresh"}, {"--turns-stdin", "--bodies"}} {
		code, doc, _ = timelineCLI(t, `{"turn_ids":["turn"]}`, args...)
		if code != exitUsage || doc["code"] != "invalid_query" {
			t.Fatalf("args %v accepted: %d %v", args, code, doc)
		}
	}
}

// A turn summary is read at display time; FinOps never stores what it shows.
func TestTimelineTurnsLeaveNoPromptTextInFinops(t *testing.T) {
	dir := seedTimelineCLI(t)
	const sentinel = "prompt-sentinel-must-not-reach-finops"
	r := trace.ActivityRecord("prompt", "hook", time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC))
	r.TS = r.OccurredAt
	r.Provider, r.SessionRef, r.SessionID = "codex", timelineTestRef, "shared-native"
	r.HookInvocationID = "prompt-invocation"
	r.Correlation = &trace.Correlation{ThreadID: "thread", TurnID: "turn"}
	field := trace.CaptureField(sentinel, true, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"prompt": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"prompt": field}}
	writeTimelineCLI(t, dir, r, true)

	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	a.stdin = strings.NewReader(`{"work_item_id":"unassigned","limit":100}`)
	if code := a.run([]string{"finops", "receipt", "--query-stdin", "--json"}); code != exitOK {
		t.Fatalf("receipt: %d %s %s", code, out, errb)
	}
	code, doc, _ := timelineCLI(t, `{"turn_ids":["turn"]}`, "--turns-stdin")
	if code != exitOK || doc["turns"].([]any)[0].(map[string]any)["prompt"].(map[string]any)["value"] != sentinel {
		t.Fatalf("turn summary must show the captured prompt: %v", doc)
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	finopsDir := filepath.Join(home, "finops")
	if _, err := os.Stat(finopsDir); err != nil {
		t.Fatalf("receipt read did not open the FinOps store, so the check would prove nothing: %v", err)
	}
	err = filepath.WalkDir(finopsDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err == nil && bytes.Contains(raw, []byte(sentinel)) {
			t.Errorf("prompt text written into FinOps file %s", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A reader may ask for long pages of the list alone. A page whose answer would
// be too large is cut to fewer actions, never to less of what they say.
func TestTimelinePageSize(t *testing.T) {
	dir := seedTimelineCLI(t)
	reply := strings.Repeat("A long reply about the export. ", 60)
	for i := range 400 {
		turn := fmt.Sprintf("turn-%d", i/2)
		r := conversationRecord("tool", "PostToolUse", fmt.Sprintf("tool-%d", i), turn, time.Duration(i)*time.Second)
		r.Correlation.ToolCallID, r.Activity.Tool, r.Activity.Execution = r.HookInvocationID, "Bash", "succeeded"
		if i%2 == 1 {
			r = withText(conversationRecord("model", "Stop", fmt.Sprintf("stop-%d", i), turn, time.Duration(i)*time.Second), "output", fmt.Sprint(i, reply))
			r.EventType = "TurnCompleted"
		}
		writeTimelineCLI(t, dir, r, i > 0)
	}
	schema := timelineSchema(t)
	size := func(args ...string) (int, map[string]any) {
		t.Helper()
		code, doc, output := timelineCLI(t, "", args...)
		if code != exitOK {
			t.Fatalf("%v: %v", args, doc)
		}
		if len(output) > timelineDocumentLimit+1 {
			t.Fatalf("%v: %d bytes", args, len(output))
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatal(err)
		}
		return len(doc["items"].([]any)), doc
	}
	if n, _ := size("--from-end"); n != 25 {
		t.Fatalf("an ordinary page holds %d", n)
	}
	n, doc := size("--from-end", "--page-size", "100")
	if n != 100 || doc["page"].(map[string]any)["size"] != float64(100) {
		t.Fatalf("a page of 100 holds %d: %v", n, doc["page"])
	}
	for _, args := range [][]string{{"--page-size", "24"}, {"--page-size", "501"}, {"--page-size", "x"}, {"--page-size", "100", "--turns-stdin"}} {
		if code, _, _ := timelineCLI(t, "", args...); code == exitOK {
			t.Errorf("%v was accepted", args)
		}
	}
}
