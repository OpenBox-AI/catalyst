package readindex

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// viewSearch answers a normalized query the way the ADR tells a direct
// reader to, through v1_state and v1_search alone. It must agree with Search
// on every hit and cursor.
func viewSearch(t *testing.T, s *sql.DB, q HistoryQuery) SearchResult {
	t.Helper()
	var cacheID string
	var epoch, watermark int64
	if err := s.QueryRow(`SELECT cache_id, epoch, watermark FROM v1_state`).Scan(&cacheID, &epoch, &watermark); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		d := q
		d.Cursor, d.Limit = "", 0
		b, _ := json.Marshal(d)
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}()
	where := []string{`a.session_ref <> ''`, `a.row <= ?`}
	args := []any{watermark}
	if q.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			W, T, R int64
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		watermark, args[0] = c.W, c.W
		where = append(where, `(a.ts_ns < ? OR (a.ts_ns = ? AND a.row < ?))`)
		args = append(args, c.T, c.T, c.R)
	}
	member := `EXISTS (SELECT 1 FROM v1_search r WHERE r.action = a.action AND r.row <= ? AND `
	in := func(column string, values []string) {
		where = append(where, member+`r.`+column+` IN (`+placeholders(len(values))+`))`)
		args = append(append(args, watermark), strArgs(values)...)
	}
	if q.SessionRef != "" {
		where, args = append(where, `a.session_ref = ?`), append(args, q.SessionRef)
	}
	if q.From != "" {
		from, _ := time.Parse(time.RFC3339Nano, q.From)
		where, args = append(where, `a.ts_ns >= ?`), append(args, from.UnixNano())
	}
	if q.To != "" {
		to, _ := time.Parse(time.RFC3339Nano, q.To)
		where, args = append(where, `a.ts_ns < ?`), append(args, to.UnixNano())
	}
	if len(q.Tools) > 0 {
		in("tool", q.Tools)
	}
	if len(q.Kinds) > 0 {
		in("kind", q.Kinds)
	}
	if len(q.Verdicts) > 0 {
		var conds []string
		named := slices.DeleteFunc(slices.Clone(q.Verdicts), func(v string) bool { return v == "unknown" })
		if len(named) > 0 {
			conds = append(conds, member+`r.verdict IN (`+placeholders(len(named))+`))`)
			args = append(append(args, watermark), strArgs(named)...)
		}
		if slices.Contains(q.Verdicts, "unknown") {
			conds = append(conds, `NOT `+member+`r.verdict <> '')`, member+`r.verdict = 'unknown')`)
			args = append(args, watermark, watermark)
		}
		where = append(where, `(`+strings.Join(conds, ` OR `)+`)`)
	}
	if len(q.Results) > 0 {
		where = append(where, `(SELECT CASE
			WHEN COUNT(DISTINCT CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END) = 1
				THEN MAX(CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END)
			WHEN COUNT(DISTINCT CASE WHEN r.result IN ('succeeded','failed','cancelled','prevented') THEN r.result END) > 1 THEN 'unreported'
			WHEN MAX(r.result = 'result_received') THEN 'unreported'
			WHEN MAX(r.result IN ('started','not_observed')) THEN 'not_observed'
			ELSE 'unreported' END
			FROM v1_search r WHERE r.action = a.action AND r.row <= ?) IN (`+placeholders(len(q.Results))+`)`)
		args = append(append(args, watermark), strArgs(q.Results)...)
	}
	if q.Text != "" {
		if utf8.RuneCountInString(q.Text) < 3 {
			where = append(where, `a.action IN (SELECT r.action FROM v1_search r WHERE r.row <= ? AND r.search_text LIKE ? ESCAPE '\')`)
			args = append(args, watermark, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Text)+"%")
		} else {
			where = append(where, `a.action IN (SELECT r.action FROM v1_search r WHERE r.row <= ? AND r.row IN (SELECT row FROM v1_search_text WHERE text LIKE ?) AND instr(lower(r.search_text), lower(?)) > 0)`)
			args = append(args, watermark, "%"+q.Text+"%", q.Text)
		}
	}
	rows, err := s.Query(`SELECT a.row, a.session_ref, a.action, a.ts_ns FROM v1_search a WHERE `+strings.Join(where, ` AND `)+
		` ORDER BY a.ts_ns DESC, a.row DESC LIMIT ?`, append(args, q.Limit+1)...)
	if err != nil {
		t.Fatal(err)
	}
	type anchor struct {
		row, action, ts int64
		ref             string
	}
	var anchors []anchor
	for rows.Next() {
		var a anchor
		if err := rows.Scan(&a.row, &a.ref, &a.action, &a.ts); err != nil {
			t.Fatal(err)
		}
		anchors = append(anchors, a)
	}
	rows.Close()
	out := SearchResult{Hits: []SearchHit{}, Page: SearchPage{Limit: q.Limit}}
	if len(anchors) > q.Limit {
		anchors = anchors[:q.Limit]
		last := anchors[len(anchors)-1]
		cursor := fmt.Sprintf(`{"v":1,"c":%q,"e":%d,"w":%d,"q":%q,"t":%d,"r":%d}`, cacheID, epoch, watermark, digest, last.ts, last.row)
		out.Page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(cursor))
	}
	for _, a := range anchors {
		hit := SearchHit{SessionRef: a.ref, RecordedAt: time.Unix(0, a.ts).UTC(), Kinds: []string{}, Verdicts: []string{}, EvidenceIDs: []string{}}
		rs, err := s.Query(`SELECT kind, tool, verdict, result, search_text, file_key, offset, line_sha256, provider FROM v1_search WHERE action = ? AND row <= ? ORDER BY row`, a.action, watermark)
		if err != nil {
			t.Fatal(err)
		}
		var executions []string
		matched := ""
		for rs.Next() {
			var kind, tool, verdict, result, text, key, digest, provider string
			var offset int64
			if err := rs.Scan(&kind, &tool, &verdict, &result, &text, &key, &offset, &digest, &provider); err != nil {
				t.Fatal(err)
			}
			if len(hit.EvidenceIDs) == 0 {
				hit.Provider = provider
			}
			parts := strings.SplitN(text, "\n", 5)
			for len(parts) < 5 {
				parts = append(parts, "")
			}
			if !slices.Contains(hit.Kinds, kind) {
				hit.Kinds = append(hit.Kinds, kind)
			}
			if verdict != "" && !slices.Contains(hit.Verdicts, verdict) {
				hit.Verdicts = append(hit.Verdicts, verdict)
			}
			executions = append(executions, result)
			for _, f := range []struct {
				dst *string
				v   string
			}{{&hit.Tool, tool}, {&hit.Path, parts[1]}, {&hit.RuleID, parts[3]}, {&hit.Quote, parts[4]}} {
				if *f.dst == "" {
					*f.dst = f.v
				}
			}
			if q.Text != "" && matched == "" && strings.Contains(asciiLower(text), asciiLower(q.Text)) {
				matched = parts[4]
			}
			id := `["` + a.ref + `",` + jsonString(key) + `,` + strconv.FormatInt(offset, 10) + `,"` + digest + `"]`
			sum := sha256.Sum256([]byte(id))
			hit.EvidenceIDs = append(hit.EvidenceIDs, "e1_"+hex.EncodeToString(sum[:]))
		}
		rs.Close()
		slices.Sort(hit.Kinds)
		slices.Sort(hit.Verdicts)
		if matched != "" {
			hit.Quote = matched
		}
		hit.Result = actionResult(executions)
		out.Hits = append(out.Hits, hit)
	}
	return out
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestViewSearchAnswersAsSearchDoes(t *testing.T) {
	at := testNow.Add(-6 * time.Hour)
	f := searchFixture(t,
		searchAction{ref: searchRefA, invocation: "a-edit-block", tool: "Edit", at: at, input: `{"file_path":"/repo/a.go"}`, verdict: "block", reason: "outside the goal", result: "not_observed"},
		searchAction{ref: searchRefA, invocation: "a-edit-allow", tool: "Edit", at: at.Add(time.Hour), input: `{"file_path":"/repo/b.go"}`, verdict: "allow", result: "succeeded"},
		searchAction{ref: searchRefA, invocation: "a-bash-fail", tool: "Bash", at: at.Add(2 * time.Hour), input: `{"command":"go test ./repo/... 100%_done"}`, result: "failed"},
		searchAction{ref: searchRefB, invocation: "b-edit-hold", tool: "Edit", at: at.Add(3 * time.Hour), input: `{"file_path":"/repo/c.go"}`, verdict: "ask"},
		searchAction{ref: searchRefB, invocation: "b-prompt", kind: "prompt", at: at.Add(4 * time.Hour)},
	)
	ro := readOnly(t, f.home)
	queries := []HistoryQuery{
		{}, {Tools: []string{"Edit"}}, {Tools: []string{"Edit"}, Verdicts: []string{"block", "hold"}},
		{Text: "/repo/a.go", Verdicts: []string{"block"}}, {Verdicts: []string{"unknown"}}, {Kinds: []string{"prompt"}},
		{Results: []string{"failed", "succeeded"}}, {Results: []string{"unreported"}}, {SessionRef: searchRefB},
		{From: at.Add(time.Hour).Format(time.RFC3339), To: at.Add(3 * time.Hour).Format(time.RFC3339)},
		{Text: "outside the GOAL"}, {Text: "%_"}, {Text: "e"}, {Text: "0%_d"}, {Text: "nowhere"},
	}
	for _, q := range queries {
		for _, limit := range []int{0, 1, 2} {
			q.Limit = limit
			n, err := q.Normalize()
			if err != nil {
				t.Fatal(err)
			}
			for page := 0; ; page++ {
				want := search(t, f, n)
				got := viewSearch(t, ro, n)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%+v page %d:\n got  %+v\n want %+v", n, page, got, want)
				}
				if want.Page.NextCursor == "" {
					break
				}
				n.Cursor = want.Page.NextCursor
			}
		}
	}
}

// The trigram index must narrow a text query made through the view, as it
// does for Search.
func TestViewSearchTextUsesTheTrigramIndex(t *testing.T) {
	f := searchFixture(t, searchAction{ref: searchRefA, invocation: "x", tool: "Bash", at: testNow.Add(-time.Hour), input: `{"command":"needle"}`})
	ro := readOnly(t, f.home)
	plan := queryPlan(t, ro, `SELECT r.action FROM v1_search r WHERE r.row <= 100 AND r.row IN (SELECT row FROM v1_search_text WHERE text LIKE '%needle%') AND instr(lower(r.search_text), lower('needle')) > 0`)
	if !slices.ContainsFunc(plan, func(s string) bool { return strings.Contains(s, "trace_search_fts VIRTUAL TABLE INDEX") }) {
		t.Fatalf("the text match does not narrow through the trigram index: %q", plan)
	}
	// A query that reads no trace column does not look trace rows up.
	plan = queryPlan(t, ro, `SELECT action FROM v1_search WHERE row <= 100 AND tool = 'Bash'`)
	if slices.ContainsFunc(plan, func(s string) bool { return strings.Contains(s, " t ") }) {
		t.Fatalf("the view joins trace for a query that does not need it: %q", plan)
	}
}

func queryPlan(t *testing.T, s *sql.DB, query string) []string {
	t.Helper()
	rows, err := s.Query(`EXPLAIN QUERY PLAN ` + query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	return plan
}
