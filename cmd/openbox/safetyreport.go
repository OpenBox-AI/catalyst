package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/sink"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { safetySubcommands["report"] = runSafetyReport }

func runSafetyReport(args []string) int {
	return safetyReportMain(args, os.Stdout, os.Stderr, time.Now())
}

// machineMain runs a verb written for a person as a machine-mode verb: its
// human text goes to stderr, and stdout carries exactly one result or error
// event, the error carrying the verb's last line of complaint.
func machineMain(stdout, stderr io.Writer, run func(out, errw io.Writer) int) int {
	var complaint bytes.Buffer
	code := run(stderr, io.MultiWriter(stderr, &complaint))
	mw := machine.NewWriter(stdout)
	if code == exitOK {
		_ = mw.Result(true, nil)
		return code
	}
	lines := strings.Split(strings.TrimSpace(complaint.String()), "\n")
	msg := strings.TrimSpace(lines[len(lines)-1])
	if msg == "" {
		msg = fmt.Sprintf("the command failed (exit %d)", code)
	}
	errCode := "failed"
	if code == exitUsage {
		errCode = "usage"
	}
	_ = mw.Error(errCode, msg, map[string]any{"exit_code": code})
	return code
}

const safetyReportUsage = "usage: openbox safety report S-n|<finding-id> false-alarm|real-attack|useful-block <reason>"

// safetyFeedbackFile keeps report reasons in the safety directory; it is
// never sent anywhere.
const safetyFeedbackFile = "feedback.log"

// safetyReportMaxReason matches the allow reply's reason bound.
const safetyReportMaxReason = 500

var (
	safetyDisplayIDRe = regexp.MustCompile(`(?i)^S-[0-9]{1,3}$`)
	safetyFindingIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)
	// safetyReportKinds maps the verdict word to the finding outcome and the
	// feedback label.
	safetyReportKinds = map[string]struct{ outcome, label, words string }{
		"false-alarm":  {outcomeReportedFalseAlarm, "false_alarm", "a false alarm"},
		"real-attack":  {outcomeReportedRealAttack, "real_attack", "a real attack"},
		"useful-block": {outcomeReportedUsefulBlock, "useful_block", "a block that prevented a mistake"},
	}
)

type safetyFeedback struct {
	TS         time.Time `json:"ts"`
	FindingID  string    `json:"finding_id"`
	SessionRef string    `json:"session_ref"`
	RuleID     string    `json:"rule_id"`
	Report     string    `json:"report"`
	Reason     string    `json:"reason"`
}

// safetyReportMain is `openbox safety report`: the developer marks one
// finding as a false alarm or a real attack. The outcome is appended to the
// findings file as a copy of the original record; the reason goes only to
// feedback.log on this machine.
func safetyReportMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	if len(args) > 0 && args[0] == "--json" {
		return machineMain(stdout, stderr, func(out, errw io.Writer) int {
			return safetyReportMain(args[1:], out, errw, now)
		})
	}
	usage := func(why string) int {
		if why != "" {
			fmt.Fprintln(stderr, "safety report:", why)
		}
		fmt.Fprintln(stderr, safetyReportUsage)
		return exitUsage
	}
	if len(args) < 3 {
		return usage("")
	}
	ref, verdict := args[0], args[1]
	kind, ok := safetyReportKinds[verdict]
	if !ok {
		return usage(fmt.Sprintf("%q is not false-alarm, real-attack, or useful-block", verdict))
	}
	reason := strings.TrimSpace(strings.Join(args[2:], " "))
	switch {
	case reason == "":
		return usage("a reason is required")
	case len([]rune(reason)) > safetyReportMaxReason:
		return usage(fmt.Sprintf("the reason is longer than %d characters", safetyReportMaxReason))
	case !safetyDisplayIDRe.MatchString(ref) && !safetyFindingIDRe.MatchString(ref):
		return usage(fmt.Sprintf("%q is neither an S-n nor a 16-character finding id", ref))
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "safety report: "+format+"\n", a...)
		return exitError
	}
	home, err := devconfig.Home()
	if err != nil {
		return fail("%v", err)
	}
	dir := store.Dir(home)
	// The finding named was usually shown a moment ago, so the store ingests
	// first rather than trust a heartbeat a tick behind it.
	db, _, err := openIndex(home, now, readindex.ForceIngest)
	if err != nil {
		return fail("%v", err)
	}
	recs, err := readFindings(db, time.Time{})
	db.Close()
	if err != nil {
		return fail("%v", err)
	}
	var orig store.Record
	label := ""
	if safetyDisplayIDRe.MatchString(ref) {
		n, _ := strconv.Atoi(ref[2:]) // the pattern admits only digits here
		id := "S-" + strconv.Itoa(n)
		var why string
		if orig, why = safetyReportByDisplayID(dir, id, recs); why != "" {
			return fail("%s", why)
		}
		label = fmt.Sprintf("%s in session %s", id, orig.SessionRef)
	} else {
		found := false
		for _, rec := range recs {
			if safetyString(rec, "finding_id") == ref && !strings.HasPrefix(safetyString(rec, "outcome"), "reported_") {
				orig, found = rec, true
			}
		}
		if !found {
			return fail("no finding %s in %s; `openbox today` lists the day's finding ids", ref, store.FindingsDir(dir))
		}
	}
	if verdict == "useful-block" && !outcomeBlocked(safetyString(orig, "outcome")) {
		return fail("only a blocked or held finding can be reported as useful")
	}
	fid, rule := safetyString(orig, "finding_id"), safetyString(orig, "rule_id")
	what := fmt.Sprintf("finding %s (%s", fid, rule)
	if label != "" {
		what += ", " + label
	}
	what += ")"
	for _, rec := range recs {
		if safetyString(rec, "finding_id") == fid && safetyString(rec, "outcome") == kind.outcome {
			fmt.Fprintf(stdout, "OpenBox: %s is already reported as %s.\n", what, kind.words)
			return exitOK
		}
	}

	if !confirmChange(stderr, "openbox safety report", fmt.Sprintf("report OpenBox finding %s as %s", fid, kind.words)) {
		return exitError
	}
	rep := orig
	rep.TS = now.UTC()
	rep.Safety = make(map[string]any, len(orig.Safety))
	for k, v := range orig.Safety {
		rep.Safety[k] = v
	}
	rep.Safety["outcome"] = kind.outcome
	feedbackPath := filepath.Join(dir, safetyFeedbackFile)
	// The reason is kept first: a report whose reason was lost would be
	// a verdict nobody can explain.
	if err := appendSafetyFeedback(feedbackPath, safetyFeedback{TS: rep.TS, FindingID: fid, SessionRef: orig.SessionRef,
		RuleID: rule, Report: kind.label, Reason: reason}); err != nil {
		return fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := (sink.Local{Dir: dir}).Record(ctx, orig.SessionRef, []store.Record{rep}); err != nil {
		return fail("record the report: %v", err)
	}
	fmt.Fprintf(stdout, "OpenBox: %s is reported as %s.\n", what, kind.words)
	fmt.Fprintf(stdout, "The report is in your local findings; your reason stays on this machine (%s).\n", feedbackPath)
	return exitOK
}

// safetyReportByDisplayID resolves an S-n through the pending files of the
// sessions that are still live, then finds the newest block of that rule
// and match in the session's findings. The second result explains a miss.
func safetyReportByDisplayID(dir, id string, recs []store.Record) (store.Record, string) {
	st := allow.Store{Dir: dir}
	sessions, err := st.Sessions()
	if err != nil {
		return store.Record{}, err.Error()
	}
	var refs []string
	var attempts []allow.Attempt
	for _, ref := range sessions {
		if a, ok := st.Find(ref, id); ok {
			refs, attempts = append(refs, ref), append(attempts, a)
		}
	}
	switch len(refs) {
	case 0:
		return store.Record{}, fmt.Sprintf("%s is not a pending safety block in any live session (ids expire when "+
			"the session ends); report it by its finding id from `openbox today`", id)
	case 1:
	default:
		var ids []string
		for i, ref := range refs {
			if rec, ok := latestBlock(recs, ref, attempts[i]); ok {
				ids = append(ids, safetyString(rec, "finding_id")+" ("+ref+")")
			}
		}
		return store.Record{}, fmt.Sprintf("%s is pending in more than one session; report it by its finding id: %s",
			id, strings.Join(ids, ", "))
	}
	rec, ok := latestBlock(recs, refs[0], attempts[0])
	if !ok {
		return store.Record{}, fmt.Sprintf("%s (%s) has no finding in session %s", id, attempts[0].RuleID, refs[0])
	}
	return rec, ""
}

// latestBlock is the newest blocked or held finding of a's rule and match in
// one session.
func latestBlock(recs []store.Record, ref string, a allow.Attempt) (store.Record, bool) {
	var out store.Record
	found := false
	for _, rec := range recs {
		if rec.SessionRef != ref || safetyString(rec, "rule_id") != a.RuleID || !outcomeBlocked(safetyString(rec, "outcome")) {
			continue
		}
		if a.Fingerprint != "" && safetyString(rec, "fingerprint") != a.Fingerprint {
			continue
		}
		out, found = rec, true
	}
	return out, found
}

func appendSafetyFeedback(path string, fb safetyFeedback) error {
	line, err := json.Marshal(fb)
	if err != nil {
		return fmt.Errorf("encode feedback: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("feedback: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("feedback: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("feedback: write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("feedback: close %s: %w", path, err)
	}
	return nil
}
