package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

func parseTimelinePage(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > 25001 || strconv.Itoa(n) != value {
		return 0, &timeline.Error{Code: "invalid_query"}
	}
	return n, nil
}

type timelineRawCursor struct {
	Version  int    `json:"v"`
	Scope    string `json:"s"`
	Boundary string `json:"b"`
	Last     string `json:"last"`
}

func (c timelineRawCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func readTimelineRaw(ctx context.Context, db *readindex.DB, dir string, r timelineRequest) ([]readindex.EvidenceRow, timeline.Page, timeline.Coverage, error) {
	page := timeline.Page{Size: 25}
	snapshot, err := db.ReadSnapshot(ctx, r.scope, r.snapshot)
	if err != nil {
		return nil, page, timeline.Coverage{}, err
	}
	rows := slices.Clone(snapshot.Rows)
	slices.Reverse(rows)
	sum := sha256.Sum256([]byte(r.snapshot))
	bound := timelineRawCursor{Version: 1, Scope: r.scope, Boundary: hex.EncodeToString(sum[:])}
	start := 0
	if r.cursor != "" {
		var previous timelineRawCursor
		raw, e := base64.RawURLEncoding.Strict().DecodeString(r.cursor)
		if e != nil || json.Unmarshal(raw, &previous) != nil || previous.encode() != r.cursor || previous.Version != 1 || previous.Scope != r.scope || previous.Boundary != bound.Boundary || !timelineEvidencePattern.MatchString(previous.Last) {
			return nil, page, timeline.Coverage{}, &timeline.Error{Code: "invalid_query"}
		}
		start = -1
		for i, row := range rows {
			if row.EvidenceID == previous.Last {
				start = i + 1
				break
			}
		}
		if start < 0 {
			return nil, page, timeline.Coverage{}, &timeline.Error{Code: "invalid_query"}
		}
	}
	end := min(start+25, len(rows))
	page.Total = len(rows)
	if end < len(rows) {
		bound.Last = rows[end-1].EvidenceID
		page.NextCursor = bound.encode()
	}
	snapshot.Rows = rows[start:end]
	byID := map[string]readindex.EvidenceRow{}
	err = db.VisitEvidence(ctx, dir, snapshot, func(row readindex.EvidenceRow) error { byID[row.EvidenceID] = row; return nil })
	if err != nil {
		return nil, page, timeline.Coverage{}, err
	}
	out := make([]readindex.EvidenceRow, 0, len(snapshot.Rows))
	for _, row := range snapshot.Rows {
		out = append(out, byID[row.EvidenceID])
	}
	return out, page, timelineRawCoverage(snapshot.Unscoped, snapshot.Truncated), nil
}

func timelineClip(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}

// Raw evidence remains a record. Presentation limits affect text only, leaving
// source availability, sizes, digests and identities untouched.
func clipTimelineValue(value any, limit int) (any, bool) {
	switch v := value.(type) {
	case string:
		return timelineClip(v, limit)
	case map[string]any:
		// trace.Body's bounded representation: never alter its hash/size.
		if v["truncated"] == true {
			if head, ok := v["head"].(string); ok {
				next, cut := timelineClip(head, limit)
				v["head"] = next
				return v, cut
			}
		}
	}
	return value, false
}

func clipTimelineRecord(record map[string]any, limit int) bool {
	changed := false
	for _, name := range []string{"summary", "err"} {
		if value, ok := record[name]; ok {
			next, cut := clipTimelineValue(value, limit)
			record[name] = next
			changed = changed || cut
		}
	}
	detail, _ := record["detail"].(map[string]any)
	for _, name := range []string{"stdin", "stdout", "input", "output", "prompt", "reason", "goal", "review", "files", "changed", "statement"} {
		if value, ok := detail[name]; ok {
			next, cut := clipTimelineValue(value, limit)
			detail[name] = next
			changed = changed || cut
		}
	}
	content, _ := detail["content"].(map[string]any)
	for _, value := range content {
		field, ok := value.(map[string]any)
		if !ok || field["state"] != "captured" {
			continue
		}
		if text, ok := field["value"].(string); ok {
			next, cut := timelineClip(text, limit)
			field["value"] = next
			changed = changed || cut
		}
	}
	return changed
}

func timelineEvidenceRows(rows []readindex.EvidenceRow, limit int) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		raw, _ := json.Marshal(row.Record)
		var record map[string]any
		_ = json.Unmarshal(raw, &record)
		cut := clipTimelineRecord(record, limit)
		out = append(out, map[string]any{"evidence_id": row.EvidenceID, "record": record, "representation": map[string]any{"truncated": cut, "body_limit": limit}})
	}
	return out
}

func trimTimelineContent(owner map[string]any, limit int) bool {
	content, _ := owner["content"].(map[string]any)
	flags, _ := owner["representation_truncated"].(map[string]any)
	changed := false
	for name, value := range content {
		field, ok := value.(map[string]any)
		if !ok {
			continue
		}
		text, ok := field["value"].(string)
		if !ok {
			continue
		}
		preview, cut := timelineClip(text, limit)
		if cut {
			if flags == nil {
				flags = map[string]any{}
				owner["representation_truncated"] = flags
			}
			field["value"] = preview
			flags[name] = true
			changed = true
		}
	}
	return changed
}

func trimTimelineDocument(doc map[string]any, limit int) {
	trimTimelineContent(doc, limit)
	if facts, ok := doc["facts"].([]any); ok {
		for _, value := range facts {
			if fact, ok := value.(map[string]any); ok {
				trimTimelineContent(fact, limit)
			}
		}
	}
	trimEvidence := func(value any) {
		item, ok := value.(map[string]any)
		if !ok {
			return
		}
		record, ok := item["record"].(map[string]any)
		if !ok {
			return
		}
		if clipTimelineRecord(record, limit) {
			rep, _ := item["representation"].(map[string]any)
			if rep == nil {
				rep = map[string]any{}
				item["representation"] = rep
			}
			rep["truncated"], rep["body_limit"] = true, limit
		}
	}
	trimEvidence(doc["evidence"])
	if rows, ok := doc["rows"].([]any); ok {
		for _, value := range rows {
			trimEvidence(value)
		}
	}
}

func (a *app) writeTimelineDocument(doc map[string]any) int {
	line, err := timelineDocumentLine(doc)
	if err != nil {
		return a.timelineFailure(err)
	}
	if _, err = a.stdout.Write(line); err != nil {
		return exitError
	}
	return exitOK
}

// timelineDocumentLine is the line `openbox timeline` prints for doc,
// trimmed to the document limit.
func timelineDocumentLine(doc map[string]any) ([]byte, error) {
	line, err := machine.DocumentLine(doc)
	if err != nil {
		return nil, &timeline.Error{Code: "query_budget_exceeded"}
	}
	if len(line)-1 > timelineDocumentLimit {
		// Normalize once so progressively smaller body representations update all
		// selected fields without rereading files or changing membership/counts.
		raw, _ := json.Marshal(doc)
		_ = json.Unmarshal(raw, &doc)
		for _, limit := range []int{8192, 2048, 512, 128, 0} {
			trimTimelineDocument(doc, limit)
			line, err = machine.DocumentLine(doc)
			if err == nil && len(line)-1 <= timelineDocumentLimit {
				break
			}
		}
	}
	if err != nil || len(line)-1 > timelineDocumentLimit {
		return nil, &timeline.Error{Code: "query_budget_exceeded"}
	}
	return line, nil
}
