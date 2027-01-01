package main

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func collectDecisionHistory(db *readindex.DB, providerName string, req pageReq, snapshot string) (attentionView, error) {
	findings, snapshot, err := db.ReadDecisionHistory(context.Background(), req.AsOf, snapshot)
	if err != nil {
		return attentionView{}, err
	}
	type key struct{ session, ref string }
	type sessionDisplay struct{ id, project, root, goal string }

	evidence := make(map[string]readindex.FindingDecision, len(findings))
	byReference := make(map[key][]readindex.FindingDecision, len(findings))
	for _, f := range findings {
		id := f.ID()
		evidence[id] = f
		if strings.HasPrefix(f.Ref, "D-") || strings.HasPrefix(f.Ref, "Q-") {
			k := key{f.SessionRef, f.Ref}
			byReference[k] = append(byReference[k], f)
		}
	}
	// A cloud thread's question names the findings that its own machine recorded.
	linkedTo := func(ref string, item attentionItem) []readindex.FindingDecision {
		if len(item.findingRefs) == 0 {
			return byReference[key{ref, item.QuestionID}]
		}
		var out []readindex.FindingDecision
		for _, f := range findings {
			if f.SessionRef == ref && slices.Contains(item.findingRefs, f.Ref) {
				out = append(out, f)
			}
		}
		return out
	}

	seen := map[string]bool{}
	sessions := map[string]sessionDisplay{}
	items := []attentionItem{}
	for _, r := range listBrowseSessions(db) {
		ref := r.token()
		if _, exists := sessions[ref]; exists {
			continue
		}
		root := r.state.ProjectRoot
		sessions[ref] = sessionDisplay{r.state.SessionID, filepath.Base(root), root, r.state.EffectiveGoal().Text}
		waiting, resolved := sessionDecisions(r)
		for _, item := range waiting {
			seen[item.ID] = true
			if linked := linkedTo(ref, item); len(linked) == 1 {
				seen[linked[0].ID()] = true
			}
		}
		for _, item := range resolved {
			if seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			linked := linkedTo(ref, item)
			if len(linked) == 1 {
				seen[linked[0].ID()] = true
			}
			if decisionActivity(item).After(req.AsOf) {
				continue
			}
			if isHumanDecision(item.Outcome) {
				item.Actor = "human"
			}
			if len(linked) == 1 {
				f := linked[0]
				evidence[item.ID] = f
				item.Execution = f.Execution
				if item.Outcome == decisionAdvisoryOnly && f.Outcome != "" {
					item.Actor, item.Outcome, item.DecisionReason, item.ResolvedAt = f.Actor, f.Outcome, f.Reason, f.ResolvedAt
					item.DecisionReasonState = f.ReasonState
					item.FinalDecision, item.DecisionSource = f.FinalDecision, f.DecisionSource
				}
			}
			items = append(items, item)
		}
	}
	for _, f := range findings {
		id := f.ID()
		if seen[id] || f.Outcome == "" {
			continue
		}
		seen[id] = true
		summary, reason := decisionFindingDescription(f)
		item := attentionItem{ID: id, QuestionID: f.Ref, SessionRef: f.SessionRef, Provider: f.Provider,
			Kind: f.Category, CheckID: f.RuleID, Summary: summary, Reason: reason, Target: f.Tool,
			AskedAt: f.At, Actor: f.Actor, DecisionReason: f.Reason, DecisionReasonState: f.ReasonState, Execution: f.Execution,
			DecisionSource: f.DecisionSource, FinalDecision: f.FinalDecision,
			RuleScope: f.RuleScope, ConfiguredAction: f.ConfiguredAction, CheckerProvider: f.CheckerProvider,
			CheckerModel: f.CheckerModel, CheckerEffort: f.CheckerEffort, FallbackReason: f.FallbackReason}
		items = append(items, resolvedAs(item, f.Outcome, f.ResolvedAt))
		if _, ok := sessions[f.SessionRef]; !ok {
			sessions[f.SessionRef] = sessionDisplay{id: f.SessionID}
		}
	}

	doc := attentionView{AsOf: req.AsOf, HistorySnapshot: snapshot, ProviderCounts: map[string]int{}, Groups: []attentionGroup{}}
	scopes := map[string]bool{}
	items = slices.DeleteFunc(items, func(item attentionItem) bool {
		doc.ProviderCounts[item.Provider]++
		if providerName != "" && item.Provider != providerName {
			return true
		}
		scopes[item.SessionRef] = true
		return false
	})
	doc.TotalItems, doc.TotalGroups = len(items), len(scopes)
	sort.Slice(items, func(i, j int) bool {
		left, right := decisionActivity(items[i]), decisionActivity(items[j])
		if !left.Equal(right) {
			return left.After(right)
		}
		return items[i].ID < items[j].ID
	})
	doc.Page = newPageInfoSize(len(items), req, attentionPageSize)
	if req.Number > doc.Page.Pages {
		return doc, nil
	}
	page, _ := pageOfSize(items, req, attentionPageSize)
	pageEvidence := map[string]readindex.FindingDecision{}
	for _, item := range page {
		if f, found := evidence[item.ID]; found {
			pageEvidence[item.ID] = f
		}
	}
	links, err := db.DecisionActivityIDs(context.Background(), snapshot, pageEvidence)
	if err != nil {
		return attentionView{}, err
	}
	for _, item := range page {
		item.ActivityID = links[item.ID]
		s := sessions[item.SessionRef]
		doc.Groups = append(doc.Groups, attentionGroup{SessionRef: item.SessionRef, SessionID: s.id, Provider: item.Provider,
			Project: s.project, ProjectRoot: s.root, Goal: s.goal, Kind: item.Kind, LastActivity: decisionActivity(item), ItemCount: 1,
			Items: []attentionItem{item}, Route: attentionAction{Type: "open_session", SessionRef: item.SessionRef}})
	}
	return doc, nil
}

func isHumanDecision(outcome string) bool {
	switch outcome {
	case constraints.DriftAckOnce, constraints.DriftAckException, constraints.DriftAckTask, constraints.DriftAckWrong,
		constraints.DriftAckDecline, constraints.AskKeepAsking, decisionDismissed:
		return true
	}
	return false
}

func decisionFindingDescription(f readindex.FindingDecision) (title, description string) {
	title = decisionFindingSummary(f.Category)
	if f.DecisionSource == "catalyst" {
		return title, f.InitialReason
	}
	if f.Mode == "autonomous" && f.RuleLabel != "" {
		return f.RuleLabel, ""
	}
	if f.Category != "security" || f.RuleID == "" {
		return title, ""
	}
	if strings.HasPrefix(f.RuleID, "ATR-") {
		if catalog, err := atr.LoadCatalogue(); err == nil {
			if rule, ok := catalog.Rules[f.RuleID]; ok && rule.Title != "" {
				return rule.Title, ""
			}
		}
		return title, ""
	}
	return f.RuleID, ""
}

func decisionFindingSummary(category string) string {
	switch category {
	case "security":
		return "Security finding"
	case "goal":
		return "Goal finding"
	case "constraint":
		return "Constraint finding"
	case "rule":
		return "Rule finding"
	default:
		return "OpenBox finding"
	}
}
