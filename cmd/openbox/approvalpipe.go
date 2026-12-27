package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// The Windows approval service signs approvals, and shows the developer's
// consent window, over a named pipe for the signed OpenBox binary alone; the
// private key never leaves the service. Clients check signatures themselves
// with the public key the service publishes. This file is the part of that
// exchange that does not touch Windows: the frame encoding, the service's
// handling of one request given its key, and the client's mapping of a reply
// to a signature, a consent or an error, so all of it is tested on every
// system.
//
// One connection carries one request and its reply. A frame is a 4-byte
// big-endian length and that many bytes of JSON.

// approvalServiceName is the Windows service's name.
const approvalServiceName = "OpenBoxApprovals"

// approvalPipeName is the pipe the service listens on.
const approvalPipeName = `\\.\pipe\ai.openbox.approvals`

// approvalMaxFrame bounds one frame. A signed record is a few hundred bytes
// of JSON, so this leaves ample room and still refuses a flood.
const approvalMaxFrame = 64 << 10

// approvalMessagePrefix starts every message approvalsig signs; the service
// signs nothing else.
const approvalMessagePrefix = "openbox-approval/"

// approvalMaxSummary bounds the text a client sends for a consent window,
// in runes.
const approvalMaxSummary = 600

// approvalMaxHeading bounds the client's own words a consent_sign window
// shows above the records it signs, in runes.
const approvalMaxHeading = 160

// approvalMaxConsentText bounds what one consent window shows, in runes. A
// consent_sign whose records do not fit is refused rather than cut: every
// record it signs is shown whole.
const approvalMaxConsentText = 6000

// approvalMaxConsentRecords bounds the records one consent_sign signs: one
// developer answer makes a few lasting records at most.
const approvalMaxConsentRecords = 16

// Request operations. A lasting kind (approvalsig.Lasting) is never signed
// by a plain sign: only by consent_sign, whose window shows the developer
// each message it carries as that record reads itself
// (approvalsig.Describe), with the client's own summary at most a labelled
// heading, and on yes signs exactly those messages; or by reseal, which
// signs a message in place of one of the same kind that the service signed
// before, and only when the change is the one that kind allows without a
// new confirmation (approvalsig.CheckReseal). So a process that is the
// signed engine but runs someone else's code (injected into a suspended
// openbox.exe) gets a lasting record signed only through the developer's
// yes to that very record, shown as it is, or by moving one the developer
// already confirmed the way OpenBox itself moves it.
const (
	approvalOpPing        = "ping"
	approvalOpSign        = "sign"
	approvalOpConsent     = "consent"
	approvalOpConsentSign = "consent_sign"
	approvalOpReseal      = "reseal"
)

// Consent answers.
const (
	approvalConsentYes = "yes"
	approvalConsentNo  = "no"
)

// Reply error codes. None of them carries the request or the key.
const (
	approvalErrMalformed   = "malformed"
	approvalErrRefused     = "refused"
	approvalErrUnavailable = "unavailable"
	approvalErrBusy        = "busy"
)

// approvalRequest is one request: a ping; a sign of Msg; a consent showing
// Summary; a consent_sign showing Msgs (under Summary's first line as a
// heading) and signing them on yes; or a reseal signing Msg in place of
// Prev, whose signature is PrevSig. Byte fields travel as base64.
type approvalRequest struct {
	Op      string   `json:"op"`
	Msg     []byte   `json:"msg,omitempty"`
	Msgs    [][]byte `json:"msgs,omitempty"`
	Prev    []byte   `json:"prev,omitempty"`
	PrevSig string   `json:"prev_sig,omitempty"`
	Summary string   `json:"summary,omitempty"`
	// A pre-action consent must expire when its hook stops waiting. Older
	// services reject this optional field and the action remains held.
	DeadlineMillis int64 `json:"deadline_ms,omitempty"`
	// Gen is a generations op's body (approvalpipe_generations.go).
	Gen *generationsRequest `json:"gen,omitempty"`
}

// approvalReply is the answer: a signature for a sign or a reseal, yes or no
// (and on yes the signatures) for a consent or a consent_sign, nothing for a
// ping, or an error code with a short fixed detail.
type approvalReply struct {
	Sig     string   `json:"sig,omitempty"`
	Sigs    []string `json:"sigs,omitempty"`
	Consent string   `json:"consent,omitempty"`
	Error   string   `json:"error,omitempty"`
	Detail  string   `json:"detail,omitempty"`
	// A pre-action consent must expire when its hook stops waiting. Older
	// services reject this optional field and the action remains held.
	DeadlineMillis int64 `json:"deadline_ms,omitempty"`
	// Gen is a generations op's answer: the caller's generations as JSON.
	Gen json.RawMessage `json:"gen,omitempty"`
}

const approvalOpEngineIdentity = "engine_identity"

var errApprovalFrame = errors.New("the approval request is malformed or too large")
var errApprovalServiceNotRunning = errors.New("the OpenBox approval service is not running")

// writeApprovalFrame writes v as one frame.
func writeApprovalFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(body) > approvalMaxFrame {
		return errApprovalFrame
	}
	frame := make([]byte, 4, 4+len(body))
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	_, err = w.Write(append(frame, body...))
	return err
}

// readApprovalFrame reads one frame into v. A length over the bound is
// refused before its body is read; unknown fields and trailing bytes are
// refused too.
func readApprovalFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return fmt.Errorf("%w: %v", errApprovalFrame, err)
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > approvalMaxFrame {
		return errApprovalFrame
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return fmt.Errorf("%w: %v", errApprovalFrame, err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errApprovalFrame
	}
	if dec.More() {
		return errApprovalFrame
	}
	return nil
}

// checkApprovalRequest refuses a request the service must not act on: an
// unknown operation, a field the operation does not take, a message that is
// not an approvalsig message, a plain sign of a lasting kind, a consent with
// no summary or one too long to show, a consent_sign of anything but a few
// lasting records, a reseal across kinds.
func checkApprovalRequest(req approvalRequest) *approvalReply {
	malformed := func(detail string) *approvalReply {
		return &approvalReply{Error: approvalErrMalformed, Detail: detail}
	}
	if req.DeadlineMillis != 0 && (req.Op != approvalOpConsent || req.DeadlineMillis < 0) {
		return malformed("only a one-time consent takes a deadline")
	}
	kindOf := func(msg []byte) (string, bool) {
		if !bytes.HasPrefix(msg, []byte(approvalMessagePrefix)) {
			return "", false
		}
		return approvalsig.KindOf(msg)
	}
	summaryOK := req.Summary != "" && utf8.ValidString(req.Summary) && utf8.RuneCountInString(req.Summary) <= approvalMaxSummary
	switch req.Op {
	case approvalOpPing, approvalOpEngineIdentity:
		if len(req.Msg) != 0 || len(req.Msgs) != 0 || len(req.Prev) != 0 || req.PrevSig != "" || req.Summary != "" {
			return malformed("a ping carries nothing")
		}
	case approvalOpSign:
		if req.Summary != "" || len(req.Msgs) != 0 || len(req.Prev) != 0 || req.PrevSig != "" {
			return malformed("a sign request carries one message")
		}
		kind, ok := kindOf(req.Msg)
		if !ok {
			return malformed("not an approval message")
		}
		if approvalsig.Lasting(kind) {
			return &approvalReply{Error: approvalErrRefused, Detail: "a lasting record is signed only with the developer's consent"}
		}
		if approvalsig.IsPeerRole(kind) {
			return &approvalReply{Error: approvalErrRefused, Detail: "the service does not prove a local peer; a peer signs its own exchange"}
		}
	case approvalOpConsent:
		if len(req.Msg) != 0 || len(req.Msgs) != 0 || len(req.Prev) != 0 || req.PrevSig != "" {
			return malformed("a consent request carries no message")
		}
		if !summaryOK {
			return malformed("a consent request needs a short summary")
		}
	case approvalOpConsentSign:
		if len(req.Msg) != 0 || len(req.Prev) != 0 || req.PrevSig != "" {
			return malformed("a consent_sign request carries its messages in msgs")
		}
		if !summaryOK {
			return malformed("a consent_sign request needs a short summary")
		}
		if len(req.Msgs) == 0 || len(req.Msgs) > approvalMaxConsentRecords {
			return malformed("a consent_sign request carries one to a few messages")
		}
		for _, m := range req.Msgs {
			if kind, ok := kindOf(m); !ok || !approvalsig.Lasting(kind) {
				return malformed("a consent_sign request signs lasting approval messages only")
			}
		}
	case approvalOpReseal:
		if req.Summary != "" || len(req.Msgs) != 0 || req.PrevSig == "" {
			return malformed("a reseal request carries a message, the one it replaces and its signature")
		}
		kind, ok := kindOf(req.Msg)
		prevKind, prevOK := kindOf(req.Prev)
		if !ok || !prevOK || kind != prevKind {
			return malformed("a reseal replaces an approval message of the same kind")
		}
		if approvalsig.IsPeerRole(kind) {
			return &approvalReply{Error: approvalErrRefused, Detail: "the service does not prove a local peer; a peer signs its own exchange"}
		}
	case approvalOpGenerations:
		return checkGenerationsRequest(req)
	default:
		return malformed("unknown operation")
	}
	if req.Gen != nil {
		return malformed("only a generations request carries a generations body")
	}
	return nil
}

// errConsentBusy is a consent the service will not show now: another window
// is up, or enough were shown in the last minute.
var errConsentBusy = errors.New("another confirmation is open, or enough were shown just now")

// consentAsker shows text to the developer and reports their answer: true
// only on yes; an error when the window could not be shown, or
// errConsentBusy.
type consentAsker func(text string) (bool, error)

// consentSignText is what a consent_sign window shows: each message it
// signs as its record reads itself (approvalsig.Describe), under at most
// the first line of the client's summary, bounded and labelled as the
// client's own words. A message no describer can read, or records too long
// to show whole, is an error: nothing is signed that the developer was not
// shown.
func consentSignText(summary string, msgs [][]byte) (string, error) {
	var b strings.Builder
	if heading, _, _ := strings.Cut(summary, "\n"); strings.TrimSpace(heading) != "" {
		fmt.Fprintf(&b, "The program asking says (its own words, not checked): %s\n\n",
			approvalsig.Quote(strings.TrimSpace(heading), approvalMaxHeading))
	}
	if len(msgs) == 1 {
		b.WriteString("Yes signs this record, as it reads itself:\n")
	} else {
		fmt.Fprintf(&b, "Yes signs these %d records, as they read themselves:\n", len(msgs))
	}
	for i, m := range msgs {
		d, err := approvalsig.Describe(m)
		if err != nil {
			return "", fmt.Errorf("record %d cannot be shown: %w", i+1, err)
		}
		fmt.Fprintf(&b, "\n%d. %s\n", i+1, d)
	}
	text := strings.TrimRight(b.String(), "\n")
	if utf8.RuneCountInString(text) > approvalMaxConsentText {
		return "", errors.New("the records are too long to show in one window")
	}
	return text, nil
}

// answerApprovalRequest is the service's answer to a request
// checkApprovalRequest let through, with its key sk and its consent window
// ask. A consent_sign shows the records it carries as they read themselves
// (consentSignText), and on yes signs exactly those messages; on no it
// signs nothing. A reseal signs only in place of a message of the same kind
// that sk signed, and only for the change that kind allows without a new
// confirmation (approvalsig.CheckReseal). The key is never put in a reply.
func answerApprovalRequest(sk ed25519.PrivateKey, req approvalRequest, ask consentAsker) approvalReply {
	if len(sk) != ed25519.PrivateKeySize {
		return approvalReply{Error: approvalErrUnavailable, Detail: "the approval service has no key"}
	}
	consent := func(text string) (bool, *approvalReply) {
		yes, err := ask(text)
		switch {
		case errors.Is(err, errConsentBusy):
			return false, &approvalReply{Error: approvalErrBusy, Detail: errConsentBusy.Error()}
		case err != nil:
			return false, &approvalReply{Error: approvalErrUnavailable, Detail: "the consent window could not be shown"}
		}
		return yes, nil
	}
	switch req.Op {
	case approvalOpPing:
		return approvalReply{}
	case approvalOpSign:
		return approvalReply{Sig: approvalsig.SignWith(sk, req.Msg)}
	case approvalOpConsent:
		yes, bad := consent(req.Summary)
		switch {
		case bad != nil:
			return *bad
		case yes:
			return approvalReply{Consent: approvalConsentYes}
		}
		return approvalReply{Consent: approvalConsentNo}
	case approvalOpConsentSign:
		text, err := consentSignText(req.Summary, req.Msgs)
		if err != nil {
			return approvalReply{Error: approvalErrMalformed, Detail: "a record it would sign cannot be shown in the consent window"}
		}
		yes, bad := consent(text)
		switch {
		case bad != nil:
			return *bad
		case !yes:
			return approvalReply{Consent: approvalConsentNo}
		}
		sigs := make([]string, len(req.Msgs))
		for i, m := range req.Msgs {
			sigs[i] = approvalsig.SignWith(sk, m)
		}
		return approvalReply{Consent: approvalConsentYes, Sigs: sigs}
	case approvalOpReseal:
		if approvalsig.VerifyWith(sk.Public().(ed25519.PublicKey), req.Prev, req.PrevSig) != nil {
			return approvalReply{Error: approvalErrRefused, Detail: "the record to replace was not signed by this service"}
		}
		if approvalsig.CheckReseal(req.Prev, req.Msg) != nil {
			return approvalReply{Error: approvalErrRefused, Detail: "that change to a confirmed record needs a new confirmation"}
		}
		return approvalReply{Sig: approvalsig.SignWith(sk, req.Msg)}
	}
	return approvalReply{Error: approvalErrMalformed, Detail: "unknown operation"}
}

// serveApprovalConn reads one request from rw and writes the reply handle
// gives it. A non-empty refusal answers "refused" without looking further:
// the client is not one the service serves. A malformed or oversize request
// is answered "malformed" and returned as an error.
func serveApprovalConn(rw io.ReadWriter, refusal string, handle func(approvalRequest) approvalReply) error {
	var req approvalRequest
	if err := readApprovalFrame(rw, &req); err != nil {
		_ = writeApprovalFrame(rw, approvalReply{Error: approvalErrMalformed, Detail: errApprovalFrame.Error()})
		return err
	}
	if refusal != "" {
		return writeApprovalFrame(rw, approvalReply{Error: approvalErrRefused, Detail: refusal})
	}
	if bad := checkApprovalRequest(req); bad != nil {
		return writeApprovalFrame(rw, *bad)
	}
	return writeApprovalFrame(rw, handle(req))
}

// exchangeApproval sends req on rw and reads the reply.
func exchangeApproval(rw io.ReadWriter, req approvalRequest) (approvalReply, error) {
	if err := writeApprovalFrame(rw, req); err != nil {
		return approvalReply{}, err
	}
	var rep approvalReply
	if err := readApprovalFrame(rw, &rep); err != nil {
		return approvalReply{}, err
	}
	return rep, nil
}

// approvalClient is the Signer that asks the approval service to sign (a
// lasting kind only with the developer's consent, approvalsig.ConsentSigner)
// and checks every signature itself with the service's public key (pub). exchange
// sends one request on a fresh connection; any failure to reach the service,
// or a refusal, is approvalsig.ErrUnavailable with the reason, so grants fail
// closed. A signature the service returns that the public key does not
// check is refused too.
type approvalClient struct {
	exchange func(approvalRequest) (approvalReply, error)
	pub      approvalsig.PublicKeySource
	// declined, when set, is told of each no in the consent window a
	// SignConfirmed showed, which the record package may report only as a
	// line of text.
	declined func()
}

var _ approvalsig.ConsentSigner = approvalClient{}

func (c approvalClient) call(req approvalRequest) (approvalReply, error) {
	rep, err := c.exchange(req)
	if err != nil {
		return approvalReply{}, fmt.Errorf("%w: the approval service: %w", approvalsig.ErrUnavailable, err)
	}
	if rep.Error == "" {
		return rep, nil
	}
	reason := rep.Error
	if rep.Detail != "" {
		reason += ": " + rep.Detail
	}
	return approvalReply{}, fmt.Errorf("%w: the approval service answered %s", approvalsig.ErrUnavailable, reason)
}

func (c approvalClient) public() (ed25519.PublicKey, error) {
	if c.pub == nil {
		return nil, fmt.Errorf("%w: no approval public key", approvalsig.ErrUnavailable)
	}
	pk, err := c.pub()
	if err != nil {
		return nil, errors.Join(approvalsig.ErrUnavailable, err)
	}
	if len(pk) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: the approval public key is malformed", approvalsig.ErrUnavailable)
	}
	return pk, nil
}

// signed checks that sig, from the service, is the published key's
// signature of msg.
func signed(pk ed25519.PublicKey, msg []byte, sig string) error {
	if sig == "" {
		return fmt.Errorf("%w: the approval service returned no signature", approvalsig.ErrUnavailable)
	}
	if approvalsig.VerifyWith(pk, msg, sig) != nil {
		return fmt.Errorf("%w: the approval service signed with a key that is not the published one", approvalsig.ErrUnavailable)
	}
	return nil
}

// Sign signs a record of a kind that is not lasting. A lasting kind is
// refused here as the service refuses it: approvalsig signs one only through
// SignConfirmed or Resign.
func (c approvalClient) Sign(msg []byte) (string, error) {
	if kind, ok := approvalsig.KindOf(msg); ok && approvalsig.Lasting(kind) {
		return "", fmt.Errorf("%w: %s is a lasting kind, signed only with the developer's consent", approvalsig.ErrUnavailable, kind)
	}
	pk, err := c.public()
	if err != nil {
		return "", err
	}
	rep, err := c.call(approvalRequest{Op: approvalOpSign, Msg: msg})
	if err != nil {
		return "", err
	}
	if err := signed(pk, msg, rep.Sig); err != nil {
		return "", err
	}
	return rep.Sig, nil
}

// SignConfirmed asks the service to show msgs in its consent window, as the
// records read themselves, and on the developer's yes to sign exactly them:
// the window and the signatures are one request, so what is signed is what
// was shown. summary's first line is shown only as a heading, labelled as
// this program's words. A no is errNotConfirmed and signs nothing.
func (c approvalClient) SignConfirmed(summary string, msgs [][]byte) ([]string, error) {
	pk, err := c.public()
	if err != nil {
		return nil, err
	}
	if reason := verbConsentReason.Load(); reason != nil {
		// The command the developer ran, then what its records grant.
		summary = *reason + "\n\n" + summary
	}
	rep, err := c.call(approvalRequest{Op: approvalOpConsentSign, Summary: boundSummary(summary), Msgs: msgs})
	if err != nil {
		return nil, err
	}
	switch rep.Consent {
	case approvalConsentNo:
		if c.declined != nil {
			c.declined()
		}
		return nil, errNotConfirmed
	case approvalConsentYes:
	default:
		return nil, fmt.Errorf("%w: the approval service gave no consent answer", approvalsig.ErrUnavailable)
	}
	if len(rep.Sigs) != len(msgs) {
		return nil, fmt.Errorf("%w: the approval service returned %d signatures for %d records", approvalsig.ErrUnavailable, len(rep.Sigs), len(msgs))
	}
	for i, m := range msgs {
		if err := signed(pk, m, rep.Sigs[i]); err != nil {
			return nil, err
		}
	}
	return rep.Sigs, nil
}

// Resign asks the service to sign msg in place of prev, a record of the same
// kind it signed (prevSig): a lasting record OpenBox moves keeps its
// signature without asking the developer again.
func (c approvalClient) Resign(prev []byte, prevSig string, msg []byte) (string, error) {
	pk, err := c.public()
	if err != nil {
		return "", err
	}
	rep, err := c.call(approvalRequest{Op: approvalOpReseal, Msg: msg, Prev: prev, PrevSig: prevSig})
	if err != nil {
		return "", err
	}
	if err := signed(pk, msg, rep.Sig); err != nil {
		return "", err
	}
	return rep.Sig, nil
}

func (c approvalClient) Verify(msg []byte, sig string) error {
	pk, err := c.public()
	if err != nil {
		return err
	}
	return approvalsig.VerifyWith(pk, msg, sig)
}

// Ready reads the published public key and pings the service, signing
// nothing.
func (c approvalClient) Ready() error {
	if _, err := c.public(); err != nil {
		return err
	}
	_, err := c.call(approvalRequest{Op: approvalOpPing})
	return err
}

// Consent asks the service to show summary in its consent window and
// returns nil on yes, errNotConfirmed on no. It signs nothing: it gates a
// change that is not itself a signed record.
func (c approvalClient) Consent(summary string) error {
	rep, err := c.call(approvalRequest{Op: approvalOpConsent, Summary: boundSummary(summary)})
	if err != nil {
		return err
	}
	switch rep.Consent {
	case approvalConsentYes:
		return nil
	case approvalConsentNo:
		return errNotConfirmed
	}
	return fmt.Errorf("%w: the approval service gave no consent answer", approvalsig.ErrUnavailable)
}

// boundSummary cuts s to what a client sends for a consent window.
func boundSummary(s string) string { return boundRunes(s, approvalMaxSummary) }

// boundConsentText cuts s to what one consent window shows. The service
// never sends more (consentSignText refuses records that do not fit); the
// window bounds what it is given all the same.
func boundConsentText(s string) string { return boundRunes(s, approvalMaxConsentText) }

func boundRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// approvalServiceCommand is the service's command line: the quoted
// administrator-owned engine and the verb. It is fixed, so no plan or tool
// can point the service at another binary; the install writes it and every
// check of the installed service compares against it.
func approvalServiceCommand(engine string) string {
	return `"` + engine + `" approval-service`
}

// consentDeadline lets the client shorten the secure-desktop window's budget.
func (req approvalRequest) consentDeadline(now time.Time) time.Time {
	end := now.Add(oobConfirmTimeout)
	if req.DeadlineMillis != 0 {
		if d := time.UnixMilli(req.DeadlineMillis); d.Before(end) {
			return d
		}
	}
	return end
}
