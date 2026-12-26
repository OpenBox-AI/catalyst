package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestChecksReview(t *testing.T) {
	home := todayHome(t)
	dir := store.Dir(home)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	traceDir := t.TempDir()
	t.Setenv(trace.EnvDir, traceDir)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "cli", Now: func() time.Time { return todayNow.Add(-time.Minute) }}))
	a := decision.Audit{At: todayNow.Add(-time.Hour), DecisionID: strings.Repeat("A", 26), RowID: "hook-review", RuleID: "ATR-2026-00403", Action: decision.Hold, Jev: "safe"}
	b := a
	b.DecisionID, b.Jev = strings.Repeat("B", 26), "risk"
	c := a
	c.DecisionID, c.Jev, c.Miss = strings.Repeat("C", 26), "", "busy"
	var raw bytes.Buffer
	for _, entry := range []decision.Audit{a, b, c} {
		if !entry.Valid() {
			t.Fatal("invalid review fixture")
		}
		if err := json.NewEncoder(&raw).Encode(entry); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, decision.AuditFile), raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := checksMain([]string{"review", "--json"}, &out, &errOut, todayNow); code != exitOK {
		t.Fatalf("exit %d %s", code, errOut.String())
	}
	todayGolden(t, "checks/review.json.golden", out.String())
	if code, _, _ := wrongRun(t, b.DecisionID); code == exitOK {
		t.Fatal("agreement accepted as an interruption")
	}
	if code, _, _ := wrongRun(t, c.DecisionID); code == exitOK {
		t.Fatal("miss accepted as an interruption")
	}
	code, result, stderr := wrongRun(t, a.DecisionID, "--json")
	if code != exitOK || !strings.Contains(result, "marked wrong") || strings.Contains(result, "change") {
		t.Fatalf("label only %d %s %s", code, result, stderr)
	}
	if code, out, errOut := wrongRun(t, a.DecisionID, "--json"); code != exitOK || !strings.Contains(out, `"already":true`) {
		t.Fatalf("repeated label %d %s %s", code, out, errOut)
	}
	if code := checksMain([]string{"review", "extra"}, &out, &errOut, todayNow); code != exitUsage {
		t.Fatal("extra argument accepted")
	}
}

func TestChecksReviewSchema(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "api", "checks-review.v1.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(spec))
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://openbox.ai/schemas/checks-review.v1.schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	if err := compiler.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "checks", "review.json.golden"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(v); err != nil {
		t.Fatal(err)
	}
}
