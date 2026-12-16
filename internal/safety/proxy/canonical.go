package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

var cacheControlKey = []byte(`"cache_control"`)

// StripCacheControl removes every "cache_control" member (key, value and the
// comma that joins it to its neighbour) from a JSON document, so a cache
// marker moving between turns leaves the digest of every message unchanged.
// The scan is string-aware: braces and the key's text inside strings are
// left alone. Input that is not JSON is returned with whatever members could
// be recognised removed; the result is only ever hashed.
func StripCacheControl(raw []byte) []byte {
	if !bytes.Contains(raw, cacheControlKey) {
		return raw
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '"' {
			out = append(out, raw[i])
			i++
			continue
		}
		end := stringEnd(raw, i)
		if bytes.Equal(raw[i:end], cacheControlKey) {
			if colon := skipSpace(raw, end); colon < len(raw) && raw[colon] == ':' {
				valEnd := valueEnd(raw, skipSpace(raw, colon+1))
				if k := lastNonSpace(out); k >= 0 && out[k] == ',' {
					// A later member: drop the comma before it.
					out = out[:k]
					i = valEnd
					continue
				}
				// The first member: drop the comma after it, if any.
				if next := skipSpace(raw, valEnd); next < len(raw) && raw[next] == ',' {
					i = next + 1
				} else {
					i = valEnd
				}
				continue
			}
		}
		out = append(out, raw[i:end]...)
		i = end
	}
	return out
}

// stringEnd returns the index just past the string starting at raw[i] == '"'.
func stringEnd(raw []byte, i int) int {
	for j := i + 1; j < len(raw); j++ {
		switch raw[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(raw)
}

// valueEnd returns the index just past the JSON value starting at raw[i].
func valueEnd(raw []byte, i int) int {
	if i >= len(raw) {
		return len(raw)
	}
	switch raw[i] {
	case '"':
		return stringEnd(raw, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(raw); j++ {
			switch raw[j] {
			case '"':
				j = stringEnd(raw, j) - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1
				}
			}
		}
		return len(raw)
	}
	j := i
	for j < len(raw) && raw[j] != ',' && raw[j] != '}' && raw[j] != ']' && !isSpace(raw[j]) {
		j++
	}
	return j
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func skipSpace(raw []byte, i int) int {
	for i < len(raw) && isSpace(raw[i]) {
		i++
	}
	return i
}

func lastNonSpace(b []byte) int {
	k := len(b) - 1
	for k >= 0 && isSpace(b[k]) {
		k--
	}
	return k
}

// CanonicalJSON encodes v with object keys sorted, no insignificant
// whitespace, HTML characters unescaped and numbers in their literal form.
// A []byte or json.RawMessage is read as a JSON document.
func CanonicalJSON(v any) ([]byte, error) {
	var raw []byte
	switch t := v.(type) {
	case []byte:
		raw = t
	case json.RawMessage:
		raw = t
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("proxy: canonical encode: %w", err)
		}
		raw = b
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("proxy: canonical decode: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("proxy: canonical decode: trailing data")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("proxy: canonical encode: %w", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Digest is the 64-hex SHA-256 of b.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
