package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

const activityPageSize = 6

var activityNow = time.Now

type activityCounts struct {
	Blocked  int `json:"blocked"`
	Warned   int `json:"warned"`
	Resolved int `json:"resolved"`
	Retried  int `json:"retried"`
}

type activitySummary struct {
	activityCounts
	HistoryGaps int `json:"history_gaps"`
}

type activitySample struct {
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	Outcome    string    `json:"outcome"`
	QuestionID string    `json:"question_id,omitempty"`
}

type activityRoute struct {
	Type       string `json:"type"`
	SessionRef string `json:"session_ref"`
}

type activityGroup struct {
	SessionRef    string           `json:"session_ref,omitempty"`
	SessionID     string           `json:"session_id"`
	Provider      string           `json:"provider"`
	Project       string           `json:"project,omitempty"`
	ProjectRoot   string           `json:"project_root,omitempty"`
	Cause         string           `json:"cause"`
	GoalRevision  int              `json:"goal_revision"`
	GoalContext   string           `json:"goal_context"`
	GoalText      string           `json:"goal_text,omitempty"`
	Count         int              `json:"count"`
	OutcomeCounts activityCounts   `json:"outcome_counts"`
	LastAt        time.Time        `json:"last_at"`
	Samples       []activitySample `json:"samples"`
	Route         *activityRoute   `json:"route,omitempty"`
	sortKey       string
}

type activityView struct {
	Since   time.Time       `json:"since"`
	Summary activitySummary `json:"summary"`
	Groups  []activityGroup `json:"groups"`
	Page    pageInfo        `json:"page"`
}

func (a *app) runActivity(args []string) int {
	fs := a.newFlagSet("openbox activity")
	asJSON := fs.Bool("json", false, "print grouped activity as JSON")
	sinceName := fs.String("since", "today", "window: today or 7d")
	providerName := fs.String("provider", "", "filter by provider")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !*asJSON || (*sinceName != "today" && *sinceName != "7d") || (*providerName != "" && !isSupportedProvider(*providerName)) {
		return a.errorf("usage: openbox activity --json [--since today|7d] [--provider claude-code|codex|muse] [--page N] [--as-of T] [--no-ingest]")
	}
	now := activityNow()
	req, err := getPage(now)
	if err != nil {
		return a.errorf("%v", err)
	}
	asOfLocal := req.AsOf.In(now.Location())
	since := time.Date(asOfLocal.Year(), asOfLocal.Month(), asOfLocal.Day(), 0, 0, 0, 0, asOfLocal.Location())
	if *sinceName == "7d" {
		since = req.AsOf.Add(-7 * 24 * time.Hour)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	mode := readMode()
	db, indexState, err := openIndex(home, now, mode)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	history, gap := projectAlignment(home, req.AsOf, db, mode != readindex.NoIngest)
	blocks, err := db.LocalBlocks(since, req.AsOf)
	if err != nil {
		return a.errorf("%v", err)
	}
	groups, summary := groupActivity(withLocalBlocks(history, blocks), listSessions(db), since, req.AsOf, *providerName)
	if gap {
		summary.HistoryGaps = 1
	}
	page, info := pageOfSize(groups, req, activityPageSize)
	return a.printIndexedDocument(activityView{Since: since.UTC(), Summary: summary, Groups: page, Page: info}, indexState)
}

func groupActivity(history []intervention.Entry, sessions []sessionRef, since, asOf time.Time, providerName string) ([]activityGroup, activitySummary) {
	type key struct {
		session, provider, cause string
		revision                 int
	}
	byKey := map[key]*activityGroup{}
	byRef := map[string]sessionRef{}
	legacy := map[string][]sessionRef{}
	for _, r := range sessions {
		byRef[r.token()] = r
		legacy[r.tool+"\x00"+r.state.SessionID] = append(legacy[r.tool+"\x00"+r.state.SessionID], r)
	}
	var summary activitySummary
	for _, e := range history {
		if e.At.Before(since) || e.At.After(asOf) || (providerName != "" && e.Provider != providerName) {
			continue
		}
		identity := e.SessionRef
		if identity == "" {
			identity = e.Provider + "\x00" + e.SessionID
		}
		k := key{identity, e.Provider, e.Cause, e.GoalRevision}
		g := byKey[k]
		if g == nil {
			g = &activityGroup{SessionRef: e.SessionRef, SessionID: e.SessionID, Provider: e.Provider, Cause: e.Cause,
				GoalRevision: e.GoalRevision, GoalContext: fmt.Sprintf("Goal revision %d", e.GoalRevision),
				sortKey: fmt.Sprintf("%s\x00%s\x00%s\x00%09d", identity, e.Provider, e.Cause, e.GoalRevision)}
			if r, ok := byRef[e.SessionRef]; ok {
				if root := r.state.ProjectRoot; root != "" {
					g.ProjectRoot, g.Project = root, filepath.Base(root)
				}
				if goal := r.state.EffectiveGoal(); goal.Revision == e.GoalRevision && goal.Text != "" {
					g.GoalContext, g.GoalText = goal.Text, goal.Text
				}
				g.Route = &activityRoute{Type: "open_session", SessionRef: e.SessionRef}
			} else if e.SessionRef == "" {
				hits := legacy[e.Provider+"\x00"+e.SessionID]
				if len(hits) == 1 {
					matched := hits[0]
					g.SessionRef = matched.token()
					if root := matched.state.ProjectRoot; root != "" {
						g.ProjectRoot, g.Project = root, filepath.Base(root)
					}
					if goal := matched.state.EffectiveGoal(); goal.Revision == e.GoalRevision && goal.Text != "" {
						g.GoalContext, g.GoalText = goal.Text, goal.Text
					}
					g.Route = &activityRoute{Type: "open_session", SessionRef: matched.token()}
				}
			}
			byKey[k] = g
		}
		g.Count++
		if e.At.After(g.LastAt) {
			g.LastAt = e.At.UTC()
		}
		addActivityOutcome(&g.OutcomeCounts, e.Outcome)
		addActivityOutcome(&summary.activityCounts, e.Outcome)
		g.Samples = append(g.Samples, activitySample{ID: e.ID, At: e.At.UTC(), Outcome: e.Outcome, QuestionID: e.QuestionID})
	}
	groups := make([]activityGroup, 0, len(byKey))
	for _, g := range byKey {
		sort.SliceStable(g.Samples, func(i, j int) bool { return g.Samples[i].At.After(g.Samples[j].At) })
		g.Samples = g.Samples[:min(3, len(g.Samples))]
		groups = append(groups, *g)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if !groups[i].LastAt.Equal(groups[j].LastAt) {
			return groups[i].LastAt.After(groups[j].LastAt)
		}
		if groups[i].Provider != groups[j].Provider {
			return groups[i].Provider < groups[j].Provider
		}
		if groups[i].SessionRef != groups[j].SessionRef {
			return groups[i].SessionRef < groups[j].SessionRef
		}
		if groups[i].SessionID != groups[j].SessionID {
			return groups[i].SessionID < groups[j].SessionID
		}
		if groups[i].Cause != groups[j].Cause {
			return groups[i].Cause < groups[j].Cause
		}
		if groups[i].GoalRevision != groups[j].GoalRevision {
			return groups[i].GoalRevision < groups[j].GoalRevision
		}
		return groups[i].sortKey < groups[j].sortKey
	})
	return groups, summary
}

func addActivityOutcome(counts *activityCounts, outcome string) {
	switch outcome {
	case intervention.Blocked:
		counts.Blocked++
	case intervention.Notify:
		counts.Warned++
	case intervention.Resolved:
		counts.Resolved++
	case intervention.Retry:
		counts.Retried++
	}
}
