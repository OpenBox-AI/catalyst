package constraints

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// The action digest is keyed per session by a random salt kept in the
// session's state: the same action gives one digest within a session and
// unrelated digests across sessions, and nothing a trace record carries (the
// session id, the action hash) reproduces it.
func TestSessionActionDigestIsSaltedPerSession(t *testing.T) {
	isolate(t)
	action := TextHash("Bash\x00/work\x00{\"command\":\"rm -rf build\"}")
	digest := func(sid string) (string, State) {
		t.Helper()
		scope := sc(sid)
		if _, err := Update(scope, func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
			t.Fatal(err)
		}
		s, err := Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		d := SessionActionDigest(t.Context(), scope, s, action)
		after, err := Load(scope)
		if err != nil {
			t.Fatal(err)
		}
		return d, after
	}
	a1, stateA := digest("sess-digest-a")
	b, stateB := digest("sess-digest-b")
	if len(a1) != 32 || len(b) != 32 {
		t.Fatalf("digests %q, %q", a1, b)
	}
	if a1 == b {
		t.Fatal("the same action in two sessions gave the same digest")
	}
	if len(stateA.ActionSalt) != 2*actionSaltBytes || stateA.ActionSalt == stateB.ActionSalt {
		t.Fatalf("salts %q, %q", stateA.ActionSalt, stateB.ActionSalt)
	}
	// The stored salt is reused: the same action again gives the same digest.
	if again := SessionActionDigest(t.Context(), sc("sess-digest-a"), stateA, action); again != a1 {
		t.Fatalf("repeat digest %q, want %q", again, a1)
	}
	if other := SessionActionDigest(t.Context(), sc("sess-digest-a"), stateA, TextHash("Bash\x00/work\x00{\"command\":\"ls\"}")); other == a1 {
		t.Fatal("two actions gave one digest")
	}
	// Nothing in the record derives it: neither the action hash itself nor a
	// key made from the session id.
	for _, guess := range []string{action[:32], keyed(TextHash("sess-digest-a"), action), keyed(TextHash(sc("sess-digest-a").Key()), action)} {
		if guess == a1 {
			t.Fatalf("digest reproduced from record fields: %q", guess)
		}
	}
	if strings.Contains(a1, action) {
		t.Fatal("digest carries the action hash")
	}
}

// A session with no stored state, or one whose state was lost, gets no
// digest and no state is written for it.
func TestSessionActionDigestNeedsAReadableState(t *testing.T) {
	isolate(t)
	scope := sc("sess-digest-none")
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if d := SessionActionDigest(t.Context(), scope, s, TextHash("x")); d != "" {
		t.Fatalf("digest without state: %q", d)
	}
	if after, err := Load(scope); err != nil || !after.CreatedAt.IsZero() {
		t.Fatalf("state was created: %+v, %v", after, err)
	}
	lost := State{CreatedAt: s.CreatedAt.AddDate(1, 0, 0), Recovery: &Recovery{Reason: "unreadable"}}
	if d := SessionActionDigest(t.Context(), scope, lost, TextHash("x")); d != "" {
		t.Fatalf("digest for a lost state: %q", d)
	}
	if d := actionDigest("not-hex", TextHash("x")); d != "" {
		t.Fatalf("digest with a malformed salt: %q", d)
	}
}

func keyed(key, action string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(action))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}
