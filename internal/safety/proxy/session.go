package proxy

import (
	"container/list"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Production bounds of the session store.
const (
	MaxSessions = 256
	MaxDigests  = 4096
)

// Delta is what one request adds to its session.
type Delta struct {
	// New are the messages to check: unseen, never the assistant's.
	New []Message
	// Digests are every message digest of the request, in order.
	Digests                     []string
	SystemChanged, ToolsChanged bool
	// Cold is an unknown session arriving with history: only its newest
	// turn was returned and ColdSkipped messages were marked seen unchecked.
	Cold        bool
	ColdSkipped int
}

// Store remembers, per session, the digests of messages already shown and
// the per-session facts the secret check and the tool facts need. It is
// memory only and bounded: the least recently used session goes first, and a
// session over its digest bound drops its oldest half.
type Store struct {
	mu          sync.Mutex
	maxSessions int
	maxDigests  int
	lru         *list.List
	byRef       map[string]*list.Element
}

type session struct {
	ref       string
	order     []string
	seen      map[string]bool
	seenFIFO  []string
	system    string
	tools     string
	toolDefs  map[string]string // wire name -> digest last enqueued
	secrets   map[string][]secretHit
	reported  map[string]bool // dedupe keys recorded
	held      map[string]string
	heldOrder []string
}

// NewStore returns a store bounded to maxSessions sessions of at most
// maxDigests digests each.
func NewStore(maxSessions, maxDigests int) *Store {
	return &Store{maxSessions: maxSessions, maxDigests: maxDigests, lru: list.New(), byRef: map[string]*list.Element{}}
}

// Len is the number of sessions held.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lru.Len()
}

func (s *Store) digests(ref string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.byRef[ref]; ok {
		return len(e.Value.(*session).seen)
	}
	return 0
}

// get returns ref's session, creating it (and evicting the least recently
// used one) when absent. The caller holds s.mu.
func (s *Store) get(ref string) (*session, bool) {
	if e, ok := s.byRef[ref]; ok {
		s.lru.MoveToFront(e)
		return e.Value.(*session), true
	}
	ss := &session{ref: ref, seen: map[string]bool{}, toolDefs: map[string]string{},
		secrets: map[string][]secretHit{}, reported: map[string]bool{}, held: map[string]string{}}
	s.byRef[ref] = s.lru.PushFront(ss)
	for s.lru.Len() > s.maxSessions {
		old := s.lru.Back()
		s.lru.Remove(old)
		delete(s.byRef, old.Value.(*session).ref)
	}
	return ss, false
}

// with runs f on ref's session under the store lock.
func (s *Store) with(ref string, f func(*session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, _ := s.get(ref)
	f(ss)
}

// Select returns the messages of p its session has not shown before and
// records p as the session's latest request.
func (s *Store) Select(ref string, p Parsed) Delta {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, known := s.get(ref)
	d := Delta{Digests: make([]string, len(p.Messages))}
	for i, m := range p.Messages {
		d.Digests[i] = m.Digest
	}
	d.SystemChanged = p.SystemDigest != ss.system
	d.ToolsChanged = p.ToolsDigest != ss.tools
	ss.system, ss.tools = p.SystemDigest, p.ToolsDigest

	switch {
	case p.PreviousResponseID != "":
		// A delta request carries only what is new since the response it names.
		for _, m := range p.Messages {
			if m.Role != "assistant" {
				d.New = append(d.New, m)
			}
		}
	case !known && len(p.Messages) > 1:
		d.Cold = true
		d.New, d.ColdSkipped = coldNew(p.Messages)
	default:
		prefix := 0
		for prefix < len(ss.order) && prefix < len(p.Messages) && ss.order[prefix] == p.Messages[prefix].Digest {
			prefix++
		}
		for _, m := range p.Messages[prefix:] {
			if m.Role != "assistant" && !ss.seen[m.Digest] {
				d.New = append(d.New, m)
			}
		}
	}
	for _, m := range p.Messages {
		ss.markSeen(m.Digest)
	}
	ss.order = d.Digests
	ss.trim(s.maxDigests)
	return d
}

func (ss *session) markSeen(digest string) {
	if !ss.seen[digest] {
		ss.seen[digest] = true
		ss.seenFIFO = append(ss.seenFIFO, digest)
	}
}

// trim drops the oldest half of a session's digests while it holds more
// than max.
func (ss *session) trim(max int) {
	for len(ss.seenFIFO) > max {
		half := len(ss.seenFIFO) / 2
		for _, dg := range ss.seenFIFO[:half] {
			delete(ss.seen, dg)
			delete(ss.secrets, dg)
		}
		ss.seenFIFO = append([]string(nil), ss.seenFIFO[half:]...)
	}
}

// coldNew picks what a lane that never saw this session checks: every
// message of the last turn (the run of non-assistant messages at the end)
// and the tool results of the turn before it. The rest is counted skipped.
func coldNew(ms []Message) (out []Message, skipped int) {
	end := len(ms)
	lastStart := end
	for lastStart > 0 && ms[lastStart-1].Role != "assistant" {
		lastStart--
	}
	prevEnd := lastStart
	for prevEnd > 0 && ms[prevEnd-1].Role == "assistant" {
		prevEnd--
	}
	prevStart := prevEnd
	for prevStart > 0 && ms[prevStart-1].Role != "assistant" {
		prevStart--
	}
	for i, m := range ms {
		switch {
		case m.Role == "assistant":
		case i >= lastStart:
			out = append(out, m)
		case i >= prevStart && i < prevEnd:
			if r := partsOfKind(m, KindToolResult); len(r) > 0 {
				out = append(out, Message{Digest: m.Digest, Role: m.Role, Parts: r})
				if len(r) < len(m.Parts) {
					skipped++
				}
			} else {
				skipped++
			}
		default:
			skipped++
		}
	}
	return out, skipped
}

func partsOfKind(m Message, kind string) []Part {
	var out []Part
	for _, p := range m.Parts {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

// SessionRef is the canonical session_ref of a request: the bare carrier
// header value when it is usable, else a conversation id keyed under the
// device key (hookless). "" when neither is available (no device key).
func SessionRef(provider, sessionID string, p Parsed) (ref string, hookless bool) {
	if store.ValidSessionRef(sessionID) {
		return sessionID, false
	}
	sys := ""
	if p.System != nil {
		sys = p.System.Text
	}
	first := ""
	if len(p.Messages) > 0 {
		first = messageText(p.Messages[0])
	}
	fp, _, err := store.Fingerprint("conv", Digest([]byte(sys))+"|"+Digest([]byte(first)))
	if err != nil {
		return "", true
	}
	return "conv-" + fp[:16], true
}

// ProviderFor is the provider a record carries: other for a hookless
// session, whose traffic no hook can claim.
func ProviderFor(provider string, hookless bool) string {
	if hookless {
		return "other"
	}
	switch provider {
	case "claude-code", "codex":
		return provider
	}
	return "other"
}

// messageText joins a message's texts.
func messageText(m Message) string {
	var b strings.Builder
	for i, p := range m.Parts {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

// changedDefs returns the definitions whose digest differs from the one this
// session last had for that wire name, and records the new digests.
func (s *Store) changedDefs(ref string, defs []ToolDef) []ToolDef {
	var out []ToolDef
	s.with(ref, func(ss *session) {
		for _, d := range defs {
			if ss.toolDefs[d.Wire] != d.Digest {
				ss.toolDefs[d.Wire] = d.Digest
				out = append(out, d)
			}
		}
	})
	return out
}
