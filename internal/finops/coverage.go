package finops

import (
	"encoding/json"
	"time"
)

// coverageUnit is the part of a stored unit (a ReceiptUnit) coverage counts.
// Decoding only it skips building the rest of every unit in the range.
type coverageUnit struct {
	SessionRef string `json:"session_ref"`
	Overlap    string `json:"overlap"`
	Accounting string `json:"accounting"`
	Tokens     struct {
		Total *int64 `json:"total"`
	} `json:"tokens"`
	Issues           []string `json:"issues"`
	Purpose          string   `json:"purpose"`
	MeasurementState string   `json:"measurement_state"`
}

func (v *view) coverage(q Query) (Coverage, error) {
	out := Coverage{Reasons: map[string]int{}}
	where, args, err := v.where(q)
	if err != nil {
		return out, err
	}
	// Coverage describes raw detail; an aggregate carries no per-unit evidence.
	rows, err := v.db.Query("SELECT data FROM finops_units"+where+" AND aggregated=0", args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var u coverageUnit
		if err = rows.Scan(&raw); err != nil {
			return out, err
		}
		if err = json.Unmarshal(raw, &u); err != nil {
			return out, err
		}
		if u.SessionRef == "" {
			out.Unlinked++
		}
		if u.Overlap == "collection_gap" {
			out.SourceGaps++
		}
		if u.Overlap == "usage_unreported" || u.Accounting == "additive" && u.Tokens.Total == nil {
			out.Unreported++
		}
		seen := map[string]bool{}
		for _, reason := range u.Issues {
			if !seen[reason] {
				out.Reasons[reason]++
				seen[reason] = true
			}
		}
		if u.Purpose == "openbox_analysis" {
			if u.MeasurementState == "partial" {
				out.IncompleteAttempts++
			}
			for _, reason := range u.Issues {
				if oneOf(reason, "timeout", "model_not_ready", "rate_limited", "invalid_output", "cancelled", "provider_error") {
					out.FailedAttempts++
					break
				}
			}
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	// Jobs can fail before any invocation measurement exists. Keep their status
	// separate from attempt usage and preserve the query snapshot's clock.
	if q.WorkItemID == "" && q.Model == "" && q.Activity == "" && q.WorkType == "" && q.Purpose != "coding" {
		for _, j := range v.meta.Head.Control.JobIndex {
			if j.Epoch != v.meta.Head.Control.Epoch || q.SessionRef != "" && j.SessionRef != q.SessionRef || q.SessionID != "" && j.SessionID != q.SessionID || q.Project != "" && j.Project != q.Project || q.Provider != "" && j.Provider != q.Provider || q.Start != nil && j.CreatedAt.Before(*q.Start) || q.End != nil && !j.CreatedAt.Before(*q.End) {
				continue
			}
			switch j.State {
			case "pending":
				out.AnalysisPending++
			case "running":
				if j.ClaimedAt == nil || v.meta.AsOf.Sub(*j.ClaimedAt) >= 15*time.Second {
					out.AnalysisInterrupted++
				} else {
					out.AnalysisPending++
				}
			case "failed":
				out.AnalysisFailed++
				if j.Attempts < 2 {
					out.AnalysisRetryPending++
				}
			case "stale":
				out.AnalysisInterrupted++
			case "completed":
				out.AnalysisCompleted++
			case "abstained":
				out.AnalysisAbstained++
			}
			if j.LastError != "" {
				out.Reasons[j.LastError]++
			}
		}
	}
	return out, nil
}
