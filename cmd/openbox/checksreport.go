package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/corpusfixture"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// `openbox checks report` measures the local checks from the developer's own
// answers: how often each check and rule fired, how often the developer let
// the action through or marked the question wrong, and which rules those
// answers call noisy. It reads the local store's copy of the trace and
// sends nothing anywhere.

const checksUsage = "usage: openbox checks report [--since 7d|48h|YYYY-MM-DD] [--json] [--export-corpus <file>] [--no-ingest]\n       openbox checks review [--json] [--no-ingest]\n       openbox checks wrong <occurrence-id> [--reason <text>] [--json]"

// The fixed flag rule: a rule or detector with at least checksFlagMinAnswers
// answers, checksFlagWrongPercent percent or more of them "wrong", is
// flagged. A count this small is still evidence because every answer is a
// developer's.
const (
	checksFlagMinAnswers   = 5
	checksFlagWrongPercent = 20
)

// What a flagged rule means, by the grade of the evidence it fired on.
var checksFlagMeaning = map[string]string{
	string(check.GradeProven):   "a fact the check relies on is wrong: fix the bug",
	string(check.GradeInferred): "a noisy note: tune or retire the detector",
	string(check.GradeUnknown):  "the check often cannot read the call: make it able to",
	"":                          "review the rule",
}

// checksRow is one check, rule and grade.
type checksRow struct {
	Check string `json:"check"`
	Rule  string `json:"rule"`
	// Grade is the evidence grade the rule fired on; "" when the check gives
	// none.
	Grade string `json:"grade,omitempty"`
	Fired int    `json:"fired"`
	// Answers is every recorded answer; Wrong, Allowed and Real split it by
	// the label it implies (false, unclear, real).
	Answers int `json:"answers"`
	Wrong   int `json:"wrong"`
	Allowed int `json:"allowed"`
	Real    int `json:"real"`
	// ChatWrong counts the "Action N: Wrong" labels typed in the agent's
	// chat. They are not answers: they count toward no flag, export or
	// mode until the developer confirms one with `openbox checks wrong`,
	// which then also counts it in Wrong.
	ChatWrong int    `json:"chat_wrong"`
	Flagged   bool   `json:"flagged"`
	Meaning   string `json:"meaning,omitempty"`
}

type checksFlagRule struct {
	MinAnswers   int `json:"min_answers"`
	WrongPercent int `json:"wrong_percent"`
}

type checksExport struct {
	File    string `json:"file"`
	Rows    int    `json:"rows"`
	Skipped int    `json:"skipped"`
}

type checksReport struct {
	Window          string               `json:"window"`
	Since           time.Time            `json:"since"`
	Flag            checksFlagRule       `json:"flag"`
	Rows            []checksRow          `json:"rows"`
	Export          *checksExport        `json:"export,omitempty"`
	Evidence        *checksEvidence      `json:"evidence,omitempty"`
	GoalCoverage    *goalCoverageView    `json:"goal_coverage,omitempty"`
	ScannerCoverage *scannerCoverageView `json:"scanner_coverage,omitempty"`
	// Activity is what the Catalyst checks did on the calls they checked,
	// over the days the trace still covers (checkActivityView).
	Activity *checkActivityView `json:"activity,omitempty"`
}

type checksEvidence struct {
	Version              int                 `json:"version"`
	EmittedEvents        int                 `json:"emitted_events"`
	EmittedOutcomes      int                 `json:"emitted_outcomes"`
	InternalObservations int                 `json:"internal_observations"`
	JoinedFeedback       int                 `json:"joined_feedback"`
	LegacyFeedback       int                 `json:"legacy_feedback"`
	UnmatchedFeedback    int                 `json:"unmatched_feedback"`
	Breakdown            []checksEvidenceRow `json:"breakdown"`
}

type checksEvidenceRow struct {
	Check        string `json:"check"`
	Rule         string `json:"rule"`
	Grade        string `json:"grade,omitempty"`
	Action       string `json:"action,omitempty"`
	Coverage     string `json:"coverage,omitempty"`
	Stage        string `json:"stage"`
	BuildVersion string `json:"build_version,omitempty"`
	RuleVersion  string `json:"rule_version,omitempty"`
	Count        int    `json:"count"`
	Wrong        int    `json:"wrong"`
	Real         int    `json:"real"`
	Unclear      int    `json:"unclear"`
}

// checksMain is `openbox checks <verb>`.
func checksMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	if len(args) > 0 && args[0] == "review" {
		return checksReviewMain(args[1:], stdout, stderr, now)
	}
	if len(args) > 0 && args[0] == "wrong" {
		return checksWrongMain(args[1:], stdout, stderr, now)
	}
	if len(args) == 0 || args[0] != "report" {
		fmt.Fprintln(stderr, checksUsage)
		return exitUsage
	}
	return checksReportMain(args[1:], stdout, stderr, now)
}

func checksReportMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("openbox checks report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sinceFlag := fs.String("since", "7d", "how far back to look: days (7d), a duration (48h) or a date (YYYY-MM-DD)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	exportPath := fs.String("export-corpus", "", "write the answered calls as sanitised corpus rows to this new file, for review")
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, checksUsage)
		return exitUsage
	}
	since, label, err := parseChecksSince(*sinceFlag, now)
	if err != nil {
		fmt.Fprintln(stderr, "checks report:", err)
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "checks report:", err)
		return exitError
	}
	db, indexState, err := openIndex(home, now, readMode())
	if err != nil {
		fmt.Fprintln(stderr, "checks report:", err)
		return exitError
	}
	defer db.Close()
	recs, _, err := traceRecords(db, readindex.TraceScan{Since: since, Until: now}, checksPrefilter, nil)
	if err != nil {
		fmt.Fprintln(stderr, "checks report:", err)
		return exitError
	}
	rep := buildChecksReport(recs, since, label)
	rep.Activity = summarizeCheckActivity(recs, since, now, devconfig.RetentionDays())
	if *exportPath != "" {
		ex, err := exportCheckLabels(*exportPath, recs)
		if err != nil {
			fmt.Fprintln(stderr, "checks report:", err)
			return exitError
		}
		rep.Export = &ex
	}
	if *asJSON {
		if err := indexedDocument(stdout, rep, indexState); err != nil {
			fmt.Fprintln(stderr, "checks report:", err)
			return exitError
		}
		return exitOK
	}
	printChecksReport(stdout, rep)
	return exitOK
}

// parseChecksSince reads --since: a day count or duration (as review reads
// it) back from now, or a UTC date.
func parseChecksSince(s string, now time.Time) (time.Time, string, error) {
	if day, err := time.Parse(time.DateOnly, s); err == nil {
		if day.After(now) {
			return time.Time{}, "", fmt.Errorf("--since %q is in the future", s)
		}
		if now.Sub(day) > reviewMaxWindow {
			return time.Time{}, "", fmt.Errorf("--since %q: the window must be within 365 days", s)
		}
		return day, "since " + s, nil
	}
	d, label, err := parseReviewWindow(s)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("--since %q: use days (7d), a duration (48h) or a date (YYYY-MM-DD)", s)
	}
	return now.Add(-d), label, nil
}

// checksPrefilter keeps the trace rows the report reads: answers, safety
// findings, the local gate's drift and judged verdicts, and the Catalyst
// records the activity figures read (activityPrefilter).
func checksPrefilter(line []byte) bool {
	return activityPrefilter(line) ||
		bytes.Contains(line, []byte(`"`+trace.StageCheckLabel+`"`)) ||
		bytes.Contains(line, []byte(`"`+constraints.StageCheckOccurrence+`"`)) ||
		bytes.Contains(line, []byte(`"safety.finding"`)) ||
		bytes.Contains(line, []byte(`"drift_judged"`))
}

// buildChecksReport counts recs into rows keyed check, rule and grade.
func buildChecksReport(recs []trace.Record, since time.Time, window string) checksReport {
	rows := map[[3]string]*checksRow{}
	row := func(chk, rule, grade string) *checksRow {
		k := [3]string{chk, rule, grade}
		r, ok := rows[k]
		if !ok {
			r = &checksRow{Check: chk, Rule: rule, Grade: grade}
			rows[k] = r
		}
		return r
	}
	for _, rec := range recs {
		if l, ok := constraints.ChatWrongLabelOf(rec); ok {
			row(l.Check, l.Rule, l.Grade).ChatWrong++
			continue
		}
		if l, ok := constraints.CheckLabelOf(rec); ok {
			r := row(l.Check, l.Rule, l.Grade)
			r.Answers++
			switch l.Label {
			case constraints.LabelFalse:
				r.Wrong++
			case constraints.LabelReal:
				r.Real++
			default:
				r.Allowed++
			}
			continue
		}
		countFired(rec, row)
	}
	rep := checksReport{Window: window, Since: since.UTC(),
		Flag: checksFlagRule{MinAnswers: checksFlagMinAnswers, WrongPercent: checksFlagWrongPercent}, Rows: []checksRow{}}
	rep.Evidence = buildChecksEvidence(recs)
	rep.GoalCoverage = summarizeGoalCoverage(recs)
	rep.ScannerCoverage = summarizeScannerCoverage(recs)
	for _, r := range rows {
		if r.Answers >= checksFlagMinAnswers && r.Wrong*100 >= checksFlagWrongPercent*r.Answers {
			r.Flagged, r.Meaning = true, checksFlagMeaning[r.Grade]
		}
		rep.Rows = append(rep.Rows, *r)
	}
	sort.Slice(rep.Rows, func(i, j int) bool {
		a, b := rep.Rows[i], rep.Rows[j]
		if a.Check != b.Check {
			return a.Check < b.Check
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Grade < b.Grade
	})
	return rep
}

func buildChecksEvidence(recs []trace.Record) *checksEvidence {
	type key struct{ provider, session, id, check, rule string }
	occurrences := map[key]constraints.CheckOccurrence{}
	feedback := map[key]string{}
	evidence := checksEvidence{Version: 2, Breakdown: []checksEvidenceRow{}}
	for _, rec := range recs {
		if o, ok := constraints.CheckOccurrenceOf(rec); ok && !scannerSettlement(o) {
			k := key{o.Provider, o.SessionID, o.ID, o.Check, o.Rule}
			previous, exists := occurrences[k]
			if !exists || (previous.Action == "" && o.Action != "") {
				occurrences[k] = o
			}
		}
		if l, ok := constraints.CheckLabelOf(rec); ok {
			if l.OccurrenceID == "" {
				evidence.LegacyFeedback++
				continue
			}
			feedback[key{l.Provider, l.SessionID, l.OccurrenceID, l.Check, l.Rule}] = l.Label
		}
	}
	if len(occurrences) == 0 && len(feedback) == 0 && evidence.LegacyFeedback == 0 {
		return nil
	}
	rows := map[[8]string]*checksEvidenceRow{}
	emitted := map[[3]string]struct{}{}
	for k, o := range occurrences {
		dimensions := [8]string{o.Check, o.Rule, o.Grade, o.Action, o.Coverage, o.Stage, o.BuildVersion, o.RuleVersion}
		row := rows[dimensions]
		if row == nil {
			row = &checksEvidenceRow{Check: o.Check, Rule: o.Rule, Grade: o.Grade, Action: o.Action, Coverage: o.Coverage,
				Stage: o.Stage, BuildVersion: o.BuildVersion, RuleVersion: o.RuleVersion}
			rows[dimensions] = row
		}
		row.Count++
		if o.Action == "" {
			evidence.InternalObservations++
			continue
		}
		evidence.EmittedOutcomes++
		emitted[[3]string{o.Provider, o.SessionID, o.ID}] = struct{}{}
		if label, ok := feedback[k]; ok {
			evidence.JoinedFeedback++
			switch label {
			case constraints.LabelFalse:
				row.Wrong++
			case constraints.LabelReal:
				row.Real++
			case constraints.LabelUnclear:
				row.Unclear++
			}
			delete(feedback, k)
		}
	}
	evidence.UnmatchedFeedback = len(feedback)
	evidence.EmittedEvents = len(emitted)
	for _, row := range rows {
		evidence.Breakdown = append(evidence.Breakdown, *row)
	}
	sort.Slice(evidence.Breakdown, func(i, j int) bool {
		a, b := evidence.Breakdown[i], evidence.Breakdown[j]
		ak := [8]string{a.Check, a.Rule, a.Grade, a.Action, a.Coverage, a.Stage, a.BuildVersion, a.RuleVersion}
		bk := [8]string{b.Check, b.Rule, b.Grade, b.Action, b.Coverage, b.Stage, b.BuildVersion, b.RuleVersion}
		for k := range ak {
			if ak[k] != bk[k] {
				return ak[k] < bk[k]
			}
		}
		return false
	})
	return &evidence
}

// countFired counts what a check did on one call, from the records the safety
// gate (safety.finding) and the local gate (gate.verdict, kind drift_judged)
// already write. A safety rule fired when it blocked or asked; a drift
// signal when the gate reminded, asked or noted it; the judged check when it
// found a match or could not run.
func countFired(rec trace.Record, row func(chk, rule, grade string) *checksRow) {
	str := func(k string) string {
		s, _ := rec.Detail[k].(string)
		return s
	}
	switch {
	case rec.Stage == "safety.finding":
		if act := str("action"); act == string(check.ActBlock) || act == string(check.ActAsk) {
			if rule := str("rule_id"); rule != "" {
				row(constraints.LabelCheckSafety, rule, str("grade")).Fired++
			}
		}
	case rec.Stage == trace.StageGateVerdict && str("kind") == "drift_judged":
		if rec.Outcome != "local_pass" {
			signals, _ := rec.Detail["drift_signals"].([]any)
			for _, sg := range signals {
				if kind, _ := sg.(string); kind != "" {
					row(constraints.LabelCheckDrift, kind, string(check.GradeProven)).Fired++
				}
			}
			if unavailable, _ := rec.Detail["drift_unavailable"].(bool); unavailable {
				row(constraints.LabelCheckDrift, constraints.SignalUnavailable, string(check.GradeUnknown)).Fired++
			}
		}
		if judged, ok := rec.Detail["judged"].(map[string]any); ok {
			switch result, _ := judged["result"].(string); result {
			case constraints.ResultViolation:
				row(constraints.LabelCheckJudged, constraints.ReuseUID, "").Fired++
			case constraints.ResultUnavailable:
				row(constraints.LabelCheckJudged, constraints.ReuseUID, string(check.GradeUnknown)).Fired++
			}
		}
	}
}

func printChecksReport(w io.Writer, rep checksReport) {
	fmt.Fprintf(w, "Check answers, %s (since %s)\n", rep.Window, rep.Since.Format(time.DateOnly))
	if len(rep.Rows) == 0 && rep.Evidence == nil && rep.GoalCoverage == nil && rep.ScannerCoverage == nil && rep.Activity == nil {
		fmt.Fprintln(w, "\nNo check fired and nothing was answered in this window.")
	} else if len(rep.Rows) > 0 {
		fmt.Fprintln(w)
		var table bytes.Buffer
		tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "CHECK\tRULE\tGRADE\tFIRED\tANSWERS\tWRONG\tALLOWED\tREAL\tCHAT WRONG\tFLAG")
		for _, r := range rep.Rows {
			grade, flagged := r.Grade, ""
			if grade == "" {
				grade = "-"
			}
			if r.Flagged {
				flagged = "flagged: " + r.Meaning
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Check, r.Rule, grade, r.Fired, r.Answers, r.Wrong, r.Allowed, r.Real, r.ChatWrong, flagged)
		}
		_ = tw.Flush()
		// An unflagged row's empty last column pads with trailing spaces.
		for _, line := range strings.Split(strings.TrimSuffix(table.String(), "\n"), "\n") {
			fmt.Fprintln(w, strings.TrimRight(line, " "))
		}
	}
	if e := rep.Evidence; e != nil {
		fmt.Fprintf(w, "\nRecorded %d emitted events with %d rule outcomes, and %d internal observations. Feedback: %d matched, %d legacy, %d unmatched.\n",
			e.EmittedEvents, e.EmittedOutcomes, e.InternalObservations, e.JoinedFeedback, e.LegacyFeedback, e.UnmatchedFeedback)
	}
	printGoalCoverage(w, rep.GoalCoverage)
	printScannerCoverage(w, rep.ScannerCoverage)
	fmt.Fprintf(w, "\nA rule is flagged at %d or more answers with %d%% or more of them marked wrong.\n", rep.Flag.MinAnswers, rep.Flag.WrongPercent)
	fmt.Fprintln(w, "Adding a name to a list fixes neither a proven nor an inferred flag.")
	if slices.ContainsFunc(rep.Rows, func(r checksRow) bool { return r.ChatWrong > 0 }) {
		fmt.Fprintln(w, "CHAT WRONG counts holds called wrong in the agent's chat; they count toward nothing. `openbox review` lists them to confirm.")
	}
	printCheckActivity(w, rep.Activity)
	if rep.Export != nil {
		fmt.Fprintf(w, "\nWrote %s to %s for review (%d skipped by the sanitiser). Nothing was added to any corpus.\n",
			plural(rep.Export.Rows, "row"), rep.Export.File, rep.Export.Skipped)
	}
}

// labelCorpusRow is one answered call in the evidence corpus's row format
// (internal/checkcorpus Row; these are its JSON names). The input is the
// label's content-free shape, so the row is not replayable until the
// reviewer completes it: Replay says so.
type labelCorpusRow struct {
	ID        string          `json:"id"`
	Check     string          `json:"check"`
	Rule      string          `json:"rule,omitempty"`
	Fired     bool            `json:"fired"`
	Label     string          `json:"label"`
	LabelNote string          `json:"label_note,omitempty"`
	Source    string          `json:"source"`
	Date      string          `json:"date"`
	Provider  string          `json:"provider"`
	Tool      string          `json:"tool"`
	Input     json.RawMessage `json:"input,omitempty"`
	Replay    string          `json:"replay,omitempty"`
	Action    string          `json:"action,omitempty"`
	Grade     string          `json:"grade,omitempty"`
}

// labelReplayNeedsInput is a row's Replay while it holds only a shape.
const labelReplayNeedsInput = "needs_input"

// What each check did when it asked the question an answer replies to.
var labelAction = map[string]string{
	constraints.LabelCheckDrift:  "ask",
	constraints.LabelCheckJudged: "ask",
	constraints.LabelCheckSafety: "block",
	// An authored constraint's local denial asks the developer to ack it.
	constraints.LabelCheckConstraint: "ask",
}

// exportCheckLabels writes each answer in recs as a sanitised corpus row to
// a new file (an existing one is never overwritten: it may be the corpus
// itself). A row the fixture scan or the secret detector objects to is
// skipped and counted.
func exportCheckLabels(path string, recs []trace.Record) (checksExport, error) {
	ex := checksExport{File: path}
	var out bytes.Buffer
	// An answer to an interruption takes that interruption's real action and
	// tool; one with no occurrence on record keeps its check's usual action.
	issued := map[string]constraints.CheckOccurrence{}
	for _, rec := range recs {
		if o, ok := constraints.CheckOccurrenceOf(rec); ok && o.Action != "" {
			issued[o.ID] = o
		}
		// A chat label stands for its Catalyst question, which a confirmed
		// wrong mark (`openbox checks wrong`) answers.
		if l, ok := constraints.ChatWrongLabelOf(rec); ok {
			if _, known := issued[l.OccurrenceID]; !known {
				issued[l.OccurrenceID] = chatLabelOccurrence(l)
			}
		}
	}
	for _, rec := range recs {
		l, ok := constraints.CheckLabelOf(rec)
		if !ok {
			continue
		}
		line, ok := labelRowLine(rec, l, issued[l.OccurrenceID])
		if !ok {
			ex.Skipped++
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
		ex.Rows++
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return ex, fmt.Errorf("--export-corpus %s already exists; name a new file", path)
		}
		return ex, fmt.Errorf("--export-corpus: %w", err)
	}
	if _, err := f.Write(out.Bytes()); err != nil {
		_ = f.Close()
		return ex, fmt.Errorf("--export-corpus: write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return ex, fmt.Errorf("--export-corpus: close %s: %w", path, err)
	}
	return ex, nil
}

// chatLabelOccurrence is the interruption a chat label stands for: the
// Catalyst question that held the action and asked the developer.
func chatLabelOccurrence(l constraints.CheckLabel) constraints.CheckOccurrence {
	return constraints.CheckOccurrence{Provider: l.Provider, SessionID: l.SessionID, ID: l.OccurrenceID, Check: l.Check, Rule: l.Rule,
		Tool: l.Tool, Grade: l.Grade, Action: "ask"}
}

// labelRowLine is one answer as a compact, sanitised corpus line, or false
// when the sanitised line still fails the committed-fixture scan or carries
// a secret.
func labelRowLine(rec trace.Record, l constraints.CheckLabel, issued constraints.CheckOccurrence) ([]byte, bool) {
	sum := sha256.Sum256([]byte(rec.TS.UTC().Format(time.RFC3339Nano) + "\x00" + rec.SessionID + "\x00" + l.Check + "\x00" + l.Rule + "\x00" + l.Answer))
	row := labelCorpusRow{ID: "lb-" + hex.EncodeToString(sum[:])[:12], Check: l.Check, Rule: l.Rule, Fired: true,
		Label: l.Label, LabelNote: "developer answered " + l.Answer, Source: "answer", Date: rec.TS.UTC().Format(time.DateOnly),
		Provider: l.Provider, Tool: cmp.Or(l.Tool, issued.Tool), Replay: labelReplayNeedsInput, Action: cmp.Or(issued.Action, labelAction[l.Check]), Grade: l.Grade}
	if l.Shape.Path != "" {
		in, err := json.Marshal(map[string]string{"file_path": l.Shape.Path})
		if err != nil {
			return nil, false
		}
		row.Input = in
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return nil, false
	}
	clean, err := corpusfixture.Sanitize(raw)
	if err != nil {
		return nil, false
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, clean); err != nil {
		return nil, false
	}
	if len(corpusfixture.Scan(compact.Bytes())) > 0 || len(secrets.Detect(compact.String())) > 0 {
		return nil, false
	}
	return compact.Bytes(), true
}
