package localcore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

func grantMessage(t *testing.T, g storedGrant) []byte {
	t.Helper()
	m, err := approvalsig.Message(sigGrant, g.fields(g.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A once grant moves without a new confirmation only to a new
// continuation: its expiry and everything it lets through stay.
func TestGrantResealsOnlyToANewContinuation(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	g := storedGrant{GrantID: "g-1", Kind: grantOnce, SessionID: "s-1", DecisionID: "d-1", FindingID: "f-1", RuleUID: "r",
		RuleRevisionUID: "rev", InputDigest: "in", Path: "a.go", Fingerprint: "fp", ContinuationHash: "h1",
		ExpiresAt: at.Add(10 * time.Minute), CreatedAt: at}
	prev := grantMessage(t, g)
	moved := g
	moved.ContinuationHash = "h2"
	if err := approvalsig.CheckReseal(prev, grantMessage(t, moved)); err != nil {
		t.Fatalf("the move to a new continuation was refused: %v", err)
	}
	for name, change := range map[string]func(*storedGrant){
		"expiry moved":    func(g *storedGrant) { g.ContinuationHash, g.ExpiresAt = "h2", g.ExpiresAt.Add(time.Hour) },
		"other rule":      func(g *storedGrant) { g.ContinuationHash, g.RuleUID = "h2", "other" },
		"other path":      func(g *storedGrant) { g.ContinuationHash, g.Path = "h2", "b.go" },
		"session grant":   func(g *storedGrant) { g.ContinuationHash, g.Kind = "h2", grantSessionException },
		"no continuation": func(g *storedGrant) { g.ContinuationHash = "" },
		"other session":   func(g *storedGrant) { g.ContinuationHash, g.SessionID = "h2", "s-2" },
	} {
		next := g
		change(&next)
		if err := approvalsig.CheckReseal(prev, grantMessage(t, next)); !errors.Is(err, approvalsig.ErrResealRefused) {
			t.Errorf("%s: resealed (%v)", name, err)
		}
	}
	session := g
	session.Kind, session.ContinuationHash, session.ExpiresAt = grantSessionException, "", time.Time{}
	reHashed := session
	reHashed.ContinuationHash = "h2"
	if err := approvalsig.CheckReseal(grantMessage(t, session), grantMessage(t, reHashed)); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Errorf("a session exception took a continuation: %v", err)
	}
}

// A suppression is never moved, so it is never resealed.
func TestSuppressionIsNeverResealed(t *testing.T) {
	sp := storedSuppression{RuleUID: "r", RuleRevisionUID: "rev", Repo: "/work", Path: "a.go", Fingerprint: "fp", CreatedAt: time.Unix(1, 0).UTC()}
	m, _ := approvalsig.Message(sigSuppression, sp.fields())
	if err := approvalsig.CheckReseal(m, m); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Fatalf("a suppression was resealed: %v", err)
	}
}

func TestAcknowledgementRecordsDescribeTheirSignedFields(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	g := storedGrant{GrantID: "g-1", Kind: grantOnce, SessionID: "s-1", DecisionID: "d-1", FindingID: "f-1", RuleUID: "rule-x",
		RuleRevisionUID: "rev-3", Path: "a.go", Fingerprint: "fp", ContinuationHash: "h1", ExpiresAt: at, CreatedAt: at}
	sp := storedSuppression{RuleUID: "rule-y", RuleRevisionUID: "rev-1", Repo: "/work", Path: "b.go", CheckKind: "regex",
		Fingerprint: "fp-2", FindingID: "f-2", CreatedAt: at}
	gm := grantMessage(t, g)
	sm, _ := approvalsig.Message(sigSuppression, sp.fields())
	for _, tc := range []struct {
		msg  []byte
		want []string
	}{
		{gm, []string{"Once", `"rule-x"`, `"rev-3"`, `"a.go"`, `"s-1"`, "1970-01-01T00:01:40Z"}},
		{sm, []string{`"rule-y"`, `"rev-1"`, `"b.go"`, `"fp-2"`, `"/work"`}},
	} {
		text, err := approvalsig.Describe(tc.msg)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%q lacks %s", text, w)
			}
		}
	}
}
