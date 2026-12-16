package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

type scanReviewer func(context.Context, provider.Name, lms.ATRSecurityEvidence) (string, error)

// scanCheckerAdvice is a second opinion over bounded excerpts from the
// deterministic report. It does not change any finding, score, or coverage.
func scanCheckerAdvice(ctx context.Context, result systemscan.Result, review scanReviewer) []systemscan.CheckerAdvice {
	var advice []systemscan.CheckerAdvice
	for _, p := range result.Providers {
		evidence, hasFindings := scanReviewEvidence(result.Findings, p.Name)
		if !hasFindings {
			continue
		}
		item := systemscan.CheckerAdvice{Provider: p.Name, Status: "unavailable"}
		if len(evidence.RuleIDs) == 0 {
			item.Status = "no_eligible_evidence"
		} else if verdict, err := review(ctx, p.Name, evidence); err == nil {
			switch verdict {
			case lms.ATRSecurityAllow:
				item.Status, item.Reviewed = "no_additional_concern", len(evidence.RuleIDs)
			case lms.ATRSecurityDeny:
				item.Status, item.Reviewed = "review_recommended", len(evidence.RuleIDs)
			}
		}
		advice = append(advice, item)
	}
	return advice
}

func scanReviewEvidence(findings []systemscan.Finding, source provider.Name) (lms.ATRSecurityEvidence, bool) {
	evidence := lms.ATRSecurityEvidence{Checkpoint: "inventory", Tool: "manual scan findings"}
	var excerpts strings.Builder
	var hasFindings bool
	for _, finding := range findings {
		// Send a shared artifact to its first recorded owner only.
		if len(finding.Locations) == 0 || finding.Locations[0].Provider != source {
			continue
		}
		hasFindings = true
		if finding.Unavailable || finding.Evidence == nil || finding.Evidence.Excerpt == "" ||
			!strings.HasPrefix(finding.RuleID, "ATR-") {
			continue
		}
		fmt.Fprintf(&excerpts, "%s (%s): %s\n", finding.RuleID, finding.Severity, finding.Evidence.Excerpt)
		evidence.RuleIDs = append(evidence.RuleIDs, finding.RuleID)
		if len(evidence.RuleIDs) == 8 {
			break
		}
	}
	evidence.Content = excerpts.String()
	return evidence, hasFindings
}

func reviewScanFindings(ctx context.Context, source provider.Name, evidence lms.ATRSecurityEvidence) (string, error) {
	tool := string(source)
	if capture, err := devconfig.ResolveContentCaptureFor(tool); err != nil || !capture {
		return "", fmt.Errorf("checker evidence is private for %s", tool)
	}
	selection := lms.ResolveChecker(ctx, tool)
	if selection.Provider == "" || selection.Reason != "" {
		return "", fmt.Errorf("the configured checker for %s is unavailable", tool)
	}
	agentID := devconfig.ResolveAgentIDFor(tool)
	if agentID == "" {
		agentID = "local"
	}
	session := lms.Session{
		Provider: tool, AgentID: agentID, CheckoutKey: lms.CheckoutKey(""),
		SessionID: fmt.Sprintf("scan-%d", time.Now().UnixNano()),
	}
	return (&lms.Client{Selection: selection}).DecideATRSecurity(ctx, session, evidence)
}
