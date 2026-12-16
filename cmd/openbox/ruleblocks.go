package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// The review surfaces (today, review, status, session list and the app on top
// of them) count the actions a rule stopped from one reader, so they agree:
// every BLOCK and HALT the enforcement sink recorded, and every
// REQUIRE_APPROVAL the developer has not answered yet. An answered one is no
// longer a block; it is listed with the acknowledgements instead.

// Rule block verdicts.
const (
	verdictBlock           = "BLOCK"
	verdictHalt            = "HALT"
	verdictRequireApproval = "REQUIRE_APPROVAL"
)

// ruleBlock is one finding of one applied BLOCK, HALT or unanswered
// REQUIRE_APPROVAL. A verdict with no authored-rule finding (a policy
// verdict) is one block named by its policy.
type ruleBlock struct {
	ID        string
	At        time.Time
	SessionID string
	Verdict   string
	Tool      string
	// Rule is the rule's label, else the policy id, else "policy".
	Rule string
	// Path is the file the rule matched, when it names one.
	Path string
	// Answer is the developer's reply to this finding (exception, wrong or
	// feedback); "" while unanswered.
	Answer string
}

// readRuleBlocks reads the rule blocks recorded since since, oldest first,
// from the store's copy of the enforcement sink.
func readRuleBlocks(home string, since time.Time, db *readindex.DB) ([]ruleBlock, error) {
	lines, err := db.EnforcementLinesSince(since)
	if err != nil {
		return nil, err
	}
	return ruleBlocksFromLines(lines, since, ackAnswers(home)), nil
}

// ackAnswers maps each acknowledged finding id to the reply's type.
func ackAnswers(home string) map[string]string {
	answers := map[string]string{}
	for _, a := range localcore.OpenAckStore(home, devconfig.RetentionWindow()).Acknowledgements() {
		answers[a.FindingID] = a.Type
	}
	return answers
}

// ruleBlocksFromLines turns enforcement sink lines into the rule blocks at or
// after since, oldest first. answers maps a finding id to the developer's
// reply; an answered REQUIRE_APPROVAL is not a block.
func ruleBlocksFromLines(lines [][]byte, since time.Time, answers map[string]string) []ruleBlock {
	var out []ruleBlock
	for _, line := range lines {
		var rec hookflow.EnforcementRecord
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		if rec.Verdict != verdictBlock && rec.Verdict != verdictHalt && rec.Verdict != verdictRequireApproval {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if err != nil || at.Before(since) {
			continue
		}
		base := ruleBlock{At: at.UTC(), SessionID: rec.SessionID, Verdict: rec.Verdict, Tool: rec.ToolKind}
		if len(rec.Findings) == 0 {
			if rec.Verdict == verdictRequireApproval {
				continue // nothing local can answer it; the approval decides
			}
			sum := sha256.Sum256(line)
			b := base
			b.ID, b.Rule = "E-"+hex.EncodeToString(sum[:6]), firstNonEmptyStr(rec.PolicyID, "policy")
			out = append(out, b)
			continue
		}
		for _, f := range rec.Findings {
			b := base
			b.ID, b.Rule, b.Path, b.Answer = f.FindingID, f.Label, f.Path, answers[f.FindingID]
			if b.Verdict == verdictRequireApproval && b.Answer != "" {
				continue
			}
			out = append(out, b)
		}
	}
	return out
}

// ruleWarning is one warning a call went on with: a warn rule it broke, or
// goal drift told in notify mode. Warnings are listed for the notifications
// and never counted as blocks.
type ruleWarning struct {
	ID        string
	At        time.Time
	SessionID string
	// Source is hookflow.WarnSourceRule or hookflow.WarnSourceGoal.
	Source    string
	Summary   string
	Tool      string
	ModelOnly bool
}

// ruleWarningsFromLines turns the enforcement sink's WARN lines into one
// warning per finding at or after since, in line order.
func ruleWarningsFromLines(lines [][]byte, since time.Time) []ruleWarning {
	var out []ruleWarning
	for _, line := range lines {
		var rec hookflow.EnforcementRecord
		if json.Unmarshal(line, &rec) != nil || rec.Verdict != hookflow.EnforcementVerdictWarn {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if err != nil || at.Before(since) {
			continue
		}
		for _, f := range rec.Findings {
			if f.FindingID == "" {
				continue
			}
			w := ruleWarning{ID: f.FindingID, At: at.UTC(), SessionID: rec.SessionID, Source: f.Source, Tool: rec.ToolKind, ModelOnly: rec.ModelOnly}
			switch f.Source {
			case hookflow.WarnSourceGoal:
				w.Summary = "Off-goal change: " + f.Reason
			case hookflow.WarnSourceRule:
				w.Summary = `Rule "` + f.Label + `" was broken: ` + f.Reason
			default:
				continue
			}
			out = append(out, w)
		}
	}
	return out
}
