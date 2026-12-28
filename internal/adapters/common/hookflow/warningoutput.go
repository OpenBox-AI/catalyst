package hookflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

const (
	checkUnavailableNext = "Verify the action against the current goal and rules yourself. If the check keeps failing, run openbox doctor."
	verifyPolicyNext     = "Check the proposed action against the named policy and adjust it to comply if the finding applies."
)

// gateWarnings collects model messages for this hook. A prompt hook may also
// produce goal context, so merge its answer into one JSON document.
type gateWarnings struct {
	text    string
	trimmed bool
}

func (w *gateWarnings) Add(note string) {
	w.text = JoinNotes(w.text, note)
}

func (w *gateWarnings) Text() string {
	return w.text
}

// Match whole notices. A shorter warning can be a prefix of a different
// one, for example when two paths share the same initial characters.
func joinWarnings(pending, current string) string {
	if pending != "" && current != "" && strings.Contains("\n\n"+pending+"\n\n", "\n\n"+current+"\n\n") {
		return pending
	}
	return JoinNotes(pending, current)
}

func (w *gateWarnings) write(stdout io.Writer, hook string, raw []byte, limit WarningOutputPolicy) bool {
	line := bytes.TrimSpace(raw)
	if w.text != "" {
		warning := boundedWarningContext(redact(w.text))
		if limit.MaxBytes > 0 {
			line, w.trimmed = fitWarningContext(line, hook, warning, limit)
			if line == nil {
				return false
			}
		} else {
			line = attachContext(line, hook, warning)
		}
	}
	if len(line) == 0 {
		return true
	}
	if stdout == nil {
		return false
	}
	line = append(line, '\n')
	n, err := stdout.Write(line)
	return err == nil && n == len(line)
}

// fitWarningContext budgets the actual encoded line, including the newline.
// Warning text stays whole before we trim any existing goal context. Provider
// output fields beside additionalContext are copied without modification.
func fitWarningContext(raw []byte, hook, warning string, limit WarningOutputPolicy) ([]byte, bool) {
	maxBytes := limit.MaxBytes
	var output map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &output) != nil {
		return nil, false
	}
	if output == nil {
		output = map[string]json.RawMessage{}
	}
	var fields map[string]json.RawMessage
	if original := output["hookSpecificOutput"]; len(original) > 0 && json.Unmarshal(original, &fields) != nil {
		return nil, false
	}
	if fields == nil {
		hookName, _ := json.Marshal(hook)
		fields = map[string]json.RawMessage{"hookEventName": hookName}
	}
	var existing string
	_ = json.Unmarshal(fields["additionalContext"], &existing)
	// Control codes can cost six bytes each after JSON escaping and convey
	// no useful warning content. JSON syntax still escapes line endings,
	// tabs, quotes and backslashes normally.
	warning = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, warning)
	encode := func(context string) []byte {
		fields["additionalContext"] = marshalContextJSON(context)
		output["hookSpecificOutput"] = marshalContextJSON(fields)
		return marshalContextJSON(output)
	}
	line := encode(JoinNotes(warning, existing))
	if len(line)+1 < maxBytes {
		return line, false
	}
	best := encode(warning)
	if len(best)+1 >= maxBytes {
		// The provider can receive a complete bounded warning if the original
		// warning contains unusually escape-heavy text.
		replacement := limit.Activity.DeliverAgentNotices(AgentNotice{Kind: NoticeGap, Source: "delivery", Ref: "advisory-output-limit", Subject: hook, Reason: "The warning details exceed the harness's output limit.", Next: checkUnavailableNext, ReasonCode: "output_limit"})
		if replacement == "" && len(raw)+1 < maxBytes {
			return append([]byte{}, raw...), false
		}
		best = encode(replacement)
		if replacement == "" {
			warning = ""
		}
		if len(best)+1 >= maxBytes {
			return nil, false
		}
	}
	runes := []rune(existing)
	for low, high := 1, len(runes); low <= high; {
		mid := low + (high-low)/2
		candidate := encode(JoinNotes(warning, string(runes[:mid])))
		if len(candidate)+1 < maxBytes {
			best, low = candidate, mid+1
		} else {
			high = mid - 1
		}
	}
	return best, existing != ""
}

func marshalContextJSON(value any) []byte {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil
	}
	return bytes.TrimSuffix(body.Bytes(), []byte{'\n'})
}

// WriteWarning emits only model context. The matched values stay out of the
// warning and provider permission decisions remain entirely native.
func WriteWarning(stdout io.Writer, hook, warning string) ApplyResult {
	res := ApplyResult{WriteState: "empty"}
	if warning == "" || hook == "" || stdout == nil {
		return res
	}
	line := append(attachContext(nil, hook, TruncateBytes(redact(warning), warningContextBytes)), '\n')
	n, err := stdout.Write(line)
	res.WriteState, res.BytesExpected, res.BytesWritten = applicationWrite(len(line), n, err)
	res.Emitted = res.WriteState == "complete"
	res.Warned = res.Emitted
	return res
}

// advisoryFindingShown reports whether a warning carries one of Core's
// advisory constraint findings to the agent: a rule that warned, could not
// check the call, or names who resolves it.
func advisoryFindingShown(f client.ConstraintFinding) bool {
	return f.Reason == "warned" || f.Result == "unavailable" || f.Approver != ""
}

func evaluationWarning(a TraceActivity, dec decision.Decision, tool string, alreadyWarned func(string) bool) (string, bool) {
	e := dec.Evaluation
	ref := e.PolicyID
	if ref == "" {
		ref = "governance"
	}
	why, next := "", verifyPolicyNext
	switch {
	case dec.FailOpen:
		ref, why, next = "local-check-unavailable", "The local rule evaluation could not finish.", checkUnavailableNext
	case e.Verdict == client.VerdictBlock || e.Verdict == client.VerdictHalt || e.Verdict == client.VerdictRequireApproval || e.SelfApproval():
		why = "The local rule evaluation flagged this proposed action."
	case e.Guardrail != nil && !e.Guardrail.Passed:
		why = "The local guardrail check found a possible issue."
	}

	if why != "" && !dec.FailOpen && e.ConstraintDecision == nil && e.Reason != "" && (e.Guardrail == nil || e.Guardrail.Passed) {
		why += " " + TruncateBytes(redact(strings.TrimSpace(e.Reason)), 650)
	}
	note := ""
	cd := e.ConstraintDecision
	hasRuleDetails := cd != nil && len(cd.Unresolved) > 0
	if why != "" && !hasRuleDetails {
		notice := findingNotice("rule", ref, tool, why, next)
		if dec.FailOpen {
			notice.Kind, notice.ReasonCode = NoticeGap, "rules_not_checked"
		}
		note = a.DeliverAgentNotices(notice)
		if e.Guardrail != nil && !e.Guardrail.Passed {
			findingRef := a.decisionFindingRef("security", "guardrail", ReasonTypes(e.Guardrail.Reasons))
			a.decisionFinding(findingRef, "security", "guardrail")
			note = decisionRefNote(note, findingRef)
		}
	}
	warned := note != ""
	if cd != nil {
		addFinding := func(f client.ConstraintFinding) {
			warned = warned || f.Result != "unavailable"
			if f.Result != "unavailable" && alreadyWarned != nil && alreadyWarned(f.RuleUID) {
				return
			}
			ref := f.RuleUID
			if ref == "" {
				ref = f.FindingID
			}
			reason := "The action may violate rule " + f.Label + "."
			next := verifyPolicyNext
			if f.Result == "unavailable" {
				reason, next = "Rule "+f.Label+" could not check this action.", checkUnavailableNext
			}
			subject := tool
			if f.Path != "" {
				subject += " at " + TruncateBytes(f.Path, 320)
			}
			notice := findingNotice("rule", ref, subject, reason, next)
			if f.Result == "unavailable" {
				notice.Kind, notice.ReasonCode = NoticeGap, "rules_not_checked"
			}
			warning := a.DeliverAgentNotices(notice)
			if f.RuleUID != "" && f.Result == "violation" {
				findingRef := a.decisionFindingRef("rule", f.RuleUID, f.RuleRevisionUID+":"+f.Path)
				a.decisionFinding(findingRef, "rule", f.RuleUID)
				warning = decisionRefNote(warning, findingRef)
			}
			note = JoinNotes(note, warning)
		}
		for _, finding := range cd.Unresolved {
			addFinding(finding)
		}
		for _, finding := range cd.Advisory {
			if advisoryFindingShown(finding) {
				addFinding(finding)
			}
		}
	}
	if len(dec.RedactionCategories) != 0 {
		warning := a.DeliverAgentNotices(findingNotice("security", "secret-redaction", tool,
			"The check detected possible secrets ("+strings.Join(dec.RedactionCategories, ", ")+").",
			"Verify the match and replace any secret values with environment or secret-manager references before persisting them."))
		ref := a.decisionFindingRef("security", "secret-redaction", strings.Join(dec.RedactionCategories, ","))
		a.decisionFinding(ref, "security", "secret-redaction")
		note = JoinNotes(note, decisionRefNote(warning, ref))
	}
	return note, warned || note != ""
}

func (g EnforceGate) applyPersonalAdvisory(a TraceActivity, dec decision.Decision, target EnforceTarget) ApplyResult {
	note, warned := evaluationWarning(a, dec, target.ToolName(), g.AlreadyWarned)
	result := ApplyResult{Warned: note != "" || (warned && dec.Evaluation.WouldBlock()), WriteState: "empty"}
	if note != "" && g.Warn != nil {
		g.Warn(note)
	}
	if g.Record != nil {
		g.Record(dec, result)
	}
	return result
}

type sessionWarningOutput struct {
	bytes.Buffer
	required            bool
	afterWrite          func(bool)
	finish              func()
	finished, delivered bool
	contextTrimmed      bool
}

// WarningOutputPolicy describes the native receiver's context and size limits.
type WarningOutputPolicy struct {
	Activity       TraceActivity
	MaxBytes       int
	AcceptsContext func([]byte) bool
}

// WithSessionWarnings uses the context on a supported event, or queues the
// warning for a later model-facing event in the same provider session.
func WithSessionWarnings(stdout io.Writer, logger *log.Logger, hook, provider, session string, supported bool, policy ...WarningOutputPolicy) (io.Writer, func(string), func()) {
	var warnings gateWarnings
	if !supported {
		return stdout, warnings.Add, func() { queueWarnings(logger, provider, session, warnings.Text()) }
	}
	var limit WarningOutputPolicy
	if len(policy) > 0 {
		limit = policy[0]
	}
	var body sessionWarningOutput
	body.finish = sync.OnceFunc(func() {
		written := false
		deliver := func(notes string) bool {
			combined := gateWarnings{text: notes}
			written = combined.write(stdout, hook, body.Bytes(), limit)
			body.contextTrimmed = combined.trimmed
			return written
		}
		if limit.AcceptsContext != nil && !limit.AcceptsContext(body.Bytes()) {
			// Deliver a closed native response intact. A later model-facing
			// hook can receive the outstanding context.
			var plain gateWarnings
			written = plain.write(stdout, hook, body.Bytes(), limit)
			queueWarnings(logger, provider, session, warnings.Text())
		} else if !withWarningQueue(logger, provider, session, func(path string) error {
			pending, err := readWarningQueue(path, warningCutoff(time.Now()))
			if err != nil {
				return err
			}
			notes := joinWarnings(pending, warnings.Text())
			if len(notes) > warningContextBytes {
				deliver(warnings.Text())
				return nil
			}
			if deliver(notes) && pending != "" {
				if err := os.Remove(path); err != nil {
					logger.Printf("warning queue cleanup: %v", err)
				}
			}
			return nil
		}) {
			deliver(warnings.Text())
		}
		body.finished, body.delivered = true, written
		if body.afterWrite != nil {
			body.afterWrite(written)
		}
		if !written {
			if body.required {
				err := errors.New("could not deliver the required hook response")
				logger.Print(err)
				panic(Fault{Cause: err})
			}
			logger.Printf("warning context could not be written")
			queueWarnings(logger, provider, session, warnings.Text())
		}
	})
	return &body, warnings.Add, body.finish
}

const warningContextBytes = 6000
const warningQueueBytes = warningContextBytes
const warningQueueFileLimit = 1024

// boundedWarningContext preserves whole findings when several have to
// share one model context field.
func boundedWarningContext(value string) string {
	if len(value) <= warningContextBytes {
		return value
	}
	if cut := strings.LastIndex(value[:warningContextBytes], warningBoundary); cut > 0 {
		return value[:cut]
	}
	// Standalone source fragments without a warning boundary still follow
	// the same transport byte cap.
	return TruncateBytes(value, warningContextBytes)
}

func warningCutoff(now time.Time) time.Time {
	return devconfig.RetentionStartDay(now, devconfig.RetentionDays())
}

func queueWarnings(logger *log.Logger, provider, session, notes string) {
	if notes == "" {
		return
	}
	now := time.Now()
	var dir string
	withWarningQueue(logger, provider, session, func(path string) error {
		dir = filepath.Dir(path)
		old, err := readWarningQueue(path, warningCutoff(now))
		if err != nil {
			return err
		}
		notes = boundedWarningContext(redact(notes))
		note := joinWarnings(old, notes)
		if note == old {
			return nil
		}
		if len(note) > warningQueueBytes {
			note = notes
		}
		return atomicWriteFile(path, []byte(note), 0o600)
	})
	if dir != "" {
		pruneWarningQueue(logger, dir, warningCutoff(now))
	}
}

func readWarningQueue(path string, cutoff time.Time) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.ModTime().Before(cutoff) {
		if err := f.Close(); err != nil {
			return "", err
		}
		return "", os.Remove(path)
	}
	b, err := io.ReadAll(io.LimitReader(f, warningQueueBytes))
	return string(b), err
}

func withWarningQueue(logger *log.Logger, provider, session string, work func(string) error) bool {
	if provider == "" || session == "" {
		return false
	}
	home, err := devconfig.Home()
	if err != nil {
		return false
	}
	dir := filepath.Join(home, "warning-delivery")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		logger.Printf("warning queue: %v", err)
		return false
	}
	digest := sha256.Sum256([]byte(provider + "\x00" + session))
	path := filepath.Join(dir, hex.EncodeToString(digest[:16]))
	lock := warningQueueStripe(dir, digest[0])
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 5*time.Millisecond)
	if err != nil || !locked {
		logger.Printf("warning queue lock unavailable")
		return false
	}
	defer lock.Unlock()
	if err := work(path); err != nil {
		logger.Printf("warning queue: %v", err)
		return false
	}
	return true
}

func warningQueueStripe(dir string, leadingByte byte) *flock.Flock {
	return flock.New(filepath.Join(dir, fmt.Sprintf(".lock-%02x", leadingByte%64)))
}

// pruneWarningQueue expires delivery files on the existing OpenBox retention
// window and caps retained undelivered sessions separately from finding
// history. It releases the global prune lock without waiting for a busy
// session stripe, which may belong to a hook delivering that warning.
func pruneWarningQueue(logger *log.Logger, dir string, cutoff time.Time) {
	prune := flock.New(filepath.Join(dir, ".prune"))
	if locked, err := prune.TryLock(); err != nil || !locked {
		return
	}
	defer prune.Unlock()
	entries, err := os.ReadDir(dir)
	if err != nil {
		logger.Printf("warning queue cleanup: %v", err)
		return
	}
	type entry struct {
		name string
		when time.Time
		lead byte
	}
	var files []entry
	for _, f := range entries {
		id, err := hex.DecodeString(f.Name())
		if err != nil || len(id) != 16 || !f.Type().IsRegular() {
			continue
		}
		if info, err := f.Info(); err == nil {
			files = append(files, entry{f.Name(), info.ModTime(), id[0]})
		}
	}
	slices.SortFunc(files, func(a, b entry) int { return a.when.Compare(b.when) })
	keep := len(files)
	for _, f := range files {
		if keep <= warningQueueFileLimit && !f.when.Before(cutoff) {
			break
		}
		stripe := warningQueueStripe(dir, f.lead)
		if locked, err := stripe.TryLock(); err != nil || !locked {
			continue
		}
		path := filepath.Join(dir, f.name)
		if info, err := os.Stat(path); err == nil && info.ModTime().Equal(f.when) {
			if err := os.Remove(path); err == nil {
				keep--
			} else {
				logger.Printf("warning queue cleanup: %v", err)
			}
		}
		_ = stripe.Unlock()
	}
}
