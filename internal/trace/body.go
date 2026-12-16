package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"unicode/utf8"
)

// truncatedMarker is what Body/JSON stores in place of a body over
// MaxBodyBytes: a reader can still recognize the body by its hash and length
// and can still see its shape via head, without the trace itself carrying an
// unbounded blob.
type truncatedMarker struct {
	Truncated bool   `json:"truncated"`
	Bytes     int    `json:"bytes"`
	SHA256    string `json:"sha256"`
	Head      string `json:"head"`
}

// Body returns s when it fits under MaxBodyBytes (the writer redacts it with
// every other string), else a marker carrying the sha256 of the whole body
// as redacted (only the scanned head can change), the original byte count,
// and a UTF-8-safe head (the first MaxBodyBytes bytes, trimmed back to a full
// rune boundary so the marker is itself valid JSON string data rather than a
// cut multi-byte sequence). The head is redacted before it is cut, so a
// secret across the cut is found whole. While content capture is off it is a
// marker with the byte count only.
func Body(s string) any {
	return BodyWithCapture(s, contentKept())
}

// BodyWithCapture is the explicit per-record variant for shared producers.
// It retains Body's shape and cap without consulting ambient provider state.
func BodyWithCapture(s string, capture bool) any {
	if !capture {
		return omittedMarker{Omitted: true, Bytes: len(s)}
	}
	if len(s) <= MaxBodyBytes {
		return s
	}
	raw := utf8Head(s, MaxBodyBytes+redactMargin)
	scanned := redact(raw)
	h := sha256.New()
	h.Write([]byte(scanned))
	h.Write([]byte(s[len(raw):]))
	return truncatedMarker{
		Truncated: true,
		Bytes:     len(s),
		SHA256:    hex.EncodeToString(h.Sum(nil)),
		Head:      utf8Head(scanned, MaxBodyBytes),
	}
}

// utf8Head returns the first n bytes of s, trimmed back so it never ends on
// a truncated multi-byte rune. s is assumed already valid UTF-8 (Go strings
// from JSON/text sources are), so the only way the prefix can be invalid is
// a cut at the tail.
func utf8Head(s string, n int) string {
	if n >= len(s) {
		return s
	}
	head := s[:n]
	for len(head) > 0 && !utf8.ValidString(head) {
		head = head[:len(head)-1]
	}
	return head
}

// JSON marshals v and returns it as json.RawMessage (the writer redacts it)
// when the encoding fits under MaxBodyBytes, else the same truncated marker Body produces, computed
// over the marshalled JSON string rather than v itself. A marshal failure is
// folded into the marker path too (over err.Error()) so a bad Detail value
// degrades a record instead of losing the Emit that carries it. While
// content capture is off it is a marker with the byte count only, as Body
// is, whatever the size: every caller passes content (an event, headers,
// attributes).
func JSON(v any) any {
	return JSONWithCapture(v, contentKept())
}

func JSONWithCapture(v any, capture bool) any {
	b, err := json.Marshal(v)
	if err != nil {
		return BodyWithCapture("trace: JSON marshal failed: "+err.Error(), capture)
	}
	if !capture {
		return omittedMarker{Omitted: true, Bytes: len(b)}
	}
	if len(b) <= MaxBodyBytes {
		return json.RawMessage(b)
	}
	return BodyWithCapture(string(b), capture)
}
