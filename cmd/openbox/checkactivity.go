package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// What the Catalyst pre-action pass did on the calls it checked, read from
// the retained trace: its constraints.per_call record lists every check it
// evaluated (considered[], with the check's verdict in checks[] at the same
// index). In organization mode the organization gate writes a second
// constraints.per_call record for the same call (outcome "org"), with a row
// per organization- and group-scope rule that applied; the two records of
// one call share its hook invocation and are counted as one call. Nothing
// here is stored anywhere else, so every figure covers at most the days the
// trace is kept, and says which days those are.
//
// Two figures are hints, never verdicts: how often a rule could not decide,
// and whether it held the same action again in one session. They count
// toward no answer, flag, promotion or demotion.

// The undecided hint: a rule or check with at least checksFlagMinAnswers
// evaluations, checksUndecidedPercent percent or more of them undecided, is
// marked. The volume guard is the noisy flag's.
const checksUndecidedPercent = 20

// Check groups, as the report names them.
const (
	activityAll       = "all"
	activityRules     = "rules"
	activityGoal      = "goal"
	activitySecurity  = "security"
	activityOrgPolicy = "org_policy"
)

var activityGroupOrder = []string{activityAll, activityRules, activityGoal, activitySecurity, activityOrgPolicy}

// activityGroupOf maps a considered row's source to its check group, "" for
// a source the report does not count. Organization policy is the rules the
// organization pushes to this machine (organization and group scope): the
// same shape as repository and personal rules, which the developer cannot
// edit or remove. The organization's threat-rule block list is part of the
// security check and counts there.
func activityGroupOf(source string) string {
	switch source {
	case constraints.SourceSession, constraints.SourceRepo, constraints.SourcePersonal:
		return activityRules
	case "goal":
		return activityGoal
	case "security":
		return activitySecurity
	case constraints.SourceOrg, constraints.SourceGroup:
		return activityOrgPolicy
	}
	return ""
}

// undecidedAnswers counts scored checks only. A timeout or old record with
// no score remains in the overall undecided count.
type undecidedAnswers struct {
	Group        string `json:"group"`
	ToolKind     string `json:"tool_kind"`
	Insufficient int    `json:"insufficient"`
	CompliantMid int    `json:"compliant_mid"`
	CompliantLow int    `json:"compliant_low"`
	ViolatingMid int    `json:"violating_mid"`
	ViolatingLow int    `json:"violating_low"`
}

func (s *undecidedAnswers) count(answer, band string) bool {
	switch {
	case answer == "insufficient" && (band == "high" || band == "mid" || band == "low"):
		s.Insufficient++
	case answer == "compliant" && band == "mid":
		s.CompliantMid++
	case answer == "compliant" && band == "low":
		s.CompliantLow++
	case answer == "violating" && band == "mid":
		s.ViolatingMid++
	case answer == "violating" && band == "low":
		s.ViolatingLow++
	default:
		return false
	}
	return true
}

type checkActivityView struct {
	UndecidedAnswers []undecidedAnswers   `json:"undecided_answers,omitempty"`
	Gaps             map[string]int       `json:"gaps,omitempty"`
	Window           checkActivityWindow  `json:"window"`
	Flag             checkActivityFlag    `json:"flag"`
	Groups           []checkActivityGroup `json:"groups"`
	// Rules are the rules and checks with a hint: an undecided evaluation or
	// a repeated hold.
	Rules []checkActivityRule `json:"rules"`
}

// checkActivityWindow is the stretch the figures actually cover: from the
// later of the requested start and the oldest retained day. Short is set
// when the request reached further back than the trace is kept; the days
// before From are not counted, as zero or otherwise.
type checkActivityWindow struct {
	From          time.Time `json:"from"`
	Days          int       `json:"days"`
	RequestedDays int       `json:"requested_days"`
	RetainedDays  int       `json:"retained_days"`
	Short         bool      `json:"short"`
}

type checkActivityFlag struct {
	MinEvaluated     int `json:"min_evaluated"`
	UndecidedPercent int `json:"undecided_percent"`
}

// checkActivityGroup is one check group's calls: those it checked, and
// whether it held or denied the call, told the agent of a finding (noted),
// or said nothing. The pass note every allowed call carries is not a
// finding. "all" is the whole call: held when any check held it.
type checkActivityGroup struct {
	Group       string `json:"group"`
	Checked     int    `json:"checked"`
	NothingSaid int    `json:"nothing_said"`
	Noted       int    `json:"noted"`
	Held        int    `json:"held"`
}

// checkActivityRule is one rule or check: how often it was evaluated, how
// often it could not decide and what the call did then, and how many of its
// holds held an action it had already held in the same session.
type checkActivityRule struct {
	Check            string `json:"check"`
	Rule             string `json:"rule"`
	Evaluated        int    `json:"evaluated"`
	Undecided        int    `json:"undecided"`
	UndecidedPassed  int    `json:"undecided_passed"`
	UndecidedAsked   int    `json:"undecided_asked"`
	UndecidedBlocked int    `json:"undecided_blocked"`
	OftenUndecided   bool   `json:"often_undecided"`
	Repeated         int    `json:"repeated"`
}

// activityPrefilter keeps the trace rows the figures read: the Catalyst and
// organization-gate per-call records, the findings a hold asked about, the
// developer's declines and the releases that let a held retry through.
func activityPrefilter(line []byte) bool {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	return has(`"`+trace.StageNoticeGap+`"`) ||
		has(`"`+trace.StagePerCall+`"`) && (has(`"catalyst"`) || has(`"outcome":"`+hookflow.OrgPerCallOutcome+`"`)) ||
		has(`"`+trace.StageDecisionFinding+`"`) && has(`"decision_required"`) ||
		has(`"`+trace.StageDecisionResponse+`"`) && has(`"developer_declined"`) ||
		has(`"`+trace.StageDecisionRetry+`"`) && has(`"authorized"`)
}

// catalystRow is one evaluated check of a Catalyst call.
type catalystRow struct {
	source, rule, method, result string
	kind, answer, band           string
	held, undecided              bool
	// revision and checkRevision are the rule and compiled check evaluated;
	// probation marks a rule in probation, and wouldStop a call it would
	// have held or denied if enforced (Considered).
	revision, checkRevision string
	probation, wouldStop    bool
}

func (r catalystRow) applied() bool { return r.method != "scope" && r.method != "class" }

// catalystCall is one Catalyst per-call record, or (org set) the
// organization gate's per-call record of the same shape.
type catalystCall struct {
	session, invocation, digest string
	provider, sessionID, tool   string
	at                          time.Time
	held, org                   bool
	rows                        []catalystRow
}

// catalystCallOf decodes a Catalyst per-call record; ok is false for any
// other record or one that cannot be read.
func catalystCallOf(rec trace.Record) (catalystCall, bool) {
	if rec.Outcome != "catalyst" {
		return catalystCall{}, false
	}
	return perCallRecordOf(rec)
}

// checkedCallOf decodes either per-call record the activity figures count:
// the Catalyst pass's or the organization gate's.
func checkedCallOf(rec trace.Record) (catalystCall, bool) {
	if rec.Outcome != "catalyst" && rec.Outcome != hookflow.OrgPerCallOutcome {
		return catalystCall{}, false
	}
	return perCallRecordOf(rec)
}

// perCallRecordOf decodes a per-call record of either outcome. An
// organization row has no checks[] entry: a rule that could not check the
// call carries grade "unknown" instead, and it held when its result breaks.
func perCallRecordOf(rec trace.Record) (catalystCall, bool) {
	if rec.Stage != trace.StagePerCall {
		return catalystCall{}, false
	}
	org := rec.Outcome == hookflow.OrgPerCallOutcome
	raw, err := json.Marshal(rec.Detail)
	if err != nil {
		return catalystCall{}, false
	}
	var d struct {
		Verdict string `json:"verdict"`
		Tool    string `json:"tool"`
		Digest  string `json:"action_digest"`
		Checks  []struct {
			Group    string `json:"group"`
			Method   string `json:"method"`
			Verdict  string `json:"verdict"`
			Fallback bool   `json:"fallback"`
			Skipped  bool   `json:"skipped"`
		} `json:"checks"`
		Considered []struct {
			RuleUID string `json:"rule_uid"`
			Source  string `json:"source"`
			Method  string `json:"method"`
			Result  string `json:"result"`
			Kind    string `json:"kind"`
			Answer  string `json:"answer"`
			Band    string `json:"band"`
			Quiet   bool   `json:"quiet"`
			Grade   string `json:"grade"`
			// Rules in probation (hookflow.Considered).
			Revision      string `json:"revision_uid"`
			CheckRevision string `json:"check_revision_uid"`
			Probation     bool   `json:"probation"`
			WouldStop     bool   `json:"would_stop"`
		} `json:"considered"`
	}
	if json.Unmarshal(raw, &d) != nil || (d.Verdict != "ALLOW" && d.Verdict != "DENY") {
		return catalystCall{}, false
	}
	call := catalystCall{session: activitySession(rec), invocation: rec.HookInvocationID, digest: d.Digest, held: d.Verdict == "DENY",
		provider: rec.Provider, sessionID: rec.SessionID, tool: d.Tool, at: rec.TS, org: org}
	for i, c := range d.Considered {
		row := catalystRow{source: c.Source, rule: cmp.Or(c.RuleUID, c.Method), method: c.Method, result: c.Result, answer: c.Answer, band: c.Band, kind: timeline.RowKind(c.Result, c.Quiet, c.Probation, c.Kind),
			held: c.Result == "breaks", revision: c.Revision, checkRevision: c.CheckRevision, probation: c.Probation, wouldStop: c.WouldStop}
		if org {
			row.undecided = c.Grade == string(check.GradeUnknown)
		} else if i < len(d.Checks) && d.Checks[i].Group == c.Source && d.Checks[i].Method == c.Method {
			// considered[i] and checks[i] describe the same check.
			k := d.Checks[i]
			row.held, row.undecided = k.Verdict == "DENY", k.Fallback || k.Skipped
		}
		call.rows = append(call.rows, row)
	}
	return call, true
}

// activitySession identifies a record's session within its provider.
func activitySession(rec trace.Record) string {
	return rec.Provider + "\x00" + cmp.Or(rec.SessionID, rec.SessionRef)
}

// activityWindowOf is the stretch figures from the trace can cover: the
// requested window cut to the days the trace is kept at asOf.
func activityWindowOf(since, asOf time.Time, retainDays int) checkActivityWindow {
	if !devconfig.ValidRetentionDays(retainDays) {
		retainDays = devconfig.DefaultRetentionDays
	}
	days := func(from time.Time) int {
		d := asOf.Sub(from)
		n := int(d / (24 * time.Hour))
		if d%(24*time.Hour) != 0 {
			n++
		}
		return max(n, 1)
	}
	from := since.UTC()
	if start := devconfig.RetentionStartDay(asOf, retainDays); from.Before(start) {
		from = start
	}
	w := checkActivityWindow{From: from, Days: days(from), RequestedDays: days(since), RetainedDays: retainDays}
	w.Short = w.RequestedDays > w.Days
	return w
}

// summarizeCheckActivity computes the figures from recs over the window. It
// returns nil when no Catalyst call was recorded in it.
func summarizeCheckActivity(recs []trace.Record, since, asOf time.Time, retainDays int) *checkActivityView {
	window := activityWindowOf(since, asOf, retainDays)
	var calls []catalystCall
	gaps := make(map[string]int)
	asked := map[string]bool{}    // invocations whose hold asked for a decision
	released := map[string]bool{} // invocations a release let through
	findingOf := map[string]struct{ invocation, rule string }{}
	var declined []string // finding refs the developer declined
	for _, rec := range recs {
		if rec.TS.Before(window.From) || rec.TS.After(asOf) {
			continue
		}
		ref, _ := rec.Detail["finding_ref"].(string)
		switch rec.Stage {
		case trace.StageNoticeGap:
			source, _ := rec.Detail["source"].(string)
			switch source {
			case "rule", "goal", "security", "result-safety", "observation", "hook", "delivery":
			default:
				source = "other"
			}
			gaps[source]++
		case trace.StagePerCall:
			if call, ok := checkedCallOf(rec); ok {
				calls = append(calls, call)
			}
		case trace.StageDecisionFinding:
			if required, _ := rec.Detail["decision_required"].(bool); required && rec.HookInvocationID != "" {
				asked[rec.HookInvocationID] = true
				rule, _ := rec.Detail["rule_id"].(string)
				if ref != "" {
					findingOf[ref] = struct{ invocation, rule string }{rec.HookInvocationID, rule}
				}
			}
		case trace.StageDecisionResponse:
			if rec.Outcome == "developer_declined" && ref != "" {
				declined = append(declined, ref)
			}
		case trace.StageDecisionRetry:
			if rec.Outcome == "authorized" && rec.HookInvocationID != "" {
				released[rec.HookInvocationID] = true
			}
		}
	}
	// A retry a release let through is the delivery of an action already
	// counted, not another call.
	calls = slices.DeleteFunc(calls, func(c catalystCall) bool { return c.invocation != "" && released[c.invocation] })
	if len(calls) == 0 && len(gaps) == 0 {
		return nil
	}
	type holdKey struct{ session, rule, digest string }
	// The holds the developer declined, keyed by the action they held: the
	// rule was right, so holding that action again is no hint.
	real := map[holdKey]bool{}
	byInvocation := map[string]catalystCall{}
	for _, c := range calls {
		// The digest a decline is joined on is on the Catalyst record.
		if c.invocation != "" && !c.org {
			byInvocation[c.invocation] = c
		}
	}
	for _, ref := range declined {
		f, ok := findingOf[ref]
		if c, found := byInvocation[f.invocation]; ok && found && c.digest != "" {
			real[holdKey{c.session, f.rule, c.digest}] = true
		}
	}

	groups := map[string]*checkActivityGroup{}
	for _, g := range activityGroupOrder {
		groups[g] = &checkActivityGroup{Group: g}
	}
	rules := map[[2]string]*checkActivityRule{}
	splits := map[[2]string]undecidedAnswers{}
	holds := map[holdKey]int{}
	holdRule := map[holdKey][2]string{}
	// One call's records (its Catalyst record and its organization-gate
	// record) share the hook invocation: the call counts once in "all", held
	// when either record held it, and once in each group any of its records
	// checked. A record with no invocation is a call of its own.
	type seen struct{ held, noted bool }
	type checkedCall struct {
		held, noted bool
		per         map[string]*seen
	}
	byCall := map[string]*checkedCall{}
	for i, c := range calls {
		callKey := c.session + "\x00" + c.invocation
		if c.invocation == "" {
			callKey = fmt.Sprintf("\x00record %d", i)
		}
		call := byCall[callKey]
		if call == nil {
			call = &checkedCall{per: map[string]*seen{}}
			byCall[callKey] = call
		}
		call.held = call.held || c.held
		for _, row := range c.rows {
			group := activityGroupOf(row.source)
			if group == "" || !row.applied() {
				continue
			}
			noted := row.kind == "finding"
			call.noted = call.noted || noted
			s := call.per[group]
			if s == nil {
				s = &seen{}
				call.per[group] = s
			}
			s.held, s.noted = s.held || row.held, s.noted || noted

			key := [2]string{row.source, row.rule}
			r := rules[key]
			if r == nil {
				r = &checkActivityRule{Check: row.source, Rule: row.rule}
				rules[key] = r
			}
			r.Evaluated++
			if row.undecided {
				r.Undecided++
				if !c.org && row.method == "jev" {
					toolKind := check.KindOf(c.tool)
					if toolKind == check.KindFileWrite {
						toolKind = check.KindFile
					}
					key := [2]string{group, toolKind}
					split := splits[key]
					if split.count(row.answer, row.band) {
						split.Group, split.ToolKind = group, toolKind
						splits[key] = split
					}
				}
				switch {
				case !c.held:
					r.UndecidedPassed++
				case asked[c.invocation]:
					r.UndecidedAsked++
				default:
					r.UndecidedBlocked++
				}
			}
			if row.held && c.digest != "" {
				h := holdKey{c.session, row.rule, c.digest}
				holds[h]++
				holdRule[h] = key
			}
		}
	}
	outcome := func(r *checkActivityGroup, held, noted bool) {
		r.Checked++
		switch {
		case held:
			r.Held++
		case noted:
			r.Noted++
		default:
			r.NothingSaid++
		}
	}
	for _, call := range byCall {
		outcome(groups[activityAll], call.held, call.noted)
		for group, s := range call.per {
			outcome(groups[group], s.held, s.noted)
		}
	}
	for h, n := range holds {
		if n > 1 && !real[h] {
			rules[holdRule[h]].Repeated += n - 1
		}
	}

	v := &checkActivityView{Window: window, Gaps: gaps, Flag: checkActivityFlag{MinEvaluated: checksFlagMinAnswers, UndecidedPercent: checksUndecidedPercent},
		Groups: []checkActivityGroup{}, Rules: []checkActivityRule{}}
	for _, g := range activityGroupOrder {
		if groups[g].Checked > 0 {
			v.Groups = append(v.Groups, *groups[g])
		}
	}
	for _, split := range splits {
		v.UndecidedAnswers = append(v.UndecidedAnswers, split)
	}
	slices.SortFunc(v.UndecidedAnswers, func(a, b undecidedAnswers) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.ToolKind, b.ToolKind))
	})
	for _, r := range rules {
		r.OftenUndecided = r.Evaluated >= checksFlagMinAnswers && r.Undecided*100 >= checksUndecidedPercent*r.Evaluated
		if r.Undecided > 0 || r.Repeated > 0 {
			v.Rules = append(v.Rules, *r)
		}
	}
	slices.SortFunc(v.Rules, func(a, b checkActivityRule) int {
		return cmp.Or(cmp.Compare(a.Check, b.Check), cmp.Compare(a.Rule, b.Rule))
	})
	return v
}

// activityShare is n of total with its rounded percentage.
func activityShare(n, total int) string {
	if total == 0 {
		return "0"
	}
	return fmt.Sprintf("%d (%d%%)", n, (n*200+total)/(total*2))
}

// printCheckActivity prints the figures as a section of their own, apart
// from the answers and their wrong marks.
func printCheckActivity(w io.Writer, v *checkActivityView) {
	if v == nil {
		return
	}
	fmt.Fprintf(w, "\nCatalyst checks, %s covered (since %s)\n", plural(v.Window.Days, "day"), v.Window.From.Format(time.DateOnly))
	if len(v.Gaps) > 0 {
		fmt.Fprintln(w, "Checks that could not finish, by source")
		for _, source := range slices.Sorted(maps.Keys(v.Gaps)) {
			fmt.Fprintf(w, "  %s: %d\n", source, v.Gaps[source])
		}
	}
	if len(v.UndecidedAnswers) > 0 {
		fmt.Fprintln(w, "Undecided judge answers by check and tool kind")
		writeTable(w, func(tw io.Writer) {
			fmt.Fprintln(tw, "CHECK	TOOL KIND	INSUFFICIENT	COMPLIANT/MID	COMPLIANT/LOW	VIOLATING/MID	VIOLATING/LOW")
			for _, s := range v.UndecidedAnswers {
				fmt.Fprintf(tw, "%s	%s	%d	%d	%d	%d	%d\n", s.Group, s.ToolKind, s.Insufficient, s.CompliantMid, s.CompliantLow, s.ViolatingMid, s.ViolatingLow)
			}
		})
	}
	if v.Window.Short {
		fmt.Fprintf(w, "The trace keeps %s, so these figures cover %s, not the %d asked for. Earlier days are not counted.\n",
			plural(v.Window.RetainedDays, "day"), plural(v.Window.Days, "day"), v.Window.RequestedDays)
	}
	fmt.Fprintln(w)
	writeTable(w, func(tw io.Writer) {
		fmt.Fprintln(tw, "GROUP\tCALLS CHECKED\tNOTHING SAID\tNOTED\tHELD OR DENIED")
		for _, g := range v.Groups {
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", strings.ReplaceAll(g.Group, "_", " "), g.Checked,
				activityShare(g.NothingSaid, g.Checked), activityShare(g.Noted, g.Checked), activityShare(g.Held, g.Checked))
		}
	})
	fmt.Fprintln(w, "Nothing said: the call went ahead and no finding reached the agent beyond the pass note.")
	if len(v.Rules) == 0 {
		return
	}
	fmt.Fprintln(w, "\nHints (to help tune a rule; they change no check and count toward nothing)")
	writeTable(w, func(tw io.Writer) {
		fmt.Fprintln(tw, "CHECK\tRULE\tEVALUATED\tUNDECIDED\tTHEN PASSED\tTHEN ASKED\tTHEN BLOCKED\tREPEATED\tHINT")
		for _, r := range v.Rules {
			var hints []string
			if r.OftenUndecided {
				hints = append(hints, "often undecided")
			}
			if r.Repeated > 0 {
				hints = append(hints, "repeated")
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Check, r.Rule, r.Evaluated, r.Undecided,
				r.UndecidedPassed, r.UndecidedAsked, r.UndecidedBlocked, r.Repeated, strings.Join(hints, ", "))
		}
	})
	fmt.Fprintf(w, "Often undecided: %d or more evaluations, %d%% or more of them undecided. Repeated: holds of an action the rule already held in the same session, other than one you declined.\n",
		v.Flag.MinEvaluated, v.Flag.UndecidedPercent)
}

// writeTable prints a tab-aligned table without trailing padding.
func writeTable(w io.Writer, rows func(io.Writer)) {
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	rows(tw)
	_ = tw.Flush()
	for _, line := range strings.Split(strings.TrimSuffix(table.String(), "\n"), "\n") {
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}
