package readindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The search index holds, for each trace row a session's timeline list can
// show, the structural facts a filter needs and a short text: the tool name,
// the file the action names, the verdict, the rule ID and up to
// searchQuoteBytes of captured text. The text comes from the stored line,
// which the trace writer redacted before it reached disk, and a quote is
// taken only from content recorded as captured, the rule the timeline's own
// search keeps. No body is indexed beyond that quote.
//
// Rows of one action (one hook invocation, else one model request or tool
// call) share an action key, so a query matches an action when every field it
// names is matched by some row of that action: the path on the tool call's
// row, the verdict on its governance row. The action's earliest stored row is
// its anchor, which orders and pages it and alone carries its session_ref:
// the other rows find it through the action key, which names the session.
const (
	searchQuoteBytes = 512
	searchPathBytes  = 512
)

var (
	searchLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)
	// The timeline's kinds; any other kind is an observation there too.
	searchKinds = []string{"prompt", "tool", "model", "goal", "review", "lifecycle", "observation"}
	// The captured fields a quote is taken from, first present wins: the
	// order the timeline picks an item's preview in, then the text it shows
	// as the agent's or the developer's own words.
	searchQuoteFields = []string{"prompt", "input", "goal", "statement", "reason", "output",
		trace.ContentMessage, trace.ContentQuestion, trace.ContentSessionTitle, trace.ContentCommandArgs}
	// Tool input keys that name the file a call acts on.
	searchPathKeys = []string{"file_path", "notebook_path", "path"}
	// Structural detail keys that carry the rule a decision came from.
	searchRuleKeys = []string{"rule_id", "policy_id"}
)

// searchRow is what one trace row contributes to search.
type searchRow struct {
	sessionRef, kind, tool, verdict, result, text string
	action, ts                                    int64
}

// The parts of search_text, one per line; cleanSearchText leaves no line
// break inside a part.
const (
	searchPartTool = iota
	searchPartPath
	searchPartVerdict
	searchPartRule
	searchPartQuote
	searchParts
)

// searchFields is the search row of a trace row, or false when no timeline
// list shows the row: it is not a scoped activity record, or the list hides
// it.
func searchFields(line []byte, rec trace.Record, routing timelineRouting, fileKey string, offset int64) (searchRow, bool) {
	a := rec.Activity
	if a == nil || routing.Version != 1 || routing.SessionRef == "" || !routing.listVisible() {
		return searchRow{}, false
	}
	row := searchRow{sessionRef: routing.SessionRef, kind: a.Kind, ts: tsKey(rec.TS)}
	if !slices.Contains(searchKinds, row.kind) {
		row.kind = "observation"
	}
	if searchLabel.MatchString(a.Tool) {
		row.tool = a.Tool
	}
	if a.Governance != nil {
		row.verdict = verdictWord(a.Governance.Verdict)
	}
	if findings, _ := timeline.CatalystRowNotices(rec); len(findings) > 0 && (row.verdict == "" || row.verdict == "allow") {
		row.verdict = "warn"
	}
	row.result = executionWord(a)
	captured := capturedFields(line, a)
	if field, ok := captured["output"]; ok && rec.Provider == "claude-code" {
		row.result = claudeSearchResult(rec, field, row.result)
	}
	parts := make([]string, searchParts)
	parts[searchPartTool], parts[searchPartVerdict] = row.tool, row.verdict
	parts[searchPartPath] = cleanSearchText(a.Labels[trace.LabelSettingsFile], searchPathBytes)
	if parts[searchPartPath] == "" {
		parts[searchPartPath] = inputPath(capturedValue(captured["input"]))
	}
	for _, key := range searchRuleKeys {
		if s, ok := rec.Detail[key].(string); ok && searchLabel.MatchString(s) {
			parts[searchPartRule] = s
			break
		}
	}
	for _, name := range searchQuoteFields {
		if quote := cleanSearchText(capturedValue(captured[name]), searchQuoteBytes); quote != "" {
			parts[searchPartQuote] = quote
			break
		}
	}
	if strings.Join(parts, "") != "" {
		row.text = strings.Join(parts, "\n")
	}
	row.action = actionKey(routing, fileKey, offset)
	return row, true
}

func claudeSearchResult(rec trace.Record, field trace.ContentField, result string) string {
	id := timeline.ClaudeFailureIdentity(rec, field)
	if id == "" {
		return result
	}
	if result == "failed" {
		return "failure:" + id
	}
	return "echo:" + id
}

// splitSearchText is the parts of a stored search_text.
func splitSearchText(text string) []string {
	parts := strings.SplitN(text, "\n", searchParts)
	for len(parts) < searchParts {
		parts = append(parts, "")
	}
	return parts
}

// verdictWord folds a verdict into the timeline's filter vocabulary.
func verdictWord(value string) string {
	switch strings.ToLower(value) {
	case "allow":
		return "allow"
	case "warn", "notify":
		return "warn"
	case "block", "deny":
		return "block"
	case "hold", "ask":
		return "hold"
	case "halt":
		return "halt"
	}
	return "unknown"
}

// executionWord is the execution a row reports. A prevented execution counts
// only when the refusal was emitted whole, as the timeline counts it.
func executionWord(a *trace.ActivityEvidence) string {
	switch a.Execution {
	case "prevented":
		g := a.Governance
		if g == nil || !g.Refused || !g.Emitted || g.WriteState != "complete" || !slices.Contains([]string{"deny", "block", "halt"}, g.Applied) {
			return "unreported"
		}
		return "prevented"
	case "succeeded", "failed", "cancelled", "result_received", "started", "not_observed", "unreported":
		return a.Execution
	}
	return ""
}

// capturedContent is the row's content values recorded as captured, both in
// the activity's availability and in the field itself.
func capturedFields(line []byte, a *trace.ActivityEvidence) map[string]trace.ContentField {
	captured := false
	for _, c := range a.Content {
		captured = captured || c.State == "captured"
	}
	if !captured {
		return nil
	}
	var doc struct {
		Detail struct {
			Content map[string]trace.ContentField `json:"content"`
		} `json:"detail"`
	}
	if json.Unmarshal(line, &doc) != nil {
		return nil
	}
	out := map[string]trace.ContentField{}
	for name, field := range doc.Detail.Content {
		if a.Content[name].State == "captured" && field.State == "captured" && field.Value != nil {
			out[name] = field
		}
	}
	return out
}

func capturedContent(line []byte, a *trace.ActivityEvidence) map[string]string {
	fields := capturedFields(line, a)
	if len(fields) == 0 {
		return nil
	}
	values := make(map[string]string, len(fields))
	for name, field := range fields {
		values[name] = *field.Value
	}
	return values
}

func capturedValue(field trace.ContentField) string {
	if field.Value == nil {
		return ""
	}
	return *field.Value
}

// inputPath is the file a captured tool input names, if it is a JSON object
// with one of searchPathKeys.
func inputPath(input string) string {
	input = strings.TrimSpace(input)
	if !strings.HasPrefix(input, "{") {
		return ""
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &fields) != nil {
		return ""
	}
	for _, key := range searchPathKeys {
		var s string
		if json.Unmarshal(fields[key], &s) == nil {
			if path := cleanSearchText(s, searchPathBytes); path != "" {
				return path
			}
		}
	}
	return ""
}

// cleanSearchText makes untrusted text one line: control, format, line and
// paragraph separator characters become spaces (joiners stay), whitespace
// collapses, and the result is cut at a rune boundary within limit bytes.
// The timeline cleans list text the same way.
func cleanSearchText(s string, limit int) string {
	if s == "" {
		return ""
	}
	s = clipRunes(s, 4*limit+64)
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '‌' || r == '‍':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			return ' '
		}
		return r
	}, s)
	return clipRunes(strings.Join(strings.Fields(s), " "), limit)
}

func clipRunes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// actionKey groups a row with the other rows of its action in its session:
// its hook invocation, else its model request, else its tool call; a row with
// none of them is an action of its own. It is 64 bits of a SHA-256, so two
// actions share a key with negligible probability.
func actionKey(routing timelineRouting, fileKey string, offset int64) int64 {
	parts := []any{"row", fileKey, offset}
	a := routing.Action
	switch {
	case routing.Invocation != "":
		parts = []any{"invocation", routing.Provider, routing.Invocation}
	case a != nil && a.Request != "":
		parts = []any{"request", routing.Provider, a.Lane, a.Request}
	case a != nil && a.ToolCall != "":
		parts = []any{"tool", routing.Provider, a.Thread, a.ToolCall}
	}
	b, _ := json.Marshal(append([]any{routing.SessionRef}, parts...))
	sum := sha256.Sum256(b)
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// searchWriter holds one transaction's prepared search statements.
type searchWriter struct {
	hasAction, put *sql.Stmt
}

func newSearchWriter(tx *sql.Tx) (*searchWriter, error) {
	w := &searchWriter{}
	var err error
	if w.hasAction, err = tx.Prepare(`SELECT 1 FROM trace_search WHERE action=? LIMIT 1`); err != nil {
		return nil, err
	}
	if w.put, err = tx.Prepare(`INSERT INTO trace_search(trace_rowid, action, session_ref, ts_ns, kind, tool, verdict, result, search_text) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`); err != nil {
		w.close()
		return nil, err
	}
	return w, nil
}

func (w *searchWriter) close() {
	for _, st := range []*sql.Stmt{w.hasAction, w.put} {
		if st != nil {
			st.Close()
		}
	}
}

// index stores the search row of the trace row rowid. Rows are stored in
// rowid order, so the first row stored for an action, its anchor, is its
// smallest.
func (w *searchWriter) index(rowid int64, r searchRow) error {
	anchorRef := ""
	var one int
	err := w.hasAction.QueryRow(r.action).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		anchorRef = r.sessionRef
	case err != nil:
		return err
	}
	_, err = w.put.Exec(rowid, r.action, anchorRef, r.ts, r.kind, r.tool, r.verdict, r.result, r.text)
	return err
}

// upgradeClaudeFailureResults patches the one indexed field v19 changed.
// Capture and text-index rows stay in place, including for unreadable sources.
func upgradeClaudeFailureResults(tx *sql.Tx) error {
	const page = 256
	type candidate struct {
		id   int64
		blob []byte
	}
	for last := int64(0); ; {
		var rows []candidate
		err := scanRows(tx, `SELECT s.trace_rowid, t.line FROM trace_search s JOIN trace t ON t.rowid=s.trace_rowid
			WHERE s.trace_rowid > ? AND t.provider='claude-code' AND s.result IN ('failed','succeeded')
			ORDER BY s.trace_rowid LIMIT ?`, func(r *sql.Rows) error {
			var c candidate
			if err := r.Scan(&c.id, &c.blob); err != nil {
				return err
			}
			rows = append(rows, c)
			return nil
		}, last, page)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, c := range rows {
			line, err := decodeStored(context.Background(), tx, c.blob)
			if err != nil {
				continue
			}
			var rec trace.Record
			if json.Unmarshal(line, &rec) != nil || rec.Activity == nil {
				continue
			}
			field := capturedFields(line, rec.Activity)["output"]
			result := claudeSearchResult(rec, field, executionWord(rec.Activity))
			if result == rec.Activity.Execution {
				continue
			}
			if _, err := tx.Exec(`UPDATE trace_search SET result=? WHERE trace_rowid=?`, result, c.id); err != nil {
				return err
			}
		}
		last = rows[len(rows)-1].id
	}
}

// backfillSearch indexes every stored trace row, for a store that kept its
// trace rows across the upgrade that added search.
func backfillSearch(tx *sql.Tx) error {
	w, err := newSearchWriter(tx)
	if err != nil {
		return err
	}
	defer w.close()
	type stored struct {
		rowid, offset int64
		key           string
		blob          []byte
	}
	for last := int64(0); ; {
		var batch []stored
		err := scanRows(tx, `SELECT rowid, file_key, offset, line FROM trace WHERE rowid > ? AND activity_version = 1 AND session_ref <> '' ORDER BY rowid LIMIT 512`, func(r *sql.Rows) error {
			var s stored
			if err := r.Scan(&s.rowid, &s.key, &s.offset, &s.blob); err != nil {
				return err
			}
			batch = append(batch, s)
			return nil
		}, last)
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, s := range batch {
			line, err := decodeStored(context.Background(), tx, s.blob)
			if err != nil {
				continue // an unreadable row is skipped by every reader too
			}
			var rec trace.Record
			if json.Unmarshal(line, &rec) != nil {
				continue
			}
			if row, ok := searchFields(line, rec, timelineRoute(rec), s.key, s.offset); ok {
				if err := w.index(s.rowid, row); err != nil {
					return err
				}
			}
		}
		last = batch[len(batch)-1].rowid
	}
}
