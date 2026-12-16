package main

import (
	"bytes"
	"cmp"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// qualityView is the weekly quality card: what OpenBox stopped, asked and
// noted in the window, what the developer marked wrong, what was restored,
// and which checks the developer's own answers moved. Every count comes from
// the local trace, and each has the rows behind it in Items, newest first.
type qualityView struct {
	Since time.Time `json:"since"`
	// CallsChecked is the tool calls the checks ran on: one PreToolUse hook
	// run each.
	CallsChecked int `json:"calls_checked"`
	Stopped      int `json:"stopped"`
	Asked        int `json:"asked"`
	Noted        int `json:"noted"`
	MarkedWrong  int `json:"marked_wrong"`
	Restored     int `json:"restored"`
	Promoted     int `json:"promoted"`
	Demoted      int `json:"demoted"`
	// Activity splits the calls checked by check group and carries the
	// undecided and repeated-hold hints, over the days the trace still
	// covers (checkActivityView). It feeds no flag.
	Activity *checkActivityView `json:"activity,omitempty"`
	// Items are the rows behind the counts, newest first, at most
	// maxQualityItems of them.
	Items []qualityItem `json:"items"`
}

// Kinds of quality item.
const (
	qualityStopped  = "stopped"
	qualityAsked    = "asked"
	qualityNoted    = "noted"
	qualityWrong    = "marked_wrong"
	qualityRestored = "restored"
	qualityPromoted = "promoted"
	qualityDemoted  = "demoted"
)

const maxQualityItems = 60

// qualityItem is one row behind a count. SessionRef opens the session's
// timeline when the record carried one.
type qualityItem struct {
	Kind         string    `json:"kind"`
	At           time.Time `json:"at"`
	SessionRef   string    `json:"session_ref,omitempty"`
	Check        string    `json:"check,omitempty"`
	Rule         string    `json:"rule,omitempty"`
	OccurrenceID string    `json:"occurrence_id,omitempty"`
	// Text is what happened to a restore or a mode change, in a sentence.
	Text string `json:"text,omitempty"`
}

func qualityPrefilter(line []byte) bool {
	if activityPrefilter(line) {
		return true
	}
	for _, stage := range []string{constraints.StageCheckOccurrence, trace.StageCheckLabel, trace.StageCheckMode, trace.StageSnapshotRestore} {
		if bytes.Contains(line, []byte(`"`+stage+`"`)) {
			return true
		}
	}
	return bytes.Contains(line, []byte(`"`+trace.StageHookIn+`"`)) && bytes.Contains(line, []byte(`"PreToolUse"`))
}

// qualitySummary reads the window's records into the card. It returns nil
// when the trace cannot be read.
func qualitySummary(db *readindex.DB, since, asOf time.Time) *qualityView {
	recs, _, err := traceRecords(db, readindex.TraceScan{Since: since, Until: asOf, Headers: true}, qualityPrefilter, nil)
	if err != nil {
		return nil
	}
	v := buildQuality(recs, since)
	v.Activity = summarizeCheckActivity(recs, since, asOf, devconfig.RetentionDays())
	if v.CallsChecked == 0 && len(v.Items) == 0 && v.Activity == nil {
		return nil
	}
	return v
}

// buildQuality counts recs. An interruption counts once however often its
// occurrence was traced (a retry keeps its id).
func buildQuality(recs []trace.Record, since time.Time) *qualityView {
	v := &qualityView{Since: since.UTC(), Items: []qualityItem{}}
	seenOccurrence, seenWrong := map[string]bool{}, map[string]bool{}
	ref := func(rec trace.Record, fallback ...string) string {
		for _, s := range append([]string{rec.SessionRef}, fallback...) {
			if s != "" {
				return s
			}
		}
		return ""
	}
	for _, rec := range recs {
		switch {
		case rec.Stage == trace.StageHookIn && rec.EventType == "PreToolUse" && rec.Outcome == "ok":
			v.CallsChecked++
		case rec.Stage == constraints.StageCheckOccurrence:
			o, ok := constraints.CheckOccurrenceOf(rec)
			if !ok || o.Action == "" || seenOccurrence[o.ID] {
				continue
			}
			seenOccurrence[o.ID] = true
			kind := ""
			switch o.Action {
			case "block":
				kind, v.Stopped = qualityStopped, v.Stopped+1
			case "ask":
				kind, v.Asked = qualityAsked, v.Asked+1
			case "note":
				kind, v.Noted = qualityNoted, v.Noted+1
			}
			if kind != "" {
				v.Items = append(v.Items, qualityItem{Kind: kind, At: rec.TS, SessionRef: ref(rec, o.SessionRef, o.SessionID), Check: o.Check, Rule: o.Rule, OccurrenceID: o.ID})
			}
		case rec.Stage == trace.StageCheckLabel:
			l, ok := constraints.CheckLabelOf(rec)
			if !ok || l.Label != constraints.LabelFalse {
				continue
			}
			if key := l.OccurrenceID; key != "" {
				if seenWrong[key] {
					continue
				}
				seenWrong[key] = true
			}
			v.MarkedWrong++
			v.Items = append(v.Items, qualityItem{Kind: qualityWrong, At: rec.TS, SessionRef: ref(rec, l.SessionID), Check: l.Check, Rule: l.Rule, OccurrenceID: l.OccurrenceID})
		case rec.Stage == trace.StageSnapshotRestore && (rec.Outcome == "ok" || rec.Outcome == "partial"):
			v.Restored++
			v.Items = append(v.Items, qualityItem{Kind: qualityRestored, At: rec.TS, SessionRef: ref(rec, rec.SessionID), Text: "restored a saved work tree"})
		case rec.Stage == trace.StageCheckMode:
			check, _ := rec.Detail["check"].(string)
			kind := qualityDemoted
			if rec.Outcome == earned.Promotion {
				kind, v.Promoted = qualityPromoted, v.Promoted+1
			} else {
				v.Demoted++
			}
			v.Items = append(v.Items, qualityItem{Kind: kind, At: rec.TS, Check: check, Text: rec.Summary})
		}
	}
	slices.SortStableFunc(v.Items, func(a, b qualityItem) int { return cmp.Compare(b.At.UnixNano(), a.At.UnixNano()) })
	if len(v.Items) > maxQualityItems {
		v.Items = v.Items[:maxQualityItems]
	}
	return v
}
