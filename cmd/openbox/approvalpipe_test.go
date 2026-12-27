package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

func approvalPipeTestKey() ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x5a}, approvalsig.KeySize))
}

func approvalPipeTestMsg(t *testing.T) []byte {
	t.Helper()
	msg, err := approvalsig.Message("allow", struct {
		Session string `json:"session"`
	}{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// pipeService is the service's handler with sk, whose consent window
// answers consent: yes, no, or (anything else) cannot be shown.
func pipeService(sk ed25519.PrivateKey, consent string) func(approvalRequest) approvalReply {
	return func(req approvalRequest) approvalReply {
		return answerApprovalRequest(sk, req, func(string) (bool, error) {
			switch consent {
			case approvalConsentYes:
				return true, nil
			case approvalConsentNo:
				return false, nil
			}
			return false, errors.New("no window")
		})
	}
}

// pipeClient is an approvalClient checking with pub whose every call runs
// one connection against serveApprovalConn over an in-memory pipe.
func pipeClient(sk ed25519.PrivateKey, pub ed25519.PublicKey, refusal, consent string) approvalClient {
	return approvalClient{exchange: func(req approvalRequest) (approvalReply, error) {
		client, server := net.Pipe()
		defer client.Close()
		go func() {
			defer server.Close()
			_ = serveApprovalConn(server, refusal, pipeService(sk, consent))
		}()
		return exchangeApproval(client, req)
	}, pub: func() (ed25519.PublicKey, error) { return pub, nil }}
}

func TestApprovalPipeSignsAndTheClientChecksLocally(t *testing.T) {
	sk := approvalPipeTestKey()
	pub := sk.Public().(ed25519.PublicKey)
	c := pipeClient(sk, pub, "", "")
	msg := approvalPipeTestMsg(t)
	sig, err := c.Sign(msg)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if approvalsig.VerifyWith(pub, msg, sig) != nil {
		t.Fatal("the service's signature does not check with its public key")
	}
	// Verify needs no service at all.
	offline := approvalClient{exchange: func(approvalRequest) (approvalReply, error) {
		t.Fatal("verify reached the service")
		return approvalReply{}, nil
	}, pub: c.pub}
	if err := offline.Verify(msg, sig); err != nil {
		t.Fatalf("verify of a good signature: %v", err)
	}
	edited := append(append([]byte(nil), msg...), ' ')
	if err := offline.Verify(edited, sig); !errors.Is(err, approvalsig.ErrBadSignature) {
		t.Fatalf("verify of an edited message = %v", err)
	}
}

// A service signing with a key that is not the published one (a squatter, or
// a replaced key) signs nothing for the client.
func TestApprovalPipeRefusesASignatureByAnotherKey(t *testing.T) {
	published := approvalPipeTestKey().Public().(ed25519.PublicKey)
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, approvalsig.KeySize))
	c := pipeClient(other, published, "", "")
	if sig, err := c.Sign(approvalPipeTestMsg(t)); sig != "" || !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("sign by another key = %q, %v", sig, err)
	}
}

func TestApprovalPipeRefusedClientGetsNothing(t *testing.T) {
	sk := approvalPipeTestKey()
	c := pipeClient(sk, sk.Public().(ed25519.PublicKey), "this program is not the signed OpenBox binary", approvalConsentYes)
	if sig, err := c.Sign(approvalPipeTestMsg(t)); sig != "" || !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("sign from a refused client = %q, %v; want no signature and ErrUnavailable", sig, err)
	}
	if err := c.Consent("allow S-1 always"); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("consent from a refused client = %v", err)
	}
}

func TestApprovalPipeConsentAnswers(t *testing.T) {
	sk := approvalPipeTestKey()
	pub := sk.Public().(ed25519.PublicKey)
	if err := pipeClient(sk, pub, "", approvalConsentYes).Consent("Allow S-1 always"); err != nil {
		t.Fatalf("yes = %v", err)
	}
	if err := pipeClient(sk, pub, "", approvalConsentNo).Consent("Allow S-1 always"); !errors.Is(err, errNotConfirmed) {
		t.Fatalf("no = %v", err)
	}
	if err := pipeClient(sk, pub, "", "").Consent("Allow S-1 always"); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("no answer = %v", err)
	}
}

func TestApprovalPipeServiceUnreachableFailsClosed(t *testing.T) {
	pub := approvalPipeTestKey().Public().(ed25519.PublicKey)
	c := approvalClient{exchange: func(approvalRequest) (approvalReply, error) {
		return approvalReply{}, errors.New("the approval service is not running")
	}, pub: func() (ed25519.PublicKey, error) { return pub, nil }}
	if _, err := c.Sign(approvalPipeTestMsg(t)); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("sign with the service down = %v, want ErrUnavailable", err)
	}
	if err := c.Consent("x"); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("consent with the service down = %v", err)
	}
	noKey := approvalClient{exchange: c.exchange, pub: func() (ed25519.PublicKey, error) { return nil, errors.New("no key file") }}
	if err := noKey.Verify(approvalPipeTestMsg(t), "v2.x"); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("verify with no public key = %v", err)
	}
}

func TestApprovalPipeRefusesMalformedRequests(t *testing.T) {
	msg := approvalPipeTestMsg(t)
	for name, req := range map[string]approvalRequest{
		"unknown op":              {Op: "export", Msg: msg},
		"verify is gone":          {Op: "verify", Msg: msg},
		"not an approval":         {Op: approvalOpSign, Msg: []byte("anything else")},
		"empty message":           {Op: approvalOpSign},
		"sign with a summary":     {Op: approvalOpSign, Msg: msg, Summary: "x"},
		"consent with a message":  {Op: approvalOpConsent, Msg: msg, Summary: "x"},
		"consent with no summary": {Op: approvalOpConsent},
		"consent too long":        {Op: approvalOpConsent, Summary: strings.Repeat("x", approvalMaxSummary+1)},
		"no op":                   {Msg: msg},
		"sign of no kind":         {Op: approvalOpSign, Msg: []byte(approvalMessagePrefix + "2\x00")},
		"ping with a message":     {Op: approvalOpPing, Msg: msg},
		"consent_sign no summary": {Op: approvalOpConsentSign, Msgs: [][]byte{approvalPipeLastingMsg(t, "a")}},
		"consent_sign no message": {Op: approvalOpConsentSign, Summary: "x"},
		"consent_sign in msg":     {Op: approvalOpConsentSign, Summary: "x", Msg: approvalPipeLastingMsg(t, "a")},
		"consent_sign one-time":   {Op: approvalOpConsentSign, Summary: "x", Msgs: [][]byte{msg}},
		"consent_sign too many":   {Op: approvalOpConsentSign, Summary: "x", Msgs: make([][]byte, approvalMaxConsentRecords+1)},
		"reseal across kinds":     {Op: approvalOpReseal, Msg: approvalPipeLastingMsg(t, "a"), Prev: msg, PrevSig: "v2.x"},
		"reseal with no sig":      {Op: approvalOpReseal, Msg: approvalPipeLastingMsg(t, "a"), Prev: approvalPipeLastingMsg(t, "b")},
	} {
		rep := checkApprovalRequest(req)
		if rep == nil || rep.Error != approvalErrMalformed || rep.Sig != "" {
			t.Errorf("%s: reply %+v, want malformed with no signature", name, rep)
		}
	}
	if rep := answerApprovalRequest(nil, approvalRequest{Op: approvalOpSign, Msg: msg}, nil); rep.Error != approvalErrUnavailable || rep.Sig != "" {
		t.Errorf("no key: reply %+v, want unavailable", rep)
	}
}

// The service signs no peer role: a client that can ask it to sign is not
// thereby a Desktop approval broker, a lane or a Jev worker.
func TestApprovalPipeRefusesPeerRoles(t *testing.T) {
	for _, role := range []approvalsig.Role{approvalsig.RoleBroker, approvalsig.RoleHook, approvalsig.RoleLaneSession, approvalsig.RoleJevVerdict} {
		msg, err := approvalsig.Message(string(role), struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		for name, req := range map[string]approvalRequest{
			"sign":   {Op: approvalOpSign, Msg: msg},
			"reseal": {Op: approvalOpReseal, Msg: msg, Prev: msg, PrevSig: "v2.x"},
		} {
			if rep := checkApprovalRequest(req); rep == nil || rep.Sig != "" {
				t.Errorf("%s of %s: reply %+v, want a refusal", name, role, rep)
			}
		}
	}
}

func TestApprovalPipeRefusesMalformedFrames(t *testing.T) {
	sk := approvalPipeTestKey()
	frame := func(body string) []byte {
		b := make([]byte, 4, 4+len(body))
		binary.BigEndian.PutUint32(b, uint32(len(body)))
		return append(b, body...)
	}
	oversize := make([]byte, 4)
	binary.BigEndian.PutUint32(oversize, approvalMaxFrame+1)
	for name, in := range map[string][]byte{
		"oversize length":  oversize,
		"zero length":      {0, 0, 0, 0},
		"short header":     {0, 0},
		"truncated body":   frame(`{"op":"sign","msg":"b3BlbmJveA=="}`)[:10],
		"not json":         frame(`sign this`),
		"unknown field":    frame(`{"op":"sign","msg":"b3BlbmJveA==","key":"1"}`),
		"trailing content": frame(`{"op":"sign"} {"op":"sign"}`),
	} {
		var out bytes.Buffer
		rw := struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(in), &out}
		if err := serveApprovalConn(rw, "", pipeService(sk, approvalConsentYes)); err == nil {
			t.Errorf("%s: served, want refused", name)
		}
		var rep approvalReply
		if err := readApprovalFrame(&out, &rep); err != nil {
			t.Errorf("%s: no reply frame: %v", name, err)
			continue
		}
		if rep.Error != approvalErrMalformed || rep.Sig != "" {
			t.Errorf("%s: reply %+v, want malformed", name, rep)
		}
	}
}

func TestApprovalPipeOversizeRequestIsNotSent(t *testing.T) {
	big := append([]byte(approvalMessagePrefix), make([]byte, approvalMaxFrame)...)
	if err := writeApprovalFrame(io.Discard, approvalRequest{Op: approvalOpSign, Msg: big}); !errors.Is(err, errApprovalFrame) {
		t.Fatalf("writing an oversize request = %v, want errApprovalFrame", err)
	}
}

// TestApprovalPipeNeverEchoesTheKey sends every kind of request and checks
// that no reply carries the private key in any encoding.
func TestApprovalPipeNeverEchoesTheKey(t *testing.T) {
	sk := approvalPipeTestKey()
	seed := sk.Seed()
	msg := approvalPipeTestMsg(t)
	var forms []string
	for _, b := range [][]byte{seed, sk} {
		forms = append(forms, string(b), hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b))
	}
	lasting := approvalPipeLastingMsg(t, "a")
	reqs := []approvalRequest{
		{Op: approvalOpSign, Msg: msg},
		{Op: approvalOpPing},
		{Op: approvalOpConsent, Summary: "Allow S-1 always"},
		{Op: approvalOpConsentSign, Summary: "Allow S-1 always", Msgs: [][]byte{lasting}},
		{Op: approvalOpReseal, Msg: lasting, Prev: lasting, PrevSig: approvalsig.SignWith(sk, lasting)},
		{Op: "key", Msg: msg},
		{Op: "export", Msg: []byte(approvalMessagePrefix + "key")},
		{Op: approvalOpSign, Msg: []byte("key")},
	}
	for _, refusal := range []string{"", "refused for the test"} {
		for _, req := range reqs {
			var in, out bytes.Buffer
			if err := writeApprovalFrame(&in, req); err != nil {
				t.Fatal(err)
			}
			_ = serveApprovalConn(struct {
				io.Reader
				io.Writer
			}{&in, &out}, refusal, pipeService(sk, approvalConsentNo))
			for _, f := range forms {
				if strings.Contains(out.String(), f) {
					t.Fatalf("reply to %q (refusal %q) carries the key", req.Op, refusal)
				}
			}
		}
	}
}

func TestApprovalServiceCommandQuotesTheEngine(t *testing.T) {
	got := approvalServiceCommand(`C:\Program Files\OpenBox\openbox.exe`)
	if want := `"C:\Program Files\OpenBox\openbox.exe" approval-service`; got != want {
		t.Fatalf("approvalServiceCommand = %q, want %q", got, want)
	}
}

// pipeAlwaysGrant is an always grant's signed fields, in the order and
// spelling the allow package signs them, so the service reads it as one.
type pipeAlwaysGrant struct {
	ProjectRoot string    `json:"project_root"`
	Tool        string    `json:"tool"`
	RuleID      string    `json:"rule_id"`
	Fingerprint string    `json:"fingerprint"`
	KeyID       string    `json:"key_id"`
	Reason      string    `json:"reason"`
	Created     time.Time `json:"created"`
}

func pipeAlways(rule string) pipeAlwaysGrant {
	return pipeAlwaysGrant{ProjectRoot: "/work/app", Tool: "Bash", RuleID: rule, Fingerprint: "fp-" + rule, KeyID: "k1",
		Reason: "vendored installer", Created: time.Unix(1, 0).UTC()}
}

// approvalPipeMsg is the message of kind for fields.
func approvalPipeMsg(t *testing.T, kind string, fields any) []byte {
	t.Helper()
	msg, err := approvalsig.Message(kind, fields)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// approvalPipeLastingMsg is a message of a lasting kind (an always grant).
func approvalPipeLastingMsg(t *testing.T, rule string) []byte {
	t.Helper()
	return approvalPipeMsg(t, "allow.always", pipeAlways(rule))
}

// A plain sign never signs a lasting kind: the signed engine's image is not
// enough, since same-user code injected into it would pass that check. The
// client refuses it too, before asking.
func TestApprovalPipeSignRefusesALastingKind(t *testing.T) {
	sk := approvalPipeTestKey()
	lasting := approvalPipeLastingMsg(t, "a")
	var in, out bytes.Buffer
	if err := writeApprovalFrame(&in, approvalRequest{Op: approvalOpSign, Msg: lasting}); err != nil {
		t.Fatal(err)
	}
	_ = serveApprovalConn(struct {
		io.Reader
		io.Writer
	}{&in, &out}, "", pipeService(sk, approvalConsentYes))
	var rep approvalReply
	if err := readApprovalFrame(&out, &rep); err != nil || rep.Sig != "" || rep.Error != approvalErrRefused {
		t.Fatalf("plain sign of a lasting kind: %+v %v", rep, err)
	}
	asked := false
	c := approvalClient{exchange: func(approvalRequest) (approvalReply, error) { asked = true; return approvalReply{}, nil },
		pub: func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil }}
	if sig, err := c.Sign(lasting); sig != "" || err == nil || asked {
		t.Fatalf("the client signed a lasting kind plainly: %q %v asked=%v", sig, err, asked)
	}
}

// consent_sign shows the records it carries and signs, only on yes, exactly
// the messages it carries; a no, or a window that cannot be shown, signs
// nothing.
func TestApprovalPipeConsentSignBindsTheSignatureToTheConsent(t *testing.T) {
	sk := approvalPipeTestKey()
	pub := sk.Public().(ed25519.PublicKey)
	msgs := [][]byte{approvalPipeLastingMsg(t, "a"), approvalPipeLastingMsg(t, "b")}
	var shown []string
	rep := answerApprovalRequest(sk, approvalRequest{Op: approvalOpConsentSign, Summary: "Allow always: Bash curl", Msgs: msgs},
		func(text string) (bool, error) { shown = append(shown, text); return true, nil })
	if rep.Consent != approvalConsentYes || len(rep.Sigs) != 2 || len(shown) != 1 ||
		!strings.Contains(shown[0], `"fp-a"`) || !strings.Contains(shown[0], `"fp-b"`) {
		t.Fatalf("yes: %+v, shown %q", rep, shown)
	}
	for i, m := range msgs {
		if approvalsig.VerifyWith(pub, m, rep.Sigs[i]) != nil {
			t.Fatalf("signature %d is not of message %d", i, i)
		}
		other := msgs[1-i]
		if approvalsig.VerifyWith(pub, other, rep.Sigs[i]) == nil {
			t.Fatalf("signature %d also checks for another message", i)
		}
	}
	for _, answer := range []struct {
		yes bool
		err error
	}{{false, nil}, {false, errConsentBusy}, {false, errors.New("no window")}} {
		rep := answerApprovalRequest(sk, approvalRequest{Op: approvalOpConsentSign, Summary: "s", Msgs: msgs},
			func(string) (bool, error) { return answer.yes, answer.err })
		if rep.Sig != "" || len(rep.Sigs) != 0 || rep.Consent == approvalConsentYes {
			t.Fatalf("answer %v/%v signed: %+v", answer.yes, answer.err, rep)
		}
	}

	// Through the client, approvalsig's lasting seal comes back from the one
	// request; a no is errNotConfirmed and is counted.
	declines := 0
	c := pipeClient(sk, pub, "", approvalConsentYes)
	c.declined = func() { declines++ }
	sigs, err := c.SignConfirmed("s", msgs)
	if err != nil || len(sigs) != 2 {
		t.Fatalf("SignConfirmed yes = %v %v", sigs, err)
	}
	no := pipeClient(sk, pub, "", approvalConsentNo)
	no.declined = func() { declines++ }
	if sigs, err := no.SignConfirmed("s", msgs); len(sigs) != 0 || !errors.Is(err, errNotConfirmed) || declines != 1 {
		t.Fatalf("SignConfirmed no = %v %v, declines %d", sigs, err, declines)
	}
	// A service that signs something else than it was given signs nothing
	// for the client.
	swapped := approvalClient{exchange: func(req approvalRequest) (approvalReply, error) {
		return approvalReply{Consent: approvalConsentYes, Sigs: []string{approvalsig.SignWith(sk, msgs[1]), approvalsig.SignWith(sk, msgs[0])}}, nil
	}, pub: c.pub}
	if _, err := swapped.SignConfirmed("s", msgs); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("swapped signatures = %v", err)
	}
}

// pipeDrift is a lasting drift confirmation's signed fields, as a JSON
// object; pipeGrant a local once grant's.
func pipeDrift(change func(map[string]any)) map[string]any {
	m := map[string]any{"session": map[string]string{"provider": "claude-code", "agent": "main", "checkout": "/work/app", "session": "s-1"},
		"scope": "exception", "kind": "outside_area", "dir": "src/api", "action_key": "", "goal_revision": 3, "segment": 1,
		"reason": "r", "label": "", "at": "1970-01-01T00:00:01Z", "attempt": "", "signals": nil, "unavailable": false}
	if change != nil {
		change(m)
	}
	return m
}

func pipeGrant(change func(map[string]any)) map[string]any {
	m := map[string]any{"grant_id": "g-1", "kind": "once", "session_id": "s-1", "decision_id": "d-1", "finding_id": "f-1",
		"rule_uid": "r", "rule_revision_uid": "rev", "input_digest": "in", "path": "a.go", "fingerprint": "fp",
		"continuation_hash": "h1", "expires_at": "1970-01-01T00:10:00Z", "created_at": "1970-01-01T00:00:00Z"}
	if change != nil {
		change(m)
	}
	return m
}

// A lasting record OpenBox moves is signed again only in place of one the
// service signed, of the same kind, and only by the change that kind
// allows without a new confirmation: code injected into the signed client
// cannot turn a confirmed record into another grant by resealing it.
func TestApprovalPipeResealOnlyMakesTheChangeTheKindAllows(t *testing.T) {
	sk := approvalPipeTestKey()
	pub := sk.Public().(ed25519.PublicKey)
	c := pipeClient(sk, pub, "", "")
	for _, tc := range []struct {
		name       string
		kind       string
		prev, next any
		allowed    bool
	}{
		{"always grant, other rule", "allow.always", pipeAlways("a"), func() any { g := pipeAlways("a"); g.RuleID = "*"; return g }(), false},
		{"always grant, other fingerprint", "allow.always", pipeAlways("a"), func() any { g := pipeAlways("a"); g.Fingerprint = "fp-any"; return g }(), false},
		{"always grant, other project", "allow.always", pipeAlways("a"), func() any { g := pipeAlways("a"); g.ProjectRoot = "/"; return g }(), false},
		{"always grant, unchanged", "allow.always", pipeAlways("a"), pipeAlways("a"), false},
		{"drift, goal revision raised", "constraints.drift_confirmation.lasting", pipeDrift(nil),
			pipeDrift(func(m map[string]any) { m["goal_revision"] = 4 }), true},
		{"drift, goal revision lowered", "constraints.drift_confirmation.lasting", pipeDrift(nil),
			pipeDrift(func(m map[string]any) { m["goal_revision"] = 2 }), false},
		{"drift, raised with another dir", "constraints.drift_confirmation.lasting", pipeDrift(nil),
			pipeDrift(func(m map[string]any) { m["goal_revision"], m["dir"] = 4, "/" }), false},
		{"drift, raised with another segment", "constraints.drift_confirmation.lasting", pipeDrift(nil),
			pipeDrift(func(m map[string]any) { m["goal_revision"], m["segment"] = 4, 2 }), false},
		{"grant, new continuation", "localcore.grant", pipeGrant(nil),
			pipeGrant(func(m map[string]any) { m["continuation_hash"] = "h2" }), true},
		{"grant, expiry moved", "localcore.grant", pipeGrant(nil),
			pipeGrant(func(m map[string]any) { m["continuation_hash"], m["expires_at"] = "h2", "1970-01-02T00:00:00Z" }), false},
		{"grant, other rule", "localcore.grant", pipeGrant(nil),
			pipeGrant(func(m map[string]any) { m["continuation_hash"], m["rule_uid"] = "h2", "other" }), false},
	} {
		prev, next := approvalPipeMsg(t, tc.kind, tc.prev), approvalPipeMsg(t, tc.kind, tc.next)
		sig, err := c.Resign(prev, approvalsig.SignWith(sk, prev), next)
		switch {
		case tc.allowed && (err != nil || approvalsig.VerifyWith(pub, next, sig) != nil):
			t.Errorf("%s: Resign = %q %v", tc.name, sig, err)
		case !tc.allowed && (sig != "" || !errors.Is(err, approvalsig.ErrUnavailable) || !strings.Contains(err.Error(), "new confirmation")):
			t.Errorf("%s: resealed: %q %v", tc.name, sig, err)
		}
	}
	prev := approvalPipeMsg(t, "localcore.grant", pipeGrant(nil))
	next := approvalPipeMsg(t, "localcore.grant", pipeGrant(func(m map[string]any) { m["continuation_hash"] = "h2" }))
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, approvalsig.KeySize))
	if sig, err := c.Resign(prev, approvalsig.SignWith(other, prev), next); sig != "" || !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Resign of a record another key signed = %q %v", sig, err)
	}
}

// The consent window that signs records shows what the records grant, read
// from the records: a benign summary from the client is only a labelled
// heading, and cannot stand in for a broad always grant it signs.
func TestApprovalPipeConsentWindowShowsTheRecordsNotTheClientsWords(t *testing.T) {
	sk := approvalPipeTestKey()
	wide := pipeAlways("a")
	wide.RuleID, wide.Fingerprint, wide.ProjectRoot = "dangerous_commands/*", "fp-any-call", "/"
	var shown []string
	summary := "Record your answer to D-1\nAllow always: nothing at all"
	rep := answerApprovalRequest(sk, approvalRequest{Op: approvalOpConsentSign, Summary: summary,
		Msgs: [][]byte{approvalPipeMsg(t, "allow.always", wide)}},
		func(text string) (bool, error) { shown = append(shown, text); return false, nil })
	if rep.Consent != approvalConsentNo || len(shown) != 1 {
		t.Fatalf("reply %+v, shown %q", rep, shown)
	}
	text := shown[0]
	for _, want := range []string{`"dangerous_commands/*"`, `"fp-any-call"`, `in project "/"`, `"Bash"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the window %q does not show the record's %s", text, want)
		}
	}
	first, _, _ := strings.Cut(text, "\n")
	if !strings.Contains(first, "its own words") || !strings.Contains(first, `"Record your answer to D-1"`) {
		t.Errorf("the client's words are not a labelled heading: %q", first)
	}
	if strings.Contains(text, "nothing at all") {
		t.Errorf("the window shows the client's text past its heading: %q", text)
	}

	// A record no describer can read, or more than one window can show, is
	// not signed and the developer is not asked.
	shown = nil
	base := approvalPipeLastingMsg(t, "a")
	odd := append(bytes.Clone(base[:len(base)-1]), `,"rule_id":"*"}`...)
	long := pipeAlways("a")
	long.ProjectRoot = strings.Repeat("p", approvalMaxConsentText)
	for name, m := range map[string][]byte{"repeated field": odd, "too long": approvalPipeMsg(t, "allow.always", long)} {
		rep := answerApprovalRequest(sk, approvalRequest{Op: approvalOpConsentSign, Summary: "s", Msgs: [][]byte{m}},
			func(text string) (bool, error) { shown = append(shown, text); return true, nil })
		if rep.Error != approvalErrMalformed || len(rep.Sigs) != 0 || len(shown) != 0 {
			t.Errorf("%s: %+v, shown %q", name, rep, shown)
		}
	}
}

// The readiness probe reads the key and pings the service; it asks for no
// signature.
func TestApprovalPipeReadyPingsWithoutSigning(t *testing.T) {
	sk := approvalPipeTestKey()
	var ops []string
	c := approvalClient{exchange: func(req approvalRequest) (approvalReply, error) {
		ops = append(ops, req.Op)
		return answerApprovalRequest(sk, req, nil), nil
	}, pub: func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil }}
	if err := c.Ready(); err != nil || len(ops) != 1 || ops[0] != approvalOpPing {
		t.Fatalf("Ready = %v, ops %v", err, ops)
	}
	down := approvalClient{exchange: func(approvalRequest) (approvalReply, error) { return approvalReply{}, errors.New("not running") }, pub: c.pub}
	if err := down.Ready(); !errors.Is(err, approvalsig.ErrUnavailable) {
		t.Fatalf("Ready with the service down = %v", err)
	}
}

func TestApprovalPipeHookConsentDeadline(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	deadline := now.Add(time.Second)
	req := approvalRequest{Op: approvalOpConsent, Summary: "Allow this fixture edit once?", DeadlineMillis: deadline.UnixMilli()}
	var wire bytes.Buffer
	if err := writeApprovalFrame(&wire, req); err != nil {
		t.Fatal(err)
	}
	var received approvalRequest
	if err := readApprovalFrame(&wire, &received); err != nil {
		t.Fatal(err)
	}
	if bad := checkApprovalRequest(received); bad != nil || !received.consentDeadline(now).Equal(deadline) {
		t.Fatalf("receiver did not honor the hook deadline: %v", bad)
	}
	if received.consentDeadline(deadline.Add(time.Second)).After(deadline) {
		t.Fatal("delayed request extended approval")
	}
	received.DeadlineMillis = now.Add(24 * time.Hour).UnixMilli()
	if !received.consentDeadline(now).Equal(now.Add(oobConfirmTimeout)) {
		t.Fatal("client extended secure desktop timeout")
	}
	received.Op = approvalOpPing
	if checkApprovalRequest(received) == nil {
		t.Fatal("ping accepted a consent deadline")
	}
}
