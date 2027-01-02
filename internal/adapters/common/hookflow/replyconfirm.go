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
	"regexp"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A reply the developer types in the agent's chat reaches OpenBox through
// the hook's stdin, which anything that can run the hook can write too. So a
// typed reply that would make a lasting grant (an always grant, an
// acknowledgement, a drift exception or task change, a continue answer: the
// record kinds approvalsig.DeclareLasting names) is never signed by the hook.
// The record package returns *approvalsig.NeedsConfirmation and records
// nothing; the hook writes a confirmation request into a private folder of
// the OpenBox home, starts the detached confirmation process
// (StartConfirmation) and consumes the prompt with a line telling the
// developer to confirm in the system prompt and then ask the agent to retry.
// The confirmation process shows what would be granted, as the record
// package summarises it, and only on the developer's yes re-applies the same
// reply through ApplyConfirmedReply with a confirmer installed, so the record
// is sealed by approvalsig.SealConfirmed. One-time answers (allow S-n once,
// a drift once) are not lasting: the hook signs them as typed. The one
// exception is the developer's Allow once for a Catalyst hard block (a hold
// that bypasses a protection, ConfirmCatalyst): it releases one attempt, but
// it is confirmed out of band like a lasting grant, and only where this
// machine has a system prompt the agent cannot answer
// (CatalystConfirmAvailable).

// The reply kinds a confirmation request carries.
const (
	ConfirmAllow = "allow"
	ConfirmAck   = "ack"
	ConfirmAsk   = "ask"
	ConfirmReuse = "reuse"
	ConfirmDrift = "drift"
	ConfirmOrg   = "org_ack"
	// ConfirmCatalyst is the explicit Allow once for a Catalyst hold that
	// bypasses a protection.
	ConfirmCatalyst = "catalyst"
)

// confirmRequestVersion is the request file's format.
const confirmRequestVersion = 1

// Bounds on confirmations. A prompt is the developer's attention, and a
// request can be started by anything that can run the hook, so prompts are
// shown one at a time (the confirmation process holds PromptLockPath) and
// at most ConfirmPromptsPerMinute a minute; a declined reply is not asked
// again for confirmDeclineLife.
const (
	ConfirmPromptsPerMinute = 3
	confirmMaxPending       = 3
	confirmPendingLife      = 10 * time.Minute
	confirmDeclineLife      = 24 * time.Hour
	confirmMaxRequest       = 64 << 10
	confirmLockWait         = 2 * time.Second
)

// ConfirmRequest is one lasting reply waiting for the developer's
// out-of-band confirmation. It names the reply and where it applies; it
// grants nothing by itself, and what the developer is shown comes from the
// record the reply would make, never from the request alone.
type ConfirmRequest struct {
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	// Scope is the session the reply was typed in.
	Scope constraints.Scope `json:"scope"`
	// SessionRef is the provider session id the safety pending file is
	// keyed by (allow replies).
	SessionRef string `json:"session_ref,omitempty"`
	// RunID is the run an org acknowledgement is filed under.
	RunID string `json:"run_id,omitempty"`
	// Prompt is the reply as typed, redacted.
	Prompt string `json:"prompt"`
	// Drift is the resolved drift answers (after any interpretation), so
	// the confirmation applies exactly what the hook would have.
	Drift []constraints.DriftReply `json:"drift,omitempty"`
	// Catalyst is the Catalyst chat answers the reply gave, by question, so
	// the confirmation records exactly the batch the hook refused.
	Catalyst []CatalystConfirmAnswer `json:"catalyst,omitempty"`
	Created  time.Time               `json:"created"`
}

// CatalystConfirmAnswer is one answer to a Catalyst chat question in a
// confirmation request.
type CatalystConfirmAnswer struct {
	QuestionID string `json:"question_id"`
	Form       string `json:"form"`
}

// Key names the attempt: the same reply in the same session is the same
// attempt, so a decline sticks to it and a second hook run does not start a
// second prompt.
func (r ConfirmRequest) Key() string {
	h := sha256.New()
	for _, part := range []string{r.Kind, r.Scope.Provider, r.Scope.AgentID, r.Scope.Checkout, r.Scope.SessionID,
		r.SessionRef, r.RunID, strings.ToLower(strings.Join(strings.Fields(r.Prompt), " "))} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	// The same words ("yes") answer different questions at different times: a
	// decline of one is no decline of the next.
	for _, a := range r.Catalyst {
		h.Write([]byte(a.QuestionID + "\x00" + a.Form + "\x00"))
	}
	for _, d := range r.Drift {
		h.Write([]byte(d.QuestionID + "\x00" + d.Form + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r ConfirmRequest) validate() error {
	switch {
	case r.Version != confirmRequestVersion:
		return fmt.Errorf("confirmation request version %d is not %d", r.Version, confirmRequestVersion)
	case r.Prompt == "" || len(r.Prompt) > 8<<10:
		return errors.New("the confirmation request names no reply")
	}
	switch r.Kind {
	case ConfirmAllow:
		if r.SessionRef == "" {
			return errors.New("an allow confirmation names no session")
		}
		return nil
	case ConfirmDrift:
		if len(r.Drift) == 0 || len(r.Drift) > 16 {
			return errors.New("a drift confirmation names no answer")
		}
		for _, d := range r.Drift {
			if d.SessionID != r.Scope.SessionID {
				return errors.New("a drift confirmation names an answer for another session")
			}
		}
	case ConfirmCatalyst:
		// File cleanup alone cannot expire a request the detached helper
		// already loaded. Validate again on every confirmation pass.
		if age := time.Since(r.Created); age < 0 || age >= confirmPendingLife {
			return errors.New("the Catalyst confirmation has expired or has an invalid creation time")
		}
		if len(r.Catalyst) == 0 || len(r.Catalyst) > 16 {
			return errors.New("a Catalyst confirmation names no answer")
		}
		for _, a := range r.Catalyst {
			if a.QuestionID == "" || a.Form != constraints.CatalystOnce && a.Form != constraints.CatalystDecline {
				return errors.New("a Catalyst confirmation names an invalid answer")
			}
		}
	case ConfirmAck, ConfirmAsk, ConfirmReuse, ConfirmOrg:
	default:
		return fmt.Errorf("unknown confirmation kind %q", r.Kind)
	}
	return r.Scope.Validate()
}

// StartConfirmation starts the detached confirmation process for the request
// file at path. The binary sets it; nil (a test, or a process that cannot
// start one) leaves the reply unconfirmed with a line that says so.
var StartConfirmation func(path string) error

// ConfirmPromptName is what the developer looks for: the system prompt the
// confirmation process shows on this machine ("the macOS prompt"), or ""
// where there is none and the reply is recorded as typed.
var ConfirmPromptName = ""

// OutOfBandConfirmCapable reports whether this machine can show a system
// prompt the agent cannot answer: on macOS, the pinned helper in the
// administrator-owned engine folder. The binary sets it; nil means no.
var OutOfBandConfirmCapable func() bool

// CatalystConfirmAvailable reports whether a Catalyst hard block can be
// released at all: only through the out-of-band confirmation, so only where
// the hook can start one and the machine has a system prompt the agent
// cannot answer. Elsewhere a hard block stays a hard block.
func CatalystConfirmAvailable() bool {
	return StartConfirmation != nil && ConfirmPromptName != "" && OutOfBandConfirmCapable != nil && OutOfBandConfirmCapable()
}

// ConfirmDir is the private folder the requests and their bookkeeping live
// in: <OpenBox home>/approval-confirm, 0700.
func ConfirmDir() (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "approval-confirm"), nil
}

// confirmRequestName is a request file's name: its attempt key.
var confirmRequestName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)

// ensureConfirmDir makes dir and its requests folder private, refusing a
// link in either place.
func ensureConfirmDir(dir string) error {
	for _, d := range []string{dir, filepath.Join(dir, "requests")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is not a private folder", d)
		}
		if err := checkPrivate(d, fi); err != nil {
			return err
		}
		if fi.Mode().Perm()&0o077 != 0 {
			if err := os.Chmod(d, 0o700); err != nil {
				return err
			}
		}
	}
	return nil
}

// confirmState is the bookkeeping the hook and the confirmation process
// share, under confirmLock. It lives in the OpenBox home, which the agent's
// account can write, so it is advisory only: a recorded decline or a full
// minute can only hold a prompt back, and nothing in it ever counts as the
// developer's yes, which comes from the system prompt alone. An agent that
// edits or deletes it gets at most more prompts, each still the developer's
// to answer.
type confirmState struct {
	// Prompts are when each recent prompt was shown.
	Prompts []time.Time `json:"prompts"`
	// Declined maps an attempt key to when the developer said no.
	Declined map[string]time.Time `json:"declined"`
}

func (s *confirmState) prune(now time.Time) {
	kept := s.Prompts[:0]
	for _, t := range s.Prompts {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	s.Prompts = kept
	for k, t := range s.Declined {
		if now.Sub(t) >= confirmDeclineLife {
			delete(s.Declined, k)
		}
	}
}

// withConfirmState runs fn on the shared bookkeeping under its lock and
// saves it when fn reports a change.
func withConfirmState(dir string, fn func(*confirmState) (changed bool, err error)) error {
	if err := ensureConfirmDir(dir); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "state.lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), confirmLockWait)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil || !ok {
		return fmt.Errorf("the confirmation bookkeeping is busy: %v", err)
	}
	defer func() { _ = lock.Unlock() }()
	path := filepath.Join(dir, "state.json")
	var st confirmState
	if raw, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(raw, &st) != nil {
			st = confirmState{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if st.Declined == nil {
		st.Declined = map[string]time.Time{}
	}
	st.prune(time.Now())
	changed, err := fn(&st)
	if err != nil || !changed {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writePrivateFile(path, raw)
}

// writePrivateFile writes data to path through a 0600 temporary file and a
// rename.
func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(0o600), tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// requestConfirmation hands a lasting reply to the out-of-band confirmation
// and returns the line the hook answers the prompt with. Nothing is recorded
// here: a decline already given for this attempt is reported, an attempt
// already waiting is not asked twice, and a flood of requests is refused.
func requestConfirmation(logger *log.Logger, req ConfirmRequest, nc *approvalsig.NeedsConfirmation) string {
	req.Version = confirmRequestVersion
	req.Created = time.Now().UTC().Round(0)
	req.Prompt = RedactText(decision.NewRedactor(), req.Prompt)
	what := "This answer lasts beyond the call it answers"
	if nc != nil && nc.Summary != "" {
		what = "This answer (" + nc.Summary + ") lasts beyond the call it answers"
	}
	if req.Kind == ConfirmCatalyst {
		what = "This answer releases an action that bypasses an OpenBox protection"
		if nc != nil && nc.Summary != "" {
			what = "This answer (" + nc.Summary + ") bypasses an OpenBox protection"
		}
	}
	dir, err := ConfirmDir()
	if err != nil {
		return "OpenBox: " + what + " and needs your confirmation, which could not be started (" + err.Error() + "); nothing was recorded"
	}
	key := req.Key()
	path := filepath.Join(dir, "requests", key+".json")
	outcome := "requested"
	var line string
	err = withConfirmState(dir, func(st *confirmState) (bool, error) {
		if _, declined := st.Declined[key]; declined {
			outcome = "declined"
			line = "OpenBox: you declined this answer in the confirmation prompt; nothing was recorded and it is not asked again. Type a different answer to be asked anew"
			return false, nil
		}
		if fi, err := os.Lstat(path); err == nil && time.Since(fi.ModTime()) < confirmPendingLife {
			outcome = "waiting"
			line = "OpenBox: this answer is already waiting for your confirmation" + promptWhere() + "; nothing was recorded yet"
			return false, nil
		}
		if pendingConfirmations(dir) >= confirmMaxPending || len(st.Prompts) >= ConfirmPromptsPerMinute {
			outcome = "rate_limited"
			line = "OpenBox: too many confirmations were asked for just now; nothing was recorded. Wait a minute, then type the answer again"
			return false, nil
		}
		return false, nil
	})
	if err != nil {
		logger.Printf("approvals: confirmation bookkeeping: %v", err)
		return "OpenBox: " + what + " and needs your confirmation, which could not be started (" + err.Error() + "); nothing was recorded. Type the answer again"
	}
	if line == "" {
		var started bool
		if line, started = startConfirmation(path, req, what); !started {
			outcome = "failed"
		}
	}
	trace.Emit(trace.Record{SessionID: req.Scope.SessionID, Stage: trace.StageApproval, Outcome: "confirm_" + outcome,
		Detail: map[string]any{"op": "confirm", "kind": req.Kind}})
	return line
}

// startConfirmation writes the request and starts its process, and returns
// the line for the developer and whether it started.
func startConfirmation(path string, req ConfirmRequest, what string) (string, bool) {
	failed := func(err error) (string, bool) {
		return "OpenBox: " + what + " and needs your confirmation, which could not be started (" + err.Error() + "); nothing was recorded", false
	}
	if StartConfirmation == nil {
		return failed(errors.New("this process cannot start the confirmation"))
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return failed(err)
	}
	if err := writePrivateFile(path, raw); err != nil {
		return failed(err)
	}
	if err := StartConfirmation(path); err != nil {
		_ = os.Remove(path)
		return failed(err)
	}
	if ConfirmPromptName == "" {
		return "OpenBox: " + what + ". This machine has no system confirmation prompt, so OpenBox records it as typed " +
			"in a moment, outside this hook; then ask the agent to retry", true
	}
	return "OpenBox: " + what + ", so it needs your confirmation outside the chat: confirm it in " + ConfirmPromptName +
		" that opens, then ask the agent to retry. Nothing was recorded yet", true
}

func promptWhere() string {
	if ConfirmPromptName == "" {
		return ""
	}
	return " in " + ConfirmPromptName
}

// pendingConfirmations counts the requests still waiting, dropping stale
// ones.
func pendingConfirmations(dir string) int {
	entries, err := os.ReadDir(filepath.Join(dir, "requests"))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !confirmRequestName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) >= confirmPendingLife {
			_ = os.Remove(filepath.Join(dir, "requests", e.Name()))
			continue
		}
		n++
	}
	return n
}

// LoadConfirmRequest reads the request file at path, refusing one outside
// the private requests folder, a link, a file another account owns, an
// oversize or malformed one, or one whose name is not its attempt key.
func LoadConfirmRequest(path string) (ConfirmRequest, error) {
	var req ConfirmRequest
	dir, err := ConfirmDir()
	if err != nil {
		return req, err
	}
	if err := ensureConfirmDir(dir); err != nil {
		return req, err
	}
	clean := filepath.Clean(path)
	if filepath.Dir(clean) != filepath.Join(dir, "requests") || !confirmRequestName.MatchString(filepath.Base(clean)) {
		return req, errors.New("the confirmation request is not in OpenBox's private folder")
	}
	fi, err := os.Lstat(clean)
	if err != nil {
		return req, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > confirmMaxRequest {
		return req, errors.New("the confirmation request is not a regular file of a bounded size")
	}
	if err := checkPrivate(clean, fi); err != nil {
		return req, err
	}
	raw, err := os.ReadFile(clean)
	if err != nil {
		return req, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("the confirmation request is malformed: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, errors.New("the confirmation request is malformed")
	}
	if err := req.validate(); err != nil {
		return req, err
	}
	if req.Key()+".json" != filepath.Base(clean) {
		return req, errors.New("the confirmation request does not match its name")
	}
	return req, nil
}

// ConfirmDeclined reports whether the developer already declined req.
func ConfirmDeclined(req ConfirmRequest) (bool, error) {
	dir, err := ConfirmDir()
	if err != nil {
		return false, err
	}
	declined := false
	err = withConfirmState(dir, func(st *confirmState) (bool, error) {
		_, declined = st.Declined[req.Key()]
		return false, nil
	})
	return declined, err
}

// ErrConfirmRateLimited is a prompt refused because enough were shown in the
// last minute.
var ErrConfirmRateLimited = errors.New("too many confirmation prompts were shown in the last minute")

// NoteConfirmPrompt records that a prompt is about to be shown, or refuses
// it with ErrConfirmRateLimited.
func NoteConfirmPrompt() error {
	dir, err := ConfirmDir()
	if err != nil {
		return err
	}
	return withConfirmState(dir, func(st *confirmState) (bool, error) {
		if len(st.Prompts) >= ConfirmPromptsPerMinute {
			return false, ErrConfirmRateLimited
		}
		st.Prompts = append(st.Prompts, time.Now().UTC())
		return true, nil
	})
}

// DeclineConfirm makes the developer's no stick to req's attempt.
func DeclineConfirm(req ConfirmRequest) error {
	dir, err := ConfirmDir()
	if err != nil {
		return err
	}
	return withConfirmState(dir, func(st *confirmState) (bool, error) {
		st.Declined[req.Key()] = time.Now().UTC()
		return true, nil
	})
}

// FinishConfirm removes a handled request file.
func FinishConfirm(path string) {
	_ = os.Remove(path)
}

// ApplyConfirmedReply re-applies req through the same functions the hook
// applies a typed reply with, and returns the line for it. The caller
// installs the confirmer (approvalsig.SetConfirmer) first, so the lasting
// record is sealed by approvalsig.SealConfirmed; without one the result is
// the same NeedsConfirmation the hook saw.
func ApplyConfirmedReply(ctx context.Context, logger *log.Logger, req ConfirmRequest) (string, error) {
	if err := req.validate(); err != nil {
		return "", err
	}
	constraints.SetLogger(logger)
	scope := req.Scope
	switch req.Kind {
	case ConfirmAllow:
		r, ok := allow.Parse(req.Prompt)
		if !ok {
			return "", errors.New("the confirmed reply is not an allow reply")
		}
		home, err := devconfig.Home()
		if err != nil {
			return "", err
		}
		a, err := (allow.Store{Dir: store.Dir(home)}).ApplyReply(req.SessionRef, r)
		if err != nil {
			return "", err
		}
		if a.Granted {
			traceAllowLabel(ReplyInput{Scope: scope, SessionRef: req.SessionRef}, r, a)
		}
		return a.Line, nil
	case ConfirmAck:
		ids, kind, reason, ok := constraints.ParseAck(req.Prompt)
		if !ok {
			return "", errors.New("the confirmed reply is not an acknowledgement")
		}
		res, err := Acknowledge(scope, ids, kind, reason)
		if err != nil {
			return "", err
		}
		return res.Line, nil
	case ConfirmAsk:
		id, answer, ok := ParseAskReply(req.Prompt)
		if !ok {
			return "", errors.New("the confirmed reply is not an answer")
		}
		return AnswerQuestionVia(scope, id, answer, constraints.AnsweredInChat, time.Now())
	case ConfirmReuse:
		kind, text, ok := constraints.ParseReuseAck(req.Prompt)
		if !ok {
			return "", errors.New("the confirmed reply is not a reuse answer")
		}
		return applyReuseAck(scope, kind, text)
	case ConfirmDrift:
		if len(req.Drift) == 1 {
			result, err := applyDriftReply(ctx, scope, req.Drift[0])
			if err != nil {
				return "", err
			}
			if result.Status == constraints.DriftNeedsConfirmation {
				return "", result.Err
			}
			return driftContinuation(result), nil
		}
		results, err := applyDriftReplies(ctx, scope, req.Drift)
		if err != nil {
			return "", err
		}
		lines := make([]string, 0, len(results))
		for _, result := range results {
			lines = append(lines, driftContinuation(result))
		}
		return strings.Join(lines, "\n"), nil
	case ConfirmOrg:
		reply, ok := orgconstraints.ParseReply(req.Prompt)
		if !ok {
			return "", errors.New("the confirmed reply is not a rule acknowledgement")
		}
		home, err := devconfig.Home()
		if err != nil {
			return "", err
		}
		st, err := orgconstraints.StoreFor(scope.Provider)
		if err != nil {
			return "", err
		}
		ack := localcore.OpenAckStore(home, devconfig.RetentionWindow())
		return submitOrgAck(ctx, logger, st, scope, req.RunID, ack, reply, true, time.Now())
	case ConfirmCatalyst:
		// A native signer may wait for consent inside the transaction.
		// The session store checks the deadline again before committing.
		ctx, cancel := context.WithDeadline(ctx, req.Created.Add(confirmPendingLife))
		defer cancel()
		requests := make([]catalystReplyRequest, 0, len(req.Catalyst))
		for _, a := range req.Catalyst {
			requests = append(requests, catalystReplyRequest{id: a.QuestionID, form: a.Form, explicit: true})
		}
		ctx = WithTraceActivity(ctx, NewTraceActivity(scope.Provider, "approval-confirm").WithScope(scope))
		line, err := applyCatalystReplies(ctx, scope, requests, time.Time{}, true)
		if err != nil {
			return "", err
		}
		return line, nil
	}
	return "", fmt.Errorf("unknown confirmation kind %q", req.Kind)
}

// needsConfirmation is the NeedsConfirmation err carries, if any.
func needsConfirmation(err error) (*approvalsig.NeedsConfirmation, bool) {
	var nc *approvalsig.NeedsConfirmation
	if errors.As(err, &nc) {
		return nc, true
	}
	if errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		return nil, true
	}
	return nil, false
}
