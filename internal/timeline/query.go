package timeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"
)

type Filters struct {
	Query         string `json:"query"`
	Kind          string `json:"kind"`
	Verdict       string `json:"verdict"`
	Result        string `json:"result"`
	EvidenceState string `json:"evidence_state"`
	Source        string `json:"source"`
	// Attention keeps items with an attention status and turns OpenBox
	// stopped or could not review.
	Attention bool `json:"attention"`
	// Outcome keeps the activities that one number of the session's
	// DecisionSummary counts.
	Outcome string `json:"outcome,omitempty"`
}

func (f Filters) Normalize() (Filters, error) {
	q, err := NormalizeQuery(f.Query)
	if err != nil {
		return f, err
	}
	f.Query = q
	for _, check := range []struct {
		value   string
		allowed []string
	}{
		{f.Kind, kinds},
		{f.Verdict, []string{"allow", "warn", "block", "hold", "halt", "unknown"}},
		{f.Result, []string{"succeeded", "failed", "cancelled", "unreported", "not_observed", "prevented"}},
		{f.EvidenceState, []string{"complete", "partial", "unknown"}},
		{f.Source, []string{"hook", "model", "inference", "openbox"}},
		{f.Outcome, outcomes},
	} {
		if check.value != "" && !slices.Contains(check.allowed, check.value) {
			return f, &Error{Code: "invalid_query"}
		}
	}
	return f, nil
}

type Page struct {
	Size       int    `json:"size"`
	Total      int    `json:"total"`
	NextCursor string `json:"next_cursor"`
	// PreviousCursor reads the lines just older than this page; absent when
	// the page starts at the session's oldest line, and never set on raw pages.
	PreviousCursor string `json:"previous_cursor,omitempty"`
}

// Group is a turn, or one marker between turns. A turn's prompt, goal,
// model, entries and summary are computed over the whole turn.
type Group struct {
	Kind            string   `json:"kind"` // turn | marker
	TurnID          string   `json:"turn_id,omitempty"`
	ThreadID        string   `json:"thread_id,omitempty"`
	ActivityIDs     []string `json:"activity_ids"`
	ContinuedBefore bool     `json:"continued_before"`
	ContinuedAfter  bool     `json:"continued_after"`
	Prompt          *Prompt  `json:"prompt,omitempty"`
	Goal            string   `json:"goal,omitempty"`
	Model           string   `json:"model,omitempty"`
	Entries         []Entry  `json:"entries,omitzero"` // [] on a turn, absent on a marker
	// OmittedMessages counts the turn's messages past the list's cap that
	// Entries leaves out; absent when none were.
	OmittedMessages int      `json:"omitted_messages,omitempty"`
	Summary         *Summary `json:"summary,omitempty"`
}
type Coverage struct {
	Completeness  string    `json:"completeness"`
	Gaps          []string  `json:"gaps"`
	RetainedFrom  time.Time `json:"retained_from,omitzero"`
	RetainedUntil time.Time `json:"retained_until,omitzero"`
}
type Result struct {
	Session Session `json:"session"`
	Items   []Item  `json:"items"`
	Groups  []Group `json:"groups"`
	Page    Page    `json:"page"`
}

// ProjectionVersion is the list and activity documents' projection version.
const ProjectionVersion = 2

type pageCursor struct {
	Version    int    `json:"v"`
	Projection int    `json:"p"`
	Scope      string `json:"s"`
	Boundary   string `json:"b"`
	Query      string `json:"q"`
	// A cursor names exactly one sort key: Last pages forward past it, Before
	// pages back to the lines just older than it.
	Last   string `json:"last,omitempty"`
	Before string `json:"before,omitempty"`
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
func (c pageCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func verdictFilter(value string) string {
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
	default:
		return "unknown"
	}
}
func matches(a Activity, f Filters) bool {
	if !a.Matches {
		return false
	}
	if f.Kind != "" && a.Item.Kind != f.Kind {
		return false
	}
	if f.EvidenceState != "" && a.Completeness != f.EvidenceState {
		return false
	}
	if f.Source != "" && a.Item.Source != f.Source && len(a.Item.Provenance["source:"+f.Source]) == 0 {
		return false
	}
	if f.Result != "" {
		result := a.Item.Execution
		if hold := a.Item.HoldOutcome; hold != nil && hold.FinalDecision == "allow" {
			result = hold.RetryExecution
		}
		switch result {
		case "result_received":
			result = "unreported"
		case "started":
			result = "not_observed"
		}
		if result != f.Result {
			return false
		}
	}
	if f.Verdict != "" && a.Item.Status == "allowed" {
		if f.Verdict != "allow" {
			return false
		}
	} else if f.Verdict == "block" {
		if a.Item.Status != "blocked" && a.Item.Status != "halted" {
			return false
		}
	} else if f.Verdict == "hold" && a.Item.Status == "held" {
		// Older Personal Warn holds were applied with a block verdict.
	} else if f.Verdict != "" {
		found := f.Verdict == "warn" && a.Item.Status == "warning" ||
			f.Verdict == "unknown" && len(a.Item.Governance) == 0 && len(a.Item.Findings) == 0
		for _, g := range a.Item.Governance {
			found = found || verdictFilter(g.Verdict) == f.Verdict
		}
		if !found {
			return false
		}
	}
	if f.Attention {
		return isLine(&a) && slices.Contains(attentionStatuses, a.Item.Status) || a.role == roleStop || a.role == roleCouldNotReview
	}
	return true
}

func activityTime(a Activity) time.Time {
	if !a.Item.OccurredAt.IsZero() {
		return a.Item.OccurredAt
	}
	return a.Item.RecordedAt
}
func sortKey(a Activity) string {
	return key(a.groupTime.UTC().Format(time.RFC3339Nano), a.groupKey, activityTime(a).UTC().Format(time.RFC3339Nano), a.Item.ID)
}

// Query filters the complete projected session before pagination. A cursor
// binds the boundary and normalized filters, and names the final sort key.
// Pages hold list lines: actions and markers, plus one slot for a selected
// turn with no line of its own (a turn that only talked), so every turn is
// shown once and a page stays bounded. Groups sort oldest first. With no
// cursor, fromEnd reads the newest page instead of the oldest; any page's
// previous cursor then walks back toward the session's start.
func Query(ctx context.Context, scope, encoded string, activities []Activity, filters Filters, cursor string, fromEnd bool) (Result, error) {
	return QuerySized(ctx, scope, encoded, activities, filters, cursor, fromEnd, PageSize)
}

// PageSize is how many actions a page holds unless a reader asks for more, up
// to MaxPageSize.
const (
	PageSize    = 25
	MaxPageSize = 500
)

// QuerySized is Query with pages of size actions. A cursor names a position,
// not a page, so one size can go on where another stopped.
func QuerySized(ctx context.Context, scope, encoded string, activities []Activity, filters Filters, cursor string, fromEnd bool, size int) (Result, error) {
	out := Result{Session: Session{InstructionFiles: []InstructionFile{}}, Items: []Item{}, Groups: []Group{}, Page: Page{Size: size}}
	if size < PageSize || size > MaxPageSize {
		return out, &Error{Code: "invalid_query"}
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !scopePattern.MatchString(scope) || len(encoded) == 0 || len(encoded) > 4096 || len(cursor) > 4096 || fromEnd && cursor != "" {
		return out, &Error{Code: "invalid_query"}
	}
	f, err := filters.Normalize()
	if err != nil {
		return out, err
	}
	filterJSON, _ := json.Marshal(f)
	bound := pageCursor{Version: 1, Projection: ProjectionVersion, Scope: scope, Boundary: digest(encoded), Query: digest(string(filterJSON))}
	var previous pageCursor
	if cursor != "" {
		raw, e := base64.RawURLEncoding.Strict().DecodeString(cursor)
		if e != nil {
			return out, &Error{Code: "invalid_query"}
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&previous) != nil || previous.encode() != cursor || previous.Version != bound.Version || previous.Projection != bound.Projection || previous.Scope != scope || previous.Boundary != bound.Boundary || previous.Query != bound.Query || (previous.Last == "") == (previous.Before == "") {
			return out, &Error{Code: "invalid_query"}
		}
	}
	// Groups and their fields derive from every visible activity, never just
	// the matching ones, so they read the same under any filter or page.
	activities = slices.Clone(activities)
	for i := range activities {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if activities[i].searchQuery != f.Query {
			return out, &Error{Code: "invalid_query"}
		}
	}
	groups, session := arrange(scope, activities)
	summary, counted := summarizeDecisions(activities)
	session.Decisions = summary
	out.Session = session
	selected := make([]Activity, 0, len(activities))
	chosen := map[string]bool{}
	hasLine := map[string]bool{}
	for _, a := range activities {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if a.groupKey == "" || !matches(a, f) || f.Outcome != "" && !counted[f.Outcome][a.Item.ID] {
			continue
		}
		chosen[a.groupKey] = true
		if isLine(&a) {
			selected = append(selected, a)
			hasLine[a.groupKey] = true
		}
	}
	total := len(selected)
	for groupKey := range chosen {
		if !hasLine[groupKey] {
			selected = append(selected, Activity{groupKey: groupKey, groupTime: groups[groupKey].start, empty: true})
		}
	}
	sort.Slice(selected, func(i, j int) bool {
		a, b := selected[i], selected[j]
		if !a.groupTime.Equal(b.groupTime) {
			return a.groupTime.Before(b.groupTime)
		}
		if a.groupKey != b.groupKey {
			return a.groupKey < b.groupKey
		}
		at, bt := activityTime(a), activityTime(b)
		if !at.Equal(bt) {
			return at.Before(bt)
		}
		return a.Item.ID < b.Item.ID
	})
	if err := ctx.Err(); err != nil {
		return out, err
	}
	start, end := 0, min(size, len(selected))
	if fromEnd {
		start, end = max(0, len(selected)-size), len(selected)
	}
	if cursor != "" {
		key := previous.Last
		if key == "" {
			key = previous.Before
		}
		at := -1
		for i, a := range selected {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			if sortKey(a) == key {
				at = i
				break
			}
		}
		if at < 0 {
			return out, &Error{Code: "invalid_query"}
		}
		if previous.Last != "" {
			start, end = at+1, min(at+1+size, len(selected))
		} else {
			start, end = max(0, at-size), at
		}
	}
	out.Page.Total = total
	lastGroup := ""
	for i := start; i < end; i++ {
		a := selected[i]
		if a.groupKey != lastGroup {
			g := groups[a.groupKey].group()
			g.ContinuedBefore = i > 0 && selected[i-1].groupKey == a.groupKey
			out.Groups = append(out.Groups, g)
			lastGroup = a.groupKey
		}
		group := &out.Groups[len(out.Groups)-1]
		group.ContinuedAfter = i == end-1 && end < len(selected) && selected[end].groupKey == a.groupKey
		if a.empty {
			continue
		}
		out.Items = append(out.Items, a.Item)
		group.ActivityIDs = append(group.ActivityIDs, a.Item.ID)
	}
	if start > 0 {
		older := bound
		older.Before = sortKey(selected[start])
		out.Page.PreviousCursor = older.encode()
	}
	if end < len(selected) {
		bound.Last = sortKey(selected[end-1])
		out.Page.NextCursor = bound.encode()
	}
	return out, ctx.Err()
}
