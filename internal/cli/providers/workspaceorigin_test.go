package providers

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/sessionorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestWorkspaceOriginHooks(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		t.Run(tool, func(t *testing.T) {
			parent := sessionorigin.Evidence{Identity: sessionorigin.Identity{Provider: tool, Profile: "same", ID: "parent", Ref: "ref-parent"}}
			parent.Add(sessionorigin.Fact{Kind: sessionorigin.Launch})
			child := sessionorigin.Evidence{Identity: sessionorigin.Identity{Provider: tool, Profile: "same", ID: "child", Ref: "ref-child"}}
			r := trace.Record{Provider: tool, Stage: trace.StageHookIn, SessionID: "parent", SessionRef: "ref-parent", EventType: "SubagentStart", Outcome: "ok", Detail: map[string]any{"subagent_id": "child"}}
			want := "subagent"
			if tool == "muse" {
				r.SessionID, r.SessionRef = "child", "ref-child"
				r.Detail = map[string]any{"background_observer": true}
				want = "background"
			}
			hooks := func(tool string, visit func(trace.Record)) { visit(r); visit(r) }
			got := WorkspaceOrigins([]sessionorigin.Evidence{parent, child}, hooks)
			if got[0].Origin != "user" || got[1].Origin != want || (want == "subagent" && got[1].ParentRef != "ref-parent") {
				t.Fatal(got)
			}
			r.SessionRef = "unrelated"
			if got := WorkspaceOrigins([]sessionorigin.Evidence{parent, child}, hooks); got[1].Origin != "unknown" {
				t.Fatal(got)
			}
			r.SessionRef = ""
			other := child
			other.Profile, other.Ref = "other", "other-ref"
			if got := WorkspaceOrigins([]sessionorigin.Evidence{parent, child, other}, hooks); got[1].Origin != "unknown" || got[2].Origin != "unknown" {
				t.Fatal(got)
			}
			child.Archive = "backup"
			if got := WorkspaceOrigins([]sessionorigin.Evidence{child}, func(string, func(trace.Record)) { t.Fatal("archive queried live hooks") }); got[0].Origin != "unknown" {
				t.Fatal(got)
			}
		})
	}
}

// A fourth provider needs only a native conversation reader. It cannot
// promote unrelated profiles, archived records or inherited child context.
func TestExternalConversationReaderContract(t *testing.T) {
	t.Setenv("OPENBOX_AGENT_ID", "current")
	t.Setenv("OPENBOX_CONFIG", t.TempDir()+"/unconfigured.json")
	root := t.TempDir()
	const tool = "future"
	row := func(id string) sessionorigin.Evidence {
		return sessionorigin.Evidence{Identity: sessionorigin.Identity{Provider: tool, ID: id, Ref: "ref-" + id, Profile: "current", Checkout: root}}
	}
	entries := []sessionorigin.Evidence{row("human"), row("unknown"), row("old"), row("duplicate"), row("duplicate"), row("backup"), row("child"), row("scan"), row("bound"), row("missing")}
	entries[2].Profile = "old"
	entries[4].Ref = "ref-other"
	entries[5].Archive = "backup"
	entries[6].Add(sessionorigin.Fact{Kind: sessionorigin.Child, Parent: "human"})
	entries[7].Add(sessionorigin.Fact{Kind: sessionorigin.Background})
	entries[8].Add(sessionorigin.Fact{Kind: sessionorigin.Launch})
	entries[9].Checkout = ""
	calls := 0
	got := workspaceOrigins(entries, nil, func(name string) conversationReader {
		if name != tool {
			t.Fatal(name)
		}
		return func(ids map[string]string) map[string]bool {
			calls++
			if len(ids) != 2 || ids["human"] != root || ids["unknown"] != root {
				t.Fatal(ids)
			}
			return map[string]bool{"human": true, "unknown": false, "old": true, "child": true, "unlisted": true}
		}
	})
	if calls != 1 {
		t.Fatal(calls)
	}
	for i, want := range []string{"user", "unknown", "unknown", "unknown", "unknown", "unknown", "subagent", "background", "user", "unknown"} {
		if got[i].Origin != want {
			t.Errorf("row %d: got %+v, want %s", i, got[i], want)
		}
	}
	if got[0].Reason != "provider_user" || got[6].ParentRef != "ref-human" {
		t.Fatal(got)
	}
}
