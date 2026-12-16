package scanner

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"slices"
	"sync"
	"time"
)

const (
	coverageWindow          = 10 * time.Minute
	maxCoverageEntries      = 1024
	maxSessionEntries       = 128
	maxCoverageBytes        = 4 << 20
	maxSessionCoverageBytes = 256 << 10
)

type coverageKey [sha256.Size]byte

type scanClaim struct {
	outcome ScanOutcome
	session string
	key     coverageKey
	done    chan struct{}
	expires time.Time
}

type coverageUsage struct {
	entries int
	bytes   int
}

// dedupe holds reusable claims and observable outcomes for one scanner's
// evaluator snapshot. Pending entries cannot be evicted. Terminal entries
// expire and are evicted in settlement order under either resource limit.
type dedupe struct {
	mu       sync.Mutex
	now      func() time.Time
	version  string
	secret   [sha256.Size]byte
	claims   map[coverageKey]*scanClaim
	refs     map[string]*scanClaim
	terminal list.List
	total    coverageUsage
	sessions map[string]coverageUsage
}

func newDedupe(now func() time.Time) *dedupe {
	d := &dedupe{now: now, claims: map[coverageKey]*scanClaim{}, refs: map[string]*scanClaim{}, sessions: map[string]coverageUsage{}}
	rand.Read(d.secret[:])
	return d
}

// key compares evaluated bytes and their block boundaries after file
// resolution. Source, inbox location and wire request ID do not affect
// evaluation. Block order is significant to the evaluator's shared budget.
func (d *dedupe) key(j *job) coverageKey {
	if j.req.ToolUseID == "" || anyTruncated(j.blocks) {
		return coverageKey{}
	}
	mac := hmac.New(sha256.New, d.secret[:])
	writeSize := func(n int) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(n))
		mac.Write(size[:])
	}
	write := func(s string) {
		writeSize(len(s))
		io.WriteString(mac, s)
	}
	write(j.req.SessionRef)
	write(j.req.Provider)
	write(j.req.Checkpoint)
	write(j.req.Tool)
	write(j.req.ToolUseID)
	skip := slices.Clone(j.req.SkipCategories)
	slices.Sort(skip)
	writeSize(len(skip))
	for _, category := range skip {
		write(category)
	}
	for _, b := range j.blocks {
		write(b.Field)
		write(b.Text)
	}
	var key coverageKey
	mac.Sum(key[:0])
	return key
}

// admit returns an existing claim or creates an opaque reference for new
// work. Capacity pressure may discard old results, never suppress new work.
func (d *dedupe) admit(session string, key coverageKey) (claim *scanClaim, outcome ScanOutcome, duplicate bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.expire()
	if key != (coverageKey{}) && d.claims[key] != nil {
		return nil, d.claims[key].outcome, true
	}
	ref := NewRequestID() + NewRequestID()
	for d.refs[ref] != nil {
		ref = NewRequestID() + NewRequestID()
	}
	c := &scanClaim{outcome: ScanOutcome{Ref: ref, State: ScanPending, CorpusVersion: d.version}, session: session, key: key, done: make(chan struct{})}
	if !d.makeRoom(session, 1, claimBytes(c)) {
		return nil, ScanOutcome{State: ScanUnavailable}, false
	}
	d.refs[ref] = c
	if key != (coverageKey{}) {
		d.claims[key] = c
	}
	d.account(c.session, 1, claimBytes(c))
	return c, c.outcome, false
}

func claimBytes(c *scanClaim) int {
	return len(c.key) + len(c.session) + len(c.outcome.Ref) + len(c.outcome.CorpusVersion) + ruleBytes(c.outcome.RuleIDs)
}

func ruleBytes(rules []string) int {
	bytes := 0
	for _, rule := range rules {
		bytes += 16 + len(rule) // string header and bytes
	}
	return bytes
}

// finish keeps the outcome visible to followers, even if incomplete work
// must release its equivalence key for a retry.
func (d *dedupe) finish(c *scanClaim, state ScanState, rules []string) ScanOutcome {
	if c == nil {
		return ScanOutcome{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if c.outcome.State != ScanPending {
		return ScanOutcome{}
	}
	d.expire()
	size := ruleBytes(rules)
	if !d.makeRoom(c.session, 0, size) {
		state, rules, size = ScanFailed, nil, 0
	}
	c.outcome.State, c.outcome.RuleIDs = state, rules
	if state != ScanCompleted && d.claims[c.key] == c {
		delete(d.claims, c.key)
	}
	d.account(c.session, 0, size)
	c.expires = d.now().Add(coverageWindow)
	d.terminal.PushBack(c)
	close(c.done)
	return c.outcome
}

func (d *dedupe) wait(ctx context.Context, session, ref string, timeout time.Duration) ScanOutcome {
	d.mu.Lock()
	d.expire()
	c := d.refs[ref]
	if c == nil || c.session != session {
		d.mu.Unlock()
		return ScanOutcome{Ref: ref, State: ScanUnavailable}
	}
	d.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return c.outcome
}

func (d *dedupe) expire() {
	now := d.now()
	for e := d.terminal.Front(); e != nil && !e.Value.(*scanClaim).expires.After(now); e = d.terminal.Front() {
		d.remove(e)
	}
}

func (d *dedupe) makeRoom(session string, entries, bytes int) bool {
	if bytes > maxSessionCoverageBytes {
		return false
	}
	for {
		usage := d.sessions[session]
		if usage.entries+entries <= maxSessionEntries && usage.bytes+bytes <= maxSessionCoverageBytes {
			break
		}
		e := d.terminal.Front()
		for e != nil && e.Value.(*scanClaim).session != session {
			e = e.Next()
		}
		if e == nil {
			return false
		}
		d.remove(e)
	}
	for d.total.entries+entries > maxCoverageEntries || d.total.bytes+bytes > maxCoverageBytes {
		e := d.terminal.Front()
		if e == nil {
			return false
		}
		d.remove(e)
	}
	return true
}

func (d *dedupe) remove(e *list.Element) {
	d.terminal.Remove(e)
	c := e.Value.(*scanClaim)
	delete(d.refs, c.outcome.Ref)
	if d.claims[c.key] == c {
		delete(d.claims, c.key)
	}
	d.account(c.session, -1, -claimBytes(c))
}

func (d *dedupe) account(session string, entries, bytes int) {
	d.total.entries += entries
	d.total.bytes += bytes
	u := d.sessions[session]
	u.entries += entries
	u.bytes += bytes
	if u.entries == 0 {
		delete(d.sessions, session)
		return
	}
	d.sessions[session] = u
}
