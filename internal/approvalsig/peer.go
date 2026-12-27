package approvalsig

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// A local peer (the Desktop approval broker, a hook, the resource lane, the
// Jev worker) proves itself inside each exchange, never by what the
// operating system reports about the other end of a socket. macOS resolves a
// unix socket's peer (its pid and its audit token alike) as whichever
// process last used the socket, as that process is now, so a stranger that
// opens the socket and then execs the genuine program passes any such check.
//
// The proof is a signature with the approval key over the verifier's fresh
// challenge, the request id the verifier asked about, and a digest of
// everything the verifier will show or act on. Each role is its own record
// kind, so a signature made in one role never verifies in another, and Seal
// refuses every role, so no verb that seals a record can be turned into a
// peer. Only the code that runs the exchange signs, through a PeerSigner
// that can sign its one role and nothing else.

// Role is a peer's part in an exchange; it is the signed message's kind.
type Role string

// The peer roles.
const (
	RoleBroker      Role = "peer.broker"  // the Desktop approval broker's answer to a hook
	RoleHook        Role = "peer.hook"    // a hook's request to the broker
	RoleLaneSession Role = "lane.session" // the resource lane's key for one held request
	RoleJevVerdict  Role = "jev.verdict"  // the Jev worker's verdict
)

// IsPeerRole reports whether kind is a peer role, which only a PeerSigner signs.
func IsPeerRole(kind string) bool {
	switch Role(kind) {
	case RoleBroker, RoleHook, RoleLaneSession, RoleJevVerdict:
		return true
	}
	return false
}

// Challenge is a verifier's fresh random value for one exchange.
type Challenge [32]byte

// NewChallenge is a fresh challenge.
func NewChallenge() (Challenge, error) {
	var c Challenge
	_, err := rand.Read(c[:])
	return c, err
}

// ErrPeer means a peer's proof did not check: the other end is not the
// genuine OpenBox peer for this exchange, or the key is unavailable.
var ErrPeer = errors.New("the other end did not prove it is OpenBox")

// peerFields is the signed body. Field order and the id alphabet make its
// JSON encoding exact, so another implementation (the Rust vault helper)
// builds the same bytes without a JSON library.
type peerFields struct {
	Challenge string `json:"challenge"`
	ID        string `json:"id"`
	Payload   string `json:"payload"`
}

// validPeerID is 1 to 128 characters of [A-Za-z0-9._-].
func validPeerID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func peerMessage(role Role, c Challenge, id string, payload []byte) ([]byte, error) {
	if !IsPeerRole(string(role)) {
		return nil, fmt.Errorf("approvalsig: %q is not a peer role", role)
	}
	if !validPeerID(id) {
		return nil, fmt.Errorf("approvalsig: %q is not a peer request id", id)
	}
	digest := sha256.Sum256(payload)
	return Message(string(role), peerFields{Challenge: hex.EncodeToString(c[:]), ID: id, Payload: hex.EncodeToString(digest[:])})
}

// PeerSigner signs one role's messages and nothing else. It holds its own
// signer rather than the process's, so a process that is a peer (the lane,
// the broker) never installs a signer that could seal a grant.
type PeerSigner struct {
	role Role
	s    Signer
}

// NewPeerSigner is a signer for role, over s's key.
func NewPeerSigner(role Role, s Signer) (*PeerSigner, error) {
	if !IsPeerRole(string(role)) {
		return nil, fmt.Errorf("approvalsig: %q is not a peer role", role)
	}
	if s == nil {
		s = unavailable{}
	}
	return &PeerSigner{role: role, s: s}, nil
}

// PrivateLoader is a Signer that can load its private key without signing.
type PrivateLoader interface{ LoadPrivate() error }

// Load loads the private key now and checks it against the pin, so a peer
// that serves for a long time fails at start, not on its first answer, when
// its key was deleted or replaced. A store that only reports that its item
// exists would still report ready after the item was overwritten.
func (p *PeerSigner) Load() error {
	if l, ok := p.s.(PrivateLoader); ok {
		return l.LoadPrivate()
	}
	return ErrUnavailable
}

// Sign signs challenge, id and payload in this signer's role.
func (p *PeerSigner) Sign(c Challenge, id string, payload []byte) (string, error) {
	msg, err := peerMessage(p.role, c, id, payload)
	if err != nil {
		return "", err
	}
	return p.s.Sign(msg)
}

// processSigner is the process's installed signer (SetSigner), looked up at
// each use so a peer signer made before SetSigner still uses the installed
// key. It never leaves this package: raw signing stays here.
type processSigner struct{}

func (processSigner) Sign(msg []byte) (string, error) {
	s, _ := signer()
	return s.Sign(msg)
}

func (processSigner) Verify(msg []byte, sig string) error {
	s, _ := signer()
	return s.Verify(msg, sig)
}

func (processSigner) LoadPrivate() error {
	s, _ := signer()
	if l, ok := s.(PrivateLoader); ok {
		return l.LoadPrivate()
	}
	return ErrUnavailable
}

// ProcessPeerSigner is a signer for role over the process's installed key.
// Call Load at start in a long-lived peer.
func ProcessPeerSigner(role Role) *PeerSigner {
	p, err := NewPeerSigner(role, processSigner{})
	if err != nil {
		panic(err) // role is one of the package's constants
	}
	return p
}

// VerifyProcessPeer is VerifyPeer with the process's installed key's pin.
func VerifyProcessPeer(role Role, c Challenge, id string, payload []byte, sig string) error {
	return VerifyPeer(processSigner{}, role, c, id, payload, sig)
}

// VerifyPeer checks a peer's signature in role over the verifier's own
// challenge, the id it asked about and the payload it received, with v's
// public key (the pin). Any failure, an unreachable pin included, is ErrPeer.
func VerifyPeer(v Signer, role Role, c Challenge, id string, payload []byte, sig string) error {
	msg, err := peerMessage(role, c, id, payload)
	if err != nil {
		return errors.Join(ErrPeer, err)
	}
	if sig == "" || v == nil {
		return ErrPeer
	}
	if err := v.Verify(msg, sig); err != nil {
		return errors.Join(ErrPeer, err)
	}
	return nil
}

// AnswerPayload is the signed payload of an answer (RoleBroker,
// RoleJevVerdict): the SHA-256 of the exact request bytes the answerer
// received, then the exact result bytes it sends. Binding the request means
// a genuine answer to one request, passed along by an impostor under another
// request's challenge and id, does not verify; the digest's fixed width
// keeps the split between request and result unambiguous. Both are hashed as
// sent on the wire, so no side re-encodes them.
func AnswerPayload(request, result []byte) []byte {
	d := sha256.Sum256(request)
	return append(d[:], result...)
}

// Offer is the resource lane's key for one held request: an X25519 public
// key, signed in RoleLaneSession over the requester's challenge, the request
// id, the key and the held request's fields as the lane will act on them.
type Offer struct {
	Key []byte `json:"key"`
	Sig string `json:"sig"`
}

// Session is the lane's private half of an Offer. It opens one box sealed for
// its request. It is not safe for concurrent use: the lane holds its sessions
// under its own lock.
type Session struct {
	priv *ecdh.PrivateKey
}

func offerPayload(key, held []byte) []byte {
	return append(append([]byte(nil), key...), held...)
}

// OfferSession makes a fresh key for request id and signs it with held,
// the request's fields, for the requester that sent challenge.
func OfferSession(lane *PeerSigner, c Challenge, id string, held []byte) (Offer, *Session, error) {
	if lane == nil || lane.role != RoleLaneSession {
		return Offer{}, nil, errors.New("approvalsig: a session is offered only in the lane's role")
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return Offer{}, nil, err
	}
	key := priv.PublicKey().Bytes()
	sig, err := lane.Sign(c, id, offerPayload(key, held))
	if err != nil {
		return Offer{}, nil, err
	}
	return Offer{Key: key, Sig: sig}, &Session{priv: priv}, nil
}

const sealInfo = "openbox-lane-seal/2"

// sealKey derives the box key for request id between the lane's key and the
// sealer's one-time key.
func sealKey(shared []byte, id string, lane, sealer []byte) ([]byte, error) {
	info := append(append([]byte(sealInfo+"\x00"+id+"\x00"), lane...), sealer...)
	return hkdf.Key(sha256.New, shared, nil, string(info), 32)
}

func sealGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// SealToSession checks offer against the pin (v) for the requester's own
// challenge, request id and the held fields it was shown, then seals
// plaintext to the offered key. The box is the sealer's one-time public key,
// a nonce and the AES-256-GCM ciphertext with id as additional data. An
// offer that does not check gets nothing.
func SealToSession(v Signer, c Challenge, id string, held []byte, offer Offer, plaintext []byte) ([]byte, error) {
	if len(offer.Key) != 32 {
		return nil, ErrPeer
	}
	if err := VerifyPeer(v, RoleLaneSession, c, id, offerPayload(offer.Key, held), offer.Sig); err != nil {
		return nil, err
	}
	mine, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, sealNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return sealWith(mine, nonce, id, offer.Key, plaintext)
}

const sealNonceSize = 12

// sealWith seals plaintext for request id to the lane key laneKey with the
// sealer's one-time key mine and nonce. SealToSession draws both fresh; a
// test fixes them to pin the encoding.
func sealWith(mine *ecdh.PrivateKey, nonce []byte, id string, laneKey, plaintext []byte) ([]byte, error) {
	lane, err := ecdh.X25519().NewPublicKey(laneKey)
	if err != nil {
		return nil, errors.Join(ErrPeer, err)
	}
	shared, err := mine.ECDH(lane)
	if err != nil {
		return nil, errors.Join(ErrPeer, err)
	}
	key, err := sealKey(shared, id, laneKey, mine.PublicKey().Bytes())
	clear(shared)
	if err != nil {
		return nil, err
	}
	aead, err := sealGCM(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != aead.NonceSize() {
		return nil, errors.New("approvalsig: wrong nonce size")
	}
	box := make([]byte, 0, 32+len(nonce)+len(plaintext)+aead.Overhead())
	box = append(append(box, mine.PublicKey().Bytes()...), nonce...)
	return aead.Seal(box, nonce, plaintext, []byte(id)), nil
}

// Open opens a box sealed for request id to this session's key. A session
// opens one box and then forgets its key: anyone who saw the offer can seal
// to it, so the lane must act on at most one delivery per held request, and
// a box is only a delivery of material, never evidence that anyone approved.
func (s *Session) Open(id string, box []byte) ([]byte, error) {
	const head = 32 + sealNonceSize
	if s == nil || len(box) < head+16 || !validPeerID(id) {
		return nil, errors.New("approvalsig: not a sealed answer")
	}
	if s.priv == nil {
		return nil, errors.New("approvalsig: this session already opened its answer")
	}
	sealer, err := ecdh.X25519().NewPublicKey(box[:32])
	if err != nil {
		return nil, err
	}
	shared, err := s.priv.ECDH(sealer)
	if err != nil {
		return nil, err
	}
	key, err := sealKey(shared, id, s.priv.PublicKey().Bytes(), box[:32])
	clear(shared)
	if err != nil {
		return nil, err
	}
	aead, err := sealGCM(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, box[32:head], box[head:], []byte(id))
	if err != nil {
		return nil, err
	}
	// Only a box that opens uses the session up, so bytes that are not a
	// box cannot spend it before the genuine delivery arrives.
	s.priv = nil
	return plaintext, nil
}

// OfferProcessSession is OfferSession in the lane's role over the process's
// installed key.
func OfferProcessSession(c Challenge, id string, held []byte) (Offer, *Session, error) {
	return OfferSession(ProcessPeerSigner(RoleLaneSession), c, id, held)
}

// CheckProcessOffer checks offer against the process's pin without sealing:
// a sender checks it before showing a prompt or reading a secret.
func CheckProcessOffer(c Challenge, id string, held []byte, offer Offer) error {
	if len(offer.Key) != 32 {
		return ErrPeer
	}
	return VerifyPeer(processSigner{}, RoleLaneSession, c, id, offerPayload(offer.Key, held), offer.Sig)
}

// SealToProcessOffer is SealToSession checked against the process's pin.
func SealToProcessOffer(c Challenge, id string, held []byte, offer Offer, plaintext []byte) ([]byte, error) {
	return SealToSession(processSigner{}, c, id, held, offer, plaintext)
}
