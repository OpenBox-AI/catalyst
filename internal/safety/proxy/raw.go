package proxy

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// windowBytes is the fallback window: the newest 48 KiB, as the relay's own
// request selector keeps.
const windowBytes = 48 << 10

// maxDecodedBody bounds a decoded body, the relay's own request limit.
const maxDecodedBody = 64 << 20

// unparsedMarker heads a window the parsers could not read.
const unparsedMarker = "[openbox: unparsed: request shape not recognised]\n"

// credentialHeaders are scrubbed before a header map is kept, the same list
// the relay redacts in its captures.
var credentialHeaders = map[string]bool{
	"Authorization": true, "Proxy-Authorization": true, "Cookie": true, "Set-Cookie": true,
	"X-Api-Key": true, "Api-Key": true, "X-Auth-Token": true, "X-Amz-Security-Token": true,
}

// RawRequest is one relayed request as the transport lane read it off the
// wire: the decoded body and the non-credential headers. Nothing in it is
// stored.
type RawRequest struct {
	Method, Host, Path string
	Headers            map[string]string
	Body               []byte
	// Undecodable reports a content encoding this package cannot read (br,
	// zstd, deflate or several layers): Body is nil and the request is only
	// counted.
	Undecodable bool
}

// FromAttribution builds a RawRequest from what the lane holds for one call.
// path loses its query; credential headers are dropped; a gzip body is
// decoded.
func FromAttribution(method, host, path string, hdr http.Header, body []byte) RawRequest {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	r := RawRequest{Method: method, Host: host, Path: path, Headers: map[string]string{}}
	for name, values := range hdr {
		canonical := textproto.CanonicalMIMEHeaderKey(name)
		if !credentialHeaders[canonical] {
			r.Headers[canonical] = strings.Join(values, ", ")
		}
	}
	enc := strings.ToLower(strings.TrimSpace(strings.Join(hdr.Values("Content-Encoding"), ",")))
	switch enc {
	case "", "identity":
		r.Body = body
	case "gzip", "x-gzip":
		if b, err := gunzip(body); err == nil {
			r.Body = b
		} else {
			r.Undecodable = true
		}
	default:
		r.Undecodable = true
	}
	return r
}

func gunzip(body []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	b, err := io.ReadAll(io.LimitReader(zr, maxDecodedBody+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxDecodedBody {
		return nil, io.ErrShortBuffer
	}
	return b, nil
}

// Window is the newest 48 KiB of the body, cut on a rune boundary and marked
// unparsed: what a request no parser reads is checked by.
func (r RawRequest) Window() string {
	if len(r.Body) == 0 {
		return ""
	}
	b := r.Body
	if len(b) > windowBytes {
		b = b[len(b)-windowBytes:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return unparsedMarker + string(b)
}

// Stash holds raw request bodies between the relay's attribution closure,
// which sees only the bytes, and its gate, which sees the headers and URL of
// the same call. It is bounded by count, bytes and age; a body nobody claims
// is evicted and counted.
type Stash struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	ttl        time.Duration
	order      []string
	items      map[string]stashed
	size       int64
	evicted    atomic.Int64
	now        func() time.Time
}

type stashed struct {
	body []byte
	at   time.Time
}

// NewStash returns a stash of at most maxEntries bodies and maxBytes bytes,
// each kept at most ttl.
func NewStash(maxEntries int, maxBytes int64, ttl time.Duration) *Stash {
	return &Stash{maxEntries: maxEntries, maxBytes: maxBytes, ttl: ttl, items: map[string]stashed{}, now: time.Now}
}

// Put keeps body (shared, not copied: the relay never changes it) and returns
// its id, or "" when the body is empty or larger than the stash.
func (s *Stash) Put(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	n := int64(len(body))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for len(s.order) > 0 {
		oldest := s.order[0]
		it, ok := s.items[oldest]
		expired := ok && now.Sub(it.at) > s.ttl
		if ok && !expired && len(s.items) < s.maxEntries && s.size+n <= s.maxBytes {
			break
		}
		s.order = s.order[1:]
		if ok {
			delete(s.items, oldest)
			s.size -= int64(len(it.body))
			s.evicted.Add(1)
		}
	}
	if n > s.maxBytes {
		s.evicted.Add(1)
		return ""
	}
	if len(s.order) > 4*s.maxEntries {
		// Claimed ids wait behind an unclaimed one; drop them.
		live := s.order[:0]
		for _, id := range s.order {
			if _, ok := s.items[id]; ok {
				live = append(live, id)
			}
		}
		s.order = live
	}
	id := newID()
	s.items[id] = stashed{body: body, at: now}
	s.order = append(s.order, id)
	s.size += n
	return id
}

// Claim takes the body stashed under id.
func (s *Stash) Claim(id string) ([]byte, bool) {
	if id == "" {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[id]
	if !ok {
		return nil, false
	}
	delete(s.items, id)
	s.size -= int64(len(it.body))
	// The id stays in order until it reaches the front; Put skips it.
	return it.body, true
}

// Len is how many bodies are stashed.
func (s *Stash) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// Bytes is the size of the stashed bodies.
func (s *Stash) Bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.size
}

// Evicted is how many bodies were dropped unclaimed.
func (s *Stash) Evicted() int64 { return s.evicted.Load() }

// newID is a random 16-hex id.
func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("proxy: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
