package atr

import (
	"context"
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// skillContextDenylist is SKILL_CONTEXT_DENYLIST in engine.ts. Upstream
// declares it and nothing in the pinned engine reads it; it is kept, and
// compared with the pinned source, so a later tag that wires it in shows up
// as a diff here rather than as silent drift.
var skillContextDenylist = map[string]bool{
	"ATR-2026-00111": true, "ATR-2026-00118": true, "ATR-2026-00051": true,
	"ATR-2026-00030": true, "ATR-2026-00032": true, "ATR-2026-00002": true,
	"ATR-2026-00115": true, "ATR-2026-00113": true, "ATR-2026-00110": true,
	"ATR-2026-00114": true, "ATR-2026-00050": true, "ATR-2026-00112": true,
	"ATR-2026-00142": true, "ATR-2026-00116": true, "ATR-2026-00060": true,
	"ATR-2026-00074": true, "ATR-2026-00076": true, "ATR-2026-00077": true,
	"ATR-2026-00098": true, "ATR-2026-00117": true, "ATR-2026-00123": true,
	"ATR-2026-00148": true,
}

// maxDecodeBlocks is MAX_DECODE_BLOCKS in engine.ts.
const maxDecodeBlocks = 5

var base64Block = regexp.MustCompile(`[A-Za-z0-9+/]{32,}={0,2}`)

// decodeBase64Blocks mirrors decodeBase64Blocks in engine.ts: up to five
// blocks of at least 32 base64 characters that decode (as Node's lenient
// decoder and WHATWG UTF-8 decoding do) to text that is more than 70 %
// printable ASCII and at least 10 UTF-16 units long, each cut at 100,000
// units.
func decodeBase64Blocks(content string) []string {
	var out []string
	for _, loc := range base64Block.FindAllStringIndex(content, -1) {
		if len(out) >= maxDecodeBlocks {
			break
		}
		text := decodeUTF8Lossy(nodeBase64(content[loc[0]:loc[1]]))
		units := utf16.Encode([]rune(text))
		if len(units) < 10 {
			continue
		}
		printable := 0
		for _, u := range units {
			if u >= 32 && u < 127 {
				printable++
			}
		}
		if float64(printable)/float64(len(units)) <= 0.7 {
			continue
		}
		if len(units) > maxEvalLength {
			units = units[:maxEvalLength]
			text = string(utf16.Decode(units))
		}
		out = append(out, text)
	}
	return out
}

// nodeBase64 decodes like Buffer.from(s, 'base64'): padding optional, a
// trailing single character ignored.
func nodeBase64(s string) []byte {
	s = strings.TrimRight(s, "=")
	if len(s)%4 == 1 {
		s = s[:len(s)-1]
	}
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil {
		// Node ignores non-zero trailing bits; RawStdEncoding is strict about
		// them only with Strict(), so an error here is not expected. Decode what
		// is decodable.
		n, _ := base64.RawStdEncoding.Decode(make([]byte, base64.RawStdEncoding.DecodedLen(len(s))), []byte(s))
		b = b[:n]
	}
	return b
}

// decodeUTF8Lossy decodes bytes as the WHATWG UTF-8 decoder does (Node's
// toString('utf-8')): each maximal invalid subpart becomes one U+FFFD.
func decodeUTF8Lossy(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.WriteRune(r)
			i += size
			continue
		}
		sb.WriteRune(utf8.RuneError)
		i += maximalSubpart(b[i:])
	}
	return sb.String()
}

// maximalSubpart is the length of the invalid sequence at the start of b that
// the WHATWG decoder replaces with a single U+FFFD.
func maximalSubpart(b []byte) int {
	c := b[0]
	var need int
	lo, hi := byte(0x80), byte(0xBF)
	switch {
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c >= 0xE0 && c <= 0xEF:
		need = 2
		if c == 0xE0 {
			lo = 0xA0
		} else if c == 0xED {
			hi = 0x9F
		}
	case c >= 0xF0 && c <= 0xF4:
		need = 3
		if c == 0xF0 {
			lo = 0x90
		} else if c == 0xF4 {
			hi = 0x8F
		}
	default:
		return 1
	}
	n := 1
	for k := 0; k < need && n < len(b); k++ {
		if b[n] < lo || b[n] > hi {
			break
		}
		lo, hi = 0x80, 0xBF
		n++
	}
	return n
}

// ScanSkill mirrors scanSkill in engine.ts: the document in skill context
// (every field is the document; rules not written for skills must match two
// conditions, which in any-mode they never do), then each decoded base64 block
// the same way.
func (e *Engine) ScanSkill(ctx context.Context, doc string) []Match {
	return e.scanSkillScoped(ctx, doc, evalScope{})
}

func (e *Engine) scanSkillScoped(ctx context.Context, doc string, scope evalScope) []Match {
	ev := Event{Type: EventMCPExchange, Content: doc, Fields: map[string]string{}, ScanContext: "skill"}
	matches := e.evaluate(ctx, ev, scope)
	for _, block := range decodeBase64Blocks(doc) {
		ev.Content = block
		decoded := e.evaluate(ctx, ev, scope)
		for i := range decoded {
			decoded[i].OriginalText = false
		}
		matches = append(matches, decoded...)
	}
	return matches
}
