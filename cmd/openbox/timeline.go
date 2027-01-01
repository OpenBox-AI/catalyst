package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const timelineDocumentLimit = 2 << 20

var timelineNow = time.Now

var timelineScopePattern = regexp.MustCompile(`^sref1_[0-9a-f]{64}$`)
var timelineActivityPattern = regexp.MustCompile(`^a1_[0-9a-f]{64}$`)
var timelineEvidencePattern = regexp.MustCompile(`^e1_[0-9a-f]{64}$`)

type timelineRequest struct {
	scope, snapshot, cursor, activity, evidence, mode string
	filters                                           timeline.Filters
	bodies, queryStdin, fromEnd, noIngest             bool
	turns                                             []string
	page, size                                        int
}

func parseTimelineArgs(args []string) (timelineRequest, error) {
	r := timelineRequest{mode: "list", page: 1, size: timeline.PageSize}
	values := map[string]string{}
	switches := map[string]bool{"json": true, "bodies": true, "query-stdin": true, "raw": true, "raw-fresh": true, "turns-stdin": true, "attention": true, "from-end": true, "no-ingest": true}
	stringsAllowed := map[string]bool{"session-ref": true, "snapshot": true, "cursor": true, "activity-id": true, "evidence-id": true, "check-snapshot": true, "kind": true, "verdict": true, "result": true, "evidence-state": true, "source": true, "outcome": true, "page": true, "page-size": true}
	bad := func() (timelineRequest, error) { return r, &timeline.Error{Code: "invalid_query"} }
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") {
			return bad()
		}
		name, value, inline := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		if _, exists := values[name]; exists {
			return bad()
		}
		if switches[name] {
			if inline {
				return bad()
			}
			values[name] = "true"
			continue
		}
		if !stringsAllowed[name] {
			return bad()
		}
		if !inline {
			i++
			if i >= len(args) {
				return bad()
			}
			value = args[i]
		}
		if value == "" || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return bad()
		}
		values[name] = value
	}
	if values["json"] == "" || !timelineScopePattern.MatchString(values["session-ref"]) {
		return bad()
	}
	r.scope, r.snapshot, r.cursor = values["session-ref"], values["snapshot"], values["cursor"]
	r.activity, r.evidence = values["activity-id"], values["evidence-id"]
	r.bodies, r.queryStdin, r.fromEnd = values["bodies"] != "", values["query-stdin"] != "", values["from-end"] != ""
	r.noIngest = values["no-ingest"] != ""
	r.filters = timeline.Filters{Kind: values["kind"], Verdict: values["verdict"], Result: values["result"], EvidenceState: values["evidence-state"], Source: values["source"], Outcome: values["outcome"], Attention: values["attention"] != ""}
	if _, err := r.filters.Normalize(); err != nil {
		return bad()
	}
	for _, pair := range [][2]string{{"activity-id", "activity"}, {"evidence-id", "evidence"}, {"raw", "raw"}, {"raw-fresh", "raw_fresh"}, {"check-snapshot", "snapshot"}, {"turns-stdin", "turns"}} {
		if values[pair[0]] == "" {
			continue
		}
		if r.mode != "list" {
			return bad()
		}
		r.mode = pair[1]
	}
	if r.mode != "list" {
		for _, name := range []string{"kind", "verdict", "result", "evidence-state", "source", "outcome", "query-stdin", "attention"} {
			if values[name] != "" {
				return bad()
			}
		}
	}
	if r.activity != "" && !timelineActivityPattern.MatchString(r.activity) || r.evidence != "" && !timelineEvidencePattern.MatchString(r.evidence) {
		return bad()
	}
	if r.mode == "activity" || r.mode == "evidence" || r.mode == "raw" {
		if r.snapshot == "" {
			return bad()
		}
	}
	if r.mode == "snapshot" {
		if r.snapshot != "" {
			return bad()
		}
		r.snapshot = values["check-snapshot"]
	}
	if r.mode != "list" && r.mode != "raw" && r.cursor != "" {
		return bad()
	}
	if r.cursor != "" && r.snapshot == "" {
		return bad()
	}
	// The newest page starts a list read; a cursor already names its position.
	if r.fromEnd && (r.mode != "list" || r.cursor != "") {
		return bad()
	}
	if values["page-size"] != "" {
		n, err := strconv.Atoi(values["page-size"])
		if err != nil || r.mode != "list" || n < timeline.PageSize || n > timeline.MaxPageSize {
			return bad()
		}
		r.size = n
	}
	if r.bodies && r.mode != "activity" && r.mode != "evidence" && r.mode != "raw_fresh" {
		return bad()
	}
	if r.mode == "raw_fresh" {
		if r.snapshot != "" {
			return bad()
		}
		if values["page"] != "" {
			n, err := parseTimelinePage(values["page"])
			if err != nil {
				return bad()
			}
			r.page = n
		}
	} else if values["page"] != "" {
		return bad()
	}
	return r, nil
}

func readTimelineQuery(reader io.Reader) (string, error) {
	bad := func() (string, error) { return "", &timeline.Error{Code: "invalid_query"} }
	if reader == nil {
		return bad()
	}
	raw, err := io.ReadAll(io.LimitReader(reader, 2049))
	if err != nil || len(raw) > 2048 || !utf8.Valid(raw) {
		return bad()
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var input sessionListQuery
	if dec.Decode(&input) != nil || input.Query == nil || dec.Decode(&struct{}{}) != io.EOF {
		return bad()
	}
	return timeline.NormalizeQuery(*input.Query)
}

type timelineTurnsInput struct {
	TurnIDs []string `json:"turn_ids"`
}

// readTimelineTurns reads the turn ids a receipt page measured. Ids travel on
// stdin because a native id may be up to 512 bytes and a page holds 100 of them.
func readTimelineTurns(reader io.Reader) ([]string, error) {
	const limit = timeline.MaxTurnIDs*530 + 64
	bad := func() ([]string, error) { return nil, &timeline.Error{Code: "invalid_query"} }
	if reader == nil {
		return bad()
	}
	raw, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || len(raw) > limit || !utf8.Valid(raw) {
		return bad()
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var input timelineTurnsInput
	if dec.Decode(&input) != nil || input.TurnIDs == nil || dec.Decode(&struct{}{}) != io.EOF {
		return bad()
	}
	return input.TurnIDs, nil
}

// legacyTimelineQuery says whether a list read's stdin is the search box's
// {"query": "..."}, filtered in the projection, rather than a
// history-query.v1 document, answered by the store's search.
func legacyTimelineQuery(raw []byte) bool {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || keys == nil {
		return true // not an object: the list reader refuses it
	}
	_, legacy := keys["query"]
	return legacy
}

// timelineHistoryQuery answers a history-query.v1 document for this
// timeline's session exactly as `openbox search` answers it with that
// session_ref. The document carries its own filters and cursor, so the list's
// own options cannot be combined with it.
func (a *app) timelineHistoryQuery(r timelineRequest, raw []byte) int {
	if r.snapshot != "" || r.cursor != "" || r.fromEnd || r.filters != (timeline.Filters{}) {
		return a.timelineFailure(&timeline.Error{Code: "invalid_query"})
	}
	q, err := readindex.DecodeHistoryQuery(raw)
	if err != nil {
		return a.timelineFailure(err)
	}
	if q.SessionRef != "" && q.SessionRef != r.scope {
		return a.timelineFailure(&timeline.Error{Code: "invalid_query"})
	}
	q.SessionRef = r.scope
	return a.answerHistoryQuery(q, r.noIngest, a.timelineFailure)
}

func (a *app) timelineFailure(err error) int {
	return a.readFailure(err, "Timeline request could not be completed.")
}

// readFailure writes a store read's failure as one machine error event with
// a stable code: invalid_query and invalid_snapshot are usage errors;
// snapshot_expired, index_unavailable and query_budget_exceeded are not.
func (a *app) readFailure(err error, message string) int {
	code := readindex.TimelineErrorCode(err)
	var projection *timeline.Error
	if errors.As(err, &projection) {
		code = projection.Code
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		code = "query_budget_exceeded"
	}
	if code == "" {
		code = "index_unavailable"
	}
	_ = machine.NewWriter(a.stdout).Error(code, message, nil)
	if code == "invalid_query" || code == "invalid_snapshot" {
		return exitUsage
	}
	return exitError
}

func (a *app) runTimeline(args []string) int {
	r, err := parseTimelineArgs(args)
	if err != nil {
		return a.timelineFailure(err)
	}
	if r.queryStdin {
		raw, err := readHistoryQueryInput(a.stdin)
		if err != nil {
			return a.timelineFailure(err)
		}
		if !legacyTimelineQuery(raw) {
			return a.timelineHistoryQuery(r, raw)
		}
		r.filters.Query, err = readTimelineQuery(bytes.NewReader(raw))
		if err != nil {
			return a.timelineFailure(err)
		}
	}
	if r.mode == "turns" {
		r.turns, err = readTimelineTurns(a.stdin)
		if err != nil {
			return a.timelineFailure(err)
		}
	}
	// The read budget covers the read itself, never the index refresh before it:
	// the first refresh after an index upgrade rebuilds rows and can outlast a read.
	const readBudget = 5 * time.Second
	doc := newTimelineDocument(r.mode, r.scope)
	dir := resolveTraceDir(a.getenv)
	limit := 8192
	if r.bodies {
		limit = trace.MaxBodyBytes
	}
	if r.mode == "raw_fresh" {
		ctx, cancel := context.WithTimeout(context.Background(), readBudget)
		defer cancel()
		fresh, backupID, e := readRawSessionTimeline(ctx, dir, r.scope, r.page)
		if e != nil {
			return a.timelineFailure(e)
		}
		if backupID != "" {
			doc["archived"], doc["backup_id"] = true, backupID
		}
		doc["read_at"], doc["rows"] = fresh.ReadAt, timelineEvidenceRows(fresh.Rows, limit)
		doc["page"] = map[string]any{"number": r.page, "size": 10, "has_more": fresh.HasMore}
		doc["coverage"] = timelineRawCoverage(fresh.Unscoped, fresh.Truncated)
		return a.writeTimelineDocument(doc)
	}
	home, e := devconfig.Home()
	if e != nil {
		return a.timelineFailure(&timeline.Error{Code: "index_unavailable"})
	}
	var db *readindex.DB
	if r.snapshot == "" || r.mode == "snapshot" {
		mode := readindex.IngestIfStale
		if r.noIngest {
			mode = readindex.NoIngest
		}
		var ready bool
		var st readindex.ReadState
		db, ready, st, err = readindex.OpenForWholeRead(home, indexSources(home), timelineNow(), mode)
		if err != nil || !ready {
			db.Close()
			return a.timelineFailure(&timeline.Error{Code: "index_unavailable"})
		}
		if st.Stale {
			doc["index"] = staleIndexReport(st)
		}
	} else {
		db, err = readindex.Open(home)
	}
	if err != nil {
		return a.timelineFailure(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), readBudget)
	defer cancel()
	if backupID, e := archivedSessionProvenance(ctx, db, r.scope); e != nil {
		return a.timelineFailure(e)
	} else if backupID != "" {
		doc["archived"], doc["backup_id"] = true, backupID
	}
	doc["snapshot"] = r.snapshot
	switch r.mode {
	case "list":
		// A long page is cut before its text is, which an ordinary page's
		// would be to stay within the document limit.
		fits := func(snapshot *readindex.Snapshot, result timeline.Result) bool {
			whole := maps.Clone(doc)
			setTimelineList(whole, snapshot, result)
			line, err := machine.DocumentLine(whole)
			return err == nil && len(line)-1 <= timelineDocumentLimit
		}
		snapshot, result, e := db.ReadTimelineSized(ctx, dir, r.scope, r.snapshot, r.filters, r.cursor, r.fromEnd, r.size, fits)
		if e != nil {
			return a.timelineFailure(e)
		}
		setTimelineList(doc, snapshot, result)
	case "turns":
		snapshot, turns, missing, e := db.ReadTurns(ctx, dir, r.scope, r.snapshot, r.turns)
		if e != nil {
			return a.timelineFailure(e)
		}
		doc["snapshot"], doc["turns"], doc["missing"] = snapshot.Encoded, turns, missing
	case "activity":
		detail, e := db.ReadActivity(ctx, dir, r.scope, r.snapshot, r.activity, limit)
		if e != nil {
			return a.timelineFailure(e)
		}
		doc["activity"], doc["content"], doc["facts"], doc["evidence"] = detail.Item, detail.Content, detail.Facts, detail.Evidence
		doc["usage"], doc["timing"], doc["checks"] = detail.Usage, detail.Timing, detail.Item.Governance
		doc["representation_truncated"] = detail.RepresentationTruncated
		doc["occurrences"] = activityOccurrences(ctx, db, dir, r, detail.Evidence)
	case "evidence":
		row, e := db.ReadEvidence(ctx, dir, r.scope, r.snapshot, r.evidence)
		if e != nil {
			return a.timelineFailure(e)
		}
		doc["evidence"] = timelineEvidenceRows([]readindex.EvidenceRow{row}, limit)[0]
	case "raw":
		rows, page, coverage, e := readTimelineRaw(ctx, db, dir, r)
		if e != nil {
			return a.timelineFailure(e)
		}
		doc["rows"], doc["page"], doc["coverage"] = timelineEvidenceRows(rows, limit), page, coverage
	case "snapshot":
		status, e := db.CheckSnapshot(ctx, r.scope, r.snapshot)
		if e != nil {
			return a.timelineFailure(e)
		}
		doc["valid"], doc["expired"], doc["has_new_evidence"] = status.Valid, status.Expired, status.HasNewEvidence
	}
	return a.writeTimelineDocument(doc)
}

// newTimelineDocument is the document a timeline read of mode fills in.
func newTimelineDocument(mode, scope string) map[string]any {
	doc := map[string]any{"projection_version": 1, "mode": mode, "session_ref": scope}
	if mode == "list" || mode == "activity" {
		doc["projection_version"] = timeline.ProjectionVersion
	}
	return doc
}

// setTimelineList fills in a list read's page.
func setTimelineList(doc map[string]any, snapshot *readindex.Snapshot, result timeline.Result) {
	doc["snapshot"], doc["recorded_as_of"] = snapshot.Encoded, snapshot.RecordedAsOf
	doc["session"], doc["items"], doc["groups"], doc["page"] = result.Session, result.Items, result.Groups, result.Page
}

func timelineRawCoverage(unscoped int, truncated bool) timeline.Coverage {
	c := timeline.Coverage{Completeness: "unknown", Gaps: []string{}}
	if unscoped > 0 {
		c.Gaps = append(c.Gaps, readindex.UnscopedTraceGap)
	}
	if truncated {
		c.Completeness = "partial"
		c.Gaps = append(c.Gaps, readindex.TruncatedGap)
	}
	return c
}
