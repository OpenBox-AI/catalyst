package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// A restore replaces the developer's personal rules (rules.yaml) and their
// compiled checks (rules.lock.yaml) wholesale. It is held to what `rules set`
// is held to: the preview names which rules it adds, removes or changes, and
// a restore that loosens any of them waits for the developer's out-of-band
// confirmation (confirmLasting) before a file is swapped.
//
// A restore never arms a rule. A rule it brings back whose action in force
// blocks or waits for approval comes back in probation, whatever status the
// backup recorded, and is armed again with `openbox rules arm`
// (restoredTransferRules). The preview, the confirmation and the installed
// files all carry that status.

// transferRulesCommand is the command the confirmation names.
const transferRulesCommand = "openbox desktop-transfer apply"

// errTransferRulesUnconfirmed: the installed rules loosen more than the
// developer confirmed, so the restore is rolled back.
var errTransferRulesUnconfirmed = errors.New("the restored rules loosen more than was confirmed")

// errTransferRulesArmed: the installed rules enforce a rule the restore
// brings back in probation, so the restore is rolled back.
var errTransferRulesArmed = errors.New("the restored rules arm a rule that comes back in probation")

// transferRuleChange names one personal rule: its id and a title, never its
// text, scope or check.
type transferRuleChange struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// transferRules is what a restore does to the developer's personal rules.
// Loosening is true when the restore removes or weakens a rule as
// ruleLoosening judges a `rules set` request.
type transferRules struct {
	Added     []transferRuleChange `json:"added"`
	Removed   []transferRuleChange `json:"removed"`
	Changed   []transferRuleChange `json:"changed"`
	Loosening bool                 `json:"loosening"`
}

// transferRuleFiles is one side of the comparison: a rule file and the
// lockfile that holds its compiled checks.
type transferRuleFiles struct {
	Rules string
	Lock  string
}

func transferRuleFilesIn(dir string) transferRuleFiles {
	file := filepath.Join(dir, localcore.UserRuleFile)
	return transferRuleFiles{Rules: file, Lock: rulelock.PathFor(file)}
}

// transferRuleTitleLimit bounds a rule's title in the preview.
const transferRuleTitleLimit = 80

// transferRuleTitle is a personal rule's title: personal rules have no title
// of their own, so it is the first line of the rule's text, cut to
// transferRuleTitleLimit characters.
func transferRuleTitle(r rulefile.V2Rule) string {
	title, _, _ := strings.Cut(strings.TrimSpace(r.Text), "\n")
	title = strings.TrimSpace(title)
	if runes := []rune(title); len(runes) > transferRuleTitleLimit {
		title = strings.TrimSpace(string(runes[:transferRuleTitleLimit-1])) + "…"
	}
	return title
}

// readTransferRules reads one side's rules as version-2 rules, with the
// lock entries a version-1 file converts to added to its lock; converted
// reports a version-1 file.
func readTransferRules(files transferRuleFiles, opts rulefile.Options) (rules []rulefile.V2Rule, lock rulelock.File, converted bool, err error) {
	lock, err = rulelock.Read(files.Lock)
	if err != nil {
		return nil, lock, false, err
	}
	rules, converted, err = readOrConvert(files.Rules, opts, &lock)
	return rules, lock, converted, err
}

// restoredTransferRules sets on incoming, next's rules checked by nextLock,
// the status each is installed with over existing, the current rules checked
// by currentLock (none when the current file cannot be read), and reports
// whether it changed one. A restore never arms a rule:
//   - a rule the backup does not enforce (probation, advisory, draft,
//     disabled) keeps the backup's status;
//   - a rule next holds exactly as current does, compiled check included, is
//     kept rather than restored, and keeps its status;
//   - any other rule the backup enforces comes back in probation when its
//     action in force blocks or waits for approval, as a new rule starts, or
//     when current holds it in probation; one that warns or asks stays
//     active.
func restoredTransferRules(incoming []rulefile.V2Rule, nextLock rulelock.File, existing []rulefile.V2Rule, currentLock rulelock.File) bool {
	changed := false
	for i, r := range incoming {
		if fileStatus(r.Status) != "active" {
			continue
		}
		idx := slices.IndexFunc(existing, func(old rulefile.V2Rule) bool { return old.ID == r.ID })
		if idx >= 0 && sameTransferRule(existing[idx], r) && transferRuleCheck(currentLock, r.ID) == transferRuleCheck(nextLock, r.ID) {
			continue
		}
		wasProbation := idx >= 0 && fileStatus(existing[idx].Status) == statusProbation
		if wasProbation || startsInProbation(r.OnViolation, transferRuleMethod(nextLock, r.ID)) {
			incoming[i].Status = statusProbation
			changed = true
		}
	}
	return changed
}

// readRestoredTransferRules reads next's rules as a restore installs them
// over current (restoredTransferRules), with next's lock. restored reports a
// status the restore rewrote, converted a version-1 next file.
func readRestoredTransferRules(current, next transferRuleFiles, opts rulefile.Options) (rules []rulefile.V2Rule, lock rulelock.File, restored, converted bool, err error) {
	rules, lock, converted, err = readTransferRules(next, opts)
	if err != nil {
		return nil, lock, false, false, err
	}
	existing, currentLock, _, err := readTransferRules(current, opts)
	if err != nil {
		// Rules that cannot be read keep nothing: every rule is restored.
		existing, currentLock = nil, rulelock.File{}
	}
	return rules, lock, restoredTransferRules(rules, lock, existing, currentLock), converted, nil
}

// stageRestoredTransferRules writes the staged personal rules in data as the
// restore installs them over home's (restoredTransferRules), before they are
// swapped in. A backup with no personal rule file stages nothing, and staged
// rules whose statuses stay as they are are left untouched.
func stageRestoredTransferRules(home, data string) error {
	next := transferRuleFilesIn(data)
	if _, err := os.Lstat(next.Rules); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	rules, lock, restored, converted, err := readRestoredTransferRules(transferRuleFilesIn(home), next, localcore.UserRuleOptions(home))
	if err != nil || !restored {
		return err
	}
	if converted {
		// The rules are written in version 2, whose checks live in the lock.
		raw, err := rulelock.Marshal(lock)
		if err != nil {
			return fmt.Errorf("stage restored rule checks: %w", err)
		}
		if err := os.WriteFile(next.Lock, raw, 0o600); err != nil {
			return fmt.Errorf("stage restored rule checks: %w", err)
		}
	}
	if err := os.WriteFile(next.Rules, rulefile.MarshalV2(rules), 0o600); err != nil {
		return fmt.Errorf("stage restored rules: %w", err)
	}
	return nil
}

// transferRuleCheck identifies the check a lock holds for rule id: its
// method, revision and key. Empty when the rule has no compiled check.
func transferRuleCheck(lock rulelock.File, id string) string {
	for _, e := range lock.Entries {
		if e.ID == id {
			return e.Method + "\x00" + e.CheckRevisionUID + "\x00" + e.Key
		}
	}
	return ""
}

// transferRuleMethod is how lock checks rule id ("" when it has no entry: the
// rule is not checked yet).
func transferRuleMethod(lock rulelock.File, id string) string {
	for _, e := range lock.Entries {
		if e.ID == id {
			return e.Method
		}
	}
	return ""
}

func sameTransferRule(a, b rulefile.V2Rule) bool {
	return a.Text == b.Text && sameSelector(a.Selector, b.Selector) && slices.Equal(a.ScopePaths, b.ScopePaths) && a.Status == b.Status &&
		a.Owner == b.Owner && a.OnViolation == b.OnViolation && a.Reference == b.Reference
}

// compareTransferRules is what replacing current with next does to the
// personal rules, and the loosening lines a confirmation names. Next's rules
// are compared as the restore installs them (restoredTransferRules). Each
// rule next keeps is judged by ruleLoosening as the `rules set` request that
// would write it, a changed compiled check as a check supplied with the
// rule, and each rule next drops as a removal. A current rule file that
// cannot be read loosens by being replaced; next must be readable.
func compareTransferRules(current, next transferRuleFiles, opts rulefile.Options) (transferRules, []string, error) {
	result := transferRules{Added: []transferRuleChange{}, Removed: []transferRuleChange{}, Changed: []transferRuleChange{}}
	incoming, nextLock, _, err := readTransferRules(next, opts)
	if err != nil {
		return result, nil, err
	}
	existing, currentLock, _, err := readTransferRules(current, opts)
	if err != nil {
		result.Loosening = true
		return result, []string{"replace personal rules OpenBox cannot read"}, nil
	}
	restoredTransferRules(incoming, nextLock, existing, currentLock)
	var loosens []string
	for _, r := range incoming {
		idx := slices.IndexFunc(existing, func(old rulefile.V2Rule) bool { return old.ID == r.ID })
		if idx < 0 {
			result.Added = append(result.Added, transferRuleChange{r.ID, transferRuleTitle(r)})
			continue
		}
		checkChanged := transferRuleCheck(currentLock, r.ID) != transferRuleCheck(nextLock, r.ID)
		if !checkChanged && sameTransferRule(existing[idx], r) {
			continue
		}
		result.Changed = append(result.Changed, transferRuleChange{r.ID, transferRuleTitle(r)})
		// An explicit scope, even "everything", so ruleLoosening judges the
		// restored scope rather than one placed from the text; an explicit
		// status, so a rule restored active is not read as "keep the current
		// status" (the restore writes the status restoredTransferRules set).
		req := setRequest{ID: r.ID, Text: r.Text, Scope: &ruleScope{Paths: r.ScopePaths, Selector: r.Selector}, Status: cmp.Or(r.Status, "active"),
			Owner: r.Owner, OnViolation: r.OnViolation, Reference: r.Reference}
		// A restored check brings its own method, which decides the action in
		// force of a rule that writes no on_violation (and a judged one asks).
		var outcome *celcheck.Outcome
		if checkChanged {
			req.Compiled = &compileView{}
			outcome = &celcheck.Outcome{Method: transferRuleMethod(nextLock, r.ID)}
		}
		lines, err := ruleLoosening(current.Rules, opts, req, outcome)
		if err != nil {
			return result, nil, err
		}
		for _, line := range lines {
			// The one line ruleLoosening writes without the rule's id is the
			// supplied check; name the rule it belongs to.
			if !strings.Contains(line, r.ID) {
				line = "replace the check of rule " + r.ID
			}
			loosens = append(loosens, line)
		}
	}
	for _, old := range existing {
		if slices.ContainsFunc(incoming, func(r rulefile.V2Rule) bool { return r.ID == old.ID }) {
			continue
		}
		result.Removed = append(result.Removed, transferRuleChange{old.ID, transferRuleTitle(old)})
		lines, err := ruleLoosening(current.Rules, opts, setRequest{ID: old.ID, Remove: true}, nil)
		if err != nil {
			return result, nil, err
		}
		loosens = append(loosens, lines...)
	}
	result.Loosening = len(loosens) > 0
	return result, loosens, nil
}

// confirmTransferRules compares the reviewed backup's personal rules with
// the current ones and, when the restore loosens any, asks the developer to
// confirm out of band, exactly as `rules set` does. It returns the loosening
// lines the developer confirmed, or the refusal: "preview_changed" for a
// stale review, "rules_loosening_unconfirmed" (with why) when the
// confirmation was declined or could not be shown. Nothing is changed.
func (a *app) confirmTransferRules(home string, opts transferArgs) (confirmed []string, code, message string) {
	if _, err := loadTransferPreview(opts); err != nil {
		return nil, "preview_changed", ""
	}
	_, loosens, err := compareTransferRules(transferRuleFilesIn(home),
		transferRuleFilesIn(filepath.Join(opts["--stage"], "data")), localcore.UserRuleOptions(home))
	if err != nil {
		return nil, "invalid_backup", ""
	}
	if len(loosens) == 0 {
		return nil, "", ""
	}
	if e := confirmLasting(a.stderr, transferRulesCommand,
		weakeningReason("loosen your OpenBox rules by restoring a backup", loosens)); e != nil {
		return nil, "rules_loosening_unconfirmed", e.message
	}
	return loosens, "", ""
}

// checkInstalledTransferRules runs inside the restore transaction, after the
// swap: the rules now installed, compared with the ones the transaction set
// aside, may loosen only what the developer confirmed, and may enforce no
// rule the restore brings back in probation. Anything more (the staged files
// changed after the confirmation) rolls the restore back.
func checkInstalledTransferRules(home string, confirmed []string) error {
	previous := filepath.Join(home, transferTransactionDir, "previous")
	before := transferRuleFiles{
		Rules: transferSavedPath(previous, localcore.UserRuleFile),
		Lock:  transferSavedPath(previous, "rules.lock.yaml"),
	}
	installed, opts := transferRuleFilesIn(home), localcore.UserRuleOptions(home)
	if _, _, armed, _, err := readRestoredTransferRules(before, installed, opts); err != nil {
		return err
	} else if armed {
		return errTransferRulesArmed
	}
	_, loosens, err := compareTransferRules(before, installed, opts)
	if err != nil {
		return err
	}
	for _, line := range loosens {
		if !slices.Contains(confirmed, line) {
			return errTransferRulesUnconfirmed
		}
	}
	return nil
}
