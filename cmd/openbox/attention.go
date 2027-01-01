package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

const (
	attentionPageSize    = 5
	attentionPreviewSize = 3
	attentionNotifyLimit = 50
)

// attentionAction is what the desktop can do with a decision: answer a rule
// ask, allow a drift review's exact action once (behind the signed macOS
// confirmation, at the review's goal revision), or open the owning session.
type attentionAction struct {
	Type         string `json:"type"`
	SessionRef   string `json:"session_ref"`
	QuestionID   string `json:"question_id,omitempty"`
	GoalRevision int    `json:"goal_revision,omitempty"`
}

// attentionItem is one decision. A resolved one also carries its outcome
// (a drift receipt's form, an ask's answer in those words, or a closing
// form) and when it was resolved.
type attentionItem struct {
	RuleReviews []hookflow.RuleReview `json:"rule_reviews,omitempty"`

	ID                  string          `json:"id"`
	QuestionID          string          `json:"question_id"`
	SessionRef          string          `json:"session_ref"`
	Provider            string          `json:"provider"`
	Kind                string          `json:"kind"`
	Target              string          `json:"target,omitempty"`
	CloudAction         bool            `json:"cloud_action,omitempty"` // Target is the whole action a cloud thread asks for, not a path
	CheckID             string          `json:"check_id,omitempty"`
	Paths               []string        `json:"paths,omitempty"`
	Summary             string          `json:"summary"`
	Reason              string          `json:"reason,omitempty"`
	AskedAt             time.Time       `json:"asked_at"`
	Outcome             string          `json:"outcome,omitempty"`
	Actor               string          `json:"actor,omitempty"`
	findingRefs         []string        // the findings behind a cloud thread's question
	Execution           string          `json:"execution,omitempty"`
	ActivityID          string          `json:"activity_id,omitempty"`
	DecisionReason      string          `json:"decision_reason,omitempty"`
	FinalDecision       string          `json:"final_decision,omitempty"`
	DecisionSource      string          `json:"decision_source,omitempty"`
	DecisionReasonState string          `json:"decision_reason_state,omitempty"`
	RuleScope           string          `json:"rule_scope,omitempty"`
	ConfiguredAction    string          `json:"configured_action,omitempty"`
	CheckerProvider     string          `json:"checker_provider,omitempty"`
	CheckerModel        string          `json:"checker_model,omitempty"`
	CheckerEffort       string          `json:"checker_effort,omitempty"`
	FallbackReason      string          `json:"fallback_reason,omitempty"`
	ResolvedAt          time.Time       `json:"resolved_at,omitzero"`
	Action              attentionAction `json:"action"`
}

// The two lists attention shows: decisions waiting for the developer, and
// decisions already resolved.
const (
	attentionWaiting  = "waiting"
	attentionResolved = "resolved"
)

type attentionGroup struct {
	TransferReview *transferReviewView `json:"transfer_review,omitempty"`
	SessionRef     string              `json:"session_ref"`
	SessionID      string              `json:"session_id"`
	Provider       string              `json:"provider"`
	Project        string              `json:"project"`
	ProjectRoot    string              `json:"project_root"`
	Goal           string              `json:"goal"`
	Kind           string              `json:"kind"`
	LastActivity   time.Time           `json:"last_activity"`
	ItemCount      int                 `json:"item_count"`
	RemainingItems int                 `json:"remaining_items"`
	Items          []attentionItem     `json:"items"`
	Route          attentionAction     `json:"route"`
}

type attentionView struct {
	AsOf            time.Time        `json:"as_of"`
	HistorySnapshot string           `json:"history_snapshot,omitempty"`
	ProviderCounts  map[string]int   `json:"provider_counts"`
	TotalGroups     int              `json:"total_groups"`
	TotalItems      int              `json:"total_items"`
	Groups          []attentionGroup `json:"groups"`
	Page            pageInfo         `json:"page"`
}

type attentionNotifications struct {
	Items     []attentionItem `json:"items"`
	HasMore   bool            `json:"has_more"`
	NextAfter string          `json:"next_after,omitempty"`
}

type attentionCursor struct {
	At         time.Time `json:"at"`
	SessionRef string    `json:"session_ref"`
	QuestionID string    `json:"question_id"`
}

func (a *app) runAttention(args []string) int {
	if len(args) > 0 && args[0] == "notifications" {
		return a.runAttentionNotifications(args[1:])
	}
	fs := a.newFlagSet("openbox attention")
	asJSON := fs.Bool("json", false, "print actionable attention groups as JSON")
	providerName := fs.String("provider", "", "filter by provider")
	state := fs.String("state", attentionWaiting, "waiting (decisions to make) or resolved (decisions made or closed)")
	history := fs.Bool("history", false, "include advisory history and page every decision")
	ref := fs.String("session-ref", "", "every waiting decision of this one chat")
	historySnapshot := fs.String("history-snapshot", "", "continue a history snapshot")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !*asJSON || (*providerName != "" && !isSupportedProvider(*providerName)) ||
		(*state != attentionWaiting && *state != attentionResolved) || (*history && *state != attentionResolved) ||
		(!*history && *historySnapshot != "") ||
		(*ref != "" && (!sessionRefPattern.MatchString(*ref) || *state != attentionWaiting || *providerName != "")) {
		return a.errorf("usage: openbox attention --json [--state waiting|resolved] [--history [--history-snapshot TOKEN]] [--provider claude-code|codex|muse] [--session-ref REF] [--page N] [--as-of T] [--no-ingest]")
	}
	now := sessionNow()
	req, err := getPage(now)
	if err != nil {
		return a.errorf("%v", err)
	}
	db, indexState, err := openHomeIndex(now, readMode())
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	if *history {
		doc, err := collectDecisionHistory(db, *providerName, req, *historySnapshot)
		if err != nil {
			return a.readFailure(err, "Decisions history could not be read.")
		}
		return a.printIndexedDocument(doc, indexState)
	}
	groups, providerCounts, totalItems := collectAttention(db, *providerName, *ref, *state, req.AsOf)
	page, info := pageOfSize(groups, req, attentionPageSize)
	return a.printIndexedDocument(attentionView{AsOf: req.AsOf, ProviderCounts: providerCounts, TotalGroups: len(groups),
		TotalItems: totalItems, Groups: page, Page: info}, indexState)
}

func isSupportedProvider(name string) bool {
	return name == "claude-code" || name == "codex" || name == "muse"
}

// collectAttention groups each session's waiting or resolved decisions, as
// of asOf (when they were asked, or resolved), newest session first. A group
// previews its first few items; ref selects one session and lists them all.
func collectAttention(db *readindex.DB, providerName, ref, state string, asOf time.Time) ([]attentionGroup, map[string]int, int) {
	groups := []attentionGroup{}
	counts := map[string]int{}
	total := 0
	at := func(item attentionItem) time.Time { return item.AskedAt }
	if state == attentionResolved {
		at = decisionActivity
	}
	for _, r := range listSessions(db) {
		if ref != "" && r.token() != ref {
			continue
		}
		waiting, resolved := sessionDecisions(r)
		decisions := waiting
		if state == attentionResolved {
			decisions = resolved
		}
		items := []attentionItem{}
		for _, item := range decisions {
			if !at(item).After(asOf) {
				items = append(items, item)
			}
		}
		if len(items) == 0 {
			continue
		}
		counts[r.tool] += len(items)
		if providerName != "" && r.tool != providerName {
			continue
		}
		g := attentionGroup{TransferReview: visibleTransferReview(r.state.TransferReview),
			SessionRef: r.token(), SessionID: r.state.SessionID, Provider: r.tool,
			Project: filepath.Base(r.state.ProjectRoot), ProjectRoot: r.state.ProjectRoot, Goal: r.state.EffectiveGoal().Text,
			Kind: attentionKind(items), LastActivity: at(items[0]), ItemCount: len(items),
			Route: attentionAction{Type: "open_session", SessionRef: r.token()}}
		preview := min(attentionPreviewSize, len(items))
		if ref != "" {
			preview = len(items)
		}
		g.Items = append([]attentionItem(nil), items[:preview]...)
		g.RemainingItems = len(items) - len(g.Items)
		groups = append(groups, g)
		total += len(items)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if !groups[i].LastActivity.Equal(groups[j].LastActivity) {
			return groups[i].LastActivity.After(groups[j].LastActivity)
		}
		return groups[i].SessionRef < groups[j].SessionRef
	})
	return groups, counts, total
}

func attentionItemOf(r sessionRef, q constraints.AskRecord) attentionItem {
	ref := r.token()
	return attentionItem{ID: ref + ":" + q.ID, QuestionID: q.ID, SessionRef: ref, Provider: r.tool, Kind: q.Method,
		Target: q.Path, Summary: q.Label, Reason: q.Reason, AskedAt: q.AskedAt.UTC(),
		Action: attentionAction{Type: "answer", SessionRef: ref, QuestionID: q.ID}}
}

func attentionKind(items []attentionItem) string {
	severity := map[string]int{constraints.MethodExact: 3, constraints.MethodJudged: 2, decisionKindDrift: 2, constraints.MethodUncompiled: 1}
	kind, rank := "", -1
	for _, item := range items {
		if next := severity[item.Kind]; next > rank || (next == rank && (kind == "" || item.Kind < kind)) {
			kind, rank = item.Kind, next
		}
	}
	return kind
}

func (a *app) runAttentionNotifications(args []string) int {
	fs := a.newFlagSet("openbox attention notifications")
	asJSON := fs.Bool("json", false, "print bounded actionable arrivals as JSON")
	after := fs.String("after", "", "opaque cursor returned by the previous call")
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !*asJSON {
		return a.errorf("usage: openbox attention notifications --json [--after CURSOR] [--no-ingest]")
	}
	var cursor attentionCursor
	if *after != "" {
		var err error
		cursor, err = decodeAttentionCursor(*after)
		if err != nil {
			return a.errorf("invalid --after cursor")
		}
	}
	now := sessionNow().UTC()
	db, indexState, err := openHomeIndex(now, readMode())
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	// Only what is waiting notifies: a resolved decision needs nobody.
	items := []attentionItem{}
	for _, r := range listSessions(db) {
		waiting, _ := sessionDecisions(r)
		for _, item := range waiting {
			// The protected system prompt already alerts the user. Keep the
			// transfer out of ordinary question notifications and their cursor.
			if item.Kind == "transfer" || item.AskedAt.After(now) {
				continue
			}
			if cursor.QuestionID == "" || attentionAfter(item, cursor) {
				items = append(items, item)
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].AskedAt.Equal(items[j].AskedAt) {
			return items[i].AskedAt.Before(items[j].AskedAt)
		}
		if items[i].SessionRef != items[j].SessionRef {
			return items[i].SessionRef < items[j].SessionRef
		}
		return items[i].QuestionID < items[j].QuestionID
	})
	hasMore := len(items) > attentionNotifyLimit
	if hasMore {
		items = items[:attentionNotifyLimit]
	}
	next := ""
	if len(items) > 0 {
		last := items[len(items)-1]
		next = encodeAttentionCursor(attentionCursor{At: last.AskedAt, SessionRef: last.SessionRef, QuestionID: last.QuestionID})
	}
	return a.printIndexedDocument(attentionNotifications{Items: items, HasMore: hasMore, NextAfter: next}, indexState)
}

func attentionAfter(item attentionItem, cursor attentionCursor) bool {
	if !item.AskedAt.Equal(cursor.At) {
		return item.AskedAt.After(cursor.At)
	}
	if item.SessionRef != cursor.SessionRef {
		return item.SessionRef > cursor.SessionRef
	}
	return item.QuestionID > cursor.QuestionID
}

func encodeAttentionCursor(c attentionCursor) string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeAttentionCursor(value string) (attentionCursor, error) {
	if len(value) > 512 || strings.ContainsAny(value, "=+/ ") {
		return attentionCursor{}, errors.New("bad cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return attentionCursor{}, err
	}
	var c attentionCursor
	if json.Unmarshal(raw, &c) != nil || c.At.IsZero() || !sessionRefPattern.MatchString(c.SessionRef) ||
		!(askIDPattern.MatchString(c.QuestionID) || desktopDriftID.MatchString(c.QuestionID)) {
		return attentionCursor{}, fmt.Errorf("bad cursor")
	}
	return c, nil
}
