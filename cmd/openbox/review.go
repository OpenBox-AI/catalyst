package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func init() { RegisterVerb("review", runReview) }

func runReview(args []string) int { return reviewMain(args, os.Stdout, os.Stderr, time.Now()) }

// reviewNoisyAt is how many allow-always replies, wrong flags and
// false-alarm reports in the window make a rule noisy.
const reviewNoisyAt = 3

// reviewMaxWindow bounds --since.
const reviewMaxWindow = 365 * 24 * time.Hour

// Review row kinds.
const (
	reviewKindSafety = "safety"
	reviewKindRule   = "rule"
)

// reviewRule is one rule's counts in the window. Safety rules (S-n blocks)
// count blocks, allows and false-alarm and real-attack reports from the
// findings files; rule-file rules (O-n blocks) count the blocks the
// enforcement sink recorded, and wrong flags and suppressions from the local
// acknowledgements.
type reviewRule struct {
	Rule          string `json:"rule"`
	Title         string `json:"title,omitempty"`
	Kind          string `json:"kind"`
	Category      string `json:"category,omitempty"`
	Blocked       int    `json:"blocked"`
	AllowedOnce   int    `json:"allowed_once"`
	AllowedAlways int    `json:"allowed_always"`
	Wrong         int    `json:"wrong"`
	FalseAlarm    int    `json:"false_alarm"`
	RealAttack    int    `json:"real_attack"`
	UsefulBlock   int    `json:"useful_block,omitempty"`
	Suppressions  int    `json:"suppressions"`
	Noisy         bool   `json:"noisy"`
	Fix           string `json:"fix,omitempty"`
	// LastAt is when the rule last fired in the window; the table is ordered
	// by it, newest first.
	LastAt time.Time `json:"last_at"`
}

func (r reviewRule) flags() int { return r.AllowedAlways + r.Wrong + r.FalseAlarm }

func (r reviewRule) total() int {
	return r.Blocked + r.AllowedOnce + r.AllowedAlways + r.Wrong + r.FalseAlarm + r.RealAttack + r.UsefulBlock + r.Suppressions
}

type reviewView struct {
	Window       string         `json:"window"`
	Since        time.Time      `json:"since"`
	Rules        []reviewRule   `json:"rules"`
	SettingsFile string         `json:"settings_file"`
	Page         pageInfo       `json:"page"`
	Alignment    *alignmentView `json:"alignment,omitempty"`
	// Quality is the window's quality card: what was stopped, asked, marked
	// wrong and restored, and which checks the developer's answers moved.
	Quality *qualityView `json:"quality,omitempty"`
	// ChatWrong are the holds called wrong in the agent's chat that the
	// developer has not confirmed, newest first (reviewChatWrong).
	ChatWrong []reviewChatWrong `json:"chat_wrong,omitempty"`
	// Probation lists the rules in probation of the current checkout and
	// the personal rule file, with their counters, arming offers and
	// reminders. Left out in an agent session.
	Probation []probationEntry `json:"probation,omitempty"`
}

// reviewChatWrong is one "Action N: Wrong" label typed in the agent's chat.
// It counts toward nothing: anything typed there can be typed by a process
// the agent started. Confirm is the command that turns it into a wrong mark,
// run by the developer outside the agent (`openbox checks wrong` is refused
// in a governed agent session). It names the check, rule and tool only: no
// text the agent wrote.
type reviewChatWrong struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at"`
	Check   string    `json:"check"`
	Rule    string    `json:"rule"`
	Tool    string    `json:"tool,omitempty"`
	Confirm string    `json:"confirm"`
}

// maxReviewChatWrong bounds the chat labels review lists.
const maxReviewChatWrong = 20

var reviewDays = regexp.MustCompile(`^([0-9]{1,4})d$`)

// parseReviewWindow reads --since: Nd for days, or a Go duration such as
// 48h. It returns the window and its label.
func parseReviewWindow(s string) (time.Duration, string, error) {
	var d time.Duration
	label := ""
	if m := reviewDays.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		d, label = time.Duration(n)*24*time.Hour, plural(n, "day")
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, "", fmt.Errorf("--since %q: use days (7d, 30d) or a duration (48h)", s)
		}
		label = d.String()
	}
	if d <= 0 || d > reviewMaxWindow {
		return 0, "", fmt.Errorf("--since %q: the window must be between 1 minute and 365 days", s)
	}
	return d, label, nil
}

// reviewMain is `openbox review`: the window's blocks, allows and flags
// per rule, to find the rules that only make noise.
func reviewMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("openbox review", flag.ContinueOnError)
	fs.SetOutput(stderr)
	since := fs.String("since", "7d", "how far back to look: days (7d, 30d) or a duration (48h)")
	asJSON := fs.Bool("json", false, "print the review as JSON")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: openbox review [--since 7d|30d|48h] [--json] [--page N] [--as-of T] [--no-ingest]")
		return exitUsage
	}
	window, label, err := parseReviewWindow(*since)
	if err != nil {
		fmt.Fprintln(stderr, "review:", err)
		return exitUsage
	}
	req, err := getPage(now)
	if err != nil {
		fmt.Fprintln(stderr, "review:", err)
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "review:", err)
		return exitError
	}
	mode := readMode()
	db, indexState, err := openIndex(home, now, mode)
	if err != nil {
		fmt.Fprintln(stderr, "review:", err)
		return exitError
	}
	defer db.Close()
	// The window is computed from as_of, so every page of one review counts
	// the same records.
	v, err := buildReview(home, req.AsOf.Add(-window), label, now, db, req, mode != readindex.NoIngest)
	if err != nil {
		fmt.Fprintln(stderr, "review:", err)
		return exitError
	}
	if cwd, err := os.Getwd(); err == nil {
		v.Probation = localProbation(os.Getenv, cwd, home, now)
	}
	if *asJSON {
		if err := indexedDocument(stdout, v, indexState); err != nil {
			fmt.Fprintln(stderr, "review:", err)
			return exitError
		}
		return exitOK
	}
	printReview(stdout, v, now.Location())
	return exitOK
}

func buildReview(home string, since time.Time, label string, now time.Time, db *readindex.DB, req pageReq, persistAlignment bool) (reviewView, error) {
	dir := store.Dir(home)
	// Only the outcomes accumulateReview counts are read.
	all, err := readFindingsWhere(db, since, blockedOutcomes, allowedOutcomes, reportOutcomes)
	if err != nil {
		return reviewView{}, err
	}
	var recs []store.Record
	for _, rec := range all {
		if !rec.TS.After(req.AsOf) {
			recs = append(recs, rec)
		}
	}
	ruleBlocks, err := readRuleBlocks(home, since, db)
	if err != nil {
		return reviewView{}, err
	}
	var blocks []ruleBlock
	for _, b := range ruleBlocks {
		if !b.At.After(req.AsOf) {
			blocks = append(blocks, b)
		}
	}
	rows := map[string]*reviewRule{}
	accumulateReview(rows, recs, blocks)
	if err := addRollups(rows, db, since, req.AsOf); err != nil {
		return reviewView{}, err
	}
	row := func(rule, kind string) *reviewRule { return reviewRow(rows, rule, kind) }
	ackLast := map[string]time.Time{}
	for _, a := range localcore.OpenAckStore(home, devconfig.RetentionWindow()).Acknowledgements() {
		if a.At.Before(since) || a.At.After(req.AsOf) {
			continue
		}
		wrong := a.Type == "wrong" || (a.Type == "feedback" && a.FeedbackLabel == "wrong")
		suppressed := a.Grant == "suppression"
		if !wrong && !suppressed {
			continue
		}
		r := row(a.Label, reviewKindRule)
		if k := reviewKindRule + "|" + a.Label; a.At.After(ackLast[k]) {
			ackLast[k] = a.At
		}
		if wrong {
			r.Wrong++
		}
		if suppressed {
			r.Suppressions++
		}
	}
	v := reviewView{Window: label, Since: since.UTC(), Rules: []reviewRule{},
		SettingsFile: filepath.Join(dir, settings.FileName)}
	for k, r := range rows {
		if r.Kind == reviewKindSafety {
			r.Title = safetyRuleTitle(r.Rule)
		}
		if r.LastAt.IsZero() {
			r.LastAt = ackLast[k].UTC() // a rule only acknowledged in the window
		}
		if r.flags() >= reviewNoisyAt {
			r.Noisy = true
			r.Fix = reviewFix(*r)
		}
		v.Rules = append(v.Rules, *r)
	}
	// Newest first: the rule that fired last leads. noisy and fix are still
	// shown on each row.
	sort.Slice(v.Rules, func(i, j int) bool {
		a, b := v.Rules[i], v.Rules[j]
		if !a.LastAt.Equal(b.LastAt) {
			return a.LastAt.After(b.LastAt)
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Rule < b.Rule
	})
	v.Rules, v.Page = pageOf(v.Rules, req)
	read := readReviewRecords(db, since, req.AsOf)
	v.Alignment = alignmentFrom(home, since, now, req.AsOf, db, persistAlignment, func(since time.Time) ([]trace.Record, error) {
		// What is retained can start later than the window.
		return slices.DeleteFunc(read.goals, func(r trace.Record) bool { return r.TS.Before(since) }), read.err
	})
	if read.err == nil {
		v.Quality = qualitySummary(read.quality, since, req.AsOf)
		v.ChatWrong = unconfirmedChatWrong(read.labels)
	}
	return v, nil
}

// reviewRecords are the trace records review's cards count, each card's own.
type reviewRecords struct {
	goals, quality, labels []trace.Record
	err                    error
}

// readReviewRecords reads the window once for all cards. A window holds every
// recorded step, so a read for each card would cost as much again.
func readReviewRecords(db *readindex.DB, since, asOf time.Time) reviewRecords {
	var out reviewRecords
	label := func(line []byte) bool { return bytes.Contains(line, []byte(`"`+trace.StageCheckLabel+`"`)) }
	out.err = db.EachTrace(readindex.TraceScan{Since: since, Until: asOf, Headers: true, Prefilter: func(line []byte) bool {
		return qualityPrefilter(line) || goalCoveragePrefilter(line) || label(line)
	}}, func(line []byte) bool {
		var r trace.Record
		if json.Unmarshal(line, &r) != nil {
			return true
		}
		if goalCoveragePrefilter(line) {
			out.goals = append(out.goals, r)
		}
		if qualityPrefilter(line) {
			out.quality = append(out.quality, r)
		}
		if label(line) {
			out.labels = append(out.labels, r)
		}
		return true
	})
	return out
}

// unconfirmedChatWrong is the window's chat labels that no wrong mark
// confirmed yet, newest first, at most maxReviewChatWrong of them. Like the
// quality card, it is left out when the trace cannot be read: the rules
// table does not depend on it.
func unconfirmedChatWrong(recs []trace.Record) []reviewChatWrong {
	var out []reviewChatWrong
	confirmed := map[string]bool{}
	for _, rec := range recs {
		if l, ok := constraints.CheckLabelOf(rec); ok && l.Label == constraints.LabelFalse && l.OccurrenceID != "" {
			confirmed[l.OccurrenceID] = true
		}
		if l, ok := constraints.ChatWrongLabelOf(rec); ok {
			out = append(out, reviewChatWrong{ID: l.OccurrenceID, At: rec.TS.UTC(), Check: l.Check, Rule: l.Rule, Tool: l.Tool,
				Confirm: "openbox checks wrong " + l.OccurrenceID})
		}
	}
	out = slices.DeleteFunc(out, func(c reviewChatWrong) bool { return confirmed[c.ID] })
	slices.SortStableFunc(out, func(a, b reviewChatWrong) int { return b.At.Compare(a.At) })
	if len(out) > maxReviewChatWrong {
		out = out[:maxReviewChatWrong]
	}
	return out
}

// reviewRow returns the row for kind|rule, creating it.
func reviewRow(rows map[string]*reviewRule, rule, kind string) *reviewRule {
	r, ok := rows[kind+"|"+rule]
	if !ok {
		r = &reviewRule{Rule: rule, Kind: kind}
		rows[kind+"|"+rule] = r
	}
	return r
}

// reviewCounts reports whether a finding outcome is counted in a review row.
func reviewCounts(outcome string) bool {
	return outcomeBlocked(outcome) || outcomeAllowed(outcome) ||
		reportLabels[outcome] != ""
}

// accumulateReview counts finding records and rule blocks into rows, keyed
// kind|rule. The read index folds old days into rollups with this same code.
func accumulateReview(rows map[string]*reviewRule, recs []store.Record, blocks []ruleBlock) {
	row := func(rule, kind string) *reviewRule { return reviewRow(rows, rule, kind) }
	for _, rec := range recs {
		f := findingOf(rec)
		var r *reviewRule
		switch {
		case outcomeBlocked(f.Outcome):
			r = row(f.RuleID, reviewKindSafety)
			r.Blocked++
		case f.Outcome == "allowed_once":
			r = row(f.RuleID, reviewKindSafety)
			r.AllowedOnce++
		case f.Outcome == "allowed_always":
			r = row(f.RuleID, reviewKindSafety)
			r.AllowedAlways++
		case f.Outcome == outcomeReportedFalseAlarm:
			r = row(f.RuleID, reviewKindSafety)
			r.FalseAlarm++
		case f.Outcome == outcomeReportedRealAttack:
			r = row(f.RuleID, reviewKindSafety)
			r.RealAttack++
		case f.Outcome == outcomeReportedUsefulBlock:
			r = row(f.RuleID, reviewKindSafety)
			r.UsefulBlock++
		default:
			continue
		}
		r.Category = f.Category
		r.seen(rec.TS)
	}
	for _, b := range blocks {
		r := row(b.Rule, reviewKindRule)
		r.Blocked++
		r.seen(b.At)
	}
}

// seen moves LastAt forward to at.
func (r *reviewRule) seen(at time.Time) {
	if at.After(r.LastAt) {
		r.LastAt = at.UTC()
	}
}

// reviewFix points developers to the controls that apply to a noisy rule.
// Privacy controls and rule-file rules can be changed individually.
func reviewFix(r reviewRule) string {
	if r.Kind == reviewKindRule {
		return fmt.Sprintf("use openbox rules show --local to find rule %s and set on_violation: acknowledge or status: advisory", r.Rule)
	}
	checkID, _, _ := strings.Cut(r.Rule, "/")
	if cat, err := builtin.Catalogue(); err == nil {
		for _, ch := range cat.Checks {
			if ch.ID == checkID {
				return "openbox safety set " + checkID + " monitor"
			}
		}
	}
	return "openbox safety show"
}

func printReview(w io.Writer, v reviewView, loc *time.Location) {
	fmt.Fprintf(w, "OpenBox review: last %s (since %s)\n", v.Window, v.Since.In(loc).Format("2006-01-02 15:04 MST"))
	defer printAlignment(w, v.Alignment, loc)
	defer printChatWrong(w, v.ChatWrong, loc)
	defer printProbation(w, v.Probation)
	if v.Page.Total == 0 {
		if v.Alignment == nil {
			fmt.Fprintf(w, "\nNothing was blocked, allowed or flagged in the last %s.\n", v.Window)
		}
		return
	}
	defer printPageLine(w, v.Page, "rules")
	fmt.Fprintln(w)
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RULE\tKIND\tBLOCKED\tALLOWED ONCE\tALLOWED ALWAYS\tWRONG\tFALSE ALARM\tREAL ATTACK\tSUPPRESSED\t")
	for _, r := range v.Rules {
		mark := ""
		if r.Noisy {
			mark = "noisy"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", r.Rule, r.Kind, r.Blocked, r.AllowedOnce,
			r.AllowedAlways, r.Wrong, r.FalseAlarm, r.RealAttack, r.Suppressions, mark)
	}
	tw.Flush()
	for _, line := range strings.SplitAfter(table.String(), "\n") {
		if line != "" {
			fmt.Fprintln(w, strings.TrimRight(line, " \n"))
		}
	}
	for _, r := range v.Rules {
		if r.UsefulBlock > 0 {
			fmt.Fprintf(w, "  %s prevented a mistake (%d reports)\n", r.Rule, r.UsefulBlock)
		}
	}
	var noisy []reviewRule
	for _, r := range v.Rules {
		if r.Noisy {
			noisy = append(noisy, r)
		}
	}
	if len(noisy) == 0 {
		return
	}
	fmt.Fprintf(w, "\nNoisy rules (%d or more allow-always replies, wrong flags or false-alarm reports)\n", reviewNoisyAt)
	for _, r := range noisy {
		fmt.Fprintf(w, "  %s: %s\n", r.Rule, reviewWhy(r, v.Window))
		switch {
		case r.Kind == reviewKindRule:
			fmt.Fprintf(w, "    %s\n", r.Fix)
		case strings.HasPrefix(r.Fix, "openbox safety set "):
			fmt.Fprintf(w, "    turn it to Monitor: %s   (writes %s)\n", r.Fix, v.SettingsFile)
		default:
			fmt.Fprintf(w, "    see current safety settings: %s\n", r.Fix)
		}
	}
}

// printChatWrong lists the holds called wrong in the agent's chat, each with
// the command that confirms it outside the agent.
func printChatWrong(w io.Writer, labels []reviewChatWrong, loc *time.Location) {
	if len(labels) == 0 {
		return
	}
	fmt.Fprintf(w, "\nCalled wrong in the agent's chat (%d, not counted)\n", len(labels))
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	for _, l := range labels {
		tool := l.Tool
		if tool == "" {
			tool = "-"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", l.At.In(loc).Format("2006-01-02 15:04"), l.Check, l.Rule, tool, l.Confirm)
	}
	_ = tw.Flush()
	fmt.Fprint(w, table.String())
	fmt.Fprintln(w, "A label typed in the chat counts toward nothing, because a process the agent started can type there too.")
	fmt.Fprintln(w, "To count one as wrong, run its command yourself, in a terminal outside the agent.")
}

func reviewWhy(r reviewRule, window string) string {
	var parts []string
	if r.AllowedAlways == 1 {
		parts = append(parts, "1 allow-always reply")
	} else if r.AllowedAlways > 1 {
		parts = append(parts, fmt.Sprintf("%d allow-always replies", r.AllowedAlways))
	}
	if r.Wrong > 0 {
		parts = append(parts, plural(r.Wrong, "wrong flag"))
	}
	if r.FalseAlarm > 0 {
		parts = append(parts, plural(r.FalseAlarm, "false-alarm report"))
	}
	return strings.Join(parts, ", ") + " in " + window
}
