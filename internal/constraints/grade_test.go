package constraints

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// Drift grades each change: a readable change outside the goal's area is
// proven and asks, and so is an MCP write naming a local path there; a
// change drift could not read is unknown and asks. An MCP call only a name
// says writes changes no local file at all: drift has nothing to ask about
// (the goal check sees it as an external action).
func TestEvaluateDriftGradesEachChange(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-grades"
	goalState(t, sid, ws, loginArea)
	s, _ := Load(sc(sid))

	if outside := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); !outside.Asks() {
		t.Fatalf("a readable change outside the area: %+v", outside)
	}
	shell := json.RawMessage(`{"command":"echo hi > $OUT"}`)
	if unknown := EvaluateDrift(s, Normalise("Bash", shell, ws, nil), DriftConfig{}); !unknown.Asks() || !unknown.Unavailable {
		t.Fatalf("an unreadable shell write: %+v", unknown)
	}
	named := Normalise("mcp__notes__write_entry", json.RawMessage(`{"path":"`+filepath.Join(fe, "src", "api", "notes.md")+`"}`), ws, nil)
	if r := EvaluateDrift(s, named, DriftConfig{}); len(named) != 1 || !r.Asks() {
		t.Fatalf("an MCP write naming a local path outside the area: %+v %+v", named, r)
	}
	nameOnly := Normalise("mcp__docs__update_page", json.RawMessage(`{"title":"x"}`), ws, nil)
	if r := EvaluateDrift(s, nameOnly, DriftConfig{}); len(nameOnly) != 0 || r.Asks() {
		t.Errorf("an MCP call only its name says writes: %+v %+v", nameOnly, r)
	}
}

// An authored constraint has nothing to find on an MCP call that changes
// no local file, where a path written by a tool that is understood is
// denied.
func TestDecideFindsNothingOnAnExternalAction(t *testing.T) {
	w := newDemoWorkspace(t)
	in := json.RawMessage(`{"title":"x"}`)
	if d := Decide(w.state, Normalise("mcp__docs__update_page", in, w.root, nil), NewAttempt("mcp__docs__update_page", in, "", "tu-1")); d.Deny || len(d.Findings)+len(d.Passed) != 0 {
		t.Fatalf("an external action: %+v", d)
	}
	_, edit := w.backendEdit()
	if d := Decide(w.state, edit, Attempt{ID: "a"}); !d.Deny {
		t.Fatal("the same path written by Edit was not denied")
	}
}
