package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	historyRefA = "sref1_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	historyRefB = "sref1_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var historyBase = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

// historyRow is one trace row of the search fixture.
type historyRow struct {
	ref, invocation, kind, tool, stage string
	minute                             int
	input, reason, verdict, execution  string
}

func (h historyRow) record() trace.Record {
	at := historyBase.Add(time.Duration(h.minute) * time.Minute)
	kind := h.kind
	if kind == "" {
		kind = "tool"
	}
	r := trace.ActivityRecord(kind, "hook", at)
	r.TS, r.Provider, r.SessionRef, r.SessionID, r.HookInvocationID = at, "claude-code", h.ref, "native-"+h.ref[6:9], h.invocation
	if h.stage != "" {
		r.Stage = h.stage
	}
	r.Activity.Tool, r.Activity.Execution = h.tool, h.execution
	content := map[string]trace.ContentField{}
	for name, value := range map[string]string{"input": h.input, "reason": h.reason} {
		if value != "" {
			content[name] = trace.CaptureField(value, true, true)
		}
	}
	if len(content) > 0 {
		r.Activity.Content = map[string]trace.ContentAvailability{}
		for name, field := range content {
			r.Activity.Content[name] = field.Availability()
		}
		r.Detail = map[string]any{"content": content}
	}
	if h.verdict != "" {
		r.Activity.Governance = &trace.GovernanceEvidence{Verdict: h.verdict, Source: "local_constraints", Applied: h.verdict}
	}
	return r
}

var historyFixture = []historyRow{
	{ref: historyRefA, invocation: "a-read", tool: "Read", minute: 1, input: `{"file_path":"/repo/internal/config/loader.go"}`, execution: "succeeded"},
	{ref: historyRefA, invocation: "a-edit", tool: "Edit", minute: 2, input: `{"file_path":"/repo/internal/config/loader.go","old_string":"zq marker"}`, execution: "not_observed"},
	{ref: historyRefA, invocation: "a-edit", tool: "Edit", minute: 2, stage: "activity.governance", verdict: "block", reason: "outside the session goal"},
	{ref: historyRefA, invocation: "a-bash", tool: "Bash", minute: 3, input: `{"command":"go test ./internal/..."}`, execution: "failed"},
	{ref: historyRefA, invocation: "a-prompt", kind: "prompt", minute: 4},
	{ref: historyRefB, invocation: "b-edit", tool: "Edit", minute: 5, input: `{"file_path":"/repo/cmd/main.go"}`, execution: "succeeded"},
	{ref: historyRefB, invocation: "b-edit", tool: "Edit", minute: 5, stage: "activity.governance", verdict: "allow"},
}

// seedHistory writes the fixture into an isolated home's trace and keeps it
// inside the retention window whatever day the test runs on.
func seedHistory(t *testing.T) {
	t.Helper()
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "trace")
	t.Setenv("OPENBOX_TRACE_DIR", dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.SetRetentionDays(devconfig.MaxRetentionDays); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, row := range historyFixture {
		line, err := json.Marshal(row.record())
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-11-14.jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runHistoryVerb(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	a.getenv = os.Getenv
	a.stdin = strings.NewReader(stdin)
	code := a.run(args)
	if errb.Len() > 0 {
		t.Logf("stderr: %s", errb)
	}
	return code, out.String()
}

func searchHitTools(t *testing.T, out string) []string {
	t.Helper()
	doc := decodeDocument(t, out)
	if doc["mode"] != "search" {
		t.Fatalf("not a search document: %s", out)
	}
	var tools []string
	for _, h := range doc["hits"].([]any) {
		hit := h.(map[string]any)
		tool, _ := hit["tool"].(string)
		if tool == "" {
			tool = "-"
		}
		tools = append(tools, hit["session_ref"].(string)[6:7]+":"+tool)
	}
	return tools
}

func TestSearchCLIFindsActionsAcrossSessions(t *testing.T) {
	seedHistory(t)
	code, out := runHistoryVerb(t, `{"text":"/repo/"}`, "search", "--json", "--query-stdin")
	if code != exitOK {
		t.Fatalf("search = %d: %s", code, out)
	}
	if got := strings.Join(searchHitTools(t, out), " "); got != "b:Edit a:Edit a:Read" {
		t.Fatalf("hits: %s\n%s", got, out)
	}
	code, out = runHistoryVerb(t, `{"verdicts":["block"],"text":"loader"}`, "search", "--json", "--query-stdin")
	if code != exitOK || strings.Join(searchHitTools(t, out), " ") != "a:Edit" {
		t.Fatalf("text and verdict = %d: %s", code, out)
	}
}

// A hit's evidence IDs are the ones the session's timeline list names in its
// items' provenance, so a reader can open the hit's activity.
func TestSearchCLIEvidenceIDsMatchTheTimeline(t *testing.T) {
	seedHistory(t)
	code, out := runHistoryVerb(t, "", "timeline", "--json", "--session-ref", historyRefA)
	if code != exitOK {
		t.Fatal(out)
	}
	owner := map[string]string{}
	for _, raw := range decodeDocument(t, out)["items"].([]any) {
		item := raw.(map[string]any)
		for _, ids := range item["provenance"].(map[string]any) {
			for _, id := range ids.([]any) {
				owner[id.(string)] = item["activity_id"].(string)
			}
		}
	}
	code, out = runHistoryVerb(t, `{"tools":["Edit","Bash","Read"]}`, "timeline", "--json", "--session-ref", historyRefA, "--query-stdin")
	hits := decodeDocument(t, out)["hits"].([]any)
	if code != exitOK || len(hits) != 3 {
		t.Fatalf("search = %d: %s", code, out)
	}
	for _, raw := range hits {
		hit := raw.(map[string]any)
		activity := ""
		for _, id := range hit["evidence_ids"].([]any) {
			a, ok := owner[id.(string)]
			if !ok || (activity != "" && a != activity) {
				t.Fatalf("evidence %s of %v is not one timeline activity's (%q)", id, hit["tool"], a)
			}
			activity = a
		}
	}
}

func TestSearchCLIRejectsBadInvocations(t *testing.T) {
	seedHistory(t)
	for _, c := range []struct {
		stdin string
		args  []string
	}{
		{`{}`, []string{"search", "--query-stdin"}},
		{`{}`, []string{"search", "--json"}},
		{`{}`, []string{"search", "--json", "--query-stdin", "--limit", "5"}},
		{`{}`, []string{"search", "--json", "--json", "--query-stdin"}},
		{`{"query":"x"}`, []string{"search", "--json", "--query-stdin"}},
		{`{"kinds":["file"]}`, []string{"search", "--json", "--query-stdin"}},
		{strings.Repeat(" ", 9000) + `{}`, []string{"search", "--json", "--query-stdin"}},
		// The timeline's own list options cannot be mixed with a document.
		{`{"text":"x"}`, []string{"timeline", "--json", "--session-ref", historyRefA, "--query-stdin", "--kind", "tool"}},
		{`{"text":"x"}`, []string{"timeline", "--json", "--session-ref", historyRefA, "--query-stdin", "--from-end"}},
		{`{"text":"x","session_ref":"` + historyRefB + `"}`, []string{"timeline", "--json", "--session-ref", historyRefA, "--query-stdin"}},
	} {
		code, out := runHistoryVerb(t, c.stdin, c.args...)
		doc := decodeDocument(t, out)
		if code != exitUsage || doc["event"] != "error" || doc["code"] != "invalid_query" {
			t.Errorf("%v %q = %d: %s", c.args, c.stdin, code, out)
		}
	}
}

func TestSearchCLIExpiredCursorIsNotAUsageError(t *testing.T) {
	seedHistory(t)
	code, out := runHistoryVerb(t, `{"limit":1}`, "search", "--json", "--query-stdin")
	if code != exitOK {
		t.Fatal(out)
	}
	page := decodeDocument(t, out)["page"].(map[string]any)
	cursor := page["next_cursor"].(string)
	if cursor == "" || page["limit"] != float64(1) {
		t.Fatalf("page: %v", page)
	}
	home, _ := devconfig.Home()
	file := filepath.Join(home, "trace", "2026-11-14.jsonl")
	line, _ := json.Marshal(historyFixture[0].record())
	if err := os.WriteFile(file, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out = runHistoryVerb(t, `{"limit":1,"cursor":"`+cursor+`"}`, "search", "--json", "--query-stdin")
	if doc := decodeDocument(t, out); code != exitError || doc["code"] != "snapshot_expired" {
		t.Fatalf("expired cursor = %d: %s", code, out)
	}
}

func TestSearchCLINoIngestReportsAStaleIndex(t *testing.T) {
	seedHistory(t)
	if code, out := runHistoryVerb(t, `{}`, "search", "--json", "--query-stdin"); code != exitOK {
		t.Fatal(out)
	}
	earlier := time.Now().Add(-time.Hour)
	pinIndexNow(t, earlier)
	a, _, errb := testApp(nil)
	a.getenv = os.Getenv
	if code := a.dispatch([]string{"index", "refresh", "--json"}); code != exitOK {
		t.Fatalf("index refresh = %d: %s", code, errb)
	}
	for _, args := range [][]string{
		{"search", "--json", "--query-stdin", "--no-ingest"},
		{"timeline", "--json", "--session-ref", historyRefA, "--query-stdin", "--no-ingest"},
	} {
		code, out := runHistoryVerb(t, `{"tools":["Edit"]}`, args...)
		doc := decodeDocument(t, out)
		index, _ := doc["index"].(map[string]any)
		if code != exitOK || index["stale"] != true || index["as_of"] != earlier.UTC().Format(time.RFC3339Nano) || len(doc["hits"].([]any)) == 0 {
			t.Fatalf("%v = %d: %s", args, code, out)
		}
	}
}

func TestTimelineLegacyQueryStillFiltersTheList(t *testing.T) {
	seedHistory(t)
	code, out := runHistoryVerb(t, `{"query":"loader"}`, "timeline", "--json", "--session-ref", historyRefA, "--query-stdin")
	doc := decodeDocument(t, out)
	if code != exitOK || doc["mode"] != "list" || len(doc["items"].([]any)) == 0 {
		t.Fatalf("legacy list query = %d: %s", code, out)
	}
}

var historyCursor = regexp.MustCompile(`"next_cursor":"[^"]+"`)

// historySchema compiles api/history-query.v1.schema.json at ref: "" for the
// query document, "#/$defs/result" for the answer.
func historySchema(t *testing.T, ref string) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(todayTestdata, "../../../api/history-query.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("history.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("history.json" + ref)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func validateJSON(t *testing.T, s *jsonschema.Schema, raw string) {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(v); err != nil {
		t.Fatalf("schema: %v\n%s", err, raw)
	}
}

// The same history-query document gives the same document from `search` and
// from `timeline` scoped to the session. The goldens and the query documents
// beside them are the fixtures the desktop's own reader is checked against.
func TestHistoryQueryGoldenSearchMatchesTimeline(t *testing.T) {
	seedHistory(t)
	queries, err := filepath.Glob(filepath.Join(todayTestdata, "search", "*.query.json"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("no query documents: %v", err)
	}
	querySchema, resultSchema := historySchema(t, ""), historySchema(t, "#/$defs/result")
	for _, path := range queries {
		name := strings.TrimSuffix(filepath.Base(path), ".query.json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			validateJSON(t, querySchema, string(raw))
			code, searched := runHistoryVerb(t, string(raw), "search", "--json", "--query-stdin")
			if code != exitOK {
				t.Fatalf("search = %d: %s", code, searched)
			}
			validateJSON(t, resultSchema, searched)
			var q struct {
				SessionRef string `json:"session_ref"`
			}
			if err := json.Unmarshal(raw, &q); err != nil {
				t.Fatal(err)
			}
			if q.SessionRef != "" {
				code, scoped := runHistoryVerb(t, string(raw), "timeline", "--json", "--session-ref", q.SessionRef, "--query-stdin")
				if code != exitOK || scoped != searched {
					t.Fatalf("timeline differs from search (%d):\n%s\n%s", code, scoped, searched)
				}
			}
			// A cursor names this store's snapshot, so the golden holds its place.
			todayGolden(t, "search/"+name+".json.golden", historyCursor.ReplaceAllString(searched, `"next_cursor":"<cursor>"`))
		})
	}
}
