package readindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// HistoryQuery is one history-query.v1 document
// (api/history-query.v1.schema.json): every verb that searches history takes
// it and answers it through Search. Fields combine with AND; the values of
// one list field combine with OR. An empty document matches every action.
type HistoryQuery struct {
	Text       string   `json:"text,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	Verdicts   []string `json:"verdicts,omitempty"`
	Results    []string `json:"results,omitempty"`
	SessionRef string   `json:"session_ref,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Cursor     string   `json:"cursor,omitempty"`
	Limit      int      `json:"limit,omitempty"`
}

const (
	// DefaultSearchLimit is a page's size when the document names none.
	DefaultSearchLimit = 25
	// MaxSearchLimit is the largest page a document may ask for.
	MaxSearchLimit = 100
	// MaxHistoryQueryBytes bounds an encoded document.
	MaxHistoryQueryBytes = 8 << 10
	// MaxSearchTextBytes matches the timeline's own search box.
	MaxSearchTextBytes = 256
	maxSearchValues    = 32
	// A trigram index needs three characters; shorter text is a LIKE scan.
	minTrigramRunes = 3
)

var (
	searchVerdicts = []string{"allow", "warn", "block", "hold", "halt", "unknown"}
	searchResults  = []string{"succeeded", "failed", "cancelled", "unreported", "not_observed", "prevented"}
	// Executions that end an action. One alone is the action's result; two
	// disagree and leave it unreported, as the timeline reports it.
	terminalResults = []string{"succeeded", "failed", "cancelled", "prevented"}
)

func invalidQuery() error { return timelineError("invalid_query", nil) }

// DecodeHistoryQuery reads one document strictly: a single JSON object of
// at most MaxHistoryQueryBytes with no unknown field, normalized.
func DecodeHistoryQuery(raw []byte) (HistoryQuery, error) {
	// Decoding null into a struct succeeds; a document must be an object.
	if len(raw) > MaxHistoryQueryBytes || !utf8.Valid(raw) || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return HistoryQuery{}, invalidQuery()
	}
	var wire struct {
		HistoryQuery
		Limit *int `json:"limit"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&wire) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return HistoryQuery{}, invalidQuery()
	}
	q := wire.HistoryQuery
	if wire.Limit != nil {
		if *wire.Limit < 1 {
			return HistoryQuery{}, invalidQuery()
		}
		q.Limit = *wire.Limit
	}
	return q.Normalize()
}

// Normalize validates q and puts it in canonical form: text cleaned to one
// line, lists sorted without duplicates, times in UTC, the default limit.
func (q HistoryQuery) Normalize() (HistoryQuery, error) {
	if !utf8.ValidString(q.Text) || len(q.Text) > MaxSearchTextBytes {
		return q, invalidQuery()
	}
	q.Text = cleanSearchText(q.Text, MaxSearchTextBytes)
	var ok bool
	if q.Tools, ok = normalizeValues(q.Tools, searchLabel.MatchString); !ok {
		return q, invalidQuery()
	}
	for _, list := range []struct {
		values  *[]string
		allowed []string
	}{{&q.Kinds, searchKinds}, {&q.Verdicts, searchVerdicts}, {&q.Results, searchResults}} {
		if *list.values, ok = normalizeValues(*list.values, func(v string) bool { return slices.Contains(list.allowed, v) }); !ok {
			return q, invalidQuery()
		}
	}
	if q.SessionRef != "" && !timelineSessionRef.MatchString(q.SessionRef) {
		return q, invalidQuery()
	}
	from, okFrom := parseSearchTime(q.From)
	to, okTo := parseSearchTime(q.To)
	if !okFrom || !okTo || (!from.IsZero() && !to.IsZero() && !from.Before(to)) {
		return q, invalidQuery()
	}
	q.From, q.To = formatSearchTime(from), formatSearchTime(to)
	if q.Limit == 0 {
		q.Limit = DefaultSearchLimit
	}
	if q.Limit < 1 || q.Limit > MaxSearchLimit {
		return q, invalidQuery()
	}
	if q.Cursor != "" {
		if _, err := decodeSearchCursor(q.Cursor); err != nil {
			return q, err
		}
	}
	return q, nil
}

func normalizeValues(values []string, valid func(string) bool) ([]string, bool) {
	if len(values) > maxSearchValues {
		return nil, false
	}
	for _, v := range values {
		if !valid(v) {
			return nil, false
		}
	}
	if len(values) == 0 {
		return nil, true
	}
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out), true
}

func parseSearchTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t.UTC(), err == nil
}

func formatSearchTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339Nano)
}

// digest names the question a cursor continues: the normalized document
// without its cursor and page size.
func (q HistoryQuery) digest() string {
	q.Cursor, q.Limit = "", 0
	b, _ := json.Marshal(q)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// searchCursor continues a query inside the store as its first page saw it:
// the snapshot (cache, epoch and trace watermark, as a timeline snapshot)
// and the last action returned.
type searchCursor struct {
	Version   int    `json:"v"`
	CacheID   string `json:"c"`
	Epoch     int64  `json:"e"`
	Watermark int64  `json:"w"`
	Query     string `json:"q"`
	TS        int64  `json:"t"`
	Row       int64  `json:"r"`
}

func (c searchCursor) encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeSearchCursor(s string) (searchCursor, error) {
	var c searchCursor
	if len(s) > 4096 {
		return c, invalidQuery()
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return c, invalidQuery()
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&c) != nil || c.encode() != s || c.Version != 1 || c.Epoch < 0 || c.Watermark < 0 || c.Row < 0 {
		return c, invalidQuery()
	}
	if u, err := uuid.Parse(c.CacheID); err != nil || u.String() != c.CacheID {
		return c, invalidQuery()
	}
	return c, nil
}

// SearchResult is one page of actions, newest first.
type SearchResult struct {
	Hits []SearchHit `json:"hits"`
	Page SearchPage  `json:"page"`
}

// SearchPage says how to read on: NextCursor is empty on the last page.
type SearchPage struct {
	Limit      int    `json:"limit"`
	NextCursor string `json:"next_cursor"`
}

// SearchHit is one action: its rows' facts and the evidence IDs its
// session's timeline names those rows by.
type SearchHit struct {
	Archived   bool      `json:"archived,omitempty"`
	BackupID   string    `json:"backup_id,omitempty"`
	SessionRef string    `json:"session_ref"`
	Provider   string    `json:"provider,omitempty"`
	RecordedAt time.Time `json:"recorded_at"`
	Kinds      []string  `json:"kinds"`
	Tool       string    `json:"tool,omitempty"`
	Path       string    `json:"path,omitempty"`
	Verdicts   []string  `json:"verdicts"`
	// Result is the action's execution in the timeline's filter vocabulary.
	Result      string   `json:"result"`
	RuleID      string   `json:"rule_id,omitempty"`
	Quote       string   `json:"quote,omitempty"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// searchMember is the condition one row of the candidate action a must meet.
const searchMember = `SELECT 1 FROM trace_search r WHERE r.action = a.action AND r.trace_rowid <= ? AND `

// An ordinary Claude completion can repeat a preceding explicit error from
// the same tool call. Keep the lookup inside the search cursor's watermark.
const precedingClaudeFailure = `EXISTS (
	SELECT 1 FROM trace_search f WHERE f.result GLOB 'failure:*'
	AND f.result = 'failure:' || substr(r.result,6) AND f.ts_ns < r.ts_ns AND f.trace_rowid <= ?
)`

const searchedExecution = `CASE
	WHEN r.result GLOB 'failure:*' THEN 'failed'
	WHEN r.result GLOB 'echo:*' THEN CASE WHEN ` + precedingClaudeFailure + ` THEN 'failed' ELSE 'succeeded' END
	ELSE r.result END`

// searchResultSQL is an action's result from its rows' executions, by the
// rule actionResult states.
const searchResultSQL = `(SELECT CASE
	WHEN COUNT(DISTINCT CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END) = 1
		THEN MAX(CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END)
	WHEN COUNT(DISTINCT CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END) > 1 THEN 'unreported'
	WHEN MAX(r.result = 'result_received') THEN 'unreported'
	WHEN MAX(r.result IN ('started','not_observed')) THEN 'not_observed'
	ELSE 'unreported' END
	FROM (SELECT ` + searchedExecution + ` AS result FROM trace_search r WHERE r.action = a.action AND r.trace_rowid <= ?) r)`

// actionResult is the result of an action whose rows report executions: its
// one terminal execution; unreported when terminal executions disagree or a
// result arrived without one; not observed when the action only started.
func actionResult(executions []string) string {
	var terminal []string
	for _, e := range executions {
		if slices.Contains(terminalResults, e) && !slices.Contains(terminal, e) {
			terminal = append(terminal, e)
		}
	}
	switch {
	case len(terminal) == 1:
		return terminal[0]
	case len(terminal) > 1, slices.Contains(executions, "result_received"):
		return "unreported"
	case slices.Contains(executions, "started"), slices.Contains(executions, "not_observed"):
		return "not_observed"
	}
	return "unreported"
}

// likeEscape makes text a literal LIKE pattern under ESCAPE '\'.
func likeEscape(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
}

// searchSQL is the page query: anchors of the actions q matches inside the
// watermark, after the cursor position, newest first.
func searchSQL(q HistoryQuery, watermark int64, after *searchCursor) (string, []any) {
	where := []string{`a.session_ref <> ''`, `a.trace_rowid <= ?`}
	args := []any{watermark}
	add := func(cond string, a ...any) {
		where = append(where, cond)
		args = append(args, a...)
	}
	member := func(cond string, a ...any) (string, []any) {
		return `EXISTS (` + searchMember + cond + `)`, append([]any{watermark}, a...)
	}
	if q.SessionRef != "" {
		add(`a.session_ref = ?`, q.SessionRef)
	}
	if q.From != "" {
		from, _ := parseSearchTime(q.From)
		add(`a.ts_ns >= ?`, tsKey(from))
	}
	if q.To != "" {
		to, _ := parseSearchTime(q.To)
		add(`a.ts_ns < ?`, tsKey(to))
	}
	if after != nil {
		add(`(a.ts_ns < ? OR (a.ts_ns = ? AND a.trace_rowid < ?))`, after.TS, after.TS, after.Row)
	}
	for _, list := range []struct {
		column string
		values []string
	}{{"tool", q.Tools}, {"kind", q.Kinds}} {
		if len(list.values) > 0 {
			c, a := member(`r.`+list.column+` IN (`+placeholders(len(list.values))+`)`, strArgs(list.values)...)
			add(c, a...)
		}
	}
	if len(q.Verdicts) > 0 {
		var conds []string
		var vargs []any
		named := slices.DeleteFunc(slices.Clone(q.Verdicts), func(v string) bool { return v == "unknown" })
		if len(named) > 0 {
			c, a := member(`r.verdict IN (`+placeholders(len(named))+`)`, strArgs(named)...)
			conds, vargs = append(conds, c), append(vargs, a...)
		}
		if slices.Contains(q.Verdicts, "unknown") {
			// No decision at all, or one the vocabulary does not name.
			none, a1 := member(`r.verdict <> ''`)
			other, a2 := member(`r.verdict = 'unknown'`)
			conds, vargs = append(conds, `NOT `+none, other), append(append(vargs, a1...), a2...)
		}
		add(`(`+strings.Join(conds, ` OR `)+`)`, vargs...)
	}
	if len(q.Results) > 0 {
		add(searchResultSQL+` IN (`+placeholders(len(q.Results))+`)`, append([]any{watermark, watermark}, strArgs(q.Results)...)...)
	}
	if q.Text != "" {
		cond, textArgs := searchTextCond(q.Text)
		add(`a.action IN (SELECT r.action FROM trace_search r WHERE r.trace_rowid <= ? AND `+cond+`)`, append([]any{watermark}, textArgs...)...)
	}
	return `SELECT a.trace_rowid, a.session_ref, a.action, a.ts_ns FROM trace_search a WHERE ` +
		strings.Join(where, ` AND `) + ` ORDER BY a.ts_ns DESC, a.trace_rowid DESC LIMIT ?`, append(args, q.Limit+1)
}

// searchTextCond keeps a trace_search row r whose text contains text,
// ignoring case. Text shorter than a trigram is a LIKE scan; longer text is
// narrowed by the trigram index (a % or _ in it only widens that) and kept
// by instr, the literal, case-folded substring.
func searchTextCond(text string) (string, []any) {
	if utf8.RuneCountInString(text) < minTrigramRunes {
		return `r.search_text LIKE ? ESCAPE '\'`, []any{"%" + likeEscape(text) + "%"}
	}
	return `r.trace_rowid IN (SELECT rowid FROM trace_search_fts WHERE search_text LIKE ?) AND instr(lower(r.search_text), lower(?)) > 0`,
		[]any{"%" + text + "%", text}
}

// SessionsMatchingText is the set of sessions with at least one stored
// action whose text contains text, matched as Search matches it. An empty
// text matches nothing, so the set is empty.
func (d *DB) SessionsMatchingText(ctx context.Context, text string) (map[string]bool, error) {
	q, err := HistoryQuery{Text: text}.Normalize()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if q.Text == "" {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// An action's session is on its anchor row only, so match any of its
	// rows and read the session from the anchor.
	cond, args := searchTextCond(q.Text)
	rows, err := d.sql.QueryContext(ctx, `SELECT DISTINCT a.session_ref FROM trace_search a WHERE a.session_ref <> '' AND a.action IN (SELECT r.action FROM trace_search r WHERE `+cond+`)`, args...)
	if err != nil {
		return nil, normalizeTimelineDBError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out[ref] = true
	}
	return out, normalizeTimelineDBError(rows.Err())
}

type searchAnchor struct {
	rowid, action, ts int64
	sessionRef        string
}

// Search answers q from the store, inside one read transaction. The first
// page fixes a snapshot; its cursor reads the following pages from the same
// snapshot, so actions stored meanwhile neither appear nor shift a page. A
// cursor from before a destructive change (retention, a replaced file)
// fails with snapshot_expired.
func (d *DB) Search(ctx context.Context, q HistoryQuery) (result SearchResult, err error) {
	defer func() {
		err = normalizeTimelineDBError(err)
		if err != nil {
			result = SearchResult{}
		}
	}()
	if q, err = q.Normalize(); err != nil {
		return SearchResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return SearchResult{}, err
	}
	defer s.Close()
	defer tx.Rollback()
	current, err := snapshotBoundary(ctx, tx, "")
	if err != nil {
		return SearchResult{}, err
	}
	bound := searchCursor{Version: 1, CacheID: current.CacheID, Epoch: current.Epoch, Watermark: current.Watermark, Query: q.digest()}
	var after *searchCursor
	if q.Cursor != "" {
		c, err := decodeSearchCursor(q.Cursor)
		if err != nil {
			return SearchResult{}, err
		}
		switch {
		case c.Query != bound.Query:
			return SearchResult{}, invalidQuery()
		case c.CacheID != current.CacheID || c.Epoch != current.Epoch:
			return SearchResult{}, timelineError("snapshot_expired", nil)
		case c.Watermark > current.Watermark:
			return SearchResult{}, invalidQuery()
		}
		bound.Watermark, after = c.Watermark, &c
	}
	query, args := searchSQL(q, bound.Watermark, after)
	var anchors []searchAnchor
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return SearchResult{}, err
	}
	for rows.Next() {
		var a searchAnchor
		if err := rows.Scan(&a.rowid, &a.sessionRef, &a.action, &a.ts); err != nil {
			rows.Close()
			return SearchResult{}, err
		}
		anchors = append(anchors, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return SearchResult{}, err
	}
	result = SearchResult{Hits: []SearchHit{}, Page: SearchPage{Limit: q.Limit}}
	if len(anchors) > q.Limit {
		anchors = anchors[:q.Limit]
		last := anchors[len(anchors)-1]
		bound.TS, bound.Row = last.ts, last.rowid
		result.Page.NextCursor = bound.encode()
	}
	for _, a := range anchors {
		hit, err := searchHit(ctx, tx, a, bound.Watermark, q.Text)
		if err != nil {
			return SearchResult{}, err
		}
		result.Hits = append(result.Hits, hit)
	}
	return result, ctx.Err()
}

// searchHit gathers an action's facts from its rows inside the watermark. Its
// provider is its anchor's.
func searchHit(ctx context.Context, tx *sql.Tx, a searchAnchor, watermark int64, text string) (SearchHit, error) {
	hit := SearchHit{SessionRef: a.sessionRef, RecordedAt: time.Unix(0, a.ts).UTC(), Kinds: []string{}, Verdicts: []string{}, EvidenceIDs: []string{}}
	rows, err := tx.QueryContext(ctx, `SELECT r.kind, r.tool, r.verdict, `+searchedExecution+`, r.search_text, t.file_key, t.offset, t.line_sha256, t.provider
		FROM trace_search r JOIN trace t ON t.rowid = r.trace_rowid
		WHERE r.action = ? AND r.trace_rowid <= ? ORDER BY r.trace_rowid`, watermark, a.action, watermark)
	if err != nil {
		return hit, err
	}
	defer rows.Close()
	var executions []string
	matchedQuote := ""
	folded := asciiLower(text)
	for rows.Next() {
		var kind, tool, verdict, result, searchText, key, digest, provider string
		var offset int64
		if err := rows.Scan(&kind, &tool, &verdict, &result, &searchText, &key, &offset, &digest, &provider); err != nil {
			return hit, err
		}
		if len(hit.EvidenceIDs) == 0 {
			hit.Provider = provider
		}
		parts := splitSearchText(searchText)
		hit.Kinds = appendSorted(hit.Kinds, kind)
		if verdict != "" {
			hit.Verdicts = appendSorted(hit.Verdicts, verdict)
		}
		executions = append(executions, result)
		first := func(dst *string, v string) {
			if *dst == "" {
				*dst = v
			}
		}
		first(&hit.Tool, tool)
		first(&hit.Path, parts[searchPartPath])
		first(&hit.RuleID, parts[searchPartRule])
		first(&hit.Quote, parts[searchPartQuote])
		if text != "" && strings.Contains(asciiLower(searchText), folded) {
			first(&matchedQuote, parts[searchPartQuote])
		}
		hit.EvidenceIDs = append(hit.EvidenceIDs, evidenceIdentity(a.sessionRef, key, offset, digest))
	}
	if err := rows.Err(); err != nil {
		return hit, err
	}
	// Show the quote the text was found in, when it was found in one.
	if matchedQuote != "" {
		hit.Quote = matchedQuote
	}
	hit.Result = actionResult(executions)
	return hit, nil
}

func appendSorted(list []string, v string) []string {
	if i, found := slices.BinarySearch(list, v); !found {
		return slices.Insert(list, i, v)
	}
	return list
}

// asciiLower folds ASCII letters only, as SQLite's lower() and LIKE do.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
