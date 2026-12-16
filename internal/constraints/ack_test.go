package constraints

import (
	"errors"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestParseAck_MultiIDAndMissingReason(t *testing.T) {
	cases := []struct {
		prompt string
		ids    string
		kind   string
		reason string
		ok     bool
	}{
		{`ack C-2 C-3 exception "backend DTO rename is required"`, "C-2,C-3", AckException, "backend DTO rename is required", true},
		{"ack C-2, C-3 wrong the glob is too wide", "C-2,C-3", AckWrong, "the glob is too wide", true},
		{"  ack C-1 C-1 exception legacy\n", "C-1", AckException, "legacy", true},
		{"ack C-2 exception", "", "", "", false},
		{"ack C-2 exception    ", "", "", "", false},
		{`ack C-2 exception ""`, "", "", "", false},
		{"ack exception because", "", "", "", false},
		{"ack C-2 maybe because", "", "", "", false},
		{"ack C-1234 exception r", "", "", "", false},
		{"please ack C-2 exception r", "", "", "", false},
		{"ack C-2 exception line one\nline two", "C-2", AckException, "line one line two", true},
		{"ACK c-2 c-3 Wrong in any case", "C-2,C-3", AckWrong, "in any case", true},
		{"ack C-2 exception " + strings.Repeat("x", 501), "", "", "", false},
	}
	for _, c := range cases {
		ids, kind, reason, ok := ParseAck(c.prompt)
		if ok != c.ok || strings.Join(ids, ",") != c.ids || kind != c.kind || reason != c.reason {
			t.Errorf("ParseAck(%q) = %q %q %q %v, want %q %q %q %v", c.prompt, ids, kind, reason, ok, c.ids, c.kind, c.reason, c.ok)
		}
	}
}

// storeDenied puts the workspace's state on disk after one denied backend
// edit, as the hook would leave it.
func storeDenied(t *testing.T, w *demoWorkspace) {
	t.Helper()
	in, ch := w.backendEdit()
	decideAndRecord(t, &w.state, ch, NewAttempt("Edit", in, "", "tu-1"))
	if _, err := Update(ScopeOf(w.state), func(st *State) error { *st = w.state; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestApplyAck_ExceptionLatches(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	w := newDemoWorkspace(t)
	storeDenied(t, &w)
	r, err := ApplyAck(ScopeOf(w.state), []string{"C-2", "C-3"}, AckException, "backend DTO rename is required")
	if err != nil {
		t.Fatal(err)
	}
	if want := "OpenBox: acknowledged C-2, C-3 (exception for this session); ask the agent to retry"; r.Line != want {
		t.Errorf("line = %q, want %q", r.Line, want)
	}
	s, _ := Load(ScopeOf(w.state))
	if len(s.Latches) != 2 || s.Latches[0].ConstraintUID != "uid-c2" || s.Latches[1].ConstraintUID != "uid-c3" ||
		s.Latches[0].Reason != "backend DTO rename is required" || len(s.Pending) != 0 {
		t.Fatalf("state = latches %+v pending %+v", s.Latches, s.Pending)
	}
	// An exception with nothing pending latches nothing, and says so.
	r, err = ApplyAck(ScopeOf(w.state), []string{"C-1"}, AckException, "why not")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Line, "C-1 had nothing pending; nothing was latched") || strings.Contains(r.Line, "retry") {
		t.Errorf("line = %q", r.Line)
	}
	if s, _ := Load(ScopeOf(w.state)); len(s.Latches) != 2 {
		t.Errorf("an exception without a pending violation latched: %+v", s.Latches)
	}
	// An unknown id is not an acknowledgement at all.
	if _, err := ApplyAck(ScopeOf(w.state), []string{"C-2", "C-9"}, AckException, "r"); !errors.Is(err, ErrUnknownConstraint) {
		t.Errorf("unknown id: err = %v", err)
	}
}

func TestApplyAck_WrongSuppressesOnlyFullKey(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	w := newDemoWorkspace(t)
	storeDenied(t, &w)
	if _, err := ApplyAck(ScopeOf(w.state), []string{"C-2"}, AckWrong, "the DTO is shared"); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(ScopeOf(w.state))
	if len(s.Suppressions) != 1 {
		t.Fatalf("suppressions = %+v", s.Suppressions)
	}
	sup := s.Suppressions[0]
	if sup.ConstraintUID != "uid-c2" || sup.Revision != 1 || sup.CheckKind != KindPathScope ||
		sup.Path != Canonical(w.backendFile) || len(sup.Fingerprint) != 64 {
		t.Fatalf("suppression = %+v", sup)
	}
	if _, still := s.Pending["C-3"]; !still {
		t.Error("acknowledging C-2 cleared C-3's pending finding")
	}
	// Same constraint, other file, value, revision or check kind: not
	// suppressed. Same file, other constraint: not suppressed.
	if !suppressed(s, sup.ConstraintUID, sup.Revision, sup.CheckKind, sup.Path, sup.Fingerprint) {
		t.Fatal("the recorded suppression does not match its own finding")
	}
	for _, alt := range []Suppression{
		{ConstraintUID: "uid-c2", Revision: 1, CheckKind: KindPathScope, Path: Canonical(w.backendFile) + ".bak", Fingerprint: sup.Fingerprint},
		{ConstraintUID: "uid-c2", Revision: 1, CheckKind: KindPathScope, Path: sup.Path, Fingerprint: Fingerprint(KindPathScope, "other")},
		{ConstraintUID: "uid-c2", Revision: 2, CheckKind: KindPathScope, Path: sup.Path, Fingerprint: sup.Fingerprint},
		{ConstraintUID: "uid-c2", Revision: 1, CheckKind: KindDesignTokens, Path: sup.Path, Fingerprint: sup.Fingerprint},
		{ConstraintUID: "uid-c3", Revision: 1, CheckKind: KindPathScope, Path: sup.Path, Fingerprint: sup.Fingerprint},
	} {
		if suppressed(s, alt.ConstraintUID, alt.Revision, alt.CheckKind, alt.Path, alt.Fingerprint) {
			t.Errorf("%+v is suppressed by %+v", alt, sup)
		}
	}
	in, ch := w.backendEdit()
	d := Decide(s, ch, NewAttempt("Edit", in, "", "tu-2"))
	if !d.Deny || displayIDs(d.Findings) != "C-3" || displayIDs(d.Passed) != "C-2" {
		t.Fatalf("after wrong on C-2: %+v", d)
	}
}
