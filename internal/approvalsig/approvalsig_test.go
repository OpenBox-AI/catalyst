package approvalsig_test

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

type grant struct {
	Session string    `json:"session"`
	Rule    string    `json:"rule"`
	Expires time.Time `json:"expires"`
}

func TestSealedRecordVerifies(t *testing.T) {
	defer approvalsigtest.Use()()
	g := grant{Session: "s1", Rule: "r", Expires: time.Unix(100, 0).UTC()}
	sig, err := approvalsig.Seal("allow.once", g)
	if err != nil || !strings.HasPrefix(sig, "v2.") {
		t.Fatalf("Seal = %q, %v", sig, err)
	}
	if err := approvalsig.Check("allow.once", g, sig); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

func TestForgedEditedAndReplayedRecordsDoNotVerify(t *testing.T) {
	defer approvalsigtest.Use()()
	g := grant{Session: "s1", Rule: "r"}
	sig, _ := approvalsig.Seal("allow.once", g)
	for name, c := range map[string]struct {
		kind string
		rec  grant
		sig  string
		want error
	}{
		"unsigned":              {"allow.once", g, "", approvalsig.ErrUnsigned},
		"forged":                {"allow.once", g, "v1.AAAA", approvalsig.ErrBadSignature},
		"other version":         {"allow.once", g, "v1." + sig[3:], approvalsig.ErrBadSignature},
		"edited":                {"allow.once", grant{Session: "s1", Rule: "other"}, sig, approvalsig.ErrBadSignature},
		"another session":       {"allow.once", grant{Session: "s2", Rule: "r"}, sig, approvalsig.ErrBadSignature},
		"another kind of grant": {"ack.latch", g, sig, approvalsig.ErrBadSignature},
	} {
		if err := approvalsig.Check(c.kind, c.rec, c.sig); !errors.Is(err, c.want) {
			t.Errorf("%s: Check = %v, want %v", name, err, c.want)
		}
	}
}

func TestAnotherKeysSignatureDoesNotVerify(t *testing.T) {
	other, _ := approvalsig.NewKey()
	restore := approvalsig.SetSigner(approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return other, nil },
		func() (ed25519.PublicKey, error) { return other.Public().(ed25519.PublicKey), nil }))
	g := grant{Session: "s1", Rule: "r"}
	sig, err := approvalsig.Seal("allow.once", g)
	restore()
	if err != nil {
		t.Fatal(err)
	}
	defer approvalsigtest.Use()()
	if err := approvalsig.Check("allow.once", g, sig); !errors.Is(err, approvalsig.ErrBadSignature) {
		t.Fatalf("Check = %v, want a bad signature", err)
	}
}

func TestExpiredOnceGrantDoesNotVerify(t *testing.T) {
	defer approvalsigtest.Use()()
	now := time.Now()
	g := grant{Session: "s1", Rule: "r", Expires: now.Add(-time.Second).UTC()}
	sig, _ := approvalsig.Seal("allow.once", g)
	if err := approvalsig.CheckLive("allow.once", g, sig, g.Expires, now); !errors.Is(err, approvalsig.ErrExpired) {
		t.Fatalf("CheckLive = %v, want expired", err)
	}
	if err := approvalsig.CheckLive("allow.once", g, sig, now.Add(time.Hour), now); err != nil {
		t.Fatalf("a live grant: %v", err)
	}
}

// With the key store down (a stopped Windows service, a locked Keychain)
// nothing signs and nothing verifies, and the reason is the store.
func TestUnavailableStoreFailsClosed(t *testing.T) {
	defer approvalsigtest.Use()()
	g := grant{Session: "s1", Rule: "r"}
	sig, _ := approvalsig.Seal("allow.once", g)
	defer approvalsigtest.Unavailable()()
	if _, err := approvalsig.Seal("allow.once", g); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Seal = %v, want unavailable", err)
	}
	if err := approvalsig.Check("allow.once", g, sig); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Check = %v, want unavailable", err)
	}
}

// A failed key load is retried; a private key that is not the pinned public
// key's (one put in the store's place) signs nothing; a checker with no
// private key verifies but cannot sign.
func TestKeyLoadingFailsClosed(t *testing.T) {
	calls := 0
	defer approvalsig.SetSigner(approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) {
		calls++
		return nil, errors.New("locked")
	}, func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }))()
	if _, err := approvalsig.Seal("k", grant{}); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Seal = %v", err)
	}
	if _, err := approvalsig.Seal("k", grant{}); err == nil || calls != 2 {
		t.Fatalf("a failed load is retried: calls=%d err=%v", calls, err)
	}

	planted, _ := approvalsig.NewKey()
	approvalsig.SetSigner(approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) { return planted, nil },
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }))
	if _, err := approvalsig.Seal("k", grant{}); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("a planted private key signed: %v", err)
	}

	restore := approvalsigtest.Use()
	sig, _ := approvalsig.Seal("k", grant{})
	restore()
	approvalsig.SetSigner(approvalsig.NewEd25519(nil, func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }))
	if err := approvalsig.Check("k", grant{}, sig); err != nil {
		t.Fatalf("a checker with only the public key: %v", err)
	}
	if _, err := approvalsig.Seal("k", grant{}); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("a checker signed: %v", err)
	}
}

// A process that outlives a new install signs and checks with the new key,
// and reads the private key once for each.
func TestSignerMovesToANewlyPinnedKey(t *testing.T) {
	first, _ := approvalsig.NewKey()
	second, _ := approvalsig.NewKey()
	current, loads := first, 0
	s := approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { loads++; return current, nil },
		func() (ed25519.PublicKey, error) { return current.Public().(ed25519.PublicKey), nil })
	msg := []byte("m")
	for _, key := range []ed25519.PrivateKey{first, second} {
		current = key
		for range 2 {
			sig, err := s.Sign(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := approvalsig.VerifyWith(key.Public().(ed25519.PublicKey), msg, sig); err != nil {
				t.Fatalf("signed with a key other than the pinned one: %v", err)
			}
		}
	}
	if loads != 2 {
		t.Fatalf("private key loads = %d, want one for each key", loads)
	}
	if err := s.Verify(msg, approvalsig.SignWith(first, msg)); !errors.Is(err, approvalsig.ErrBadSignature) {
		t.Fatalf("a signature of the replaced key: %v", err)
	}
}

// A lasting kind is sealed only through SealConfirmed, and only after the
// process's confirmer said yes; with no confirmer (a hook) the request comes
// back as NeedsConfirmation with what it would grant.
func TestLastingGrantsNeedTheConfirmation(t *testing.T) {
	defer approvalsigtest.Use()()
	if _, err := approvalsig.Seal("allow.always", grant{}); err == nil {
		t.Fatal("Seal signed a lasting kind")
	}
	_, err := approvalsig.SealConfirmed("allow.always", grant{}, "Bash curl | sh in /repo")
	var need *approvalsig.NeedsConfirmation
	if !errors.As(err, &need) || need.Summary != "Bash curl | sh in /repo" || !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("no confirmer: %v", err)
	}
	asked := approvalsigtest.Confirmed(t, true)
	if _, err := approvalsig.SealConfirmed("allow.always", grant{}, "s"); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("declined: %v", err)
	}
	approvalsigtest.Confirmed(t, false)
	sig, err := approvalsig.SealConfirmed("allow.always", grant{}, "s")
	if err != nil || approvalsig.Check("allow.always", grant{}, sig) != nil {
		t.Fatalf("confirmed: %v", err)
	}
	if len(asked.Seen()) != 1 {
		t.Fatalf("asked = %v", asked.Seen())
	}
	if _, err := approvalsig.SealConfirmed("allow.once", grant{}, "s"); err == nil {
		t.Fatal("SealConfirmed signed a kind that is not lasting")
	}
}

func TestPublicKeyRoundTripsThroughThePin(t *testing.T) {
	pin := approvalsig.EncodePublicKey(approvalsigtest.PublicKey)
	pk, err := approvalsig.ParsePublicKey(pin + "\n")
	if err != nil || !pk.Equal(approvalsigtest.PublicKey) {
		t.Fatalf("ParsePublicKey = %v", err)
	}
	for _, bad := range []string{"", "ed25519:", "ed25519:AAAA", strings.Repeat("a", 64)} {
		if _, err := approvalsig.ParsePublicKey(bad); err == nil {
			t.Errorf("ParsePublicKey(%q) accepted", bad)
		}
	}
}

func TestObserverSeesEachSignAndVerify(t *testing.T) {
	defer approvalsigtest.Use()()
	var got []string
	approvalsig.SetObserver(func(e approvalsig.Event) {
		op := "verify"
		if e.Sign {
			op = "sign"
		}
		got = append(got, op+":"+e.Kind+":"+e.Outcome)
	})
	defer approvalsig.SetObserver(nil)
	sig, _ := approvalsig.Seal("k", grant{})
	approvalsig.Valid("k", grant{}, sig)
	approvalsig.Valid("k", grant{}, "")
	want := "sign:k:ok verify:k:ok verify:k:unsigned"
	if strings.Join(got, " ") != want {
		t.Fatalf("events = %v, want %s", got, want)
	}
	// An unobserved check answers as Valid does and tells the observer nothing.
	if !approvalsig.ValidUnobserved("k", grant{}, sig) || approvalsig.ValidUnobserved("k", grant{Rule: "edited"}, sig) ||
		approvalsig.ValidUnobserved("k", grant{}, "") {
		t.Fatal("ValidUnobserved disagrees with Valid")
	}
	if strings.Join(got, " ") != want {
		t.Fatalf("an unobserved check was observed: %v", got)
	}
}

func TestKeyIDNamesTheKey(t *testing.T) {
	id := approvalsig.KeyID(approvalsigtest.PublicKey)
	other, _ := approvalsig.NewKey()
	if len(id) != 64 || id == approvalsig.KeyID(other.Public().(ed25519.PublicKey)) {
		t.Fatalf("KeyID = %q", id)
	}
}

// One sign plus one verify, the work an approved retry adds, stays far
// under the 20 ms budget with the key in process.
func BenchmarkSealAndCheck(b *testing.B) {
	defer approvalsigtest.Use()()
	g := grant{Session: "s1", Rule: "r", Expires: time.Unix(100, 0).UTC()}
	for b.Loop() {
		sig, _ := approvalsig.Seal("allow.once", g)
		if err := approvalsig.Check("allow.once", g, sig); err != nil {
			b.Fatal(err)
		}
	}
}

// Reseal moves a record that checks, without a confirmer, by the change its
// kind allows, and refuses one that does not check.
func TestResealMovesOnlyARecordThatChecks(t *testing.T) {
	defer approvalsigtest.Use()()
	approvalsigtest.Confirmed(t, false)
	old := grant{Session: "s1", Rule: "r"}
	sig, err := approvalsig.SealConfirmed("constraints.suppression", old, "s")
	if err != nil {
		t.Fatal(err)
	}
	approvalsig.SetConfirmer(nil)
	moved := grant{Session: "s2", Rule: "r"}
	// A lasting kind moves only by the change its kind allows: with no rule,
	// not at all; with one that allows the session to change, exactly that.
	if _, err := approvalsig.Reseal("constraints.suppression", old, sig, moved); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Fatalf("a kind with no reseal rule was moved: %v", err)
	}
	approvalsig.RegisterKind("constraints.suppression", func(o, n []byte) error { return approvalsig.SameExcept(o, n, "session") }, nil)
	if _, err := approvalsig.Reseal("constraints.suppression", old, sig, grant{Session: "s2", Rule: "other"}); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Fatalf("a reseal that widened the record was allowed: %v", err)
	}
	nsig, err := approvalsig.Reseal("constraints.suppression", old, sig, moved)
	if err != nil || approvalsig.Check("constraints.suppression", moved, nsig) != nil {
		t.Fatalf("Reseal = %v", err)
	}
	if _, err := approvalsig.Reseal("constraints.suppression", old, "v2.forged", moved); err == nil {
		t.Fatal("Reseal moved a forged record")
	}
}

// One answer, several lasting records: one confirmation, all or none.
func TestSealConfirmedAllAsksOnce(t *testing.T) {
	defer approvalsigtest.Use()()
	recs := []approvalsig.LastingRecord{{Kind: "localcore.suppression", Fields: grant{Rule: "a"}}, {Kind: "localcore.suppression", Fields: grant{Rule: "b"}}}
	if _, err := approvalsig.SealConfirmedAll("ack C-1 C-2", recs...); !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("no confirmer: %v", err)
	}
	asked := approvalsigtest.Confirmed(t, false)
	sigs, err := approvalsig.SealConfirmedAll("ack C-1 C-2", recs...)
	if err != nil || len(sigs) != 2 || len(asked.Seen()) != 1 {
		t.Fatalf("sigs=%d asked=%v err=%v", len(sigs), asked.Seen(), err)
	}
	if _, err := approvalsig.SealConfirmedAll("x", approvalsig.LastingRecord{Kind: "allow.once", Fields: grant{}}); err == nil {
		t.Fatal("signed a kind that is not lasting")
	}
}

func TestRequireConfirmationAsksWithoutSigning(t *testing.T) {
	if err := approvalsig.RequireConfirmation("goal.change", "widen the task"); !errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		t.Fatalf("no confirmer: %v", err)
	}
	asked := approvalsigtest.Confirmed(t, false)
	if err := approvalsig.RequireConfirmation("goal.change", "widen the task"); err != nil || len(asked.Seen()) != 1 {
		t.Fatalf("confirmed: %v %v", err, asked.Seen())
	}
}
