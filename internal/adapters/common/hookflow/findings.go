package hookflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// They land in the dashboard today but never in the developer's session.
//   - INV-2: the summary is built only from content-free AdvisoryRecord fields
//     (verdict/would_block/risk/constraint count, guardrail reason categories
//     via reasonTypeCategories, drift boolean + count), plus, for a non-ALLOW
//     verdict, the policy that decided it and the reason its author wrote,
//     redacted, on one line and capped (policyReason). Guardrail free text is
//     never read.
//   - INV-3: it emits only additionalContext + systemMessage; never a decision
//     / permissionDecision / blocking field.

// SurfaceFindings surfaces the content-free summary of any advisory findings
// recorded since the last surface, then advances the cursor.
func SurfaceFindings(provider, hook string, stdout io.Writer, logger interface{ Printf(string, ...any) }) {
	defer func() {
		if r := recover(); r != nil && logger != nil {
			logger.Printf("findings: recovered: %v", r)
		}
	}()
	if stdout == nil {
		return
	}

	advPath := DefaultAdvisoryPath()
	curPath := devconfig.ResolveFindingsCursor(provider)
	cur := readCursor(curPath, filepath.Base(advPath))
	active, err := SegmentPath(advPath, segmentNow())
	if err != nil {
		return
	}
	if caughtUp(active, cur) {
		return // nothing new
	}

	complete, next := readFindingsDelta(advPath, active, cur)
	if len(complete) == 0 {
		if next != cur {
			advanceCursor(curPath, next, logger)
		}
		return
	}

	sum := summarizeFindings(complete)
	if sum == "" {
		advanceCursor(curPath, next, logger)
		return
	}

	if err := writeFindingsOutput(stdout, hook, sum); err != nil {
		// Never blocks (INV-3).
		if logger != nil {
			logger.Printf("findings: surface write failed (will retry): %v", err)
		}
		return
	}
	advanceCursor(curPath, next, logger)
	if logger != nil {
		logger.Printf("findings: surfaced summary at %s (cursor→%s@%d)", hook, next.Segment, next.Offset)
	}
}

type findingsSummary struct {
	total           int
	wouldBlock      int
	verdicts        map[string]bool
	guardrailCats   map[string]bool
	driftFindings   int
	driftViolations int
	constraints     int
	maxRisk         float64
	// policies are the distinct "<VERDICT> by policy <id>: <reason>"
	// entries, in the order first seen.
	policies []string
}

// summarizeFindings every field it reads is a category/count/label, or the
// redacted, capped policy reason; never guardrail free text or tool content
// (INV-2).
func summarizeFindings(delta []byte) string {
	s := findingsSummary{verdicts: map[string]bool{}, guardrailCats: map[string]bool{}}
	r := decision.NewRedactor()
	for line := range bytes.SplitSeq(delta, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec AdvisoryRecord
		if json.Unmarshal(line, &rec) != nil {
			continue // skip a corrupt line; never fail the whole summary
		}
		s.total++
		if rec.WouldBlock {
			s.wouldBlock++
		}
		if rec.Verdict != "" && rec.Verdict != string(client.VerdictAllow) {
			s.verdicts[rec.Verdict] = true
			if e := policyEntry(r, rec); e != "" && !slices.Contains(s.policies, e) {
				s.policies = append(s.policies, e)
			}
		}
		for _, c := range ReasonTypeCategories(rec.GuardrailReasons) {
			s.guardrailCats[sanitizeCategory(c)] = true
		}
		if rec.DriftDetected {
			s.driftFindings++
			s.driftViolations += rec.DriftViolations
		}
		s.constraints += len(rec.Constraints)
		if rec.RiskScore > s.maxRisk {
			s.maxRisk = rec.RiskScore
		}
	}
	if s.total == 0 {
		return ""
	}
	return s.render()
}

func (s findingsSummary) render() string {
	var parts []string
	v := slices.Sorted(maps.Keys(s.verdicts))
	switch {
	case s.wouldBlock > 0 && len(v) > 0:
		parts = append(parts, fmt.Sprintf("%d would-block [%s]", s.wouldBlock, strings.Join(v, ",")))
	case s.wouldBlock > 0:
		parts = append(parts, fmt.Sprintf("%d would-block", s.wouldBlock))
	case len(v) > 0:
		parts = append(parts, fmt.Sprintf("verdicts [%s]", strings.Join(v, ",")))
	}
	if len(s.policies) > maxPoliciesShown {
		parts = append(parts, s.policies[:maxPoliciesShown]...)
		parts = append(parts, fmt.Sprintf("+%d more", len(s.policies)-maxPoliciesShown))
	} else {
		parts = append(parts, s.policies...)
	}
	if g := slices.Sorted(maps.Keys(s.guardrailCats)); len(g) > 0 {
		parts = append(parts, fmt.Sprintf("guardrails [%s]", joinCapped(g, maxCategoriesShown)))
	}
	if s.driftFindings > 0 {
		parts = append(parts, fmt.Sprintf("goal-drift on %d (%d violation(s))", s.driftFindings, s.driftViolations))
	}
	if s.constraints > 0 {
		parts = append(parts, fmt.Sprintf("%d constraint(s)", s.constraints))
	}
	if s.maxRisk > 0 {
		parts = append(parts, fmt.Sprintf("max risk %.2f", s.maxRisk))
	}
	detail := ""
	if len(parts) > 0 {
		detail = ": " + strings.Join(parts, "; ")
	}
	return fmt.Sprintf("OpenBox governance; %d finding(s) from recent activity%s. Review detail in the OpenBox dashboard.",
		s.total, detail)
}

func writeFindingsOutput(stdout io.Writer, hook string, summary string) error {
	return WriteContext(stdout, hook, summary, summary)
}

// WriteContext writes the one stdout line a non-blocking hook answer is:
// additionalContext for the agent (under hookSpecificOutput, omitted when
// empty) and a systemMessage for the developer (omitted when empty). It never
// carries a decision or any blocking field (INV-3), and a run calls it at most
// once: a second JSON document on the stream would be unparseable.
func WriteContext(stdout io.Writer, hook, context, systemMessage string) error {
	out := map[string]any{}
	if context != "" {
		out["hookSpecificOutput"] = map[string]any{
			"hookEventName":     hook,
			"additionalContext": context,
		}
	}
	if systemMessage != "" {
		out["systemMessage"] = systemMessage
	}
	if len(out) == 0 {
		return nil
	}
	line, err := json.Marshal(out)
	if err != nil {
		return err
	}
	n, err := stdout.Write(append(line, '\n'))
	if err == nil && n != len(line)+1 {
		return io.ErrShortWrite
	}
	return err
}

// readCursor a missing/unparsable file yields 0 (surface from the start);
// never an error (INV-3).
// findingsCursor is how far a provider has surfaced the advisory sink: a
// segment's file name (see Segments) and a byte offset into it. The zero
// cursor has surfaced nothing.
type findingsCursor struct {
	Segment string `json:"segment"`
	Offset  int64  `json:"offset"`
}

// readCursor reads a provider's cursor. A bare number is a cursor written
// before the sink had segments: an offset into the undated file, legacy.
// An absent or unreadable cursor is the zero cursor.
func readCursor(path, legacy string) findingsCursor {
	raw, err := os.ReadFile(path)
	if err != nil {
		return findingsCursor{}
	}
	text := strings.TrimSpace(string(raw))
	var c findingsCursor
	if json.Unmarshal([]byte(text), &c) == nil {
		if c.Segment == "" || c.Offset < 0 || filepath.Base(c.Segment) != c.Segment {
			return findingsCursor{}
		}
		return c
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n < 0 {
		return findingsCursor{}
	}
	return findingsCursor{Segment: legacy, Offset: n}
}

func advanceCursor(path string, c findingsCursor, logger interface{ Printf(string, ...any) }) {
	raw, err := json.Marshal(c)
	if err != nil {
		if logger != nil {
			logger.Printf("findings: cursor marshal failed: %v", err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		if logger != nil {
			logger.Printf("findings: cursor mkdir failed: %v", err)
		}
		return
	}
	if err := atomicWriteFile(path, raw, 0o600); err != nil {
		if logger != nil {
			logger.Printf("findings: cursor write failed: %v", err)
		}
	}
}

// caughtUp is the per-hook fast path: the cursor sits at the end of active,
// the segment writers append to now, so nothing can be newer. Writers never
// open a later segment while that one is under the size limit, so a stat or
// two answer it without listing the directory.
func caughtUp(active string, c findingsCursor) bool {
	if c.Segment == "" || filepath.Base(active) != c.Segment {
		return false
	}
	fi, err := os.Stat(active)
	if errors.Is(err, fs.ErrNotExist) {
		return c.Offset == 0
	}
	return err == nil && fi.Size() == c.Offset
}

// readFindingsDelta reads the complete lines after c across base's segments,
// up to maxFindingsDelta, and the cursor just past them. It resumes at the
// cursor's segment, or at the first one after it once that segment is gone
// (the ingester deletes closed segments), and moves on to a later segment only
// after reading the current one to its end on a line boundary, so a line
// still being written holds the cursor. A segment shorter than its offset was
// truncated and is read from the start. When every segment was read to its
// end and active, the segment writers append to now, is newer than all of
// them, the cursor moves to the start of active, so the next hook's fast path
// (caughtUp) holds without listing the directory.
func readFindingsDelta(base, active string, c findingsCursor) ([]byte, findingsCursor) {
	segs := Segments(base)
	_, stem, ext := splitSegmentBase(base)
	start, off := 0, int64(0)
	if c.Segment != "" {
		if ck, ok := parseSegmentName(stem, ext, c.Segment); ok {
			start = len(segs)
			for i, p := range segs {
				name := filepath.Base(p)
				if name == c.Segment {
					start, off = i, c.Offset
					break
				}
				if k, _ := parseSegmentName(stem, ext, name); k.compare(ck) > 0 {
					start = i
					break
				}
			}
		}
	}
	var delta []byte
	next := c
	drained := true
	for i := start; i < len(segs); i++ {
		if i != start {
			off = 0
		}
		budget := int64(maxFindingsDelta - len(delta))
		if budget <= 0 {
			drained = false
			break
		}
		data, from, err := readFrom(segs[i], off, budget)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			drained = false
			break
		}
		lastNL := bytes.LastIndexByte(data, '\n')
		if lastNL >= 0 {
			delta = append(delta, data[:lastNL+1]...)
			next = findingsCursor{Segment: filepath.Base(segs[i]), Offset: from + int64(lastNL+1)}
		}
		if lastNL != len(data)-1 || int64(len(data)) == budget {
			drained = false // a partial line, or the budget is spent
			break
		}
	}
	if drained {
		ak, ok := parseSegmentName(stem, ext, filepath.Base(active))
		newest := len(segs) == 0
		if !newest {
			lk, _ := parseSegmentName(stem, ext, filepath.Base(segs[len(segs)-1]))
			newest = ak.compare(lk) > 0
		}
		if ok && newest {
			next = findingsCursor{Segment: filepath.Base(active)}
		}
	}
	return delta, next
}

// readFrom reads up to limit bytes of path from offset, or from the start when
// the file is now shorter than offset, and reports where it read from.
func readFrom(path string, offset, limit int64) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if fi.Size() < offset {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, 0, err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	return data, offset, err
}

const maxFindingsDelta = 4 << 20 // 4 MiB

const (
	maxCategoryLen     = 40
	maxCategoriesShown = 12
)

func sanitizeCategory(c string) string {
	c = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, c)
	if len(c) > maxCategoryLen {
		c = c[:maxCategoryLen]
	}
	return c
}

func joinCapped(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ",")
	}
	return strings.Join(items[:n], ",") + fmt.Sprintf(",+%d more", len(items)-n)
}

// Bounds on the policy entries a summary lists.
const (
	maxPoliciesShown     = 3
	maxPolicyIDLen       = 64
	maxPolicyReasonBytes = 120
)

// policyEntry names a non-ALLOW verdict's policy and the reason its author
// wrote, "<VERDICT> by policy <id>: <reason>", or "" when the record names
// neither.
func policyEntry(r *decision.Redactor, rec AdvisoryRecord) string {
	verdict := sanitizeCategory(rec.Verdict)
	id := fitPart(oneLine(printableOnly(rec.PolicyID)), maxPolicyIDLen)
	reason := policyReason(r, rec.Reason)
	switch {
	case id == "" && reason == "":
		return ""
	case id == "":
		return verdict + " by an unnamed policy: " + reason
	case reason == "":
		return verdict + " by policy " + id
	}
	return verdict + " by policy " + id + ": " + reason
}

// policyReason is a policy's reason as a summary may show it: control
// characters dropped, folded onto one line, passed through the redactor
// and capped at maxPolicyReasonBytes. A nil redactor gets a fresh one.
func policyReason(r *decision.Redactor, s string) string {
	s = oneLine(printableOnly(s))
	if s == "" {
		return ""
	}
	if r == nil {
		r = decision.NewRedactor()
	}
	return fitPart(RedactText(r, s), maxPolicyReasonBytes)
}

// printableOnly turns every control character into a space.
func printableOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}
