package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// demoWorkspace is the demo layout: example-backend and example-fe with the
// real legacy login form and globals.css, and the three demo checks
// compiled against it (C-1 design_tokens, C-2 deny backend, C-3 allow fe).
type demoWorkspace struct {
	root, canon string
	backendFile string
	loginForm   string
	state       State
}

func newDemoWorkspace(t *testing.T) demoWorkspace {
	t.Helper()
	isolate(t)
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "example-fe-legacy", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	root, canon := buildTree(t, map[string]string{
		"example-fe/package.json":    `{"dependencies":{"react":"19.1.0"}}`,
		"example-fe/src/globals.css": read("src/globals.css"),
		"example-fe/src/components/pages/login/organization-login-form.tsx": read("src/components/pages/login/organization-login-form.tsx"),
		"example-backend/src/auth/login-request.dto.ts":                     "export class LoginRequestDto {\n  org: string;\n}\n",
	}, nil)
	w := demoWorkspace{root: root, canon: canon,
		backendFile: filepath.Join(root, "example-backend/src/auth/login-request.dto.ts"),
		loginForm:   filepath.Join(root, "example-fe/src/components/pages/login/organization-login-form.tsx")}
	w.state = State{SessionID: "sess-decide", Tool: testTool, AgentID: testAgent, ProjectRoot: root, Extracted: Memory{Constraints: []Constraint{
		{UID: "uid-c1", ID: "C-1", Text: "follow the OpenBox design system", Source: SourceExtracted, Revision: 1,
			Check: &Check{Kind: KindDesignTokens, Status: CheckProposed, Root: canon, Allowlist: &TokenAllowlist{
				Sources: []string{canon + "/example-fe/src/globals.css"},
				Values:  []string{"#ffffff"},
				Files:   []string{canon + "/example-fe/src/**/*.{ts,tsx,css}"},
			}}},
		{UID: "uid-c2", ID: "C-2", Text: "do not change example-backend", Source: SourceExtracted, Revision: 1,
			Check: &Check{Kind: KindPathScope, Status: CheckProposed, Root: canon, Deny: []string{canon + "/example-backend/**"}}},
		{UID: "uid-c3", ID: "C-3", Text: "only work on frontend code", Source: SourceExtracted, Revision: 1,
			Check: &Check{Kind: KindPathScope, Status: CheckProposed, Root: canon, Allow: []string{canon + "/example-fe/**"}}},
	}}}
	return w
}

func editInput(path, oldS, newS string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"file_path": path, "old_string": oldS, "new_string": newS})
	return b
}

func (w demoWorkspace) backendEdit() (json.RawMessage, []FileChange) {
	in := editInput(w.backendFile, "org: string;", "organization: string;")
	return in, Normalise("Edit", in, w.root, nil)
}

func displayIDs(fs []Finding) string {
	var ids []string
	seen := map[string]bool{}
	for _, f := range fs {
		if !seen[f.DisplayID] {
			seen[f.DisplayID] = true
			ids = append(ids, f.DisplayID)
		}
	}
	return strings.Join(ids, ",")
}

// unavailableBash is a Bash write whose target cannot be known.
func unavailableBash(w demoWorkspace) (json.RawMessage, []FileChange) {
	in := json.RawMessage(`{"command":"echo hi > $OUT"}`)
	return in, Normalise("Bash", in, w.root, nil)
}

// decideAndRecord is what the hook does: decide, record under the lock.
func decideAndRecord(t *testing.T, s *State, changes []FileChange, a Attempt) Decision {
	t.Helper()
	d := Decide(*s, changes, a)
	d.Record(s, time.Now())
	return d
}

// ackInMemory applies an ack to s through the store, as the prompt does.
func ackInMemory(t *testing.T, s *State, kind string, ids ...string) AckResult {
	t.Helper()
	if _, err := Update(ScopeOf(*s), func(st *State) error { *st = *s; return nil }); err != nil {
		t.Fatal(err)
	}
	r, err := ApplyAck(ScopeOf(*s), ids, kind, "the reason")
	if err != nil {
		t.Fatal(err)
	}
	*s, _ = Load(ScopeOf(*s))
	return r
}

func TestDecide_TransitionTable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	t.Run("violation/none: deny and pending, denied again", func(t *testing.T) {
		w := newDemoWorkspace(t)
		in, ch := w.backendEdit()
		a := NewAttempt("Edit", in, "", "")
		d := decideAndRecord(t, &w.state, ch, a)
		if !d.Deny || displayIDs(d.Findings) != "C-2,C-3" {
			t.Fatalf("decision = %+v", d)
		}
		if p, ok := w.state.Pending["C-2"]; !ok || p.Result != ResultViolation || p.Attempt != a.Fingerprint || len(p.Matches) != 1 {
			t.Fatalf("pending C-2 = %+v", w.state.Pending)
		}
		if d2 := Decide(w.state, ch, NewAttempt("Edit", in, "", "")); !d2.Deny || displayIDs(d2.Findings) != "C-2,C-3" {
			t.Fatalf("retry without a reply: %+v", d2)
		}
	})
	t.Run("violation/exception: latch on the uid, latched pass, others deny", func(t *testing.T) {
		w := newDemoWorkspace(t)
		in, ch := w.backendEdit()
		decideAndRecord(t, &w.state, ch, NewAttempt("Edit", in, "", "tu-1"))
		r := ackInMemory(t, &w.state, AckException, "C-2")
		if strings.Join(r.Latched, ",") != "C-2" || len(w.state.Latches) != 1 || w.state.Latches[0].ConstraintUID != "uid-c2" {
			t.Fatalf("ack = %+v latches %+v", r, w.state.Latches)
		}
		d := Decide(w.state, ch, NewAttempt("Edit", in, "", "tu-2"))
		if !d.Deny || displayIDs(d.Findings) != "C-3" || displayIDs(d.Passed) != "C-2" {
			t.Fatalf("after exception on C-2: %+v", d)
		}
	})
	t.Run("violation/wrong: suppression of the full key, other files still deny", func(t *testing.T) {
		w := newDemoWorkspace(t)
		in, ch := w.backendEdit()
		decideAndRecord(t, &w.state, ch, NewAttempt("Edit", in, "", ""))
		ackInMemory(t, &w.state, AckWrong, "C-2", "C-3")
		if len(w.state.Suppressions) != 2 {
			t.Fatalf("suppressions = %+v", w.state.Suppressions)
		}
		d := Decide(w.state, ch, NewAttempt("Edit", in, "", ""))
		if d.Deny || len(d.Passed) != 2 || d.Passed[0].Result != ResultSuppressed {
			t.Fatalf("the suppressed match: %+v", d)
		}
		other := Normalise("Write", json.RawMessage(`{"file_path":"`+w.root+`/example-backend/src/main.ts","content":"x"}`), w.root, nil)
		if d := Decide(w.state, other, NewAttempt("Write", nil, "", "")); !d.Deny || displayIDs(d.Findings) != "C-2,C-3" {
			t.Fatalf("another file: %+v", d)
		}
	})
	t.Run("unavailable: a silent note, never a denial", func(t *testing.T) {
		w := newDemoWorkspace(t)
		in, ch := unavailableBash(w)
		d := decideAndRecord(t, &w.state, ch, NewAttempt("Bash", in, "", ""))
		if d.Deny || len(d.Findings) != 0 || len(d.Passed) == 0 {
			t.Fatalf("decision = %+v", d)
		}
		for _, f := range d.Passed {
			if f.Result != ResultUnavailable || !strings.HasPrefix(f.Reason, "not checked: ") {
				t.Fatalf("passed = %+v", f)
			}
		}
		if len(w.state.Pending) != 0 {
			t.Fatalf("a silent note left a pending finding: %+v", w.state.Pending)
		}
	})
	t.Run("suppressed: pass, trace only", func(t *testing.T) {
		w := newDemoWorkspace(t)
		_, ch := w.backendEdit()
		for _, f := range Decide(w.state, ch, Attempt{ID: "x"}).Findings {
			w.state.Suppressions = append(w.state.Suppressions, signed(t, w.state, Suppression{ConstraintUID: f.ConstraintUID, Revision: 1, CheckKind: f.Kind, Path: f.Path, Fingerprint: f.Fingerprint}))
		}
		d := Decide(w.state, ch, Attempt{ID: "y"})
		if d.Deny || d.Reason != "" || len(d.Passed) != 2 {
			t.Fatalf("suppressed: %+v", d)
		}
		for _, f := range d.Passed {
			if f.Result != ResultSuppressed {
				t.Errorf("result %q", f.Result)
			}
		}
	})
	t.Run("capped and stale: not produced locally", func(t *testing.T) {
		w := newDemoWorkspace(t)
		_, ch := w.backendEdit()
		d := Decide(w.state, ch, Attempt{ID: "z"})
		for _, f := range append(d.Findings, d.Passed...) {
			if f.Result != ResultViolation && f.Result != ResultUnavailable && f.Result != ResultSuppressed {
				t.Errorf("unexpected result %q", f.Result)
			}
		}
	})
}

// One ack never hides another finding: ack C-2 alone leaves C-3 denying.
func TestDecide_TwoFindingsAckOneStillDenies(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	w := newDemoWorkspace(t)
	in, ch := w.backendEdit()
	d := decideAndRecord(t, &w.state, ch, NewAttempt("Edit", in, "", "tu-1"))
	if displayIDs(d.Findings) != "C-2,C-3" {
		t.Fatalf("findings %s", displayIDs(d.Findings))
	}
	ackInMemory(t, &w.state, AckException, "C-2")
	d = Decide(w.state, ch, NewAttempt("Edit", in, "", "tu-2"))
	if !d.Deny || displayIDs(d.Findings) != "C-3" {
		t.Fatalf("after ack C-2: %+v", d)
	}
	if !strings.Contains(d.Reason, `C-3 "only work on frontend code"`) || strings.Contains(d.Reason, `C-2 "`) {
		t.Errorf("reason:\n%s", d.Reason)
	}
	ackInMemory(t, &w.state, AckException, "C-3")
	if d := Decide(w.state, ch, NewAttempt("Edit", in, "", "tu-3")); d.Deny {
		t.Fatalf("both acknowledged: %+v", d)
	}
}

// A latch decides what a finding means, never whether the check runs.
func TestDecide_LatchStillRunsCheck(t *testing.T) {
	w := newDemoWorkspace(t)
	w.state.Latches = []Latch{signed(t, w.state, Latch{ConstraintUID: "uid-c2", Revision: 1}), signed(t, w.state, Latch{ConstraintUID: "uid-c3", Revision: 1})}
	_, ch := w.backendEdit()
	d := Decide(w.state, ch, Attempt{ID: "a"})
	if d.Deny || displayIDs(d.Passed) != "C-2,C-3" {
		t.Fatalf("latched: %+v", d)
	}
	for _, f := range d.Passed {
		if f.Result != ResultViolation || f.ID == "" || f.Match != "example-backend/src/auth/login-request.dto.ts" {
			t.Errorf("latched finding not produced by a check run: %+v", f)
		}
	}
	// A latch on C-2 does not pass C-1's design-token finding.
	old := `<h2 className="text-card-foreground mb-6 text-xl font-semibold">`
	fe := Normalise("Edit", editInput(w.loginForm, old, strings.Replace(old, "text-card-foreground", "text-[#ff5a1f]", 1)), w.root, nil)
	if d := Decide(w.state, fe, Attempt{ID: "b"}); !d.Deny || displayIDs(d.Findings) != "C-1" {
		t.Fatalf("token finding under a C-2 latch: %+v", d)
	}
}

// passedBecause reports whether every passed finding of d names why.
func passedBecause(d Decision, why string) bool {
	for _, f := range d.Passed {
		if !strings.HasPrefix(f.Reason, why) {
			return false
		}
	}
	return len(d.Passed) > 0
}

// Extra coverage outside the Verify patterns.

func TestFindingIDAndAttemptShape(t *testing.T) {
	a := NewAttempt("Edit", json.RawMessage(`{"b":1, "a":2}`), "", "")
	b := NewAttempt("Edit", json.RawMessage(`{"a":2,"b":1}`), "", "toolu_1")
	if a.Fingerprint != b.Fingerprint || len(a.Fingerprint) != 64 || a.ID != a.Fingerprint || b.ID != "toolu_1" {
		t.Fatalf("attempts %+v %+v", a, b)
	}
	if NewAttempt("Write", json.RawMessage(`{"a":2,"b":1}`), "", "").Fingerprint == a.Fingerprint {
		t.Fatal("the tool name is not in the fingerprint")
	}
	id := FindingID("toolu_1", "uid", 2)
	if len(id) != 16 || id == FindingID("toolu_1", "uid", 3) || id == FindingID("toolu_2", "uid", 2) {
		t.Fatalf("finding id %q", id)
	}
}

func TestDenyTextQuotesConstraintAndReplies(t *testing.T) {
	w := newDemoWorkspace(t)
	_, ch := w.backendEdit()
	d := Decide(w.state, ch, Attempt{ID: "a"})
	for _, want := range []string{
		`C-2 "do not change example-backend" (your instruction, proposed check) — example-backend/src/auth/login-request.dto.ts`,
		`C-3 "only work on frontend code" (your instruction, proposed check) — example-backend/src/auth/login-request.dto.ts`,
		"Reply: ack C-2 C-3 exception <reason> | ack C-2 C-3 wrong <reason>",
	} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("deny text missing %q:\n%s", want, d.Reason)
		}
	}
}

// The deny names where the decision was made and promises nothing about
// egress: the agent reads it and may describe it in its reply, which content
// capture sends like any other reply, so "nothing was sent" would overclaim.
func TestDenyTextMakesNoEgressClaim(t *testing.T) {
	w := newDemoWorkspace(t)
	_, ch := w.backendEdit()
	d := Decide(w.state, ch, Attempt{ID: "a"})
	if header, _, _ := strings.Cut(d.Reason, "\n"); header != "OpenBox blocked this change locally:" {
		t.Errorf("deny header = %q", header)
	}
	if strings.Contains(d.Reason, "was sent") {
		t.Errorf("deny text makes an egress claim:\n%s", d.Reason)
	}
}

// An exception latch was made for one revision of a constraint: once the
// constraint changes, its findings deny again until acknowledged anew.
func TestDecide_LatchIsBoundToTheConstraintRevision(t *testing.T) {
	w := newDemoWorkspace(t)
	w.state.Latches = []Latch{signed(t, w.state, Latch{ConstraintUID: "uid-c2", Revision: 1}), signed(t, w.state, Latch{ConstraintUID: "uid-c3", Revision: 1})}
	for i := range w.state.Extracted.Constraints {
		if w.state.Extracted.Constraints[i].UID == "uid-c2" {
			w.state.Extracted.Constraints[i].Revision = 2
		}
	}
	_, ch := w.backendEdit()
	d := Decide(w.state, ch, Attempt{ID: "a"})
	if !d.Deny || displayIDs(d.Findings) != "C-2" || displayIDs(d.Passed) != "C-3" {
		t.Fatalf("after C-2 changed revision: findings %s passed %s, want C-2 denied again and C-3 still latched",
			displayIDs(d.Findings), displayIDs(d.Passed))
	}
}

// An unperformed-check acceptance answers that exact call for the rest of
// the session, and no other call or constraint.
func TestOverrideHoldsForTheExactCall(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	s := State{SessionID: "sess"}
	s.Overrides = []Override{signed(t, s, Override{Attempt: "fp", ConstraintUID: "u", At: now})}
	if overrideFor(s, "fp", "u") != 0 {
		t.Fatal("the override did not apply to its own call")
	}
	if overrideFor(s, "other", "u") != -1 || overrideFor(s, "fp", "v") != -1 {
		t.Fatal("an override applied to another call or constraint")
	}
}

// The answer key is exact: payloads that differ only in invalid UTF-8
// bytes, and a call with no working directory against one with an empty
// trailing part, never share a fingerprint.
func TestNewAttemptIsExact(t *testing.T) {
	a := NewAttempt("Bash", json.RawMessage("{\"command\":\"echo \xff\"}"), "/repo", "")
	b := NewAttempt("Bash", json.RawMessage("{\"command\":\"echo \xfe\"}"), "/repo", "")
	if a.Fingerprint == b.Fingerprint {
		t.Fatal("payloads differing in invalid UTF-8 share a fingerprint")
	}
	if NewAttempt("Bash", json.RawMessage(`{"command":"ls"}`), "", "").Fingerprint ==
		NewAttempt("Bash", json.RawMessage(`{"command":"ls"}`), "/", "").Fingerprint {
		t.Fatal("no directory and the root share a fingerprint")
	}
	if NewAttempt("Bash", json.RawMessage(`{"command":"ls"}`), "/repo", "").Fingerprint !=
		NewAttempt("Bash", json.RawMessage(`{ "command": "ls" }`), "/repo/", "").Fingerprint {
		t.Fatal("the same call written differently got another fingerprint")
	}
}
