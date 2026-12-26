package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

const checksWrongUsage = "usage: openbox checks wrong <occurrence-id> [--reason <text>] [--json]"

// checksWrongMaxReason bounds the optional reason, as the safety report's.
const checksWrongMaxReason = safetyReportMaxReason

// checksWrongResult is what marking an interruption wrong did, in the words
// the CLI prints and the desktop shows.
type checksWrongResult struct {
	OccurrenceID string `json:"occurrence_id"`
	Check        string `json:"check"`
	Rule         string `json:"rule"`
	// Already is set when the interruption had been marked wrong before:
	// nothing is recorded twice.
	Already bool `json:"already,omitempty"`
	// Change names a demotion this answer caused.
	Change string `json:"change,omitempty"`
	// NeedsConfirmation is set when the mark meets the bar to step the check
	// back to monitor and that step-back was held for the developer's
	// confirmation: the mark is recorded, nothing was lowered.
	NeedsConfirmation bool `json:"needs_confirmation,omitempty"`
	// NotCounted is set when the mark is kept as a label but does not count
	// toward a mode (the approval key is not reachable).
	NotCounted bool   `json:"not_counted,omitempty"`
	Text       string `json:"text"`
}

// checksWrongMain is `openbox checks wrong`: the developer marks one
// interruption (a block, a question or a note, named by the occurrence the
// check traced for it, or a Catalyst hold called wrong in the agent's chat,
// named by its chat label's id) as one the check should not have made. It records the
// label through the same path as `ack ... wrong`: a check.label trace row the
// corpus export reads, and, for a safety check, a count toward its measured
// mode. The optional reason stays in feedback.log on this machine.
func checksWrongMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("openbox checks wrong", flag.ContinueOnError)
	fs.SetOutput(stderr)
	reason := fs.String("reason", "", "why it was wrong (kept on this machine, never exported)")
	asJSON := fs.Bool("json", false, "print the result as one machine-readable result event")
	readMode := noIngestFlag(fs)
	// Flags may follow the id.
	var id string
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--reason" || a == "-reason":
			// The reason's text is the flag's value, not the id.
			rest = append(rest, a)
			if i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
		case id == "" && !strings.HasPrefix(a, "-"):
			id = a
		default:
			rest = append(rest, a)
		}
	}
	if code, ok := parseFlags(fs, rest); !ok {
		return code
	}
	if id == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, checksWrongUsage)
		return exitUsage
	}
	// Only the developer marks an interruption wrong: a mark can step a check
	// back to monitor, so the governed agent never gets to.
	if err := agentSessionRefusal(os.Getenv); err != nil {
		fmt.Fprintf(stderr, "error: `openbox checks wrong`: %v\n", err)
		return exitError
	}
	text := strings.TrimSpace(*reason)
	if len([]rune(text)) > checksWrongMaxReason {
		fmt.Fprintf(stderr, "checks wrong: the reason is longer than %d characters\n", checksWrongMaxReason)
		return exitUsage
	}
	if *asJSON {
		return checksWrongJSON(id, text, readMode(), stdout, stderr, now)
	}
	res, err := checksWrong(id, text, readMode(), now)
	if err != nil {
		fmt.Fprintln(stderr, "checks wrong:", err)
		return exitError
	}
	fmt.Fprintln(stdout, res.Text)
	return exitOK
}

func checksWrongJSON(id, reason string, mode readindex.ReadMode, stdout, stderr io.Writer, now time.Time) int {
	mw := machine.NewWriter(stdout)
	res, err := checksWrong(id, reason, mode, now)
	if err != nil {
		fmt.Fprintln(stderr, "checks wrong:", err)
		_ = mw.Error("failed", err.Error(), map[string]any{"exit_code": exitError})
		return exitError
	}
	fields := map[string]any{"occurrence_id": res.OccurrenceID, "check": res.Check, "rule": res.Rule, "text": res.Text}
	if res.Already {
		fields["already"] = true
	}
	if res.Change != "" {
		fields["change"] = res.Change
	}
	if res.NeedsConfirmation {
		fields["needs_confirmation"] = true
	}
	if res.NotCounted {
		fields["not_counted"] = true
	}
	_ = mw.Result(true, fields)
	return exitOK
}

// heldBackNote is what a mark that did not count in full says. A mark that
// meets the bar to step a check back needs the developer's confirmation of
// that step, which the run may not have held: the mark is kept, nothing was
// lowered, and the output says so rather than reading as a plain success.
func heldBackNote(rule string, measured, counted, needsConfirmation bool) string {
	switch {
	case needsConfirmation:
		return "\nThis mark meets the bar to step " + rule + " back to monitor, but that needs your confirmation, which was not given: the check was not stepped back. Mark it again from a terminal to confirm."
	case measured && !counted:
		return "\nThe approval key is not reachable, so this mark is kept as a label but does not count toward the check's mode."
	}
	return ""
}

// checksWrong records the label for occurrence id. The count comes before the
// trace label, so a count that fails leaves the mark retryable instead of
// answering "already marked wrong" next time. A mark that would step a check
// back asks for the developer's confirmation first, as `safety set` to a lower
// mode does, and records nothing when it is refused.
func checksWrong(id, reason string, mode readindex.ReadMode, now time.Time) (checksWrongResult, error) {
	home, err := devconfig.Home()
	if err != nil {
		return checksWrongResult{}, err
	}
	db, _, err := openIndex(home, now, mode)
	if err != nil {
		return checksWrongResult{}, err
	}
	defer db.Close()
	needle := []byte(id)
	recs, _, err := traceRecords(db, readindex.TraceScan{Since: now.Add(-reviewMaxWindow), Until: now},
		func(line []byte) bool { return bytes.Contains(line, needle) }, nil)
	if err != nil {
		return checksWrongResult{}, err
	}
	var occ, chat constraints.CheckOccurrence
	var occAt, chatAt time.Time
	found, fromChat, labelled := false, false, false
	for _, rec := range recs {
		if o, ok := constraints.CheckOccurrenceOf(rec); ok && o.ID == id && o.Action != "" {
			occ, occAt, found = o, rec.TS, true
		}
		// A hold called wrong in the agent's chat is confirmed here, outside
		// it: the chat label stands for the Catalyst question it named.
		if l, ok := constraints.ChatWrongLabelOf(rec); ok && l.OccurrenceID == id {
			chat, chatAt, fromChat = chatLabelOccurrence(l), rec.TS, true
		}
		if l, ok := constraints.CheckLabelOf(rec); ok && l.OccurrenceID == id && l.Label == constraints.LabelFalse {
			labelled = true
		}
	}
	if !found && fromChat {
		occ, occAt, found = chat, chatAt, true
	}
	labelOnly := false
	if !found {
		// A local Jev disagreement can identify a reviewed interruption
		// without an issued check occurrence. Only the developer's explicit
		// answer creates a label. It cannot change a measured check mode.
		a, ok, err := db.DisputedInterruption(id, now)
		if err != nil {
			return checksWrongResult{}, err
		}
		if ok {
			occ = constraints.CheckOccurrence{ID: id, Check: constraints.LabelCheckSafety, Rule: a.RuleID}
			found, labelOnly = true, true
		}
	}
	if !found {
		return checksWrongResult{}, fmt.Errorf("no interruption %s in the local record; the desktop's This is wrong control, `openbox review --json` (quality.items) and `openbox review` (holds called wrong in chat) list the ids", id)
	}
	res := checksWrongResult{OccurrenceID: id, Check: occ.Check, Rule: occ.Rule}
	dir := store.Dir(home)
	measured := !labelOnly && occ.Check == constraints.LabelCheckSafety
	declines := consentDeclines.Load()
	if measured {
		check, would, err := settings.WouldDemote(dir, occ.Rule, id, occAt, now)
		if err != nil {
			return checksWrongResult{}, err
		}
		st, err := earned.Load(dir)
		if err != nil {
			return checksWrongResult{}, err
		}
		// Every mark that counts is a lasting answer: it stays in the check's
		// tally for the window and can step the check back. The developer confirms it out of band before it is
		// sealed (the macOS prompt, or on Windows the one consent window that
		// signs the record), and nothing is labelled while the answer is a
		// refusal. A mark that goes on without counting (the approval key is
		// unreachable, or a step-back that was not confirmed) is still
		// labelled, and reported as not_counted or needs_confirmation. A mark
		// already counted asks nothing again.
		if check != "" && !st.Marked(check, id) {
			what := fmt.Sprintf("mark this wrong, which counts toward %s's mode", check)
			if would {
				what = fmt.Sprintf("mark this wrong, which steps %s back to monitor", check)
			}
			e, release := confirmLastingRecords(os.Stderr, "openbox checks wrong", what)
			if e != nil {
				return checksWrongResult{}, fmt.Errorf("%s; nothing was recorded", e.message)
			}
			defer release()
		}
		measured = check != ""
	}
	counted, needsConfirmation, markAlready := true, false, false
	var changes []earned.Change
	if measured {
		// A mark the developer declined (or could not seal) fails the mark
		// itself: nothing is counted, and nothing below is written.
		mark, err := settings.MarkWrong(dir, occ.Rule, id, occAt, now)
		if consentDeclines.Load() != declines {
			return checksWrongResult{}, fmt.Errorf("`openbox checks wrong` was not confirmed in the OpenBox window: %s stays where it was and the mark is not labelled", occ.Rule)
		}
		if err != nil {
			return checksWrongResult{}, err
		}
		counted, changes, needsConfirmation, markAlready = mark.Counted, mark.Changes, mark.NeedsConfirmation, mark.Already
	}
	// The reason is kept before the label: a verdict nobody can explain is
	// worth less.
	if reason != "" && !labelled {
		if err := appendSafetyFeedback(filepath.Join(dir, safetyFeedbackFile), safetyFeedback{TS: now.UTC(), FindingID: id,
			SessionRef: occ.SessionRef, RuleID: occ.Rule, Report: "wrong", Reason: reason}); err != nil {
			return checksWrongResult{}, err
		}
	}
	// "Already marked" is true of the count where there is one: a label left
	// by a mark that never counted does not make a counted mark a repeat.
	if labelled && (!measured || markAlready) {
		res.Already = true
		res.Text = "OpenBox: this was already marked wrong; nothing was recorded again."
		return res, nil
	}
	if !labelled {
		label := constraints.CheckLabel{Provider: occ.Provider, SessionID: occ.SessionID, Check: occ.Check, OccurrenceID: id,
			Rule: occ.Rule, Tool: occ.Tool, Answer: constraints.DriftAckWrong, Grade: occ.Grade}
		constraints.EmitCheckLabel(label)
	}
	hookflow.TraceModeChanges(occ.Provider, occ.SessionID, changes)
	res.Text = "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine."
	res.NeedsConfirmation = needsConfirmation
	res.NotCounted = measured && !counted && !needsConfirmation
	res.Text += heldBackNote(occ.Rule, measured, counted, needsConfirmation)
	for _, c := range changes {
		if c.Kind == earned.Demotion {
			res.Change, res.Text = c.Kind, res.Text+"\n"+c.Summary()+"; openbox safety set "+c.Check+" <mode> pins it."
		}
	}
	return res, nil
}
