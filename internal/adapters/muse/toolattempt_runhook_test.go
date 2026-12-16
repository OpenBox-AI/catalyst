package muse

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestGoalAttempt_RunHook_FoldedChildrenKeepSeparateNativeIdentity(t *testing.T) {
	goalEnv(t)
	const parent = "goal-attempt-parent"
	root := goalRepo(t, parent)
	scope := museScope(t, parent, root)
	lc := lifecycle{Dir: lifecycleDir(DefaultSpoolDir())}
	path := filepath.Join(root, "src/login/result.txt")
	event := map[string]any{
		"tool_name": "write_file", "tool_use_id": "child-local-id",
		"tool_input": map[string]string{"path": path, "content": "result"},
	}
	for _, child := range []string{"child-one", "child-two"} {
		lc.saveLink(subagentLink{ChildSessionID: child, ParentSessionID: parent, AgentID: child + "-agent"})
		out := hookflowtest.PreviousPreTool(t, scope, outputContract{}, payload("PreToolUse", child, root, event), child, child+"-agent")
		if strings.Contains(out, `"decision":"deny"`) {
			t.Fatalf("folded child %s unexpectedly denied: %s", child, out)
		}
	}
	load := func() constraints.State {
		t.Helper()
		s, err := constraints.Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := load(); len(s.ToolAttempts) != 2 || len(s.Drift.FilesInSegment) != 0 {
		t.Fatalf("folded preflights collided: %+v", s.ToolAttempts)
	}
	event["tool_response"] = map[string]any{"filePath": path, "structuredPatch": []any{}}
	runHook(t, "PostToolUseFailure", payload("PostToolUseFailure", "child-two", root, event))
	runHook(t, "PostToolUse", payload("PostToolUse", "child-one", root, event))
	s := load()
	if !slices.Equal(s.Drift.FilesInSegment, []string{path}) || len(s.ToolAttempts) != 1 {
		t.Fatalf("folded outcomes were not settled independently: %v %+v", s.Drift.FilesInSegment, s.ToolAttempts)
	}
	for _, a := range s.ToolAttempts {
		if a.Phase != constraints.AttemptUnresolved || !a.Dispatched || !slices.Equal(a.Paths, []string{path}) {
			t.Fatalf("failed child gained a completed effect: %+v", a)
		}
	}
}
