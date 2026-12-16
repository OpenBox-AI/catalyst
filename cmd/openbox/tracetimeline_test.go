package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// timelineContract renders a deny as one JSON line: the local gate needs a
// contract, and this session's calls go on, so it never writes.
type timelineContract struct{}

func (timelineContract) ApprovalDecision() string   { return hookflow.DecisionDeny }
func (timelineContract) ContentFieldKeys() []string { return nil }
func (timelineContract) Render(d, reason string, _ json.RawMessage) ([]byte, string) {
	if d == "" {
		return nil, ""
	}
	b, _ := json.Marshal(map[string]string{"decision": d, "reason": reason})
	return b, d
}

// The live Timeline records a goal change, a subagent re-tell, a Model Judge
// reminder, and an end-of-run review. The frozen raw-reader goldens below
// preserve the older trace shape consumed by the desktop fixtures.
func TestTraceTimelineGolden(t *testing.T) {
	isolateHome(t)
	devconfigtest.SetLocalConstraints(t, true)
	t.Setenv(devconfig.EnvContentCapture, "1")
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		at = at.Add(time.Second)
		return at
	}}))
	trace.SetContentCapture(func() bool { return true })
	t.Cleanup(func() { trace.SetContentCapture(devconfig.ResolveContentCapture) })

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "sess-timeline"
	scope := goalScope(t, sid, root)
	logger := log.New(io.Discard, "", 0)

	rev, err := constraints.QueuePrompt(scope, "Rework the login page so it follows the design system.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace,
		Goal: "rework the login page", AreaPaths: []string{"src/login/**"}}) {
		t.Fatal("goal not applied")
	}
	if !hookflow.SubagentGoalHooks(logger, "SubagentStart", hookflow.GoalEvent{Scope: scope}, io.Discard) {
		t.Fatal("the subagent was not told the goal")
	}
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "src", "api", "auth.ts"), "content": "export const login = 1\n"})
	var out bytes.Buffer
	const judgedCall = "toolu_01"
	const nextCall = "toolu_02"
	const reason = "The API change does not rework the login page."
	check := hookflow.PerCallInput{Contract: timelineContract{}, Scope: scope, Cwd: root, Tool: "Write", Input: in,
		ToolUseID: judgedCall, AlignmentPolicy: devconfig.LocalActionBlock}
	first := hookflow.PerCallGate(t.Context(), &out, logger, check)
	if first.Handled || first.Notification != "" || out.Len() != 0 {
		t.Fatalf("goal evidence became a finding before the model answered: %+v %q", first, out.String())
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		queued, _ := constraints.QueuePostJudgement(s, judgedCall, "", at)
		if !queued {
			t.Fatal("no completed action queued for the Model Judge")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := constraints.RunPostJudgements(t.Context(), scope, func(_ context.Context, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		if req.Goal != "rework the login page" || !strings.Contains(req.Action, "src/api/auth.ts") || !strings.Contains(req.Action, "outside the area") {
			t.Fatalf("goal judgement request omitted structural evidence: %+v", req)
		}
		return constraints.BatchVerdicts{Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextBreaks, Reason: reason}}
	}); err != nil {
		t.Fatal(err)
	}

	check.ToolUseID = nextCall
	check.Input, _ = json.Marshal(map[string]string{"file_path": filepath.Join(root, "src", "login", "form.ts"), "content": "export const form = 1\n"})
	check.Activity = hookflow.NewTraceActivity(scope.Provider, "PreToolUse").WithScope(scope)
	check.Activity.Correlation.ToolCallID = nextCall
	pc := hookflow.PerCallGate(t.Context(), &out, logger, check)
	if pc.Handled || !strings.Contains(pc.Notification, reason) || !strings.Contains(pc.Notification, "src/api/auth.ts") || out.Len() != 0 {
		t.Fatalf("the later call did not carry the modeled reminder: %+v %q", pc, out.String())
	}
	pc.SettleResponse(logger, hookflow.ApplyResult{WriteState: "complete", Emitted: true}, pc.Notification)
	if !hookflow.EndOfRunReview(context.Background(), logger, &out, hookflow.StopEvent{Scope: scope, Hook: "Stop"}) {
		t.Fatal("no review was sent")
	}
	// The agent puts the file back during the review.
	hookflow.PostToolLocal(io.Discard, logger, scope, "PostToolUse", root, "Write", in, "toolu_03")
	hookflow.EndOfRunReview(context.Background(), logger, io.Discard, hookflow.StopEvent{Scope: scope, Hook: "Stop", StopHookActive: true,
		LastAssistantMessage: "Kept src/api/auth.ts: the login form calls it.", CaptureContent: true})

	mask := func(s string) string {
		s = regexp.MustCompile(`"pid":\d+`).ReplaceAllString(s, `"pid":1`)
		return strings.ReplaceAll(s, root, "/work/project")
	}

	// Assert the inclusive raw command against the live producers before exercising
	// the frozen raw-reader contract. New activity rows must remain inspectable.
	decode := func(raw []byte) []trace.Record {
		t.Helper()
		var rows []trace.Record
		for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
			var r trace.Record
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatal(err)
			}
			if r.SessionID != "" {
				rows = append(rows, r)
			}
		}
		return rows
	}
	var live []trace.Record
	for page := 1; page <= 2; page++ {
		a, stdout, stderr := testApp(nil)
		if code := a.run([]string{"trace", sid, "--json", "--bodies", "--dir", dir, "--as-of", "2026-11-12T10:00:00Z", "--page", strconv.Itoa(page)}); code != exitOK {
			t.Fatalf("live raw trace page %d exit=%d: %s", page, code, stderr.String())
		}
		if raw := stdout.String(); strings.Contains(raw, "outside the area") || strings.Contains(raw, "export const login") {
			t.Fatal("raw trace disclosed evidence sent to the Model Judge")
		}
		live = append(live, decode([]byte(mask(stdout.String())))...)
	}
	frozen, err := os.ReadFile(filepath.Join(todayTestdata, "trace", "timeline-bodies.json.golden"))
	if err != nil {
		t.Fatal(err)
	}
	legacy := decode(frozen)
	if len(legacy) != 6 {
		t.Fatalf("frozen trace has %d records, want 6", len(legacy))
	}
	seen := map[string]int{}
	staged, reminded := 0, 0
	for _, r := range live {
		stage := r.Stage + ":" + r.Outcome
		seen[stage]++
		if r.Activity != nil && (r.SessionRef != "sref1_"+scope.Key() || r.Activity.Version != 1) {
			t.Fatal("new producer evidence lost scope/version")
		}
		switch stage {
		case "lms.goal.apply:applied":
			if r.Detail["goal"] != "rework the login page" || r.Detail["prompt"] != "Rework the login page so it follows the design system." {
				t.Fatalf("goal application = %+v", r)
			}
		case "lms.goal.retold:written":
			if r.Summary != "hook=SubagentStart" || r.Provider != scope.Provider {
				t.Fatalf("goal re-tell = %+v", r)
			}
		case trace.StageGoalJudgement + ":" + constraints.PostJudgeDone:
			if r.Provider != scope.Provider || r.Activity != nil || r.Summary != "" || r.Detail["tool_use_id"] != judgedCall ||
				r.Detail["goal"] != constraints.TextBreaks || len(r.Detail) != 6 {
				t.Fatalf("expected content-free judgement evidence for the prior call: %+v", r)
			}
		case "constraints.per_call:allow":
			items, _ := r.Detail["considered"].([]any)
			if r.Detail["decision"] != "allow" || r.Detail["tool"] != "Write" || len(items) == 0 || len(items) > 2 {
				t.Fatalf("incorrect per-call check evidence: %+v", r)
			}
			for _, raw := range items {
				item, _ := raw.(map[string]any)
				if item["rule_uid"] != constraints.GoalItemID || item["method"] != "goal" {
					t.Fatalf("incorrect goal check identity: %+v", item)
				}
				switch item["result"] {
				case "judged_after":
					staged++
				case "reminded":
					if item["reason"] != reason {
						t.Fatalf("reminder lost the model's assessment: %+v", item)
					}
					reminded++
				default:
					t.Fatalf("unexpected goal assessment: %+v", item)
				}
			}
		case "activity.governance:":
			if r.Activity == nil {
				t.Fatal("modeled advisory has no activity evidence")
			}
			g := r.Activity.Governance
			if g == nil || g.Source != "per_call" || g.Verdict != "notify" || g.Emitted || g.Refused ||
				g.WriteState != "not_rendered" || g.EvaluatedSessionRef != r.SessionRef || r.Correlation == nil || r.Correlation.ToolCallID != nextCall ||
				r.Activity.Content["reason"].State != "captured" {
				t.Fatalf("modeled advisory governance = %+v", r)
			}
		case "lms.review.sent:sent":
			want := []any{"src/api/auth.ts"}
			if !reflect.DeepEqual(r.Detail["files"], want) {
				t.Fatalf("review omitted the originally judged file: %+v", r)
			}
			flagged, _ := r.Detail["flagged"].([]any)
			if len(flagged) != 1 {
				t.Fatalf("review has the wrong number of findings: %+v", r)
			}
			flag, _ := flagged[0].(map[string]any)
			if flag["kind"] != constraints.SignalGoalJudge || flag["path"] != "src/api/auth.ts" {
				t.Fatalf("review lost the source of its finding: %+v", r)
			}
		case "lms.review.done:done":
			if !reflect.DeepEqual(r.Detail["changed"], []any{"src/api/auth.ts"}) ||
				r.Detail["statement"] != "Kept src/api/auth.ts: the login form calls it." {
				t.Fatalf("review completion = %+v", r)
			}
		case "activity.goal:applied":
			if r.Activity.Kind != "goal" || r.Activity.Source != "inference" || r.Activity.Content["goal"].State != "captured" {
				t.Fatal("missing goal evidence")
			}
		case "activity.review:sent":
			g := r.Activity.Governance
			if g == nil || !g.Emitted || g.Applied != "block" || g.WriteState != "complete" || g.BytesWritten != g.BytesExpected || r.Activity.Content["files"].State != "capture_disabled" {
				t.Fatal("incorrect review application or capture evidence")
			}
		case "activity.review:done":
			if r.Activity.Kind != "review" || r.Activity.Content["statement"].State != "captured" {
				t.Fatal("missing review completion evidence")
			}
		default:
			t.Fatalf("unexpected live evidence %s: %+v", stage, r)
		}
	}
	if len(seen) != 10 || len(live) != 11 || seen["constraints.per_call:allow"] != 2 || staged != 2 || reminded != 1 {
		t.Fatalf("unexpected live records: %v (staged=%d, reminded=%d)", seen, staged, reminded)
	}
	// Read frozen source records through the unchanged command, with and without
	// bodies. These fixtures are also consumed by the desktop raw-trace tests.
	dir = t.TempDir()
	var raw bytes.Buffer
	for _, r := range legacy {
		b, _ := json.Marshal(r)
		raw.Write(b)
		raw.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-11-12.jsonl"), raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ golden, flag string }{
		{"trace/timeline.json.golden", ""},
		{"trace/timeline-bodies.json.golden", "--bodies"},
	} {
		args := []string{"trace", sid, "--json", "--dir", dir, "--as-of", "2026-11-12T10:00:00Z"}
		if tc.flag != "" {
			args = append(args, tc.flag)
		}
		a, stdout, stderr := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("%v: exit %d: %s", args, code, stderr.String())
		}
		todayGolden(t, tc.golden, mask(stdout.String()))
	}
}
