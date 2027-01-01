package main

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type alignmentView struct {
	Since          time.Time         `json:"since"`
	Blocked        int               `json:"blocked"`
	Notified       int               `json:"notified"`
	Resolved       int               `json:"resolved"`
	Retried        int               `json:"retried"`
	Entries        []alignmentEvent  `json:"entries,omitempty"`
	HistoryGap     bool              `json:"history_gap,omitempty"`
	GoalCoverage   *goalCoverageView `json:"goal_coverage,omitempty"`
	ConfirmedDrift *int              `json:"confirmed_drift_interruptions,omitempty"`
}

func printAlignment(w io.Writer, v *alignmentView, loc *time.Location) {
	if v == nil {
		return
	}
	fmt.Fprintf(w, "\nLocal alignment since %s\n  %d blocked, %d warned, %d answered, %d retried\n",
		v.Since.In(loc).Format("2006-01-02 15:04 MST"), v.Blocked, v.Notified, v.Resolved, v.Retried)
	if v.ConfirmedDrift != nil {
		fmt.Fprintf(w, "  %d confirmed drift interruptions\n", *v.ConfirmedDrift)
	}
	printGoalCoverage(w, v.GoalCoverage)
	if v.HistoryGap {
		fmt.Fprintln(w, "  Some intervention history could not be recovered.")
	}
}

type alignmentEvent struct {
	ID           string    `json:"id"`
	At           time.Time `json:"at"`
	SessionID    string    `json:"session_id"`
	Provider     string    `json:"provider"`
	Cause        string    `json:"cause"`
	Outcome      string    `json:"outcome"`
	QuestionID   string    `json:"question_id,omitempty"`
	Policy       string    `json:"policy,omitempty"`
	Form         string    `json:"form,omitempty"`
	GoalRevision int       `json:"goal_revision"`
	RecoveryMS   *int64    `json:"recovery_ms,omitempty"`
}

// readAlignment is the alignment history inside the retention window at now,
// from the store. gap is set when the store could not answer: its last
// ingest did not read every alignment file.
func readAlignment(now time.Time, db *readindex.DB) (history []intervention.Entry, gap bool) {
	window := devconfig.RetentionWindow()
	history, err := db.Alignment(intervention.WindowStart(now, window), now, window)
	return history, err != nil
}

// The receipt is part of the approval transaction. A read or sweep can
// recover a missing projection even if that transaction's hook was killed.
// Nothing is projected while the store cannot say which entries exist.
func reconcileAlignment(home string, now time.Time, db *readindex.DB) ([]intervention.Entry, bool) {
	return projectAlignment(home, now, db, true)
}

// No-ingest reads can show receipt projections without repairing the journal.
func projectAlignment(home string, now time.Time, db *readindex.DB, persist bool) ([]intervention.Entry, bool) {
	history, gap := readAlignment(now, db)
	if gap {
		return history, true
	}
	known := make(map[string]bool, len(history))
	for _, e := range history {
		known[e.ID] = true
	}
	floor := intervention.WindowStart(now, devconfig.RetentionWindow())
	for _, r := range listSessions(db) {
		state := r.state
		gapAt := state.Drift.ReceiptHistoryGapAt
		if gapAt.IsZero() && state.Drift.ReceiptsRetired {
			gapAt = state.UpdatedAt
		}
		gap = gap || (!gapAt.Before(floor) && !gapAt.After(now))
		project := func(receipt constraints.DriftReceipt) {
			// A question closed unanswered was never an intervention outcome.
			if receipt.Closed() || receipt.At.Before(floor) || receipt.At.After(now) {
				return
			}
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(r.scope().Key()+"\x00resolved\x00"+receipt.QuestionID)))
			if known[id] {
				return
			}
			e := intervention.Entry{ID: id, At: receipt.At, SessionID: state.SessionID, Provider: r.tool,
				SessionRef: r.token(),
				Cause:      constraints.CauseDrift, Outcome: intervention.Resolved, QuestionID: receipt.QuestionID,
				Policy: "block", Form: receipt.Form, ActionKey: receipt.ActionKey, GoalRevision: receipt.GoalRevision}
			if persist {
				if err := intervention.Append(home, e); err != nil {
					gap = true
				}
			}
			history = append(history, e)
			known[id] = true
		}
		for _, receipt := range state.Drift.Receipts {
			project(receipt)
		}
		for _, q := range state.Asks.Records {
			if q.Method == constraints.MethodAlignmentGoal && !q.AnsweredAt.IsZero() {
				revision, _ := strconv.Atoi(q.RuleRevisionUID)
				project(constraints.DriftReceipt{At: q.AnsweredAt, QuestionID: q.ID, GoalRevision: revision,
					Form: q.Answer, ActionKey: q.Fingerprint})
			}
		}
	}
	return history, gap
}

func alignmentSummary(home string, since, now, asOf time.Time, db *readindex.DB, persist bool) *alignmentView {
	return alignmentFrom(home, since, now, asOf, db, persist, func(since time.Time) ([]trace.Record, error) {
		recs, _, err := traceRecords(db, readindex.TraceScan{Since: since, Until: asOf, Headers: true}, goalCoveragePrefilter, nil)
		return recs, err
	})
}

// alignmentFrom is alignmentSummary on the goal records read returns, those at
// or after the time it is given.
func alignmentFrom(home string, since, now, asOf time.Time, db *readindex.DB, persist bool, read func(since time.Time) ([]trace.Record, error)) *alignmentView {
	floor := intervention.WindowStart(now, devconfig.RetentionWindow())
	if since.Before(floor) {
		since = floor
	}
	history, gap := projectAlignment(home, now, db, persist)
	recs, err := read(since)
	v := &alignmentView{Since: since.UTC(), HistoryGap: gap || err != nil, GoalCoverage: summarizeGoalCoverage(recs)}
	if len(history) == 0 && !v.HistoryGap && v.GoalCoverage == nil {
		return nil
	}
	slices.SortFunc(history, func(a, b intervention.Entry) int {
		if byTime := a.At.Compare(b.At); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.ID, b.ID)
	})
	legacyAssessments := legacyGoalAssessments(history, recs)
	var confirmedDrift int
	type question struct{ provider, session, id string }
	opened := map[question]time.Time{}
	const visible = 50
	for _, e := range history {
		key := question{e.Provider, e.SessionID, e.QuestionID}
		if e.Outcome == intervention.Blocked && e.QuestionID != "" && opened[key].IsZero() {
			opened[key] = e.At
		}
		if e.At.Before(since) || e.At.After(asOf) {
			continue
		}
		cause, confirmed := alignmentGoalCause(e, legacyAssessments)
		if confirmed {
			confirmedDrift++
		}
		event := alignmentEvent{ID: e.ID, At: e.At, SessionID: e.SessionID, Provider: e.Provider,
			Cause: cause, Outcome: e.Outcome, QuestionID: e.QuestionID, Policy: e.Policy,
			Form: e.Form, GoalRevision: e.GoalRevision}
		switch e.Outcome {
		case intervention.Blocked:
			v.Blocked++
		case intervention.Notify:
			v.Notified++
		case intervention.Resolved:
			v.Resolved++
		case intervention.Retry:
			v.Retried++
		}
		if start := opened[key]; (e.Outcome == intervention.Resolved || e.Outcome == intervention.Retry) && !start.IsZero() && !e.At.Before(start) {
			ms := e.At.Sub(start).Milliseconds()
			event.RecoveryMS = &ms
		}
		v.Entries = append(v.Entries, event)
	}
	if v.GoalCoverage != nil || confirmedDrift > 0 {
		v.ConfirmedDrift = &confirmedDrift
	}
	v.Entries = v.Entries[max(0, len(v.Entries)-visible):]
	slices.Reverse(v.Entries)
	return v
}
