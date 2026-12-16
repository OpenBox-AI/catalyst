package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestFinopsInputIsClosedAndBounded(t *testing.T) {
	for _, args := range [][]string{{}, {"worker", "--json"}, {"status", "--json", "--query-stdin"}, {"mutate", "--json"}, {"items", "--json", "--query-stdin", "private-label"}, {"status", "--json", "--json"}, {"mutate", "--json", "--request-stdin", "--no-worker"}, {"summary", "--json", "--query-stdin", "--no-worker", "--no-worker"}} {
		if _, err := parseFinopsArgs(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if verb, err := parseFinopsArgs([]string{"summary", "--json", "--query-stdin", "--no-worker"}); verb != "summary" || err != nil {
		t.Fatalf("restored workspace query rejected: %q, %v", verb, err)
	}
	for _, input := range []string{"null", "[]", "{} {}", `{"unknown":"private"}`, strings.Repeat(" ", finops.MaxRecordBytes+1)} {
		var q finops.Query
		if readFinopsInput(strings.NewReader(input), &q) == nil {
			t.Fatal("accepted invalid input")
		}
	}
	var q finops.Query
	if err := readFinopsInput(strings.NewReader(`{"provider":"codex","limit":20}`), &q); err != nil || q.Provider != "codex" {
		t.Fatal(err, q)
	}
}

func TestFinopsDesktopWeekInNamedZone(t *testing.T) {
	bin := buildHookIntegrationCLI(t, "openbox.exe")
	profile := isolateHome(t)
	home := filepath.Join(profile, "Profile #1 %23")
	t.Setenv(devconfig.EnvHome, home)
	if runtime.GOOS == "windows" {
		// Windows CI installs Go. Hide its zoneinfo.zip from the child so the
		// lookup uses only what ships to a desktop without a toolchain.
		empty := t.TempDir()
		t.Setenv("GOROOT", empty)
		t.Setenv("ZONEINFO", empty)
		t.Setenv("USERPROFILE", profile)
	}
	// Local Monday to Monday across the spring change from EST to EDT.
	const query = `{"timezone":"America/New_York","start":"2026-03-02T05:00:00Z","end":"2026-03-09T04:00:00Z","group_by":"work_type","sort":"cost"}`
	for _, verb := range []string{"summary", "items"} {
		cmd := exec.CommandContext(t.Context(), bin, "finops", verb, "--json", "--query-stdin", "--no-worker")
		cmd.Stdin = strings.NewReader(query)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", verb, err, out)
		}
		var doc struct{ Kind string }
		if err := json.Unmarshal(out, &doc); err != nil || doc.Kind != verb {
			t.Fatalf("%s: %s (error %v)", verb, out, err)
		}
	}
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if zone, err := store.ProjectionTimezone(); err != nil || zone != "America/New_York" {
		t.Fatalf("stored projection timezone = %q, error = %v", zone, err)
	}
}

func TestFinopsMachineContractAndPersistedCorrection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	initial, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	status, err := store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: initial.Epoch, ExpectedRevision: initial.Revision, Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	call := func(verb, input string) map[string]any {
		t.Helper()
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(input)
		args := []string{"finops", verb, "--json"}
		if verb == "outcome" {
			args = append(args, "--work-item", input)
		} else if verb != "status" {
			flag := "--query-stdin"
			if verb == "mutate" || verb == "settings" {
				flag = "--request-stdin"
			}
			args = append(args, flag)
		}
		if code := a.run(args); code != exitOK {
			t.Fatalf("%s exit%d %s %s", verb, code, out.String(), errb.String())
		}
		var doc map[string]any
		if json.Unmarshal(out.Bytes(), &doc) != nil || doc["schema_version"] != float64(1) || doc["finops_version"] != float64(1) || doc["kind"] != verb {
			t.Fatalf("invalid doc %s", out.String())
		}
		if os.Getenv("OPENBOX_UPDATE_FINOPS_FIXTURES") == "1" {
			fixture := filepath.Join("..", "..", "desktop", "src", "cli", "testdata", "finops-"+verb+".json")
			if err := os.MkdirAll(filepath.Dir(fixture), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(fixture, out.Bytes(), 0644); err != nil {
				t.Fatal(err)
			}
		}
		return doc
	}
	call("status", "")
	call("summary", "{}")
	call("items", "{}")
	call("receipt", `{"work_item_id":"unassigned"}`)
	now := time.Now().UTC()
	if err = store.Record(finops.Observation{ID: "golden-unit", Epoch: status.Epoch, Provider: "claude-code", Project: "test-project", SessionID: "golden-session", SourceID: "native", CanonicalID: "golden-unit", Lane: "hook", Granularity: "call", Model: "unpriced-test-model", Purpose: "coding", SourceTime: now, ObservedAt: now, Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)}, CacheSemantics: "separate", Evidence: "fixture metadata"}); err != nil {
		t.Fatal(err)
	}
	title, kind := "Invoice export", "feature"
	request := finops.Mutation{OperationID: "create", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "test-project", Title: &title, Type: &kind, ObservationIDs: []string{"golden-unit"}}
	raw, _ := json.Marshal(request)
	doc := call("mutate", string(raw))
	data := doc["data"].(map[string]any)
	zone := "Local"
	settings, _ := json.Marshal(finops.SettingsRequest{OperationID: "settings", Epoch: status.Epoch, ExpectedRevision: uint64(data["revision"].(float64)), Timezone: &zone})
	call("settings", string(settings))
	call("status", "")
	call("summary", "{}")
	call("items", "{}")
	receiptQuery, _ := json.Marshal(finops.Query{WorkItemID: data["work_item_id"].(string)})
	call("receipt", string(receiptQuery))
	call("outcome", data["work_item_id"].(string))
	rates, ratesOut, ratesErr := testApp(nil)
	if code := rates.run([]string{"finops", "rates", "show", "--json"}); code != exitOK {
		t.Fatalf("rates show exit%d %s %s", code, ratesOut.String(), ratesErr.String())
	}
	if os.Getenv("OPENBOX_UPDATE_FINOPS_FIXTURES") == "1" {
		if err := os.WriteFile(filepath.Join("..", "..", "desktop", "src", "cli", "testdata", "finops-rates.json"), ratesOut.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	a, out, _ := testApp(nil)
	a.stdin = bytes.NewReader(raw)
	if code := a.run([]string{"finops", "mutate", "--request-stdin", "--json"}); code != exitOK {
		t.Fatalf("idempotent replay %s", out.String())
	}
	store.Close()
	store, err = finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	items, err := store.Items(finops.Query{})
	if err != nil || len(items.Items) != 1 || items.Items[0].Title != title {
		t.Fatal(err, items)
	}
}
func TestFinopsInvocationUnknownAndExactAttempt(t *testing.T) {
	job := finops.Job{ID: "job", Epoch: 2, Project: "project", SessionID: "session"}
	start := lms.InvocationEvent{Phase: "start", Provider: "codex", AttemptID: "attempt", RequestID: "request", At: time.Now()}
	o := finopsAttempt(job, start)
	if o.Raw.Input != nil || o.Raw.Total != nil || o.Purpose != "openbox_analysis" || o.Model != "" {
		t.Fatalf("invented usage %+v", o)
	}
	finish := start
	finish.Phase = "finish"
	finish.UsageKnown = true
	finish.Invocation = lms.Invocation{Served: "gpt-6-luna", Usage: json.RawMessage(`{"input_tokens":100,"cached_input_tokens":60,"output_tokens":10}`)}
	f := finopsAttempt(job, finish)
	if f.CanonicalID != o.CanonicalID || f.Supersedes != o.ID || f.ID == o.ID || *f.Raw.Input != 100 || *f.Raw.CacheRead != 60 {
		t.Fatalf("identity/usage mismatch %+v", f)
	}
	n, err := finops.Normalize(f)
	if err != nil || *n.Tokens.Input != 40 || *n.Tokens.Total != 110 {
		t.Fatal(err, n)
	}
}

// No enable step: the worker collects as soon as the ledger exists, even with
// the core finops key off.
func TestFinopsWorkerCollectsWithoutAnEnableStep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	t.Setenv("OPENBOX_FINOPS", "0")
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.Ensure(); err != nil {
		t.Fatal(err)
	}
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("session-%d", i)
		o := finops.Observation{ID: id, Epoch: status.Epoch, Provider: "muse", SessionID: id, SourceID: "otel", CanonicalID: id, Lane: "otel", Granularity: "call", Purpose: "coding", SourceTime: now, ObservedAt: now, Raw: finops.Tokens{Input: finops.Ptr(8), Output: finops.Ptr(2), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)}, CacheSemantics: "separate"}
		if err = store.EnqueueCollection(finops.CollectionRequest{ID: id, Kind: "observation", Epoch: status.Epoch, Provider: "muse", SessionID: id, Observation: &o, ObservedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	a, _, _ := testApp(nil)
	if code := a.runFinopsWorker(nil); code != exitOK {
		t.Fatalf("worker exit %d", code)
	}
	summary, err := store.Summary(finops.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Coding.Units != 5 || summary.Coding.Tokens.Total == nil || *summary.Coding.Tokens.Total != 50 {
		t.Fatalf("collection lost: %+v", summary.Coding)
	}
	status, err = store.Status()
	if err != nil || status.PendingCollections != 0 || status.PendingJobs != 0 {
		t.Fatalf("unexpected pending work: %+v %v", status, err)
	}
}

func TestFinopsSettingsRefuseSwitchingOffAndStoreRetention(t *testing.T) {
	isolateHome(t)
	for _, tc := range []struct{ request, want string }{
		{`{"operation_id":"off","epoch":1,"expected_revision":0,"enabled":false}`, "always on"},
		{`{"operation_id":"off","epoch":1,"expected_revision":0,"suggestions":false}`, "always on"},
		{`{"operation_id":"days","epoch":1,"expected_revision":0,"retention_days":30}`, "`openbox config set` key retention_days"},
	} {
		a, out, _ := testApp(nil)
		a.stdin = strings.NewReader(tc.request)
		if code := a.run([]string{"finops", "settings", "--request-stdin", "--json"}); code != exitUsage {
			t.Fatalf("%s: exit %d %s", tc.request, code, out.String())
		}
		if !strings.Contains(out.String(), `"invalid_input"`) || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%s: refusal %s; want invalid_input naming %q", tc.request, out.String(), tc.want)
		}
	}
}

func TestFinopsStatusReportsAlwaysOnAndTheProductRetention(t *testing.T) {
	isolateHome(t)
	if err := devconfig.SetRetentionDays(30); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"finops", "status", "--json"}); code != exitOK {
		t.Fatalf("status exit %d %s", code, out.String())
	}
	var doc struct {
		Data struct {
			Version  int `json:"version"`
			Settings struct {
				Enabled       *bool  `json:"enabled"`
				Suggestions   *bool  `json:"suggestions"`
				RetentionDays int    `json:"retention_days"`
				BudgetBytes   int64  `json:"budget_bytes"`
				Timezone      string `json:"timezone"`
			} `json:"settings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.Data.Settings
	if doc.Data.Version != 1 || s.Enabled == nil || !*s.Enabled || s.Suggestions == nil || !*s.Suggestions || s.RetentionDays != 30 || s.BudgetBytes != finops.BudgetBytes || s.Timezone == "" {
		t.Fatalf("status document %s", out.String())
	}
}

// The finops package cannot import devconfig; its fallback windows mirror the
// product defaults.
func TestFinopsDefaultRetentionMirrorsTheProductSetting(t *testing.T) {
	if finops.DefaultRetentionDays != devconfig.DefaultRetentionDays || finops.DefaultAggregateRetentionDays != devconfig.AggregateRetentionDays {
		t.Fatalf("finops defaults %d/%d, product %d/%d", finops.DefaultRetentionDays, finops.DefaultAggregateRetentionDays, devconfig.DefaultRetentionDays, devconfig.AggregateRetentionDays)
	}
}

func TestFinopsGoldenDocumentsValidateAgainstSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "finops.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	const url = "https://openbox.ai/schemas/finops.v1.schema.json"
	if err = compiler.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"status", "summary", "items", "receipt", "settings", "mutate", "rates", "outcome"} {
		t.Run(kind, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "desktop", "src", "cli", "testdata", "finops-"+kind+".json"))
			if err != nil {
				t.Fatal(err)
			}
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err = schema.Validate(value); err != nil {
				t.Fatal(err)
			}
		})
	}
}
