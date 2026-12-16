package trace

import (
	"encoding/json"
	"reflect"
	"sync/atomic"
)

// The trace keeps no API key, bearer token or private key, and keeps no
// command or file text while content capture is off. This package has no
// secret detector of its own (it has no repo imports); the process installs
// one with SetRedactor, and the switch with SetContentCapture. Every string
// a record carries passes the redactor once, when it is written; a body too
// large to keep whole is redacted by Body before it is cut, so a secret
// across the cut is still found whole.

var (
	redactor       atomic.Pointer[func(string) string]
	contentCapture atomic.Pointer[func() bool]
)

// SetRedactor installs the function that removes secrets from every string
// the trace stores. nil removes it.
func SetRedactor(fn func(string) string) {
	if fn == nil {
		redactor.Store(nil)
		return
	}
	redactor.Store(&fn)
}

// SetContentCapture installs the switch Body consults: while it reports
// false a body is recorded by its size only. nil means content is kept.
func SetContentCapture(fn func() bool) {
	if fn == nil {
		contentCapture.Store(nil)
		return
	}
	contentCapture.Store(&fn)
}

func redact(s string) string {
	fn := redactor.Load()
	if fn == nil || s == "" {
		return s
	}
	return (*fn)(s)
}

func contentKept() bool {
	fn := contentCapture.Load()
	return fn == nil || (*fn)()
}

// ContentKept reports whether the trace keeps content (a prompt, a goal, an
// agent's message) as text: the switch Body consults. A caller putting such
// text in a record's Summary, which Body never sees, asks it first.
func ContentKept() bool { return contentKept() }

// redactMargin is how far past the body cap a body is scanned, so a secret
// the cut crosses is redacted before the cut.
const redactMargin = 8 << 10

// omittedMarker stands for a body content capture keeps out of the trace.
type omittedMarker struct {
	Omitted bool `json:"omitted"`
	Bytes   int  `json:"bytes"`
}

// scrubDetail redacts every string in a record's detail, recursively.
func scrubDetail(d map[string]any) map[string]any {
	if d == nil || redactor.Load() == nil {
		return d
	}
	out := make(map[string]any, len(d))
	for k, v := range d {
		out[k] = scrubValue(v)
	}
	return out
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case nil, bool, int, int64, uint64, float64, omittedMarker:
		return v
	case string:
		return redact(x)
	case json.RawMessage:
		if len(x) == 0 {
			return v
		}
		return redactJSON(x)
	case truncatedMarker:
		return v // Body redacted its head before the cut
	case map[string]any:
		return scrubDetail(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = scrubValue(e)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = redact(e)
		}
		return out
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint,
		reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return v
	}
	b, err := json.Marshal(v)
	if err != nil {
		return v // the writer's own marshal reports it
	}
	return redactJSON(b)
}

// redactJSON redacts an encoded value. The redactor's placeholders are JSON
// string-safe; a result that no longer parses is kept as a string.
func redactJSON(b []byte) any {
	out := redact(string(b))
	switch {
	case out == string(b):
		return json.RawMessage(b)
	case json.Valid([]byte(out)):
		return json.RawMessage(out)
	}
	return out
}
