// Package approvalsig signs and checks the records that let a call through:
// an allow reply's grant, an acknowledgement, a drift answer, an answered
// question. A record is signed when OpenBox accepts the developer's own
// answer (a typed reply, or a CLI verb after the out-of-band confirmation),
// and every reader checks the signature before the record counts. An
// unsigned, edited or expired record, or one copied from another session,
// counts as absent: the reader grants nothing and a note goes to the trace.
//
// Records are signed with Ed25519. The private key never lives in a file the
// agent can write; which store holds it is the binary's choice (the macOS
// Keychain, a Windows service, a key file elsewhere), injected with
// SetSigner. Verifying needs only the public key, which an administrator-owned
// pin holds. With no signer set, nothing can be signed and nothing verifies,
// so every grant fails closed.
//
// A lasting grant (one that outlives the call it answers: an always grant, an
// acknowledgement, a continue answer, anything that weakens protection) is
// sealed only through SealConfirmed, which first asks the process's
// Confirmer: the developer's out-of-band confirmation. A process with no
// Confirmer (a hook) cannot seal one; Seal refuses every lasting kind. A
// signer that shows the developer's confirmation itself (ConsentSigner, the
// Windows approval service) also refuses a lasting kind on a plain Sign and
// signs one only with the confirmation bound to its bytes.
package approvalsig

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Version is the signed encoding's version. It is part of every signed
// message and the prefix of every signature, so a change to the encoding
// invalidates old signatures instead of reinterpreting them.
const Version = 2

// sigPrefix starts every signature: the version and a dot.
var sigPrefix = fmt.Sprintf("v%d.", Version)

// ErrUnavailable means no key could be reached: the store is missing, locked
// or refused this process. Signing fails and verification grants nothing.
var ErrUnavailable = errors.New("the approval signing key is unavailable")

// ErrBadSignature means a signature does not match its record.
var ErrBadSignature = errors.New("the approval signature does not match the record")

// Signer turns a message into a signature and checks one. Implementations
// hold the key outside every file the agent can write.
type Signer interface {
	Sign(msg []byte) (string, error)
	Verify(msg []byte, sig string) error
}

// Event is one sign or verify, for the trace: which record kind, whether it
// was a sign, the outcome, and how long it took.
type Event struct {
	Kind     string
	Sign     bool
	Outcome  string // "ok", "unsigned", "bad_signature", "expired", "unavailable"
	Err      error
	Duration time.Duration
}

var (
	mu       sync.RWMutex
	current  Signer = unavailable{}
	observer func(Event)
	verified = map[[sha256.Size]byte]bool{}
)

// SetSigner installs the process's signer and returns a function that puts
// the previous one back. A nil signer is the unavailable one.
func SetSigner(s Signer) (restore func()) {
	mu.Lock()
	defer mu.Unlock()
	prev := current
	if s == nil {
		s = unavailable{}
	}
	current = s
	clear(verified)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		current = prev
		clear(verified)
	}
}

// SetObserver installs fn to receive every sign and verify; nil removes it.
func SetObserver(fn func(Event)) {
	mu.Lock()
	defer mu.Unlock()
	observer = fn
}

func signer() (Signer, func(Event)) {
	mu.RLock()
	defer mu.RUnlock()
	return current, observer
}

// Message is the exact bytes signed for a record of kind with fields: the
// version, the kind and the fields' JSON, so a signature for one kind never
// verifies another. fields is a struct the caller defines per kind; its JSON
// encoding is deterministic (fixed field order, UTC times).
func Message(kind string, fields any) ([]byte, error) {
	if kind == "" || strings.ContainsRune(kind, 0) {
		return nil, fmt.Errorf("approvalsig: %q is not a record kind", kind)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("approvalsig: encode %s: %w", kind, err)
	}
	msg := make([]byte, 0, len(body)+len(kind)+32)
	msg = fmt.Appendf(msg, "openbox-approval/%d\x00%s\x00", Version, kind)
	return append(msg, body...), nil
}

// Seal signs a record of a kind that is not lasting and returns its
// signature. A lasting kind is refused: it is sealed only by SealConfirmed.
func Seal(kind string, fields any) (string, error) {
	if IsPeerRole(kind) {
		return "", fmt.Errorf("approvalsig: %s is a peer role; only the exchange that proves the peer signs it (PeerSigner)", kind)
	}
	if Lasting(kind) {
		return "", fmt.Errorf("approvalsig: %s is a lasting kind; it is sealed only after the developer's confirmation (SealConfirmed)", kind)
	}
	return seal(kind, fields)
}

func seal(kind string, fields any) (string, error) {
	start := time.Now()
	s, observe := signer()
	msg, err := Message(kind, fields)
	var sig string
	if err == nil {
		sig, err = s.Sign(msg)
	}
	if observe != nil {
		observe(Event{Kind: kind, Sign: true, Outcome: outcome(err), Err: err, Duration: time.Since(start)})
	}
	if err != nil {
		return "", err
	}
	return sig, nil
}

// Valid reports whether sig is a good signature of the record. An empty
// sig, a bad one, or an unreachable key is not valid; each is reported to
// the observer as a note, never to the agent.
func Valid(kind string, fields any, sig string) bool {
	return Check(kind, fields, sig) == nil
}

// ValidUnobserved is Valid without telling the observer: for a check whose
// caller must leave no record of having run (a hook standing down while
// OpenBox is paused writes nothing, the trace included).
func ValidUnobserved(kind string, fields any, sig string) bool {
	s, _ := signer()
	return check(s, kind, fields, sig) == nil
}

// Check is Valid with the reason.
func Check(kind string, fields any, sig string) error {
	start := time.Now()
	s, observe := signer()
	err := check(s, kind, fields, sig)
	if observe != nil {
		observe(Event{Kind: kind, Outcome: outcome(err), Err: err, Duration: time.Since(start)})
	}
	return err
}

// ErrUnsigned is a record that carries no signature at all.
var ErrUnsigned = errors.New("the record is not signed")

// ErrExpired is a signed record past its expiry.
var ErrExpired = errors.New("the record has expired")

func check(s Signer, kind string, fields any, sig string) error {
	if sig == "" {
		return ErrUnsigned
	}
	if !strings.HasPrefix(sig, sigPrefix) {
		return ErrBadSignature
	}
	msg, err := Message(kind, fields)
	if err != nil {
		return err
	}
	key := sha256.Sum256(append(append([]byte(nil), msg...), sig...))
	mu.RLock()
	ok := verified[key]
	mu.RUnlock()
	if ok {
		return nil
	}
	if err := s.Verify(msg, sig); err != nil {
		return err
	}
	mu.Lock()
	if len(verified) > 4096 {
		clear(verified)
	}
	verified[key] = true
	mu.Unlock()
	return nil
}

// Live reports whether a record with expiry expires is still live at now. A
// zero expiry is a record whose kind does not expire.
func Live(expires, now time.Time) bool {
	return expires.IsZero() || now.Before(expires)
}

// CheckLive is Check, then the expiry: a good signature on an expired
// record is ErrExpired, noted as such.
func CheckLive(kind string, fields any, sig string, expires, now time.Time) error {
	if err := Check(kind, fields, sig); err != nil {
		return err
	}
	if !Live(expires, now) {
		if _, observe := signer(); observe != nil {
			observe(Event{Kind: kind, Outcome: "expired", Err: ErrExpired})
		}
		return ErrExpired
	}
	return nil
}

func outcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrUnsigned):
		return "unsigned"
	case errors.Is(err, ErrBadSignature):
		return "bad_signature"
	case errors.Is(err, ErrExpired):
		return "expired"
	}
	return "unavailable"
}

type unavailable struct{}

func (unavailable) Sign([]byte) (string, error) { return "", ErrUnavailable }
func (unavailable) Verify([]byte, string) error { return ErrUnavailable }
func (unavailable) Ready() error                { return ErrUnavailable }

// Prober is a Signer that can tell whether its key can be reached without
// signing anything: the public key loads and the private key is where the
// store keeps it.
type Prober interface {
	Ready() error
}

// Ready reports whether the process's signer can reach its key now, and why
// not, without signing: a readiness check (doctor) must not use the private
// key it is checking for. A signer that is not a Prober is checked by
// loading its public key.
func Ready() error {
	s, _ := signer()
	if p, ok := s.(Prober); ok {
		return p.Ready()
	}
	msg, err := Message("probe", struct{}{})
	if err != nil {
		return err
	}
	if err := s.Verify(msg, sigPrefix); err != nil && !errors.Is(err, ErrBadSignature) {
		return err
	}
	return nil
}

// KeySize is the private key's seed length in bytes.
const KeySize = ed25519.SeedSize

// PrivateKeySource returns the private key. Once it succeeds it is not called
// again while the public key stays the same; a failure is retried on the next
// use.
type PrivateKeySource func() (ed25519.PrivateKey, error)

// PublicKeySource returns the public key the signatures are checked with. It
// is called at every use, so it must be cheap and never prompt.
type PublicKeySource func() (ed25519.PublicKey, error)

// NewEd25519 is a Signer that signs in this process with the private key priv
// returns and checks with the public key pub returns. The private key is
// loaded on first use and kept while pub still names it, so a store that
// costs a round trip is reached once, and a process that outlives a new
// install (the Desktop approval broker, the resource lane) moves to the new
// key without a restart. A process that only checks never loads the private
// key. A nil priv makes a checker that cannot sign.
func NewEd25519(priv PrivateKeySource, pub PublicKeySource) Signer {
	return &edSigner{priv: priv, pub: pub}
}

type edSigner struct {
	priv PrivateKeySource
	pub  PublicKeySource
	mu   sync.Mutex
	sk   ed25519.PrivateKey
}

func (e *edSigner) public() (ed25519.PublicKey, error) {
	if e.pub == nil {
		return nil, ErrUnavailable
	}
	pk, err := e.pub()
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	if len(pk) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: the public key is %d bytes, not %d", ErrUnavailable, len(pk), ed25519.PublicKeySize)
	}
	return pk, nil
}

func (e *edSigner) private() (ed25519.PrivateKey, error) {
	pk, err := e.public()
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sk != nil && pk.Equal(e.sk.Public()) {
		return e.sk, nil
	}
	if e.priv == nil {
		return nil, fmt.Errorf("%w: this process only checks signatures", ErrUnavailable)
	}
	sk, err := e.priv()
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	if len(sk) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: the private key is %d bytes, not %d", ErrUnavailable, len(sk), ed25519.PrivateKeySize)
	}
	// A private key that is not the pinned public key's (one put in the
	// store's place) signs nothing.
	if !pk.Equal(sk.Public()) {
		return nil, fmt.Errorf("%w: the stored key is not the pinned one", ErrUnavailable)
	}
	e.sk = sk
	return sk, nil
}

func (e *edSigner) Sign(msg []byte) (string, error) {
	sk, err := e.private()
	if err != nil {
		return "", err
	}
	return SignWith(sk, msg), nil
}

// LoadPrivate loads the private key and checks it against the pinned public
// key, signing nothing.
func (e *edSigner) LoadPrivate() error {
	_, err := e.private()
	return err
}

// Ready loads the public key only: a process that only checks never loads
// the private key, and a probe signs nothing.
func (e *edSigner) Ready() error {
	_, err := e.public()
	return err
}

func (e *edSigner) Verify(msg []byte, sig string) error {
	pk, err := e.public()
	if err != nil {
		return err
	}
	return VerifyWith(pk, msg, sig)
}

// SignWith is the signature of msg under sk, in the signature format.
func SignWith(sk ed25519.PrivateKey, msg []byte) string {
	return sigPrefix + base64.RawURLEncoding.EncodeToString(ed25519.Sign(sk, msg))
}

// VerifyWith checks sig against msg under pk.
func VerifyWith(pk ed25519.PublicKey, msg []byte, sig string) error {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sig, sigPrefix))
	if err != nil || !strings.HasPrefix(sig, sigPrefix) || len(pk) != ed25519.PublicKeySize || !ed25519.Verify(pk, msg, raw) {
		return ErrBadSignature
	}
	return nil
}

// NewKey is a fresh random private key.
func NewKey() (ed25519.PrivateKey, error) {
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	return sk, err
}

// KeyFromSeed is the private key a stored seed holds.
func KeyFromSeed(seed []byte) (ed25519.PrivateKey, error) {
	if len(seed) != KeySize {
		return nil, fmt.Errorf("the stored key is %d bytes, not %d", len(seed), KeySize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// pinPrefix starts an encoded public key.
const pinPrefix = "ed25519:"

// EncodePublicKey is pk as a pin holds it.
func EncodePublicKey(pk ed25519.PublicKey) string {
	return pinPrefix + base64.StdEncoding.EncodeToString(pk)
}

// ParsePublicKey reads a pin's public key.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, pinPrefix) {
		return nil, errors.New("not an approval public key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, pinPrefix))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("not an approval public key")
	}
	return ed25519.PublicKey(raw), nil
}

// KeyID names a public key: a domain-separated SHA-256 of it, in hex.
func KeyID(pk ed25519.PublicKey) string {
	d := sha256.Sum256(append([]byte("openbox-approval-key-id\x00"), pk...))
	return fmt.Sprintf("%x", d[:])
}
