package main

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// todayKindCatalyst is a block Catalyst's own checks decided on this machine.
const todayKindCatalyst = "catalyst"

// readLocalBlocks reads the actions Catalyst itself refused from since to until
// (zero: unbounded), oldest first, leaving out a refusal that is also a blocked
// safety finding: that list already has it. Status, today and the session list
// all count blocks with it, so they agree with each other and the timeline.
func readLocalBlocks(db *readindex.DB, since, until time.Time) ([]readindex.LocalBlock, error) {
	blocks, err := db.LocalBlocks(since, until)
	if err != nil || len(blocks) == 0 {
		return nil, err
	}
	findings, err := readFindingsWhere(db, since, blockedOutcomes)
	if err != nil {
		return nil, err
	}
	listed := map[string]bool{}
	for _, f := range findings {
		if f.InvocationID != "" {
			listed[f.InvocationID] = true
		}
	}
	out := blocks[:0]
	for _, b := range blocks {
		if !listed[b.Invocation] {
			out = append(out, b)
		}
	}
	return out, nil
}

// localBlockID names a block by the hook run that refused it.
func localBlockID(b readindex.LocalBlock) string {
	sum := sha256.Sum256([]byte(b.SessionRef + "\x00" + b.Invocation))
	return "C-" + hex.EncodeToString(sum[:6])
}

// localBlockFinding is a Catalyst block as a review row. The trace keeps the
// reason as content, so the row names the check, not what it said.
func localBlockFinding(b readindex.LocalBlock) todayFinding {
	return todayFinding{TS: b.At, Kind: todayKindCatalyst, FindingID: localBlockID(b), SessionRef: b.SessionID,
		RuleID: todayKindCatalyst, Title: "Stopped by Catalyst", Category: todayKindCatalyst, Tool: b.Tool, Outcome: "blocked"}
}

// withLocalBlocks adds the actions Catalyst refused to the goal and session
// rule history, leaving out a refusal the history already names.
func withLocalBlocks(history []intervention.Entry, blocks []readindex.LocalBlock) []intervention.Entry {
	named := map[string]bool{}
	for _, e := range history {
		if e.Outcome == intervention.Blocked && e.InvocationID != "" {
			named[e.InvocationID] = true
		}
	}
	out := slices.Clone(history)
	for _, b := range blocks {
		if !named[b.Invocation] {
			out = append(out, intervention.Entry{ID: localBlockID(b), SessionID: b.SessionID, SessionRef: b.SessionRef,
				Provider: b.Provider, Cause: todayKindCatalyst, Outcome: intervention.Blocked, At: b.At})
		}
	}
	return out
}
