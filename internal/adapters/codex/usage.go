package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/capturepause"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// So we carry input_tokens / output_tokens / total_tokens directly and must
// not add the cache/reasoning sub-counts (adding would double-count).

// maxRolloutLine bounds what is held in memory. A longer line is skipped; the
// rollout itself may be any size.
const maxRolloutLine = 64 << 20 // 64 MiB

// errRolloutStop stops a line walk early without an error.
var errRolloutStop = errors.New("stop")

// rolloutTokenUsage is the numbers-only projection of a Codex `TokenUsage`
// (codex-rs @ rust-v0.145.0).
type rolloutTokenUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
	// CachedInputTokens / CacheWriteInputTokens are SUB-counts of InputTokens,
	// unlike Claude Code's cache counts which are additive siblings. Bound as of
	// contract v1.1 so they can be reported in their own fields; which means
	// Input must have them subtracted out to be pure input, not added to it.
	CachedInputTokens     int `json:"cached_input_tokens"`
	CacheWriteInputTokens int `json:"cache_write_input_tokens"`
}

type rolloutTokenInfo struct {
	TotalTokenUsage *rolloutTokenUsage `json:"total_token_usage"`
}

const rolloutReasoningType = "reasoning"

// rolloutReasoningSummary is the ONLY reasoning field bound. A reasoning record
// also carries `encrypted_content`, an opaque blob that is deliberately absent
// from this struct: a field with no Go name cannot be egressed by any later
// edit, which is a stronger guarantee than remembering not to send it.
type rolloutReasoningSummary struct {
	Text string `json:"text"`
}

// rolloutPayload is the ALLOWLIST of rollout fields this reader may bind.
//
// It used to be a numbers-only projection, and that structure was itself the
// guarantee that no content escaped. Capturing reasoning gives that up, so the
// guarantee becomes declarative instead: this struct is the complete list, and
// TestRolloutAllowlistIsExhaustive fails when the rollout grows a payload field
// that nobody has classified as bind-or-ignore. A new field must be looked at by
// a person before it can ride along.
type rolloutPayload struct {
	Info *rolloutTokenInfo `json:"info"`
	// Model is the ONE string the numbers projection egresses, and it appears at
	// exactly this path: `turn_context.payload.model`.
	Model string `json:"model"`
	// Type discriminates a response_item; only "reasoning" is read.
	Type string `json:"type"`
	// Summary is the reasoning summary text (content, gated on content_capture and
	// redacted before attachment, like every other content field).
	Summary []rolloutReasoningSummary `json:"summary"`
}

// rolloutAllowedPayloadFields is the classification the exhaustiveness test
// checks against: every payload key the reader may encounter, and whether it is
// bound or deliberately ignored.
var rolloutAllowedPayloadFields = map[string]string{
	"info":    "bound: token counts (numbers only)",
	"model":   "bound: model id",
	"type":    "bound: discriminator",
	"summary": "bound: reasoning summary text (content-gated, redacted)",

	"encrypted_content":                          "IGNORED: opaque provider blob, never egressed",
	"internal_chat_message_metadata_passthrough": "IGNORED: internal correlation only",
	"id":               "IGNORED: provider-local record id",
	"content":          "IGNORED: message bodies are not a Codex content class",
	"role":             "IGNORED: structural",
	"call_id":          "IGNORED: structural",
	"name":             "IGNORED: structural",
	"arguments":        "IGNORED: tool arguments are not egressed by this reader",
	"output":           "IGNORED: tool output is not a Codex content class",
	"status":           "IGNORED: structural",
	"cwd":              "IGNORED: structural",
	"message":          "IGNORED: structural",
	"last_token_usage": "IGNORED: per-CALL usage; the turn number is a window delta",
}

type rolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Payload   *rolloutPayload `json:"payload"`
}

// readRolloutUsage returns (nil, "", nil) when the rollout carries no token
// counts at all (a valid session that never recorded usage; the caller then
// attaches nothing, same as finops-off).
func readRolloutUsage(path string, pauses ...capturepause.Intervals) (*client.Tokens, string, error) {
	r, err := openRollout(path)
	if err != nil {
		return nil, "", err
	}
	defer r.Close()
	if len(pauses) > 0 && pauses[0].HasIntervals() {
		window, err := readRolloutWindow(r, r.size, 0, pauses[0])
		if err != nil || !window.HasUsage {
			return nil, window.Model, err
		}
		return window.tokens(), window.Model, nil
	}
	return aggregateRolloutUsage(r, r.size)
}

// aggregateRolloutUsage empty when the rollout names none, in which case the
// pair is still emitted and the core-side extractor buckets it as unknown;
// never substituted from anywhere else. Both numbers it needs are the last of
// their kind, so it reads from the end.
func aggregateRolloutUsage(r io.ReaderAt, size int64) (*client.Tokens, string, error) {
	var latest rolloutTokenUsage
	var seen bool
	var model string

	err := rolloutLinesBack(r, size, func(line []byte) error {
		rl, ok := decodeRolloutLine(line)
		if !ok {
			return nil
		}
		if model == "" {
			model = rl.Payload.Model // last non-empty turn_context wins
		}
		if !seen && rl.Payload.Info != nil && rl.Payload.Info.TotalTokenUsage != nil {
			latest = *rl.Payload.Info.TotalTokenUsage // last cumulative snapshot wins
			seen = true
		}
		if seen && model != "" {
			return errRolloutStop
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}

	if !seen {
		return nil, model, nil // valid, but nothing to report
	}

	rawIn := nonNegRollout(latest.InputTokens)
	cacheRead := nonNegRollout(latest.CachedInputTokens)
	cacheWrite := nonNegRollout(latest.CacheWriteInputTokens)
	in := nonNegRollout(rawIn - cacheRead - cacheWrite)
	out := nonNegRollout(latest.OutputTokens)
	total := nonNegRollout(latest.TotalTokens)
	// If a snapshot omitted it (0), fall back to the derived sum so Total is
	// never a spurious 0 while the parts are non-zero.
	if total == 0 {
		total = in + out + cacheRead + cacheWrite
	}
	tokens := &client.Tokens{
		Input:              intPtrRollout(in),
		Output:             intPtrRollout(out),
		CacheCreationInput: intPtrRollout(cacheWrite),
		CacheRead:          intPtrRollout(cacheRead),
		Total:              intPtrRollout(total),
	}
	return tokens, model, nil
}

func intPtrRollout(v int) *int { return &v }

func nonNegRollout(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// ---------------------------------------------------------------------------
// Per-turn windowed reader.
//
// This is a second reader beside aggregateRolloutUsage, which the SessionEnd
// rollup uses.
//
// Codex's rollout carries CUMULATIVE snapshots -- verified on a real 93-snapshot
// rollout: total_token_usage is monotonically non-decreasing, and its delta
// equals last_token_usage on every transition. So a
// per-turn number is a DELTA between two snapshots, never a read of one.
//
// last_token_usage is deliberately not used as the per-turn value: it is the
// last model CALL's usage, which equals the turn only when the turn made exactly
// one call. The window delta is right in both cases.
// ---------------------------------------------------------------------------

// maxThinkingBytes bounds the reasoning text gathered from one window before it
// is handed to the mapper. It must stay comfortably ABOVE the client's own wire
// cap, which counts 65536 RUNES: a rune is up to 4 bytes, so a byte bound below
// 4x the rune cap would truncate here, in a unit the wire does not measure in,
// and the client's cap would never get the chance to do its job. The bound has
// one owner and it is the client.
const maxThinkingBytes = 4 * 65536

// turnWindow is one turn's usage delta plus the model and reasoning text in
// effect for it.
type turnWindow struct {
	Input              int
	Output             int
	CacheCreationInput int
	CacheRead          int
	Total              int
	// Model is the last non-empty model id IN this window, never carried across
	// windows and never back-filled from the session's start: attributing a
	// window's tokens to a model that may not have spent them is a fabricated
	// number, the same class of error as deriving a cost.
	Model string
	// Thinking is the reasoning SUMMARY text in this window. encrypted_content is
	// never bound (see rolloutAllowedPayloadFields).
	Thinking string
	// HasUsage reports whether the window's delta carried any usage at all.
	HasUsage bool
}

func (w turnWindow) tokens() *client.Tokens {
	return &client.Tokens{
		Input:              intPtrRollout(w.Input),
		Output:             intPtrRollout(w.Output),
		CacheCreationInput: intPtrRollout(w.CacheCreationInput),
		CacheRead:          intPtrRollout(w.CacheRead),
		Total:              intPtrRollout(w.Total),
	}
}

// normalizeRollout applies the SAME cache-as-sub-count normalization the session
// rollup applies, so a turn delta and the rollup total are computed in one unit.
// Codex's cache counts are sub-counts OF input_tokens, unlike Claude Code's
// additive siblings; adding them would double-count.
func normalizeRollout(u rolloutTokenUsage) (in, out, cacheRead, cacheWrite, total int) {
	rawIn := nonNegRollout(u.InputTokens)
	cacheRead = nonNegRollout(u.CachedInputTokens)
	cacheWrite = nonNegRollout(u.CacheWriteInputTokens)
	in = nonNegRollout(rawIn - cacheRead - cacheWrite)
	out = nonNegRollout(u.OutputTokens)
	total = nonNegRollout(u.TotalTokens)
	if total == 0 {
		total = in + out + cacheRead + cacheWrite
	}
	return
}

// readTurnUsage computes one turn's window, tracking byte position so the
// cursor's Offset selects the boundary.
//
//   - prev = the last cumulative snapshot whose line ENDS at or before pos.Offset
//   - cur  = the last cumulative snapshot overall
//   - delta = normalize(cur) - normalize(prev), floored at 0
//
// It runs at the end of every turn, so it reads only the window and, backwards
// from there, as far as the snapshot before it: a long chat costs no more.
//
// An Offset beyond the file re-anchors to 0 rather than emitting a negative or
// giant delta: /compact and rotation can rewrite a rollout underneath us.
func readTurnUsage(path string, pos hookflow.TurnPos, pauses ...capturepause.Intervals) (turnWindow, hookflow.TurnPos, error) {
	next := pos

	r, err := openRollout(path)
	if err != nil {
		return turnWindow{}, next, err
	}
	defer r.Close()
	if pos.Offset < 0 || pos.Offset > r.size {
		pos.Offset = 0 // rotated or truncated ⇒ re-anchor
	}

	var gaps capturepause.Intervals
	if len(pauses) > 0 {
		gaps = pauses[0]
	}
	window, err := readRolloutWindow(r, r.size, pos.Offset, gaps)
	if err != nil {
		return turnWindow{}, next, err
	}
	next.Offset = r.size
	return window, next, nil
}

func readRolloutWindow(r io.ReaderAt, size, offset int64, gaps capturepause.Intervals) (turnWindow, error) {
	var w turnWindow
	var prev, cur rolloutTokenUsage
	var sawPrev, sawCur bool
	var thinking []string
	thinkingBytes := 0

	// Walk back to the start of the line the offset is in, then on to the last
	// snapshot before it.
	first := int64(-1)
	err := rolloutLinesBackAt(r, offset, func(line []byte, at int64) error {
		if first < 0 {
			first = at
			return nil // read again below, whole
		}
		if rl, ok := decodeRolloutLine(line); ok && rl.Payload.Info != nil && rl.Payload.Info.TotalTokenUsage != nil {
			prev, sawPrev = *rl.Payload.Info.TotalTokenUsage, true
			cur, sawCur = prev, true
			return errRolloutStop
		}
		return nil
	})
	if err != nil {
		return w, err
	}

	// contentEnd is where a line's bytes END, NOT counting the newline that may
	// or may not follow. That distinction is the whole correctness of the
	// window: the cursor is stored as the file's size, so a rollout whose last
	// line is not yet newline-terminated would, on the next read, recompute that
	// line's end as cursor+1 and re-classify an already-counted line as in-window
	// -- counting its tokens twice AND losing the `prev` baseline, which degrades
	// the delta to the whole cumulative total.
	err = rolloutLines(r, max(first, 0), size, func(line []byte, contentEnd int64) {
		rl, ok := decodeRolloutLine(line)
		if !ok {
			return
		}
		inWindow := contentEnd > offset
		allowed := inWindow && gaps.AllowsTimestamp(rl.Timestamp)

		if rl.Payload.Model != "" && allowed {
			w.Model = rl.Payload.Model
		}
		if rl.Payload.Info != nil && rl.Payload.Info.TotalTokenUsage != nil {
			if gaps.HasIntervals() && allowed {
				w.addUsageDelta(*rl.Payload.Info.TotalTokenUsage, cur)
			}
			cur, sawCur = *rl.Payload.Info.TotalTokenUsage, true
			if !inWindow {
				prev, sawPrev = cur, true
			}
		}
		if allowed && rl.Payload.Type == rolloutReasoningType {
			for _, s := range rl.Payload.Summary {
				if s.Text == "" || thinkingBytes >= maxThinkingBytes {
					continue
				}
				thinking = append(thinking, s.Text)
				thinkingBytes += len(s.Text)
			}
		}
	})
	if err != nil {
		return w, err
	}

	if sawCur && !gaps.HasIntervals() {
		if !sawPrev {
			prev = rolloutTokenUsage{}
		}
		w.addUsageDelta(cur, prev)
	}
	w.Thinking = strings.Join(thinking, "\n")
	return w, nil
}

func (w *turnWindow) addUsageDelta(cur, prev rolloutTokenUsage) {
	curIn, curOut, curRead, curWrite, curTotal := normalizeRollout(cur)
	prevIn, prevOut, prevRead, prevWrite, prevTotal := normalizeRollout(prev)
	w.Input += nonNegRollout(curIn - prevIn)
	w.Output += nonNegRollout(curOut - prevOut)
	w.CacheRead += nonNegRollout(curRead - prevRead)
	w.CacheCreationInput += nonNegRollout(curWrite - prevWrite)
	w.Total += nonNegRollout(curTotal - prevTotal)
	w.HasUsage = w.Input+w.Output+w.CacheRead+w.CacheCreationInput+w.Total > 0
}

// decodeRolloutLine reads a line that can hold usage, a model or reasoning. The
// rest, mostly tool output, is not decoded; quotes inside a string are escaped
// there, so text cannot look like one of these names.
func decodeRolloutLine(line []byte) (rolloutLine, bool) {
	var rl rolloutLine
	if !bytes.Contains(line, []byte(`"total_token_usage"`)) && !bytes.Contains(line, []byte(`"model"`)) && !bytes.Contains(line, []byte(`"`+rolloutReasoningType+`"`)) {
		return rl, false
	}
	return rl, json.Unmarshal(line, &rl) == nil && rl.Payload != nil
}

// rolloutFile is an open rollout and its size at that moment.
type rolloutFile struct {
	*os.File
	size int64
}

func openRollout(path string) (rolloutFile, error) {
	if path == "" {
		return rolloutFile{}, fmt.Errorf("no transcript_path")
	}
	f, err := os.Open(path)
	if err != nil {
		return rolloutFile{}, fmt.Errorf("open rollout: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return rolloutFile{}, fmt.Errorf("stat rollout: %w", err)
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return rolloutFile{}, fmt.Errorf("rollout is not a regular file")
	}
	return rolloutFile{f, fi.Size()}, nil
}

// rolloutLines hands over each line from start, a line's first byte, to size,
// with the offset its content ends at.
func rolloutLines(r io.ReaderAt, start, size int64, yield func(line []byte, contentEnd int64)) error {
	in := bufio.NewReaderSize(io.NewSectionReader(r, start, size-start), 1<<20)
	var long []byte
	skip := false
	for at := start; ; {
		part, err := in.ReadSlice('\n')
		at += int64(len(part))
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return fmt.Errorf("read rollout: %w", err)
		}
		more := err == bufio.ErrBufferFull
		if more || len(long) > 0 {
			if skip = skip || len(long)+len(part) > maxRolloutLine; skip {
				long = long[:0]
			} else {
				long = append(long, part...)
			}
			part = long
		}
		if more {
			continue
		}
		if !skip && len(part) > 0 {
			line := bytes.TrimSuffix(part, []byte{'\n'})
			yield(line, at-int64(len(part)-len(line)))
		}
		long, skip = long[:0], false
		if err == io.EOF {
			return nil
		}
	}
}

// rolloutLinesBack hands over each line of the first size bytes, last first,
// until yield returns errRolloutStop.
func rolloutLinesBack(r io.ReaderAt, size int64, yield func(line []byte) error) error {
	return rolloutLinesBackAt(r, size, func(line []byte, _ int64) error { return yield(line) })
}

// rolloutLinesBackAt also says where each line starts. A line too long to hold
// is handed over empty.
func rolloutLinesBackAt(r io.ReaderAt, size int64, yield func(line []byte, at int64) error) error {
	block := make([]byte, 64<<10)
	var tail [][]byte // the end of a line that starts in an earlier block, last first
	tailSize := 0
	emit := func(head []byte, at int64) error {
		line := head
		if tailSize > 0 {
			if line = nil; len(head)+tailSize <= maxRolloutLine {
				line = append(make([]byte, 0, len(head)+tailSize), head...)
				for _, part := range slices.Backward(tail) {
					line = append(line, part...)
				}
			}
		}
		tail, tailSize = nil, 0
		return yield(line, at)
	}
	for size > 0 {
		if len(block) < 1<<20 && tailSize > 0 {
			block = make([]byte, 1<<20)
		}
		n := min(size, int64(len(block)))
		size -= n
		if got, err := r.ReadAt(block[:n], size); int64(got) < n {
			return fmt.Errorf("read rollout: %w", err)
		}
		rest := block[:n]
		for {
			i := bytes.LastIndexByte(rest, '\n')
			if i < 0 {
				break
			}
			if err := emit(rest[i+1:], size+int64(i)+1); err != nil {
				return stopped(err)
			}
			rest = rest[:i]
		}
		if tailSize += len(rest); tailSize > maxRolloutLine {
			tail = nil
		} else {
			tail = append(tail, bytes.Clone(rest))
		}
	}
	return stopped(emit(nil, 0))
}

func stopped(err error) error {
	if errors.Is(err, errRolloutStop) {
		return nil
	}
	return err
}
