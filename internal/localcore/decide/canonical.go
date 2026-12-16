// Package decide is the reference model of the authored
// constraint leg: the canonical policy projection and its hash, the
// transition from client facts, stored grants and suppressions to findings,
// and the mapping of findings to a verdict. It is pure (no I/O), so the same
// cases (testdata/decisions.json) drive this model and the live leg.
package decide

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"unicode/utf8"
)

// Canonical encodes v as canonical JSON: object keys sorted by Unicode code
// point, no insignificant whitespace, strings escaped only where JSON
// requires it (", \ and U+0000..U+001F, the latter as \u00xx except the five
// short forms), integers in plain decimal. It is RFC 8785 restricted to the
// value types a policy projection holds, and it is byte-identical to the
// Backend's TypeScript encoder on the shared vectors (testdata/hash-vectors).
//
// Accepted values: nil, bool, string, int, int64, []any, []string,
// map[string]any. Anything else, a float included, is an error: a projection
// with a value the other side would encode differently must not hash at all.
func Canonical(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := encode(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func encode(b *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		return encodeString(b, t)
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case []string:
		b.WriteByte('[')
		for i, s := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encodeString(b, s); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encode(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		SortCodePoints(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encodeString(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := encode(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("constraintdecision: %T has no canonical encoding", v)
	}
	return nil
}

var errInvalidUTF8 = errors.New("constraintdecision: string is not valid UTF-8")

func encodeString(b *bytes.Buffer, s string) error {
	if !utf8.ValidString(s) {
		return errInvalidUTF8
	}
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 {
				fmt.Fprintf(b, `\u%04x`, c)
			} else {
				b.WriteByte(c) // UTF-8 bytes pass through, U+2028/U+2029 included
			}
		}
	}
	b.WriteByte('"')
	return nil
}

// SortCodePoints sorts strings by Unicode code point. For valid UTF-8 that
// is byte order, which differs from UTF-16 code-unit order only above the
// BMP; the TypeScript side compares code points explicitly to match.
func SortCodePoints(s []string) { sort.Strings(s) }
