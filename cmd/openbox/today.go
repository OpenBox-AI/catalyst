package main

import (
	"context"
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
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { RegisterVerb("today", runToday) }

func runToday(args []string) int { return todayMain(args, os.Stdout, os.Stderr, time.Now()) }

// todayFinding is one finding as the review surfaces show it: a safety
// finding, or (Kind "rule") an action one of your or your organization's
// rules stopped. A safety finding's fields come from the content-free
// finding record: a rule id and a structural path, never matched text.
// Command is the action's command, secrets removed, kept only while
// content capture is on.
type todayFinding struct {
	TS         time.Time `json:"ts"`
	Kind       string    `json:"kind,omitempty"`
	FindingID  string    `json:"finding_id"`
	SessionRef string    `json:"session_ref"`
	RuleID     string    `json:"rule_id"`
	Title      string    `json:"title,omitempty"`
	Category   string    `json:"category"`
	Severity   string    `json:"severity"`
	Mode       string    `json:"mode"`
	Tool       string    `json:"tool,omitempty"`
	Path       string    `json:"path,omitempty"`
	Command    string    `json:"command,omitempty"`
	Outcome    string    `json:"outcome"`
	// Report is an earlier report on this finding: false_alarm or
	// real_attack.
	Report string `json:"report,omitempty"`
	// Answer is the developer's reply to a rule block: exception, wrong or
	// feedback.
	Answer string `json:"answer,omitempty"`
}

// Rule block entries in the review surfaces.
const (
	todayKindRule = "rule"
	// outcomeNeedsAnswer is a rule block waiting for the developer's answer.
	outcomeNeedsAnswer = "needs_answer"
)

// newestFirst orders findings newest first, then by finding id.
func newestFirst(fs []todayFinding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if !fs[i].TS.Equal(fs[j].TS) {
			return fs[i].TS.After(fs[j].TS)
		}
		return fs[i].FindingID < fs[j].FindingID
	})
}

// printSectionPage is one list's page line; a list that fits one page has none.
func printSectionPage(w io.Writer, p pageInfo, section, items string) {
	if p.Pages <= 1 {
		return
	}
	fmt.Fprintf(w, "  Page %d of %d (%d %s)", p.Number, p.Pages, p.Total, items)
	if p.Number < p.Pages {
		fmt.Fprintf(w, "; next: --section %s --page %d --as-of %s", section, p.Number+1, p.AsOf.Format(time.RFC3339))
	}
	fmt.Fprintln(w)
}

// ruleBlockFinding is a rule block as a review row.
func ruleBlockFinding(b ruleBlock) todayFinding {
	outcome := "blocked"
	if b.Verdict == verdictRequireApproval {
		outcome = outcomeNeedsAnswer
	}
	return todayFinding{TS: b.At, Kind: todayKindRule, FindingID: b.ID, SessionRef: b.SessionID, RuleID: b.Rule,
		Category: todayKindRule, Tool: b.Tool, Path: b.Path, Outcome: outcome, Answer: b.Answer}
}

// reportLabels maps the safety report outcomes to todayFinding.Report.
var reportLabels = map[string]string{
	outcomeReportedFalseAlarm: "false_alarm", outcomeReportedRealAttack: "real_attack",
	outcomeReportedUsefulBlock: "useful_block",
}

type todayCount struct {
	Category string `json:"category"`
	Count    int    `json:"count"`
}

type todayAck struct {
	At            time.Time `json:"at"`
	Rule          string    `json:"rule"`
	Type          string    `json:"type"`
	FeedbackLabel string    `json:"feedback_label,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

// todayRules is the rule-file state in standalone mode, where a failed file
// blocks every governed call.
type todayRules struct {
	State  string `json:"state"` // ok | none | failed
	Rules  int    `json:"rules"`
	File   string `json:"file,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type todayView struct {
	Date    string         `json:"date"`
	Since   time.Time      `json:"since"`
	Blocked []todayFinding `json:"blocked"`
	Allowed []todayFinding `json:"allowed"`
	// BlockedPage and AllowedPage page Blocked and Allowed; their totals are
	// the day's counts.
	BlockedPage  pageInfo       `json:"blocked_page"`
	AllowedPage  pageInfo       `json:"allowed_page"`
	Watched      []todayCount   `json:"watched"`
	Acknowledged []todayAck     `json:"acknowledged"`
	Scanner      string         `json:"scanner"`
	ModelService string         `json:"model_service"`
	Rules        *todayRules    `json:"rules,omitempty"`
	Alignment    *alignmentView `json:"alignment,omitempty"`
}

// Finding outcomes, grouped the way the review surfaces count them.
const (
	outcomeHeld                = "held"
	outcomeWatched             = "watched"
	outcomeUnavailable         = "unavailable"
	outcomeReportedFalseAlarm  = "reported_false_alarm"
	outcomeReportedRealAttack  = "reported_real_attack"
	outcomeReportedUsefulBlock = "reported_useful_block"
)

// The outcome classes, as lists a store query selects on and as predicates.
var (
	blockedOutcomes     = []string{"blocked", outcomeHeld}
	allowedOutcomes     = []string{"allowed_once", "allowed_always"}
	watchedOnlyOutcomes = []string{outcomeWatched, outcomeUnavailable}
	reportOutcomes      = []string{outcomeReportedFalseAlarm, outcomeReportedRealAttack, outcomeReportedUsefulBlock}
)

func outcomeBlocked(o string) bool { return slices.Contains(blockedOutcomes, o) }
func outcomeAllowed(o string) bool { return slices.Contains(allowedOutcomes, o) }

// safetyString reads one string key of a record's openbox_safety object.
func safetyString(rec store.Record, key string) string {
	s, _ := rec.Safety[key].(string)
	return s
}

// safetyRuleTitle resolves known rules without turning a category into a claim
// that an attack occurred. Unknown or removed rules keep their original ID only.
func safetyRuleTitle(id string) string {
	if !strings.HasPrefix(id, "ATR-") {
		privacy, err := builtin.Catalogue()
		if err != nil {
			return ""
		}
		rule, _ := privacy.Rule(id)
		return rule.Title
	}
	catalogue, err := atr.LoadCatalogue()
	if err != nil {
		return ""
	}
	return catalogue.Rules[id].Title
}

func findingOf(rec store.Record) todayFinding {
	return todayFinding{
		TS: rec.TS.UTC(), FindingID: safetyString(rec, "finding_id"), SessionRef: rec.SessionRef,
		RuleID: safetyString(rec, "rule_id"), Title: safetyRuleTitle(safetyString(rec, "rule_id")), Category: safetyString(rec, "category"),
		Severity: safetyString(rec, "severity"), Mode: safetyString(rec, "mode"), Tool: safetyString(rec, "tool"),
		Path: safetyString(rec, "path"), Command: rec.Command, Outcome: safetyString(rec, "outcome"),
	}
}

// todayMain is `openbox today`: what OpenBox did since local midnight, from
// local data only.
func todayMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("openbox today", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the day as JSON")
	section := fs.String("section", "", "page one list: blocked or allowed")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	restoredRead := fs.Bool("restored-read", false, "read restored history without starting provider checks")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: openbox today [--json] [--section blocked|allowed] [--page N] [--as-of T] [--no-ingest]")
		return exitUsage
	}
	req, err := getPage(now)
	switch {
	case err != nil:
		fmt.Fprintln(stderr, "today:", err)
		return exitUsage
	case *section != "" && *section != "blocked" && *section != "allowed":
		fmt.Fprintln(stderr, "today: --section must be blocked or allowed")
		return exitUsage
	case *section == "" && req.Number != 1:
		fmt.Fprintln(stderr, "today: --page needs --section")
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "today:", err)
		return exitError
	}
	mode := readMode()
	if *restoredRead {
		mode = readindex.NoIngest
	}
	db, indexState, err := openIndex(home, now, mode)
	if err != nil {
		fmt.Fprintln(stderr, "today:", err)
		return exitError
	}
	defer db.Close()
	v, err := buildToday(home, now, db, req, *section, mode != readindex.NoIngest)
	if err != nil {
		fmt.Fprintln(stderr, "today:", err)
		return exitError
	}
	if !*restoredRead {
		v.ModelService = modelServiceState()
	}
	if *asJSON {
		if err := indexedDocument(stdout, v, indexState); err != nil {
			fmt.Fprintln(stderr, "today:", err)
			return exitError
		}
		return exitOK
	}
	printToday(stdout, v, now.Location(), *section)
	return exitOK
}

// buildToday is the day up to req's as_of: it starts at local midnight of
// as_of and leaves out anything after it, so every page of one day counts the
// same records. section names the list req pages; the other list is page 1.
func buildToday(home string, now time.Time, db *readindex.DB, req pageReq, section string, persistAlignment bool) (todayView, error) {
	dir := store.Dir(home)
	asOf := req.AsOf.In(now.Location())
	since := time.Date(asOf.Year(), asOf.Month(), asOf.Day(), 0, 0, 0, 0, asOf.Location())
	// Watched-only findings are only counted, by category, so their lines
	// are never read.
	recs, err := readFindingsWhere(db, since, blockedOutcomes, allowedOutcomes, reportOutcomes)
	if err != nil {
		return todayView{}, err
	}
	watched, err := db.FindingCountsByCategory(since, req.AsOf, watchedOnlyOutcomes)
	if err != nil {
		return todayView{}, err
	}
	ruleBlocks, err := readRuleBlocks(home, since, db)
	if err != nil {
		return todayView{}, err
	}
	v := todayView{Date: since.Format("2006-01-02"), Since: since.UTC(), Blocked: []todayFinding{},
		Allowed: []todayFinding{}, Watched: []todayCount{}, Acknowledged: []todayAck{}}
	reports := map[string]string{}
	for _, rec := range recs {
		if rec.TS.After(req.AsOf) {
			continue
		}
		f := findingOf(rec)
		switch {
		case outcomeBlocked(f.Outcome):
			v.Blocked = append(v.Blocked, f)
		case outcomeAllowed(f.Outcome):
			v.Allowed = append(v.Allowed, f)
		case reportLabels[f.Outcome] != "":
			reports[f.FindingID] = reportLabels[f.Outcome]
		}
	}
	for _, b := range ruleBlocks {
		if !b.At.After(req.AsOf) {
			v.Blocked = append(v.Blocked, ruleBlockFinding(b))
		}
	}
	localBlocks, err := readLocalBlocks(db, since, req.AsOf)
	if err != nil {
		return todayView{}, err
	}
	for _, b := range localBlocks {
		v.Blocked = append(v.Blocked, localBlockFinding(b))
	}
	for _, list := range [][]todayFinding{v.Blocked, v.Allowed} {
		for i := range list {
			list[i].Report = reports[list[i].FindingID]
		}
	}
	blockedReq, allowedReq := pageReq{Number: 1, AsOf: req.AsOf}, pageReq{Number: 1, AsOf: req.AsOf}
	switch section {
	case "blocked":
		blockedReq = req
	case "allowed":
		allowedReq = req
	}
	newestFirst(v.Blocked)
	newestFirst(v.Allowed)
	v.Blocked, v.BlockedPage = pageOf(v.Blocked, blockedReq)
	v.Allowed, v.AllowedPage = pageOf(v.Allowed, allowedReq)
	// With a section, only that list is filled; the other keeps its total.
	switch section {
	case "blocked":
		v.Allowed = []todayFinding{}
	case "allowed":
		v.Blocked = []todayFinding{}
	}
	for c, n := range watched {
		v.Watched = append(v.Watched, todayCount{Category: c, Count: n})
	}
	sort.Slice(v.Watched, func(i, j int) bool {
		if v.Watched[i].Count != v.Watched[j].Count {
			return v.Watched[i].Count > v.Watched[j].Count
		}
		return v.Watched[i].Category < v.Watched[j].Category
	})
	for _, a := range localcore.OpenAckStore(home, devconfig.RetentionWindow()).Acknowledgements() {
		if a.At.Before(since) || a.At.After(req.AsOf) {
			continue
		}
		v.Acknowledged = append(v.Acknowledged, todayAck{At: a.At.UTC(), Rule: a.Label, Type: a.Type,
			FeedbackLabel: a.FeedbackLabel, Reason: a.Reason})
	}
	v.Alignment = alignmentSummary(home, since, now, req.AsOf, db, persistAlignment)
	v.Scanner = scannerState(dir)
	if devconfig.Standalone() {
		v.Rules = todayRuleState(home)
	}
	return v, nil
}

// scannerState is one line about the resident scanner the hook hands
// content to.
func scannerState(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c := &scanner.Client{Socket: store.SocketPath(dir), Deadline: 500 * time.Millisecond, AckWait: time.Second}
	st, err := c.Status(ctx)
	switch {
	case errors.Is(err, scanner.ErrUnreachable):
		return "not running"
	case err != nil:
		return "error: " + err.Error()
	}
	return fmt.Sprintf("running (%d rules, corpus %s, %d dropped)", st.Rules, st.CorpusVersion, st.DroppedTotal)
}

func modelServiceState() string { return summarizeProviders(recentModelProviders()) }

func todayRuleState(home string) *todayRules {
	cwd, err := os.Getwd()
	if err != nil {
		return &todayRules{State: "failed", Reason: "read current directory: " + err.Error()}
	}
	lr := loadLocalRules(cwd, home)
	if f := lr.failed(); f != nil {
		return &todayRules{State: "failed", File: f.Path, Reason: f.Error}
	}
	if lr.Err != nil {
		return &todayRules{State: "failed", Reason: lr.Err.Error()}
	}
	if len(lr.Pack.Rules) == 0 {
		return &todayRules{State: "none"}
	}
	return &todayRules{State: "ok", Rules: len(lr.Pack.Rules)}
}

// printToday prints the day. With a section, it prints only that list.
func printToday(w io.Writer, v todayView, loc *time.Location, only string) {
	defer printAlignment(w, v.Alignment, loc)
	since := v.Since.In(loc)
	fmt.Fprintf(w, "OpenBox today: %s (since %s)\n", since.Format("Monday 2 January 2006"), since.Format("15:04 MST"))
	clock := func(t time.Time) string { return t.In(loc).Format("15:04") }

	section := func(title string, n int) bool {
		if n == 0 {
			fmt.Fprintf(w, "\n%s: none\n", title)
			return false
		}
		fmt.Fprintf(w, "\n%s (%d)\n", title, n)
		return true
	}
	if only == "allowed" {
		goto allowed
	}
	if section("Blocked", v.BlockedPage.Total) {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, f := range v.Blocked {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\tfinding %s%s\n", clock(f.TS), f.RuleID, f.Category,
				orDash(toolLabel(f.Tool)), orDash(targetOf(f)), strings.ReplaceAll(f.Outcome, "_", " "), f.FindingID, findingNote(f))
		}
		tw.Flush()
		printSectionPage(w, v.BlockedPage, "blocked", "findings")
	}
	if only == "blocked" {
		return
	}
allowed:
	if section("Allowed", v.AllowedPage.Total) {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, f := range v.Allowed {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s%s\n", clock(f.TS), f.RuleID, f.Category,
				orDash(toolLabel(f.Tool)), orDash(targetOf(f)), strings.ReplaceAll(f.Outcome, "allowed_", "allowed "), findingNote(f))
		}
		tw.Flush()
		printSectionPage(w, v.AllowedPage, "allowed", "findings")
	}
	if only != "" {
		return
	}
	total := 0
	for _, c := range v.Watched {
		total += c.Count
	}
	if section("Watched", total) {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, c := range v.Watched {
			fmt.Fprintf(tw, "  %s\t%d\n", c.Category, c.Count)
		}
		tw.Flush()
	}
	if section("Acknowledged", len(v.Acknowledged)) {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, a := range v.Acknowledged {
			kind := a.Type
			if a.FeedbackLabel != "" {
				kind += " (" + a.FeedbackLabel + ")"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", clock(a.At), a.Rule, kind, orDash(oneLine(a.Reason)))
		}
		tw.Flush()
	}
	fmt.Fprintf(w, "\nscanner: %s\nmodel service: %s\n", v.Scanner, v.ModelService)
	if r := v.Rules; r != nil {
		switch r.State {
		case "failed":
			if r.File != "" {
				fmt.Fprintf(w, "rules: FAILED (%s)\n  %s\n  every governed call is blocked until this file is fixed\n", r.File, r.Reason)
			} else {
				fmt.Fprintf(w, "rules: FAILED (%s)\n  every governed call is blocked until it is fixed\n", r.Reason)
			}
		case "none":
			fmt.Fprintln(w, "rules: no rules apply here")
		default:
			fmt.Fprintf(w, "rules: %s active (openbox rules show --local)\n", plural(r.Rules, "rule"))
		}
	}
}

// targetOf is what a finding was found in: the command when it was kept,
// else the structural path.
func targetOf(f todayFinding) string {
	if f.Command != "" {
		return oneLine(f.Command)
	}
	return f.Path
}

// findingNote is what the developer already said about a finding.
func findingNote(f todayFinding) string {
	switch {
	case f.Report == "useful_block":
		return " (prevented a mistake)"
	case f.Report != "":
		return " (reported as " + strings.ReplaceAll(f.Report, "_", " ") + ")"
	case f.Answer != "":
		return " (answered: " + f.Answer + ")"
	}
	return ""
}

// toolLabel names a prompt finding, which has no tool.
func toolLabel(tool string) string {
	if tool == "" {
		return "prompt"
	}
	return tool
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// oneLine keeps a developer's reason on one table row.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
