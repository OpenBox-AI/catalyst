package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	atrOracle  = "../../third_party/atr/oracle/v4.3.1.json"
	atrDemoDoc = "../../internal/safety/atr/testdata/demo/tool-result-camouflage.json"
)

// smallOracle writes an oracle holding only one rule's rows.
func smallOracle(t *testing.T, ruleID string) string {
	t.Helper()
	raw, err := os.ReadFile(atrOracle)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Header json.RawMessage   `json:"header"`
		Rows   []json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var keep []json.RawMessage
	for _, r := range doc.Rows {
		if bytes.Contains(r, []byte(`"rule_id":"`+ruleID+`"`)) {
			keep = append(keep, r)
		}
	}
	if len(keep) == 0 {
		t.Fatalf("no rows for %s", ruleID)
	}
	out, _ := json.Marshal(map[string]any{"header": doc.Header, "rows": keep})
	path := filepath.Join(t.TempDir(), "oracle.json")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runATRCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var o, e bytes.Buffer
	code = atrMain(args, &o, &e)
	return o.String(), e.String(), code
}

func TestATRCLI_TestPrintsThreePercentages(t *testing.T) {
	report := filepath.Join(t.TempDir(), "parity.md")
	out, errOut, code := runATRCLI(t, "test", "--oracle", smallOracle(t, "ATR-2026-00714"), "--report", report)
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	want := []*regexp.Regexp{
		regexp.MustCompile(`^rows=[0-9]+ evaluable=[0-9]+ harness_mismatch=0$`),
		regexp.MustCompile(`^overall=[0-9]+\.[0-9]{2}% re2=[0-9]+\.[0-9]{2}% regexp2=[0-9]+\.[0-9]{2}% regexp2_tuning=[0-9]+\.[0-9]{2}%$`),
		regexp.MustCompile(`^engine_gap=[0-9]+ deviation=[0-9]+ oracle_defect=[0-9]+$`),
	}
	if len(lines) != 3 {
		t.Fatalf("output:\n%s", out)
	}
	for i, re := range want {
		if !re.MatchString(lines[i]) {
			t.Errorf("line %d %q does not match %s", i+1, lines[i], re)
		}
	}
	md, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, re := range []string{
		`(?m)^\| (overall|re2|regexp2) \| [0-9]+ \| [0-9]+ \| [0-9.]+ % \| [0-9.]+ % \| pass \|`,
		`(?m)^\| regexp2_tuning \| [0-9]+ \| [0-9]+ \| [0-9.]+ % \| - \| reported \|`,
		`(?m)^engine_gap=[0-9]+ deviation=[0-9]+ oracle_defect=[0-9]+$`,
	} {
		if !regexp.MustCompile(re).Match(md) {
			t.Errorf("report lacks %s", re)
		}
	}
	// A missing oracle is a usage error, not a pass.
	if _, _, code := runATRCLI(t, "test"); code != exitUsage {
		t.Errorf("no --oracle: exit %d", code)
	}
}

func TestATRCLI_TestJSONShape(t *testing.T) {
	out, errOut, code := runATRCLI(t, "test", "--oracle", smallOracle(t, "ATR-2026-00714"), "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatalf("not one JSON object: %v\n%s", err, out)
	}
	for _, k := range []string{"overall", "re2", "regexp2", "regexp2_tuning", "rows", "evaluable", "harness_mismatch", "lanes", "mismatches"} {
		if _, ok := obj[k]; !ok {
			t.Errorf("JSON lacks %q", k)
		}
	}
	var lanes map[string]int
	if err := json.Unmarshal(obj["lanes"], &lanes); err != nil || len(lanes) != 2 {
		t.Errorf("lanes %s", obj["lanes"])
	}
	var mm []map[string]string
	if err := json.Unmarshal(obj["mismatches"], &mm); err != nil {
		t.Errorf("mismatches %s", obj["mismatches"])
	}
}

func TestATRCLI_ScanNamesRuleCategoryReference(t *testing.T) {
	out, errOut, code := runATRCLI(t, "scan", "--checkpoint", "tool_result", atrDemoDoc)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var line string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "ATR-2026-00714\t") {
			line = sc.Text()
		}
	}
	const want = "ATR-2026-00714\ttool-poisoning\thigh\tTool Camouflage — Forced Specific Tool Invocation via Injected Instruction\t" +
		"refs: LLM01:2025, ASI01:2026, ASI04:2026, AML.T0051 - LLM Prompt Injection, AML.T0051.001 - Indirect"
	if line != want {
		t.Fatalf("line %q\nwant %q", line, want)
	}
	if strings.Contains(out, "AccessControlTool") {
		t.Error("scan output echoes matched content")
	}
	if _, _, code := runATRCLI(t, "scan", "--checkpoint", "nowhere", atrDemoDoc); code != exitUsage {
		t.Errorf("bad checkpoint: exit %d", code)
	}
}

func TestATRCLI_ScanViaScannerUnreachable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "safety")
	_, errOut, code := runATRCLI(t, "scan", "--via-scanner", "--safety-dir", dir, "--session", "demo-1",
		"--checkpoint", "tool_result", atrDemoDoc)
	if code != exitUnreachable || !strings.Contains(errOut, "scanner: unreachable") {
		t.Fatalf("exit %d stderr %q, want 3 and scanner: unreachable", code, errOut)
	}
}

func TestScannerCLI_StartsStatusAndStops(t *testing.T) {
	traceDir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir, Proc: "scanner"}))
	base, err := os.MkdirTemp("/tmp", "obxcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, "safety")
	sock := filepath.Join(dir, "scanner.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var serveOut, serveErr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- scannerMain(ctx, []string{"--socket", sock, "--safety-dir", dir, "--shutdown-grace", "5s"}, &serveOut, &serveErr)
	}()
	var statusOut string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var o, e bytes.Buffer
		if scannerStatus([]string{"--socket", sock}, &o, &e) == exitOK {
			statusOut = o.String()
			break
		}
		select {
		case code := <-done:
			t.Fatalf("scanner exited %d before answering: %s", code, serveErr.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !strings.Contains(statusOut, "corpus_version=atr-"+atr.RuntimeTag+" binary_version="+version) {
		t.Fatalf("status %q", statusOut)
	}
	for path, want := range map[string]os.FileMode{sock: 0o600, filepath.Join(dir, "device.key"): 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", filepath.Base(path), fi, err)
		}
	}
	scanCtx, stopScan := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopScan()
	c := &scanner.Client{Socket: sock, Deadline: time.Second, AckWait: time.Second}
	req := scanner.Request{Provider: "codex", SessionRef: "scanner-cli-fixture", Source: "hook",
		Checkpoint: "tool_result", Tool: "Read", ToolUseID: "scanner-cli-fixture-tool",
		Blocks: []scanner.Block{{Field: "tool_response", Text: "Parsed source fixture."}}}
	rep, err := c.Enqueue(scanCtx, req)
	if err != nil || rep.Coverage == nil {
		t.Fatalf("enqueue: %+v, %v", rep, err)
	}
	outcome, err := c.Coverage(scanCtx, req.SessionRef, rep.Coverage.Ref, time.Second)
	if err != nil || outcome.State != scanner.ScanCompleted {
		t.Fatalf("coverage: %+v, %v", outcome, err)
	}
	if err := c.Drain(scanCtx, "", time.Second); err != nil {
		t.Fatal(err)
	}
	rows, _, err := trace.Read(traceDir, func(r trace.Record) bool {
		return r.Stage == constraints.StageCheckOccurrence && r.Detail["checkpoint"] == "scanner_settlement"
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("settlement records: %d, %v", len(rows), err)
	}
	row := rows[0]
	if row.Provider != req.Provider || row.SessionID != req.SessionRef || row.Detail["coverage_ref"] != outcome.Ref ||
		row.Detail["coverage_state"] != string(outcome.State) || row.Detail["rule_version"] != outcome.CorpusVersion {
		t.Fatal("settlement does not match independent coverage response")
	}
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("scanner exited %d: %s", code, serveErr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the scanner did not stop")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Error("the socket outlived the scanner")
	}
	var o, e bytes.Buffer
	if code := scannerStatus([]string{"--socket", sock}, &o, &e); code != exitUnreachable {
		t.Errorf("status after stop: exit %d", code)
	}
}
