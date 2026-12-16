package hookflow

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestDeliverNotices(t *testing.T) {
	finding := AgentNotice{Kind: NoticeFinding, Ref: "rule-7", Subject: "Write", Reason: "Outside scope.", Next: "Use the permitted directory."}
	gap := AgentNotice{Kind: NoticeGap, Source: "hook", Ref: "hook-unavailable", Subject: "PreToolUse", Reason: "The check could not finish.", Next: "Check the action.", ReasonCode: "hook_fault"}
	note := AgentNotice{Kind: NoticeNote, Reason: "Reminder text."}
	const findingText = "OpenBox warning [rule-7] about Write.\nWhy: Outside scope.\nNext: Use the permitted directory."
	const gapText = "OpenBox warning [hook-unavailable] about PreToolUse.\nWhy: The check could not finish.\nNext: Check the action."
	record := GapRecord{Source: "hook", Ref: "hook-unavailable", Hook: "PreToolUse", ToolKind: "shell", ReasonCode: "hook_fault"}
	for _, tc := range []struct {
		name                   string
		notices                []AgentNotice
		personal, organization string
		gaps                   []GapRecord
	}{
		{"finding", []AgentNotice{finding}, findingText, findingText, nil},
		{"gap", []AgentNotice{gap}, "", gapText, []GapRecord{record}},
		{"note", []AgentNotice{note}, note.Reason, note.Reason, nil},
		{"finding and gap", []AgentNotice{finding, gap}, findingText, JoinNotes(findingText, gapText), []GapRecord{record}},
		{"mixed order", []AgentNotice{gap, note, finding}, JoinNotes(note.Reason, findingText), JoinNotes(gapText, JoinNotes(note.Reason, findingText)), []GapRecord{record}},
	} {
		for _, personal := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/personal=%t", tc.name, personal), func(t *testing.T) {
				want := tc.organization
				if personal {
					want = tc.personal
				}
				text, gaps := DeliverNotices(personal, "PreToolUse", "shell", tc.notices)
				if text != want || !slices.Equal(gaps, tc.gaps) {
					t.Fatalf("text %q, gaps %+v; want %q, %+v", text, gaps, want, tc.gaps)
				}
			})
		}
	}
}

func TestGapRecordHasNoContent(t *testing.T) {
	const marker = "MARKER-7f3a"
	gap := AgentNotice{Kind: NoticeGap, Source: marker, Ref: marker, Subject: marker, Reason: marker, Next: marker, ReasonCode: "made up"}
	_, records := DeliverNotices(true, marker, marker, []AgentNotice{gap})
	if len(records) != 1 || records[0].ReasonCode != "other" || strings.Contains(fmt.Sprintf("%+v", records), marker) {
		t.Fatalf("unexpected gap metadata %+v", records)
	}
}

func TestNoAgentWarningTextOutsideDelivery(t *testing.T) {
	gomod, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(strings.TrimSpace(string(gomod)))
	owner := filepath.Join(root, "internal", "adapters", "common", "hookflow", "agent-notice.go")
	for _, tree := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if path == owner || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(data), "OpenBox warning [") || strings.Contains(string(data), "warningText(") {
				t.Errorf("%s formats agent warnings outside DeliverNotices", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestGapRecordWrittenContentFree(t *testing.T) {
	dir := withTraceDir(t)
	const marker = "MARKER-7f3a"
	a := NewTraceActivity("codex", "PostToolUse")
	a.Tool = marker
	n := AgentNotice{Kind: NoticeGap, Source: "observation", Ref: "worktree-observation", Subject: marker, Reason: marker, Next: marker, ReasonCode: "observation_unmeasured"}
	_, gaps := DeliverNotices(true, a.Hook, "shell", []AgentNotice{n, n})
	writeGapRecords(a, gaps)
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("gap records %v: %v", rows, err)
	}
	for _, r := range rows {
		if r.Stage != trace.StageNoticeGap || r.HookInvocationID != a.InvocationID || len(r.Detail) != 5 || r.Detail["source"] != "observation" || r.Detail["ref"] != "worktree-observation" || r.Detail["hook"] != "PostToolUse" || r.Detail["tool_kind"] != "shell" || r.Detail["reason_code"] != "observation_unmeasured" || strings.Contains(fmt.Sprintf("%+v %+v", r, r.Activity), marker) {
			t.Fatalf("unexpected gap record: %+v", r)
		}
	}
}

func TestPersonalWorktreeFindingsSurvivePartialCoverage(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "Keep private files untouched", constraints.SourceCLI)
		_, err := constraints.EditCheck(s, "C-1", constraints.CheckEdit{Kind: constraints.KindPathScope, Deny: []string{"private"}, SetDeny: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := NewTraceActivity(f.scope.Provider, "PostToolUse").WithScope(f.scope)
	a.Tool = "Bash"
	path := filepath.Join(f.root, "private", "a.txt")
	e := WorktreeEffect{Outcome: "partial", Reason: "coverage_limited", pathGap: true, Changes: []constraints.FileChange{{Path: path, CanonicalPath: path, Op: constraints.OpWrite, Coverage: constraints.CoverageFull}}}
	dir := withTraceDir(t)
	e.record(discard(), f.scope, a, WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: a.Tool, ID: "call"}, nil)
	text, _ := DeliverNotices(true, a.Hook, "shell", append(e.Findings, e.Gaps...))
	if !strings.Contains(text, "C-1") || strings.Contains(text, "coverage_limited") {
		t.Fatalf("mixed worktree result %q", text)
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool {
		return r.Stage == trace.StageNoticeGap && r.Detail["source"] == "observation"
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("worktree gap records %+v, %v", rows, err)
	}
}
