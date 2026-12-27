package hookflow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/session"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/sink"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The safety gate runs the ATR verdict before session constraints and
// records content-free findings through the existing safety sink.

// SafetyInput is one call the safety gate checks: a tool call (Tool set) or
// a typed prompt (Tool empty, Prompt set).
type SafetyInput struct {
	// AfterReply receives work to run once the hook has answered. Nil runs
	// it when the gate returns.
	AfterReply    func(func())
	offline       bool
	offlinePolicy func(string) (settings.Settings, error)
	pass          *securityDecision
	// DeferCatalystVerdict collects pre-action security findings for the combined native response.
	DeferCatalystVerdict bool
	Personal             bool // explicit lane or bound hook mode
	Activity             TraceActivity
	Provider             string // "claude-code" or "codex"
	SessionRef           string // the provider session id: the pending file and findings key
	Contract             OutputContract
	Tool                 string
	Input                json.RawMessage
	Prompt               string
	Cwd                  string
	// ProjectRoot keys an always grant: the directory the session works in.
	ProjectRoot string
	ToolUseID   string
	// PermissionMode is the harness's permission mode for the call
	// (default, acceptEdits, bypassPermissions, ...): the session rules
	// read whether anybody was asked.
	PermissionMode string
	// Delivery, in cloud mode, stamps each finding with the coordinates the
	// hook drains it to core under. Nil keeps findings local.
	Delivery *store.Delivery
}

// safetyGateFailedText is the deny a safety gate that could not finish
// renders: a call is never let through because the check broke.
const safetyGateFailedText = "OpenBox blocked this call: the safety check failed (unavailable), so it could not be checked. Retry; if this keeps happening, run `openbox doctor`."

// safetySink is where findings go: the local sink in standalone; in cloud
// mode the journal the hook drains to core (see SafetyInput.Delivery).
var safetySink = func(in SafetyInput, dir string) sink.Sink {
	if in.Personal || in.Delivery == nil || devconfig.Standalone() {
		return sink.Local{Dir: dir}
	}
	return sink.Cloud{Dir: dir, Origin: in.Delivery.Origin, RunID: in.Delivery.RunID, RunGeneration: in.Delivery.Generation}
}

// safetyBlockList is the release block list; a test substitutes its own.
var safetyBlockList = blocklist.Release

// TeamBlockList is the organisation's signed block list from a verified
// cloud bundle: its version and the rule ids this device runs from it
// (sync-eligible, pattern-matched, within the cap).
type TeamBlockList struct {
	Version int64
	Rules   []string
}

var (
	teamBlockListMu  sync.Mutex
	teamBlockListSrc func() (*TeamBlockList, error)
)

// RegisterTeamBlockList sets where the team's block list comes from; nil
// removes it. Standalone never reads it.
func RegisterTeamBlockList(fn func() (*TeamBlockList, error)) {
	teamBlockListMu.Lock()
	defer teamBlockListMu.Unlock()
	teamBlockListSrc = fn
}

// teamBlockList is the registered team list, or nil (standalone, none
// registered, none signed, or the bundle could not be read; the last is
// logged and the release list still runs).
func teamBlockList(logger *log.Logger) *TeamBlockList {
	if devconfig.Standalone() {
		return nil
	}
	teamBlockListMu.Lock()
	fn := teamBlockListSrc
	teamBlockListMu.Unlock()
	if fn == nil {
		return nil
	}
	l, err := fn()
	if err != nil {
		logger.Printf("safety: the team block list is not loaded: %v", err)
		return nil
	}
	return l
}

// BundlePosture is the signed team bundle's state as posture reports it.
type BundlePosture struct {
	Pinned bool
	State  string // fresh, stale or missing
	Age    time.Duration
}

var (
	bundlePostureMu  sync.Mutex
	bundlePostureSrc func() BundlePosture
)

// RegisterBundlePosture sets where posture reads the bundle state; nil
// removes it (posture then reports no pin and no bundle).
func RegisterBundlePosture(fn func() BundlePosture) {
	bundlePostureMu.Lock()
	defer bundlePostureMu.Unlock()
	bundlePostureSrc = fn
}

func bundlePosture() BundlePosture {
	bundlePostureMu.Lock()
	fn := bundlePostureSrc
	bundlePostureMu.Unlock()
	if fn == nil {
		return BundlePosture{State: "missing"}
	}
	return fn()
}

// blockListEngine holds the release list (loaded once per process), the
// ATR catalogue, and one compiled block list per distinct rule set.
var blockListEngine = struct {
	once    sync.Once
	release []string
	cat     *atr.Catalogue
	mu      sync.Mutex
	engines map[string]*builtBlockList
}{}

// builtBlockList is one compiled block list and the rules it actually runs:
// the joined set, or the release list alone when the joined set did not
// compile.
type builtBlockList struct {
	engine *atr.Sync
	rules  map[string]bool
}

// newBlockListSync compiles a rule set; a variable so a test can make a
// joined set fail.
var newBlockListSync = atr.NewSync

func resetBlockListForTest() {
	blockListEngine.once = sync.Once{}
	blockListEngine.release, blockListEngine.cat, blockListEngine.engines = nil, nil, nil
}

// blockListRules is the release list's rules followed by the team list's,
// without repeats, at most atr.MaxSyncRules: the release list keeps its
// place when the two together are over the cap.
func blockListRules(release []string, team *TeamBlockList) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ids []string) {
		for _, id := range ids {
			if !seen[id] && len(out) < atr.MaxSyncRules {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	add(release)
	if team != nil {
		add(team.Rules)
	}
	return out
}

// loadBlockList returns the compiled block list (the release list joined by
// the team's signed list in cloud mode), or nil when it is empty or cannot
// be loaded. A list that fails its signature or names a rule the hook may
// not run is a defective build: it is logged and skipped, because denying
// every call for it would leave the developer no way forward.
func loadBlockList(logger *log.Logger, team *TeamBlockList) (*atr.Sync, *atr.Catalogue, string) {
	b, cat := buildBlockList(logger, team)
	if b == nil {
		return nil, nil, ""
	}
	return b.engine, cat, atr.CorpusVersion()
}

// buildBlockList compiles the release list joined by team, once per rule
// set. When the joined set does not compile, the release list runs alone:
// its enforcement must never depend on the team's input. The reason is
// logged.
func buildBlockList(logger *log.Logger, team *TeamBlockList) (*builtBlockList, *atr.Catalogue) {
	blockListEngine.once.Do(func() {
		list, err := safetyBlockList()
		if err != nil {
			logger.Printf("safety: the release block list is not loaded: %v", err)
		} else {
			blockListEngine.release = list.Rules
		}
		cat, err := atr.LoadCatalogue()
		if err != nil {
			logger.Printf("safety: the block list is not loaded: %v", err)
			return
		}
		blockListEngine.cat = cat
	})
	if blockListEngine.cat == nil {
		return nil, nil
	}
	rules := blockListRules(blockListEngine.release, team)
	if len(rules) == 0 {
		return nil, nil
	}
	key := strings.Join(rules, ",")
	blockListEngine.mu.Lock()
	defer blockListEngine.mu.Unlock()
	if b := blockListEngine.engines[key]; b != nil {
		return b, blockListEngine.cat
	}
	s, err := newBlockListSync(rules)
	if err != nil && team != nil && len(blockListEngine.release) > 0 {
		logger.Printf("safety: the team block list (version %d) does not compile with the release list, so only the release list runs: %v",
			team.Version, err)
		rules = blockListRules(blockListEngine.release, nil)
		s, err = newBlockListSync(rules)
	}
	if err != nil {
		logger.Printf("safety: the block list is not loaded: %v", err)
		return nil, nil
	}
	b := &builtBlockList{engine: s, rules: make(map[string]bool, len(rules))}
	for _, id := range rules {
		b.rules[id] = true
	}
	if blockListEngine.engines == nil {
		blockListEngine.engines = map[string]*builtBlockList{}
	}
	blockListEngine.engines[key] = b
	return b, blockListEngine.cat
}

// enforcedTeamBlockList is the team's signed list version and how many of
// its rules the compiled block list actually runs. A version is only worth
// reporting when that count is above zero.
func enforcedTeamBlockList(logger *log.Logger) (version int64, enforced int) {
	team := teamBlockList(logger)
	if team == nil {
		return 0, 0
	}
	b, _ := buildBlockList(logger, team)
	if b == nil {
		return team.Version, 0
	}
	for _, id := range team.Rules {
		if b.rules[id] {
			enforced++
		}
	}
	return team.Version, enforced
}

// SafetyResult is what the safety gate decided for one call.
type SafetyResult struct {
	// Preserve scan completion even when self-protection replaces the verdict.
	shellChecked     bool
	CatalystSecurity *RuntimeATRDecision
	Warning          string
	// Denied: the gate wrote the refusal and owns stdout.
	Denied bool
	// Private: the call's content must not leave this machine. Set when a
	// secret or personal-data check matched (whatever the developer later
	// allowed) and when the gate could not finish, so content it could not
	// check is never sent.
	Private bool
	// Outcome is the one finding the parent event carries
	// (openbox_safety_outcome): a blocking finding first. Nil when nothing
	// was recorded.
	Outcome map[string]any
}

// SafetyGate applies independent self-protection and then the ATR runtime verdict.
func SafetyGate(ctx context.Context, logger *log.Logger, stdout io.Writer, in SafetyInput) (res SafetyResult) {
	if in.Activity.InvocationID == "" {
		private := in.Activity.ContentPrivate
		in.Activity = TraceActivityFrom(ctx)
		in.Activity.ContentPrivate = private || in.Activity.ContentPrivate
	}
	// What the gate decides about the action's content does not make the
	// session private: a hard block's confirmation may still show the
	// action, redacted, unless it was private before the gate ran.
	sessionPrivate := in.Activity.ContentPrivate
	in.pass = hookDecision(in, logger)
	in.pass.afterReply = in.AfterReply
	defer func() {
		// Adapters withhold legacy Personal replies after this gate returns.
		// An audit must honor that decision before it leaves the hook.
		if res.Private || sessionPrivate || (in.Personal && in.Tool == "" && IsLegacyApprovalReply(in.Prompt)) {
			in.pass.audit = nil
		}
		verdict := in.pass.finish()
		if res.CatalystSecurity != nil {
			res.CatalystSecurity.actionShown = !sessionPrivate
			res.CatalystSecurity.verdict = verdict
		}
	}()
	w := &countingWriter{w: stdout}
	defer func() {
		if r := recover(); r != nil {
			a := in.pass.gateFailure(in.Personal && !in.DeferCatalystVerdict)
			if in.DeferCatalystVerdict {
				logger.Print("safety: pre-action check could not finish")
				res = catalystSecurityUnavailable()
				return
			}
			if !a.Stops() {
				logger.Printf("safety: check could not finish: %v", r)
				res = safetyUnavailable(in)
				return
			}
			logger.Printf("safety: the safety gate panicked, denying the call: %v\n%s", r, debug.Stack())
			res = SafetyResult{Denied: w.n > 0 || writeSafetyLine(w, logger, in, DecisionDeny, safetyGateFailedText, safetyFailedNotice), Private: true}
		}
	}()
	return safetyGate(ctx, w, logger, in)
}

// failed is the result of a gate that could not finish: denied, private.
func failed(denied bool) SafetyResult { return SafetyResult{Denied: denied, Private: true} }

func safetySubject(in SafetyInput) string {
	if in.Tool == "" {
		return "the submitted prompt"
	}
	return in.Tool
}

func safetyUnavailable(in SafetyInput) SafetyResult {
	return SafetyResult{Private: true, Warning: in.Activity.deliverNotices(in.Personal, AgentNotice{Kind: NoticeGap, Source: "security", Ref: "safety-unavailable", Subject: safetySubject(in),
		Reason: "The safety check could not evaluate the action.", Next: checkUnavailableNext, ReasonCode: "safety_unavailable"})}
}

func (in SafetyInput) resolvePolicy(dir string) (settings.Settings, error) {
	if in.offline && in.offlinePolicy != nil {
		return in.offlinePolicy(dir)
	}
	return settings.Resolve(dir)
}

func safetyGate(ctx context.Context, stdout io.Writer, logger *log.Logger, in SafetyInput) SafetyResult {
	var protected *RuntimeATRDecision
	unavailable := func(decision string) SafetyResult {
		a := in.pass.gateFailure(in.Personal && !in.DeferCatalystVerdict)
		if in.DeferCatalystVerdict {
			return catalystSecurityUnavailable()
		}
		if !a.Stops() {
			return safetyUnavailable(in)
		}
		return failed(writeSafetyLine(stdout, logger, in, decision, safetyGateFailedText, safetyFailedNotice))
	}
	home, err := devconfig.Home()
	if err != nil {
		logger.Printf("safety: %v", err)
		return unavailable(DecisionDeny)
	}
	dir := store.Dir(home)
	in.pass.dir = dir
	s, err := in.resolvePolicy(dir)
	if err != nil {
		logger.Printf("safety: settings: %v", err)
		return unavailable(decisionFor(in))
	}
	for _, line := range s.Ignored {
		logger.Printf("safety: %s", line)
	}
	in.pass.configure(dir, s, in.Personal)
	if in.offline && in.offlinePolicy != nil {
		in.pass.input.Deployment = "managed"
	}
	// Self-protection runs whether or not the other checks are on, under
	// its own mode: Block refuses the change, Warn lets it through with a
	// warning, Off skips it. Lowering it from Block needs the developer's
	// confirmation (settings seal), so an agent cannot switch it off first.
	var protectedWarning *CatalystActionCheck
	if in.Tool != "" {
		if bad, v := selfTamperViolation(in.Tool, in.Input, in.Cwd, home, in.Personal || devconfig.Standalone()); bad {
			mode := hookCheckMode(s, in.Personal, builtin.CheckSelfProtection)
			outcome := checkTrace(in.pass.add(selfProtectionFinding(v.Rule)))
			traceCheckDecision(&in.Activity, "", "", builtin.CheckSelfProtection, mode, outcome, v.Rule)
			switch {
			case outcome == outcomeBlock && in.DeferCatalystVerdict:
				protected = &RuntimeATRDecision{Baseline: atr.VerdictDeny, Final: atr.VerdictDeny, Source: "self_protection", DecidingRule: v.Rule, Reason: selfProtectionText(in.Tool, v), NonOverridable: true, selfUnread: v.Unread}
				in.Activity.ContentPrivate = true
			case outcome == outcomeBlock:
				trace.Emit(trace.Record{SessionID: in.SessionRef, Stage: trace.StageGateVerdict, Outcome: "local_deny",
					Detail: map[string]any{"source": "safety", "kind": "self_ack"}})
				return SafetyResult{Denied: writeSafetyLine(stdout, logger, in, DecisionDeny, selfProtectionText(in.Tool, v), selfProtectionNotice(v),
					constraints.CheckOccurrence{ID: constraints.NewCheckOccurrenceID(), Provider: in.Provider,
						SessionID: in.SessionRef, Check: constraints.LabelCheckSafety, Rule: v.Rule, Action: "block", Stage: "pre_tool"})}
			case outcome == outcomeWarn && in.DeferCatalystVerdict:
				in.Activity.ContentPrivate = true
				protectedWarning = &CatalystActionCheck{Group: "security", RuleUID: v.Rule, Method: "protection", Verdict: catalystAllow, Advisory: true,
					Reason: selfProtectionWarnReason, next: guidedNext(selfCorrectable(v.Rule, v.Unread))}
			case outcome == outcomeWarn:
				o := constraints.CheckOccurrence{ID: constraints.NewCheckOccurrenceID(), Provider: in.Provider,
					SessionID: in.SessionRef, Check: constraints.LabelCheckSafety, Rule: v.Rule, Action: "note", Stage: "pre_tool"}
				constraints.EmitCheckOccurrence(o)
				ref := in.Activity.decisionFindingRef("security", v.Rule, "self_protection")
				in.Activity.decisionFinding(ref, "security", v.Rule)
				note := in.Activity.DeliverAgentNotices(findingNotice("security", v.Rule, in.Tool, selfProtectionWarnReason,
					cmp.Or(guidedNext(selfCorrectable(v.Rule, v.Unread)),
						"Verify the target and its effect. Keep changes outside OpenBox's protected configuration and use the documented commands for intentional settings changes.")))
				return SafetyResult{Private: true, Warning: decisionRefNote(note, ref)}
			}
		}
	}
	if !s.Enabled && !in.DeferCatalystVerdict {
		return SafetyResult{}
	}
	// The inventory uses the session root for transport observations.
	if in.Tool != "" {
		if err := writeSessionRoot(dir, in.SessionRef, in.ProjectRoot); err != nil {
			logger.Printf("safety: session root: %v", err)
		}
	}
	userHome, err := os.UserHomeDir()
	if err != nil || userHome == "" {
		logger.Printf("safety: cannot locate the user's home directory: %v", err)
		return unavailable(decisionFor(in))
	}
	if _, _, ok := check.SplitMCP(in.Tool); ok {
		mergeMCPDefinitions(logger, dir)
	}
	run := safetyRun{in: in, home: home, dir: dir, userHome: userHome, settings: s, logger: logger}
	res := run.enforceATR(ctx, stdout)
	if protected != nil {
		protected.receipt = res.CatalystSecurity.receipt
		protected.checks = append(res.CatalystSecurity.checks, CatalystActionCheck{Group: "security", RuleUID: protected.DecidingRule, Method: "protection", Verdict: catalystDeny, Reason: protected.Reason, selfUnread: protected.selfUnread})
		res.CatalystSecurity = protected
	}
	if protectedWarning != nil && res.CatalystSecurity != nil {
		res.CatalystSecurity.checks = append(res.CatalystSecurity.checks, *protectedWarning)
		res.Private = true
	}
	return res
}

// selfProtectionWarnReason is what an agent is told about a change to
// OpenBox's protected configuration that self-protection only watches.
const selfProtectionWarnReason = "The action may change protected OpenBox settings or state. OpenBox self-protection is set to Warn, so it was not blocked."

func parentOutcome(recs []store.Record) map[string]any {
	var pick *store.Record
	for i := range recs {
		o, _ := recs[i].Safety["outcome"].(string)
		if o == "blocked" || o == "held" {
			pick = &recs[i]
			break
		}
		if pick == nil {
			pick = &recs[i]
		}
	}
	if pick == nil {
		return nil
	}
	return map[string]any{"finding_id": pick.Safety["finding_id"], "rule_id": pick.Safety["rule_id"], "outcome": pick.Safety["outcome"]}
}

// decisionFor is the refusal a call's contract renders: deny for a tool
// call, block (a held prompt) for a typed prompt.
func decisionFor(in SafetyInput) string {
	if in.Tool == "" {
		return promptDecisionBlock
	}
	return DecisionDeny
}

// safetyFailedNotice is what the developer is told when the safety check
// could not finish and the call was refused for it.
var safetyFailedNotice = Notice{Kind: NoticeBlock, Cause: "the safety check could not finish",
	Detail: "Retry; if this keeps happening, run `openbox doctor`."}

func writeSafetyLine(stdout io.Writer, logger *log.Logger, in SafetyInput, decision, text string, n Notice, occurrences ...constraints.CheckOccurrence) bool {
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() { in.Activity.AppliedGovernance(decision, "safety", application) }()
	line, applied := withDefaultNotice(in.Contract, n).Render(decision, text, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return false
	}
	written, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, written, err)
	if err != nil {
		logger.Printf("safety: write deny: %v", err)
		return written > 0 // a torn line still owns stdout
	}
	application.Decision, application.Emitted = applied, true
	if written == len(line)+1 {
		for _, occurrence := range occurrences {
			constraints.EmitCheckOccurrence(occurrence)
			MeasureInterruption(occurrence, time.Now())
		}
	}
	return true
}

// safetyHit is one result with what the gate needs to decide it.
type safetyHit struct {
	proofs []string
	check.Result
	mode     string
	category string
	corpus   string
	// onUnknown is what the check declares an unknown result does.
	onUnknown check.OnUnknown
	// reference is the check's OWASP reference ("" for none); checkpoint
	// overrides the call's own (tool_call, ai_request) for the checks that
	// run at another (inventory, session).
	reference  string
	checkpoint string
}

// owaspReference is the first OWASP Top 10 for LLM reference of a check.
func owaspReference(refs []string) string {
	for _, r := range refs {
		if strings.HasPrefix(r, "LLM") {
			return "OWASP " + r
		}
	}
	return ""
}

type safetyRun struct {
	in        SafetyInput
	home      string // the OpenBox home
	dir       string // the safety directory under the OpenBox home
	userHome  string // the developer's home directory, for path checks
	settings  settings.Settings
	logger    *log.Logger
	requestID string
	source    string
}

func (r *safetyRun) checkInput() check.Input {
	return builtin.Input(r.in.Tool, r.in.Input, r.in.Prompt, r.in.Cwd, r.userHome)
}

// fingerprinter keys matches with the device key, created only when a
// check first has something to key.
func (r *safetyRun) fingerprinter() check.Fingerprinter {
	var (
		once sync.Once
		dev  *store.Device
		err  error
	)
	return func(kind, match string) (string, string, error) {
		once.Do(func() { dev, err = store.EnsureDevice(r.dir) })
		if err != nil {
			return "", "", err
		}
		fp, keyID := dev.Fingerprint(kind, match)
		return fp, keyID, nil
	}
}

func (r *safetyRun) urlSeen(fp check.Fingerprinter) secrets.URLSeen {
	if !store.ValidSessionRef(r.in.SessionRef) {
		return nil
	}
	var (
		once sync.Once
		st   session.State
		err  error
	)
	return func(value string) bool {
		once.Do(func() { st, err = session.Load(r.dir, r.in.SessionRef) })
		if err != nil {
			return false
		}
		f, _, ferr := fp(session.KindURLIdentifier, value)
		return ferr == nil && session.SeenInURL(st, f)
	}
}

// recordURLIdentifiers keeps the path segments and query values of the URLs
// in texts (session.URLValues) as identifiers the session has seen, keyed by
// fp: the state never holds a value. A failure is logged, and a later
// generic match of the value is then noted, as without the evidence.
func recordURLIdentifiers(logger *log.Logger, dir, sessionRef string, fp check.Fingerprinter, texts []string) {
	if !store.ValidSessionRef(sessionRef) {
		return
	}
	var fps []string
	for _, t := range texts {
		for _, v := range session.URLValues(t) {
			f, _, err := fp(session.KindURLIdentifier, v)
			if err != nil {
				logger.Printf("safety: URL identifiers not recorded: %v", err)
				return
			}
			fps = append(fps, f)
		}
	}
	if len(fps) == 0 {
		return
	}
	if err := session.Update(dir, sessionRef, func(st *session.State) error {
		session.RecordURLIdentifiers(st, fps)
		return nil
	}); err != nil {
		logger.Printf("safety: URL identifiers not recorded: %v", err)
	}
}

// jsonStrings is every non-blank string in a JSON value; nil when raw is
// absent or not JSON.
func jsonStrings(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	v, err := decodeJSONValue(raw)
	if err != nil {
		return nil
	}
	var out []string
	var collect func(any)
	collect = func(x any) {
		switch t := x.(type) {
		case string:
			if strings.TrimSpace(t) != "" {
				out = append(out, t)
			}
		case map[string]any:
			for _, e := range t {
				collect(e)
			}
		case []any:
			for _, e := range t {
				collect(e)
			}
		}
	}
	collect(v)
	return out
}

func (r *safetyRun) blockListHits(fp check.Fingerprinter, in check.Input, team *TeamBlockList) []safetyHit {
	engine, cat, ver := loadBlockList(r.logger, team)
	if engine == nil {
		return nil
	}
	cp, blocks := atr.CheckpointToolCall, []atr.Block{{Field: "tool_args", Text: string(in.Input)}}
	if in.Checkpoint == check.CheckpointAIRequest {
		cp, blocks = atr.CheckpointAIRequest, []atr.Block{{Field: "user_input", Text: in.Prompt}}
	}
	mode := r.mode(builtin.CheckOrgBlockList)
	seen := map[string]bool{}
	var out []safetyHit
	for _, ev := range atr.EventForCheckpoint(cp, in.Tool, blocks) {
		if ev.Event.Type == "" {
			continue
		}
		for _, m := range engine.Evaluate(ev.Event) {
			if seen[m.RuleID] {
				continue
			}
			seen[m.RuleID] = true
			rule := cat.Rules[m.RuleID]
			// A block-list rule is one the release (or the team's signed
			// list) chose to stop on its match: proven. An engine that could
			// not evaluate it is unknown.
			res := check.Result{Check: "atr", Rule: m.RuleID, Title: rule.Title, Severity: rule.Severity,
				Grade: check.GradeProven, Truncated: m.Truncated}
			if m.Unavailable {
				res = check.Unavailable(nil, res, m.Reason, "atr", "")
				res.Fingerprint, res.KeyID = "", ""
			} else {
				res = check.Hit(fp, res, "atr", m.Text)
			}
			out = append(out, safetyHit{Result: res, mode: mode, category: rule.Category, corpus: ver, onUnknown: check.OnUnknownAskOnce})
		}
	}
	return out
}

func (r *safetyRun) record(h safetyHit, outcome string) (store.Record, bool) {
	ref := r.in.SessionRef
	dedupeFP := r.dedupeFingerprint(h)
	cp := check.CheckpointToolCall
	if r.in.Tool == "" {
		cp = check.CheckpointAIRequest
	}
	if h.checkpoint != "" {
		cp = h.checkpoint
	}
	safety := map[string]any{
		"finding_id":     r.findingID(h),
		"rule_id":        h.Rule,
		"corpus_version": h.corpus,
		"category":       h.category,
		"severity":       h.Severity,
		"checkpoint":     cp,
		"mode":           h.mode,
		"outcome":        outcome,
		"truncated":      h.Truncated,
		"source":         devconfig.FirstNonEmpty(r.source, "hook"),
	}
	if h.Fingerprint != "" && h.KeyID != "" {
		safety["fingerprint"], safety["key_id"] = h.Fingerprint, h.KeyID
	}
	if r.in.Tool != "" {
		safety["tool"] = truncateRunes(r.in.Tool, 128)
	}
	if h.Path != "" {
		safety["path"] = store.TailPath(h.Path)
	}
	rec := store.Record{V: store.RecordVersion, TS: time.Now().UTC(), SessionRef: ref, Provider: r.in.Provider,
		RequestID: r.requestID, Safety: safety, DedupeKey: store.DedupeKey(ref, h.Rule, dedupeFP),
		InvocationID: r.in.Activity.InvocationID}
	rec.Proofs = h.proofs[:min(len(h.proofs), store.MaxProofs)]
	if err := rec.Validate(); err != nil {
		r.logger.Printf("safety: finding for %s not recorded: %v", h.Rule, err)
		return store.Record{}, false
	}
	return rec, true
}

// dedupeFingerprint keys a hit's finding: one finding per dedupe key, so a
// repeat of the same match (and its later allowed outcome) names the finding
// the journal delivered once. A hit with no fingerprint is its request's own.
func (r *safetyRun) dedupeFingerprint(h safetyHit) string {
	if h.Fingerprint != "" {
		return h.Fingerprint
	}
	return r.requestID
}

// findingID is the id a hit's finding is recorded and reported under.
func (r *safetyRun) findingID(h safetyHit) string {
	return store.FindingID(r.in.SessionRef, "hook", h.Rule, r.dedupeFingerprint(h), "")
}

func newSafetyRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand does not fail on supported platforms; a fixed id only
		// weakens per-request de-duplication, never a decision.
		return "0000000000000000"
	}
	return hex.EncodeToString(b)
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// SafetySessionEnd expires the session's S-n ids and once grants, and drops
// its session counters and project-root record.
func SafetySessionEnd(logger *log.Logger, sessionRef string) {
	if !store.ValidSessionRef(sessionRef) {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	dir := store.Dir(home)
	if err := (allow.Store{Dir: dir}).EndSession(sessionRef); err != nil {
		logger.Printf("safety: session end: %v", err)
	}
	if err := session.Delete(dir, sessionRef); err != nil {
		logger.Printf("safety: session end: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, sessionRootsDir, sessionRef)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Printf("safety: session end: %v", err)
	}
}

func catalystSecurityUnavailable() SafetyResult {
	return SafetyResult{Private: true, CatalystSecurity: &RuntimeATRDecision{Final: atr.VerdictDeny, Source: "atr_unavailable", Coverage: "unavailable", Reason: safetyGateFailedText, NonOverridable: true}}
}
