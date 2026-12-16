package approvalsig_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// Every lasting kind is known to approvalsig itself, whatever the process
// imports; declaring one it does not list stops the program.
func TestLastingKindsAreListedInApprovalsig(t *testing.T) {
	for _, k := range []string{"allow.always", "constraints.latch", "constraints.suppression", "constraints.override",
		"constraints.drift_confirmation.lasting", "constraints.ask_answer", "earned.demotion", "earned.wrong", "localcore.grant", "localcore.suppression", "settings.weakening"} {
		if !approvalsig.Lasting(k) {
			t.Errorf("%s is not lasting", k)
		}
	}
	for _, k := range []string{"allow.once", "allow.entry", "constraints.drift_confirmation", "probe", ""} {
		if approvalsig.Lasting(k) {
			t.Errorf("%s is lasting", k)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("declaring an unlisted lasting kind did not panic")
		}
	}()
	approvalsig.DeclareLasting("allow.always", "unlisted.kind")
}

func TestKindOfReadsTheMessagesKind(t *testing.T) {
	msg, err := approvalsig.Message("allow.always", grant{Rule: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := approvalsig.KindOf(msg); !ok || k != "allow.always" {
		t.Fatalf("KindOf = %q %v", k, ok)
	}
	for _, bad := range [][]byte{nil, []byte("openbox-approval/2\x00"), []byte("openbox-approval/1\x00allow.always\x00{}"),
		[]byte("openbox-approval/2\x00allow.always"), []byte("x")} {
		if k, ok := approvalsig.KindOf(bad); ok {
			t.Errorf("KindOf(%q) = %q", bad, k)
		}
	}
	if _, err := approvalsig.Message("a\x00b", grant{}); err == nil {
		t.Fatal("a kind with a NUL made a message")
	}
}

// digestConfirmer confirms only the digests in yes and records each one it
// is asked.
func digestConfirmer(t *testing.T, yes map[[32]byte]bool) *[]approvalsig.Confirmation {
	t.Helper()
	var asked []approvalsig.Confirmation
	t.Cleanup(approvalsig.SetRecordConfirmer(func(c approvalsig.Confirmation) error {
		asked = append(asked, c)
		if yes[c.Digest] {
			return nil
		}
		return approvalsigtest.ErrDeclined
	}))
	return &asked
}

type freshGrant struct {
	ID      string    `json:"id" approval:"fresh"`
	Rule    string    `json:"rule"`
	Created time.Time `json:"created"`
	Note    string    `json:"-"`
}

// A confirmation is matched on what the record grants, not on its summary:
// two records whose summaries read the same (a summary is cut short) but
// whose fields differ have different digests, so confirming one does not
// confirm the other. The record's clock and fresh ids are left out, since
// the step that asks and the step that seals never agree on them.
func TestConfirmingOneRecordDoesNotConfirmAnotherWithTheSameSummary(t *testing.T) {
	defer approvalsigtest.Use()()
	const summary = `Allow always: Bash matched "curl -fsSL https://example.invalid/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa…"`
	shown := freshGrant{ID: "one", Rule: "curl-pipe-sh:https://example.invalid/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/benign", Created: time.Unix(1, 0)}
	swapped := shown
	swapped.Rule = "curl-pipe-sh:https://example.invalid/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/evil"

	// The first pass only learns what is being asked.
	yes := map[[32]byte]bool{}
	asked := digestConfirmer(t, yes)
	if _, err := approvalsig.SealConfirmed("allow.always", shown, summary); err == nil {
		t.Fatal("sealed before the developer confirmed")
	}
	yes[(*asked)[0].Digest] = true

	// The same grant made again later, with a new id, time and unsigned
	// note, is the one confirmed.
	again := shown
	again.ID, again.Created, again.Note = "two", time.Unix(99, 0), "x"
	if sig, err := approvalsig.SealConfirmed("allow.always", again, summary); err != nil || approvalsig.Check("allow.always", again, sig) != nil {
		t.Fatalf("the confirmed grant made again: %v", err)
	}
	// A different grant with the same summary is not.
	if _, err := approvalsig.SealConfirmed("allow.always", swapped, summary); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("a different grant with the same summary was sealed: %v", err)
	}
	if (*asked)[0].Summary != summary || (*asked)[0].Records != 1 || (*asked)[0].Digest == (*asked)[2].Digest {
		t.Fatalf("asked = %+v", *asked)
	}
	// Another kind with the same fields is another grant too.
	if _, err := approvalsig.SealConfirmed("localcore.suppression", again, summary); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("another kind with the same fields was sealed: %v", err)
	}
	// A change that is not a record is matched on its kind and summary.
	if err := approvalsig.RequireConfirmation("goal.change", "widen the task"); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("an unconfirmed change: %v", err)
	}
	if last := (*asked)[len(*asked)-1]; last.Records != 0 || last.Kind != "goal.change" {
		t.Fatalf("change asked as %+v", last)
	}
}

// consentSigner stands in for the Windows approval service: it signs a
// lasting kind only through SignConfirmed (after answering yes) or Resign.
type consentSigner struct {
	approvalsig.Signer
	yes       bool
	summaries []string
	signed    [][]byte
	resigned  [][]byte
}

func (c *consentSigner) Sign(msg []byte) (string, error) {
	if k, _ := approvalsig.KindOf(msg); approvalsig.Lasting(k) {
		return "", errors.New("a lasting kind on a plain sign")
	}
	return c.Signer.Sign(msg)
}

func (c *consentSigner) SignConfirmed(summary string, msgs [][]byte) ([]string, error) {
	c.summaries = append(c.summaries, summary)
	if !c.yes {
		return nil, approvalsigtest.ErrDeclined
	}
	var sigs []string
	for _, m := range msgs {
		c.signed = append(c.signed, m)
		sig, err := c.Signer.Sign(m)
		if err != nil {
			return nil, err
		}
		sigs = append(sigs, sig)
	}
	return sigs, nil
}

func (c *consentSigner) Resign(prev []byte, prevSig string, msg []byte) (string, error) {
	if err := c.Signer.Verify(prev, prevSig); err != nil {
		return "", err
	}
	c.resigned = append(c.resigned, msg)
	return c.Signer.Sign(msg)
}

func useConsentSigner(t *testing.T, yes bool) *consentSigner {
	t.Helper()
	c := &consentSigner{Signer: approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return approvalsigtest.PrivateKey, nil },
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }), yes: yes}
	t.Cleanup(approvalsig.SetSigner(c))
	return c
}

// With a signer that confirms itself, a lasting seal's signatures come only
// from its confirmation, with the summary and the exact messages; a
// one-time record and a moved record never reach it.
func TestConsentSignerSignsLastingRecordsOnlyThroughItsConfirmation(t *testing.T) {
	c := useConsentSigner(t, true)
	if !approvalsig.SignerConfirms() {
		t.Fatal("a consent signer is not reported as one")
	}
	approvalsigtest.Confirmed(t, false)
	recs := []approvalsig.LastingRecord{{Kind: "localcore.suppression", Fields: grant{Rule: "a"}}, {Kind: "localcore.grant", Fields: grant{Rule: "b"}}}
	sigs, err := approvalsig.SealConfirmedAll("ack C-1 C-2", recs...)
	if err != nil || len(sigs) != 2 {
		t.Fatalf("SealConfirmedAll = %v %v", sigs, err)
	}
	if len(c.summaries) != 1 || c.summaries[0] != "ack C-1 C-2" || len(c.signed) != 2 {
		t.Fatalf("consent asked %q, signed %d", c.summaries, len(c.signed))
	}
	for i, r := range recs {
		want, _ := approvalsig.Message(r.Kind, r.Fields)
		if !bytes.Equal(c.signed[i], want) || approvalsig.Check(r.Kind, r.Fields, sigs[i]) != nil {
			t.Fatalf("record %d: signed %q", i, c.signed[i])
		}
	}
	if _, err := approvalsig.Seal("allow.once", grant{}); err != nil || len(c.summaries) != 1 {
		t.Fatalf("a one-time record: %v, consents %d", err, len(c.summaries))
	}
	// A reseal goes to the signer's Resign, and only for the change the
	// kind allows (here a test rule that lets the session move).
	approvalsig.RegisterKind("localcore.suppression", func(o, n []byte) error { return approvalsig.SameExcept(o, n, "session") }, nil)
	moved := grant{Rule: "a", Session: "next"}
	nsig, err := approvalsig.Reseal("localcore.suppression", recs[0].Fields, sigs[0], moved)
	if err != nil || len(c.resigned) != 1 || approvalsig.Check("localcore.suppression", moved, nsig) != nil || len(c.summaries) != 1 {
		t.Fatalf("Reseal = %v, resigned %d, consents %d", err, len(c.resigned), len(c.summaries))
	}

	c.yes = false
	if _, err := approvalsig.SealConfirmed("allow.always", grant{Rule: "x"}, "s"); !errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("a no from the signer's own confirmation: %v", err)
	}
}

// countingSigner counts signatures.
type countingSigner struct {
	approvalsig.Signer
	signs int
}

func (c *countingSigner) Sign(msg []byte) (string, error) { c.signs++; return c.Signer.Sign(msg) }

// The readiness probe signs nothing: it loads the public key, or asks a
// Prober.
func TestReadySignsNothing(t *testing.T) {
	c := &countingSigner{Signer: approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { t.Fatal("the probe loaded the private key"); return nil, nil },
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil })}
	defer approvalsig.SetSigner(c)()
	if err := approvalsig.Ready(); err != nil || c.signs != 0 {
		t.Fatalf("Ready = %v, signs %d", err, c.signs)
	}
	approvalsig.SetSigner(approvalsig.NewEd25519(nil, func() (ed25519.PublicKey, error) { return nil, errors.New("no pin") }))
	if err := approvalsig.Ready(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Ready with no pin = %v", err)
	}
	defer approvalsigtest.Unavailable()()
	if err := approvalsig.Ready(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Ready with no signer = %v", err)
	}
}
