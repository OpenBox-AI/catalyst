package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestLocalNotifyExtractedConstraints(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(map[bool]string{false: "violation", true: "unavailable"}[unavailable], func(t *testing.T) {
			goalEnv(t, true)
			root, _ := seedLocalChecks(t, "notify-constraints")
			scope := testScope(t, "notify-constraints", root)
			tool := "Write"
			in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend/src/x.ts"), "content": "x"})
			if unavailable {
				tool, in = "Bash", json.RawMessage(`{"command":"echo hello > $OUT"}`)
			}
			var out bytes.Buffer
			r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, tool, in, "notify-call")
			if unavailable {
				// A check that could not read the call is a silent note.
				if r.Handled || out.Len() != 0 || strings.Contains(r.Notification, "C-2") {
					t.Fatalf("an unreadable call interrupted: %+v stdout %s", r, out.String())
				}
			} else if r.Handled || out.Len() != 0 || !strings.Contains(r.Notification, "C-2") || !strings.Contains(r.Notification, "Check whether this detection is correct") {
				t.Fatalf("result %+v stdout %s", r, out.String())
			}
			s, _ := constraints.Load(scope)
			if len(s.Pending) != 0 || s.Interruptions.Total != 0 {
				t.Fatalf("notification recorded a denial: %+v", s)
			}
		})
	}
}

func TestLocalNotifyGoalDrift(t *testing.T) {
	for _, tc := range []struct {
		name, source, action string
	}{
		{"extracted default", constraints.SourceExtracted, ""},
		{"extracted block", constraints.SourceExtracted, devconfig.LocalActionBlock},
		{"goal set by you default", constraints.SourceCLI, ""},
		{"goal set by you block", constraints.SourceCLI, devconfig.LocalActionBlock},
		{"unknown provenance default", "", ""},
		{"unknown provenance block", "", devconfig.LocalActionBlock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goalEnv(t, true)
			if tc.action != "" {
				if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: tc.action}}); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			scope := testScope(t, "notify-goal", root)
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				memory := &s.Extracted
				if tc.source != constraints.SourceExtracted {
					memory = &s.Accepted
				}
				memory.Goal = constraints.Goal{Text: "update the login page", Source: tc.source, Status: constraints.GoalActive, Revision: 1, AreaPaths: []string{"src/login/**"}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "package.json"), "content": "{}"})
			var out bytes.Buffer
			for _, id := range []string{"goal-call", "goal-call-again"} {
				r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Write", in, id)
				if r.Handled || r.Notification != "" || out.Len() != 0 {
					t.Fatalf("structural evidence issued a pre-action verdict: %+v %s", r, out.String())
				}
			}
			s, _ := constraints.Load(scope)
			if s.Drift.PendingQuestion != nil || s.Interruptions.Total != 0 || s.Drift.Reminded != nil {
				t.Fatalf("inferred structure changed the approval state: %+v", s.Drift)
			}
		})
	}
}

func TestAlignmentRuntimePolicy(t *testing.T) {
	goalEnv(t, true)
	root := t.TempDir()
	scope := testScope(t, "policy-observed", root)
	_, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Source: constraints.SourceCLI, Text: "edit the login page", Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"login/**"}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	observe := func() map[string]any {
		t.Helper()
		s, err := constraints.Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		value, _ := fields["alignment_policy"].(map[string]any)
		return value
	}
	if got := observe(); got != nil {
		t.Fatalf("new state already has hook observation: %v", got)
	}
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "api", "route.go"), "content": "package api"})
	logger := log.New(io.Discard, "", 0)
	if r := LocalGate(context.Background(), io.Discard, logger, denyContract{}, scope, root, "Write", in, "warn"); r.Handled {
		t.Fatalf("expected Warn to pass drift: %+v", r)
	}
	first := observe()
	if first["mode"] != "notify" || first["source"] != "default" || first["observed_at"] == nil {
		t.Fatalf("expected Warn observation, got %v", first)
	}
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{
		LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock},
	}); err != nil {
		t.Fatal(err)
	}
	if got := observe(); got["mode"] != "notify" || got["observed_at"] != first["observed_at"] {
		t.Fatalf("changing config rewrote a hook observation: %v", got)
	}
	if r := LocalGate(context.Background(), io.Discard, logger, denyContract{}, scope, root, "Write", in, "block"); r.Handled || r.Notification != "" {
		t.Fatalf("Block applied a decision before the Model Judge: %+v", r)
	}
	if got := observe(); got["mode"] != "block" || got["source"] != "config" {
		t.Fatalf("expected Block observation, got %v", got)
	}
}

func TestAlignmentSteeringUsesTheModelFinding(t *testing.T) {
	root, scope := driftSession(t, "alignment-steering", devconfig.LocalActionNotify)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	a := goalJudgeAgent{contract: denyContract{}}
	if stopped, out, note := goalJudgeCall(t, a, scope, root, "api/route.go", "change", "first"); stopped || out != "" || note != "" {
		t.Fatalf("steering arrived before the model result: %q %q", out, note)
	}
	if stopped, _, note := goalJudgeCall(t, a, scope, root, "src/login/page.go", "change", "next"); stopped ||
		!strings.Contains(note, "api/route.go") || !strings.Contains(note, "OpenBox goal check") {
		t.Fatalf("steering dropped its model evidence: %q", note)
	}
}

func TestLocalNotifyDoesNotSoftenManualConstraints(t *testing.T) {
	goalEnv(t, true)
	root, _ := seedLocalChecks(t, "notify-mixed")
	scope := testScope(t, "notify-mixed", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		c := s.Extracted.Constraints[1]
		c.Source = constraints.SourceCLI
		s.Accepted.Constraints = append(s.Accepted.Constraints, c)
		s.Extracted.Constraints = append(s.Extracted.Constraints[:1], s.Extracted.Constraints[2:]...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend/src/x.ts"), "content": "x"})
	var out bytes.Buffer
	r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Write", in, "mixed-call")
	var line map[string]any
	if !r.Handled || json.Unmarshal(out.Bytes(), &line) != nil {
		t.Fatalf("result %+v stdout %s", r, out.String())
	}
	if line["decision"] != "deny" {
		t.Fatalf("manual constraint did not deny: %v", line)
	}
	hso, _ := line["hookSpecificOutput"].(map[string]any)
	note, _ := hso["additionalContext"].(string)
	if !strings.Contains(note, "C-3") || strings.Contains(note, "C-2") {
		t.Fatalf("notification did not respect provenance: %s", note)
	}
	s, _ := constraints.Load(scope)
	if len(s.Pending) != 1 || s.Pending["C-2"].ID == "" {
		t.Fatalf("pending: %+v", s.Pending)
	}
}

func TestLocalNotifyAfterBlockPreservesLongConstraintWarning(t *testing.T) {
	goalEnv(t, true)
	root, _ := seedLocalChecks(t, "notify-after-block")
	scope := testScope(t, "notify-after-block", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Constraints[1].Text = strings.Repeat("do not change the backend; ", 150)
		s.Extracted.Constraints[2].Text = strings.Repeat("only work on frontend code; ", 150)
		s.Extracted.Goal = constraints.Goal{Text: strings.Repeat("update the login page; ", 150), Source: constraints.SourceExtracted,
			Status: constraints.GoalActive, Revision: 1, AreaPaths: []string{"example-fe/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "example-backend/src/x.ts"), "content": "x"})
	var out bytes.Buffer
	logger := log.New(io.Discard, "", 0)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	if r := LocalGate(context.Background(), &out, logger, denyContract{}, scope, root, "Write", in, "block-call"); !r.Handled {
		t.Fatalf("block did not deny: %+v", r)
	}
	before, _ := constraints.Load(scope)
	// The constraint deny wins: the call's first drift signal is neither
	// asked nor recorded as a reminder.
	if len(before.Pending) != 2 || before.Drift.PendingQuestion != nil || before.Drift.Reminded != nil || before.Interruptions.Total != 1 {
		t.Fatalf("missing block state: %+v", before)
	}
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionNotify}}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	r := LocalGate(context.Background(), &out, logger, denyContract{}, scope, root, "Write", in, "notify-call")
	if r.Handled || out.Len() != 0 {
		t.Fatalf("notify denied: %+v stdout %s", r, out.String())
	}
	for _, want := range []string{"extracted constraint", "do not change the backend", "Check whether this detection is correct"} {
		if !strings.Contains(r.Notification, want) {
			t.Errorf("long notification lost %q: %s", want, r.Notification)
		}
	}
	after, _ := constraints.Load(scope)
	if len(after.Pending) != 0 || after.Drift.PendingQuestion != nil || after.Interruptions.Total != before.Interruptions.Total {
		t.Fatalf("notification retained pending acknowledgements or counted an interruption: %+v", after)
	}
}

func TestUnresolvedPlanLetsEditsThroughAndKeepsExistingRules(t *testing.T) {
	for _, mode := range []string{devconfig.LocalActionBlock, devconfig.LocalActionNotify} {
		t.Run(mode, func(t *testing.T) {
			goalEnv(t, true)
			root, _ := seedLocalChecks(t, "new-task")
			scope := testScope(t, "new-task", root)
			if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: mode}}); err != nil {
				t.Fatal(err)
			}
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				s.Extracted.Goal = constraints.Goal{Source: constraints.SourceCLI, Text: "Update the old login task", Revision: 1, Status: constraints.GoalActive,
					AreaPaths: []string{"old-login/**"}}
				c := s.Extracted.Constraints[1]
				c.Source = constraints.SourceCLI
				s.Accepted.Constraints = []constraints.Constraint{c}
				s.Extracted.Constraints = nil
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// A plan OpenBox could not read: the developer's words are queued.
			if _, err := constraints.QueueIntent(scope, "new-turn", "/ak-cook implement this plan", "/ak-cook implement this plan", constraints.IntentSourcePlan, true); err != nil {
				t.Fatal(err)
			}
			logger := log.New(io.Discard, "", 0)
			call := func(path, id string, out io.Writer) LocalGateResult {
				t.Helper()
				input, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, path), "content": "fixture"})
				return LocalGate(context.Background(), out, logger, denyContract{}, scope, root, "Write", input, id)
			}
			var out bytes.Buffer
			result := call("example-fe/src/new.ts", "new", &out)
			if result.Handled || out.Len() != 0 {
				t.Fatalf("old goal handled the edit: %+v %s", result, &out)
			}
			// Nothing holds the edit while the new goal is read, in either
			// mode, and nothing about the old goal is said.
			if strings.Contains(result.Notification, "plan") || strings.Contains(result.Notification, "old login") {
				t.Fatalf("missing plan note: %+v", result)
			}
			s, err := constraints.Load(scope)
			if err != nil || len(constraints.PendingDriftQuestions(s)) != 0 {
				t.Fatalf("old drift question recorded: %+v, error: %v", s.Drift, err)
			}
			if denied := call("example-backend/src/new.ts", "protected", &out); !denied.Handled {
				t.Fatalf("manual restriction bypassed: %+v", denied)
			}
		})
	}
}

// A structural goal-drift warning in notify mode (the default) is recorded
// as a WARN from the goal once the answer carries it; block mode's reminder
// is not a warning and records none.
func TestLocalNotifyGoalDriftRecordsAWarning(t *testing.T) {
	for _, action := range []string{devconfig.LocalActionNotify, devconfig.LocalActionBlock} {
		t.Run(action, func(t *testing.T) {
			root, scope := driftSession(t, "notify-goal-warn", action)
			warns := warnSink(t)
			scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
			a := goalJudgeAgent{contract: denyContract{}}
			goalJudgeCall(t, a, scope, root, "package.json", "{}", "goal-call")
			stopped, _, note := goalJudgeCall(t, a, scope, root, "src/login/page.ts", "fixture", "delivery")
			if stopped || note == "" {
				t.Fatalf("the model finding was not delivered: %q", note)
			}
			recs := warns()
			if action == devconfig.LocalActionBlock {
				if len(recs) != 0 {
					t.Fatalf("block mode's reminder recorded a warning: %+v", recs)
				}
				return
			}
			if len(recs) != 1 || len(recs[0].Findings) != 1 || recs[0].Findings[0].Source != WarnSourceGoal {
				t.Fatalf("WARN records = %+v; want one model goal warning", recs)
			}
		})
	}
}
