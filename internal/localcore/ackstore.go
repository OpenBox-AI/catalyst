package localcore

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
)

// The local acknowledgement store follows core's acknowledgement semantics
// as the decider encodes them: an acknowledgement names a finding this
// machine recorded, everything a grant is scoped by is copied from that
// finding, and only a fresh attempt is ever decided differently. Two
// standalone differences: a rule that asks for an approval is the
// developer's own to acknowledge (there is no second person), and a wrong
// reply to a blocking rule is recorded as feedback and grants nothing.
//
// Every grant and suppression is signed (approvalsig) when the developer's
// acknowledgement is accepted, and every reader counts only records whose
// signature checks: a grant for the session it names, a suppression for the
// repo it names. An unsigned, edited or expired record, or a grant copied
// from another session, is absent, so the call is asked again. Both kinds
// are lasting: an acknowledgement's records are signed together only after
// the developer's out-of-band confirmation of what it grants
// (approvalsig.SealConfirmedAll), so a reply typed in the agent's chat alone
// records nothing. A file from before signing is read, and its unsigned
// records stay absent; nothing ever signs them.

const (
	ackFileName = "acks.json"
	// ackStateVersion is the file format: 2 is signed grants and
	// suppressions. A version-1 file is still read (its unsigned records
	// count as absent, and its findings and audit are kept) and is written
	// back at version 2.
	ackStateVersion       = 2
	legacyAckStateVersion = 1
	maxAckItems           = 64
	maxAckReason          = 500
	onceGrantTTL          = 10 * time.Minute
	ackLockTimeout        = 5 * time.Second
	recordRetention       = 90 * 24 * time.Hour
	maxFindings           = 5000
	maxRecords            = 5000
)

// Grant kinds and reply types, as core names them.
const (
	grantSessionException = "session_exception"
	grantOnce             = "once"
	grantSuppression      = "suppression"
	grantNone             = "none"

	replyFeedback = "feedback"
)

// The signed record kinds. A finding is signed by the engine when it decides
// the call (a hook), so it is not lasting: it grants nothing by itself, it
// fixes what a reply to it may earn and what that reply is confirmed as.
const (
	sigGrant       = "localcore.grant"
	sigSuppression = "localcore.suppression"
	sigFinding     = "localcore.finding"
)

// A grant is resealed only to point a once grant at a new continuation
// (resealGrant); a suppression is never moved, so any change to it is a new
// grant the developer confirms. Both read in a consent window from their
// own signed fields (ackdescribe.go).
func init() {
	approvalsig.DeclareLasting(sigGrant, sigSuppression)
	approvalsig.RegisterKind(sigGrant, resealGrant, describeGrant)
	approvalsig.RegisterKind(sigSuppression, nil, describeSuppression)
}

// maxAckSummary bounds what the developer is shown to confirm, in runes.
const maxAckSummary = 200

// storedFinding is one finding a local decision recorded, with what an
// acknowledgement of it is checked against. Everything an acknowledgement,
// its confirmation summary or its grant reads from it is signed when the
// engine records it; a finding whose signature does not check cannot be
// acknowledged.
type storedFinding struct {
	FindingID       string    `json:"finding_id"`
	DecisionID      string    `json:"decision_id"`
	SessionID       string    `json:"session_id"`
	Repo            string    `json:"repo"`
	RuleUID         string    `json:"rule_uid"`
	RuleRevisionUID string    `json:"rule_revision_uid"`
	Label           string    `json:"label"`
	Result          string    `json:"result"`
	Path            string    `json:"path,omitempty"`
	Fingerprint     string    `json:"fingerprint,omitempty"`
	CheckKind       string    `json:"check_kind"`
	InputDigest     string    `json:"input_digest"`
	Approver        string    `json:"approver"`
	OnViolation     string    `json:"on_violation"` // as authored, before the standalone mapping
	ReasonPolicy    string    `json:"reason_policy"`
	ReasonCode      string    `json:"reason_code,omitempty"`
	Unresolved      bool      `json:"unresolved"`
	At              time.Time `json:"at"`
	// Sig signs every other field, as the engine recorded them.
	Sig string `json:"sig,omitempty"`
}

// findingFields is what a finding's signature covers: every field of the
// finding, including the session it was decided for, so a finding edited
// (another rule revision, approver, action or result) or copied into
// another session does not check.
type findingFields struct {
	FindingID       string    `json:"finding_id"`
	DecisionID      string    `json:"decision_id"`
	SessionID       string    `json:"session_id"`
	Repo            string    `json:"repo"`
	RuleUID         string    `json:"rule_uid"`
	RuleRevisionUID string    `json:"rule_revision_uid"`
	Label           string    `json:"label"`
	Result          string    `json:"result"`
	Path            string    `json:"path"`
	Fingerprint     string    `json:"fingerprint"`
	CheckKind       string    `json:"check_kind"`
	InputDigest     string    `json:"input_digest"`
	Approver        string    `json:"approver"`
	OnViolation     string    `json:"on_violation"`
	ReasonPolicy    string    `json:"reason_policy"`
	ReasonCode      string    `json:"reason_code"`
	Unresolved      bool      `json:"unresolved"`
	At              time.Time `json:"at"`
}

func (f storedFinding) fields() findingFields {
	return findingFields{FindingID: f.FindingID, DecisionID: f.DecisionID, SessionID: f.SessionID, Repo: f.Repo,
		RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, Label: f.Label, Result: f.Result, Path: f.Path,
		Fingerprint: f.Fingerprint, CheckKind: f.CheckKind, InputDigest: f.InputDigest, Approver: f.Approver,
		OnViolation: f.OnViolation, ReasonPolicy: f.ReasonPolicy, ReasonCode: f.ReasonCode, Unresolved: f.Unresolved,
		At: f.At.UTC()}
}

// signed reports whether the finding is one the engine recorded, unedited.
func (f storedFinding) signed() bool {
	return approvalsig.Valid(sigFinding, f.fields(), f.Sig)
}

// storedGrant is one acknowledgement grant.
type storedGrant struct {
	GrantID          string    `json:"grant_id"`
	Kind             string    `json:"kind"`
	SessionID        string    `json:"session_id"`
	DecisionID       string    `json:"decision_id"`
	FindingID        string    `json:"finding_id"`
	RuleUID          string    `json:"rule_uid"`
	RuleRevisionUID  string    `json:"rule_revision_uid"`
	InputDigest      string    `json:"input_digest,omitempty"`
	Path             string    `json:"path,omitempty"`
	Fingerprint      string    `json:"fingerprint,omitempty"`
	ContinuationHash string    `json:"continuation_hash,omitempty"`
	ExpiresAt        time.Time `json:"expires_at,omitzero"`
	ConsumedAt       time.Time `json:"consumed_at,omitzero"`
	CreatedAt        time.Time `json:"created_at"`
	// Sig signs every field but ConsumedAt, which only ever narrows.
	Sig string `json:"sig,omitempty"`
}

// grantFields is what a grant's signature covers: what it lets through, the
// session it was granted in, and for a once grant its continuation and the
// expiry the developer's reply set. GrantID and ContinuationHash are drawn
// at random each time the reply is applied, so the pass that asks the
// developer and the pass that seals never agree on them: they are signed,
// but left out of the confirmation's digest (approvalsig, `approval:"fresh"`).
type grantFields struct {
	GrantID          string    `json:"grant_id" approval:"fresh"`
	Kind             string    `json:"kind"`
	SessionID        string    `json:"session_id"`
	DecisionID       string    `json:"decision_id"`
	FindingID        string    `json:"finding_id"`
	RuleUID          string    `json:"rule_uid"`
	RuleRevisionUID  string    `json:"rule_revision_uid"`
	InputDigest      string    `json:"input_digest"`
	Path             string    `json:"path"`
	Fingerprint      string    `json:"fingerprint"`
	ContinuationHash string    `json:"continuation_hash" approval:"fresh"`
	ExpiresAt        time.Time `json:"expires_at"`
	CreatedAt        time.Time `json:"created_at"`
}

// fields is the grant's signed fields as a reader in sessionID sees them,
// so a grant copied into another session does not check.
func (g storedGrant) fields(sessionID string) grantFields {
	return grantFields{GrantID: g.GrantID, Kind: g.Kind, SessionID: sessionID, DecisionID: g.DecisionID,
		FindingID: g.FindingID, RuleUID: g.RuleUID, RuleRevisionUID: g.RuleRevisionUID, InputDigest: g.InputDigest,
		Path: g.Path, Fingerprint: g.Fingerprint, ContinuationHash: g.ContinuationHash,
		ExpiresAt: g.ExpiresAt.UTC(), CreatedAt: g.CreatedAt.UTC()}
}

// live reports whether the grant is one the developer gave in sessionID,
// unedited and unexpired.
func (g storedGrant) live(sessionID string, now time.Time) bool {
	return approvalsig.CheckLive(sigGrant, g.fields(sessionID), g.Sig, g.ExpiresAt, now) == nil
}

// storedSuppression is one wrong-label suppression.
type storedSuppression struct {
	RuleUID         string    `json:"rule_uid"`
	RuleRevisionUID string    `json:"rule_revision_uid"`
	Repo            string    `json:"repo"`
	Path            string    `json:"path"`
	CheckKind       string    `json:"check_kind"`
	Fingerprint     string    `json:"fingerprint"`
	FindingID       string    `json:"finding_id"`
	CreatedAt       time.Time `json:"created_at"`
	Sig             string    `json:"sig,omitempty"`
}

// suppressionFields is what a suppression's signature covers: the exact
// match it lets through, in its repo. A suppression is the repo's for good,
// so it names no session and does not expire.
type suppressionFields struct {
	RuleUID         string    `json:"rule_uid"`
	RuleRevisionUID string    `json:"rule_revision_uid"`
	Repo            string    `json:"repo"`
	Path            string    `json:"path"`
	CheckKind       string    `json:"check_kind"`
	Fingerprint     string    `json:"fingerprint"`
	FindingID       string    `json:"finding_id"`
	CreatedAt       time.Time `json:"created_at"`
}

func (sp storedSuppression) fields() suppressionFields {
	return suppressionFields{RuleUID: sp.RuleUID, RuleRevisionUID: sp.RuleRevisionUID, Repo: sp.Repo, Path: sp.Path,
		CheckKind: sp.CheckKind, Fingerprint: sp.Fingerprint, FindingID: sp.FindingID, CreatedAt: sp.CreatedAt.UTC()}
}

// valid reports whether the suppression is one the developer gave, unedited.
func (sp storedSuppression) valid() bool {
	return approvalsig.Valid(sigSuppression, sp.fields(), sp.Sig)
}

// Acknowledgement is one recorded reply: the local audit of what the
// developer answered and what it earned.
type Acknowledgement struct {
	AcknowledgementID string    `json:"acknowledgement_id"`
	RequestID         string    `json:"request_id"`
	FindingID         string    `json:"finding_id"`
	SessionID         string    `json:"session_id"`
	Label             string    `json:"label"`
	Path              string    `json:"path,omitempty"`
	Type              string    `json:"type"`
	Grant             string    `json:"grant"`
	FeedbackLabel     string    `json:"feedback_label,omitempty"`
	Reason            string    `json:"reason,omitempty"`
	Channel           string    `json:"channel"`
	At                time.Time `json:"at"`
}

// judgedAction counts toward a session's judged interruption cap.
type judgedAction struct {
	SessionID string    `json:"session_id"`
	ActionID  string    `json:"action_id"`
	At        time.Time `json:"at"`
}

type ackState struct {
	Version          int                 `json:"version"`
	Findings         []storedFinding     `json:"findings"`
	Grants           []storedGrant       `json:"grants"`
	Suppressions     []storedSuppression `json:"suppressions"`
	Acknowledgements []Acknowledgement   `json:"acknowledgements"`
	Judged           []judgedAction      `json:"judged"`
}

// AckStore keeps standalone acknowledgements, grants and suppressions in
// ~/.openbox/standalone/acks.json (0600), written atomically under a file
// lock. It implements orgconstraints.Acknowledger. Findings are signed by
// the engine when it records them, since a finding says what a reply may
// earn and what the developer is asked to confirm; the audit of replies is
// not signed, as it grants nothing.
type AckStore struct {
	path             string
	now              func() time.Time
	findingRetention time.Duration
}

// OpenAckStore returns the store under the OpenBox home. Nothing is read or
// created until it is used. findingRetention is how long a finding no live
// grant names is kept, the machine's local retention window; acknowledgement
// records keep their own longer window.
func OpenAckStore(home string, findingRetention time.Duration) *AckStore {
	return &AckStore{path: filepath.Join(home, "standalone", ackFileName), findingRetention: findingRetention}
}

func (s *AckStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

// load reads the state without a lock. A missing or unreadable file reads
// as empty: losing grants only ever re-asks, never relaxes.
func (s *AckStore) load() ackState {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return ackState{Version: ackStateVersion}
	}
	var st ackState
	if json.Unmarshal(raw, &st) != nil || !knownVersion(st.Version) {
		return ackState{Version: ackStateVersion}
	}
	return st
}

// knownVersion reports whether a file of version v is read: the signed
// format, or the one before signing, whose unsigned records count as absent.
func knownVersion(v int) bool { return v == ackStateVersion || v == legacyAckStateVersion }

// update runs fn over the current state under the store's lock and writes
// the result atomically. A file that does not parse is set aside (never
// overwritten in place) and the update starts from an empty state; a record
// whose signature does not check is not a parse failure, it is kept and
// read as absent. The file is written at the signed version. When fn fails
// nothing is written.
func (s *AckStore) update(ctx context.Context, fn func(*ackState) error) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("local acknowledgements: create %s: %w", dir, err)
	}
	lk := flock.New(s.path+".lock", flock.SetPermissions(0o600))
	lctx, cancel := context.WithTimeout(ctx, ackLockTimeout)
	defer cancel()
	locked, err := lk.TryLockContext(lctx, 5*time.Millisecond)
	if err != nil || !locked {
		return fmt.Errorf("local acknowledgements: lock %s: %w", s.path, errors.Join(err, lctx.Err()))
	}
	defer func() { _ = lk.Unlock() }()

	st := ackState{Version: ackStateVersion}
	raw, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if json.Unmarshal(raw, &st) != nil || !knownVersion(st.Version) {
			aside := fmt.Sprintf("%s.corrupt-%d", s.path, time.Now().UnixNano())
			if rerr := os.Rename(s.path, aside); rerr != nil {
				return fmt.Errorf("local acknowledgements: set aside unreadable %s: %w", s.path, rerr)
			}
			st = ackState{Version: ackStateVersion}
		}
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("local acknowledgements: read %s: %w", s.path, err)
	}
	if err := fn(&st); err != nil {
		return err
	}
	st.Version = ackStateVersion
	prune(&st, s.clock(), s.findingRetention)
	out, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("local acknowledgements: marshal: %w", err)
	}
	if err := atomicfile.Write(s.path, append(out, '\n'), 0o600); err != nil {
		return fmt.Errorf("local acknowledgements: write %s: %w", s.path, err)
	}
	// The atomic writer does not promise the mode it was handed; this does.
	if err := os.Chmod(s.path, 0o600); err != nil {
		return fmt.Errorf("local acknowledgements: chmod %s: %w", s.path, err)
	}
	return nil
}

// prune drops what can no longer change a decision or be acknowledged:
// findings older than findingRetention that no live grant names, spent or
// expired once grants, and audit beyond its retention.
func prune(st *ackState, now time.Time, findingRetention time.Duration) {
	live := map[string]bool{}
	grants := st.Grants[:0]
	for _, g := range st.Grants {
		dead := g.Kind == grantOnce && (!g.ConsumedAt.IsZero() || !now.Before(g.ExpiresAt)) && now.Sub(g.CreatedAt) > time.Hour
		stale := now.Sub(g.CreatedAt) > recordRetention
		if dead || stale {
			continue
		}
		grants = append(grants, g)
		live[g.FindingID] = true
	}
	st.Grants = grants

	findings := st.Findings[:0]
	for _, f := range st.Findings {
		if live[f.FindingID] || now.Sub(f.At) <= findingRetention {
			findings = append(findings, f)
		}
	}
	if n := len(findings); n > maxFindings {
		findings = findings[n-maxFindings:]
	}
	st.Findings = findings

	acks := st.Acknowledgements[:0]
	for _, a := range st.Acknowledgements {
		if now.Sub(a.At) <= recordRetention {
			acks = append(acks, a)
		}
	}
	if n := len(acks); n > maxRecords {
		acks = acks[n-maxRecords:]
	}
	st.Acknowledgements = acks

	judged := st.Judged[:0]
	for _, j := range st.Judged {
		if now.Sub(j.At) <= recordRetention {
			judged = append(judged, j)
		}
	}
	if n := len(judged); n > maxRecords {
		judged = judged[n-maxRecords:]
	}
	st.Judged = judged
}

// Grants returns the grants a decision in session may use: the session's
// unspent exceptions and, for a presented continuation, the unspent
// unexpired once grants it covers. Only grants signed for this session
// count.
func (s *AckStore) Grants(sessionID, continuation string, now time.Time) []decide.Grant {
	st := s.load()
	out, _ := sessionGrants(&st, sessionID, continuation, now)
	return out
}

// sessionGrants is Grants over a loaded state, with each grant's index into
// st.Grants so a decision can spend the ones it used.
func sessionGrants(st *ackState, sessionID, continuation string, now time.Time) ([]decide.Grant, []int) {
	hash := ""
	if continuation != "" {
		hash = decide.ContinuationHash(continuation)
	}
	var out []decide.Grant
	var at []int
	for i, g := range st.Grants {
		if g.SessionID != sessionID || !g.ConsumedAt.IsZero() {
			continue
		}
		switch {
		case g.Kind == grantSessionException:
		case g.Kind == grantOnce && hash != "" && g.ContinuationHash == hash && now.Before(g.ExpiresAt):
		default:
			continue
		}
		if !g.live(sessionID, now) {
			continue
		}
		out = append(out, decide.Grant{Kind: g.Kind, RuleRevisionUID: g.RuleRevisionUID, InputDigest: g.InputDigest,
			Path: g.Path, Fingerprint: g.Fingerprint, ExpiresAt: g.ExpiresAt})
		at = append(at, i)
	}
	return out, at
}

// Suppressions returns the developer's signed suppressions for one repo.
func (s *AckStore) Suppressions(repo string) []decide.Suppression {
	st := s.load()
	return repoSuppressions(&st, repo)
}

func repoSuppressions(st *ackState, repo string) []decide.Suppression {
	var out []decide.Suppression
	for _, sp := range st.Suppressions {
		if sp.Repo == repo && sp.valid() {
			out = append(out, decide.Suppression{RuleRevisionUID: sp.RuleRevisionUID, Repo: sp.Repo, Path: sp.Path,
				CheckKind: sp.CheckKind, Fingerprint: sp.Fingerprint})
		}
	}
	return out
}

// Acknowledgements returns the recorded replies, oldest first.
func (s *AckStore) Acknowledgements() []Acknowledgement {
	return s.load().Acknowledgements
}

// FindingSession is the session (the wire run id) a recorded finding was
// decided for, the one an acknowledgement of it must name. It only routes
// the reply: a finding whose signature does not check still names its
// session here, so that Acknowledge refuses it with a reason instead of the
// reply reading as a finding that is gone.
func (s *AckStore) FindingSession(findingID string) (string, bool) {
	st := s.load()
	f, rec := lookupFinding(&st, findingID)
	if f == nil {
		f = rec
	}
	if f == nil {
		return "", false
	}
	return f.SessionID, true
}

// SelfApproved reports whether a finding's rule asked for an approval that
// standalone resolves by the developer's own acknowledgement. Only a signed
// finding says so.
func (s *AckStore) SelfApproved(findingID string) bool {
	st := s.load()
	f, _ := lookupFinding(&st, findingID)
	return f != nil && f.OnViolation == decide.ActionApprove
}

func refuse(status int, code, findingID string) error {
	return &client.AckRefusal{Status: status, Code: code, FindingID: findingID}
}

// Acknowledge validates and records one request. Its grants and
// suppressions are lasting: they are signed together after the developer's
// out-of-band confirmation of what the request grants. In a process that
// cannot confirm (a hook) the error wraps *approvalsig.NeedsConfirmation
// and nothing is recorded; a feedback-only request needs no confirmation.
func (s *AckStore) Acknowledge(ctx context.Context, req client.AckRequest) (client.AckResponse, error) {
	if _, err := uuid.Parse(req.RequestID); err != nil || req.SessionID == "" || len(req.SessionID) > 256 ||
		(req.Channel != "prompt" && req.Channel != "cli") ||
		len(req.Items) == 0 || len(req.Items) > maxAckItems || len([]rune(req.Reason)) > maxAckReason {
		return client.AckResponse{}, refuse(400, "invalid_request", "")
	}
	var resp client.AckResponse
	err := s.update(ctx, func(st *ackState) error {
		resp = client.AckResponse{RequestID: req.RequestID}
		now := s.clock().UTC().Round(0)
		onceExpires := now.Add(onceGrantTTL)
		token := ""
		onceDecisions := map[string]bool{}
		seen := map[string]bool{}
		var (
			recs    []approvalsig.LastingRecord
			setSig  []func(string)
			granted []string
		)
		queue := func(kind string, fields any, set func(string), what string) {
			recs, setSig, granted = append(recs, approvalsig.LastingRecord{Kind: kind, Fields: fields}), append(setSig, set), append(granted, what)
		}
		for _, it := range req.Items {
			if _, err := uuid.Parse(it.FindingID); err != nil || seen[it.FindingID] {
				return refuse(400, "invalid_request", "")
			}
			seen[it.FindingID] = true
			// Everything below, the confirmation summary and every grant,
			// is read from the finding the engine signed, never from a
			// record whose signature does not check.
			f, rec := lookupFinding(st, it.FindingID)
			if f == nil && rec == nil {
				return refuse(404, "finding_not_found", it.FindingID)
			}
			if f == nil {
				if err := approvalsig.Check(sigFinding, rec.fields(), rec.Sig); errors.Is(err, approvalsig.ErrUnavailable) {
					return fmt.Errorf("local acknowledgements: check the finding: %w", err)
				}
				return refuse(403, "finding_not_signed", it.FindingID)
			}
			if prior := priorAck(st, req.RequestID, it.FindingID); prior != nil {
				if prior.Type != it.Type {
					return refuse(409, "already_acknowledged", it.FindingID)
				}
				if prior.Grant == grantOnce {
					onceDecisions[f.DecisionID] = true
				}
				resp.Acknowledgements = append(resp.Acknowledgements, client.AckOutcome{FindingID: it.FindingID,
					AcknowledgementID: prior.AcknowledgementID, Type: prior.Type, Grant: prior.Grant, Replayed: true})
				continue
			}
			grant, err := classify(f, it, req.SessionID, req.Reason)
			if err != nil {
				return err
			}
			if grant != grantNone && grantFor(st, it.FindingID) {
				return refuse(409, "already_acknowledged", it.FindingID)
			}
			// Each grant is queued unsigned here and signed below with the
			// rest of the reply, once the developer confirmed it; when that
			// fails the update fails and nothing is kept.
			label := quoted(f.Label)
			switch grant {
			case grantSessionException:
				g := newGrant(f, grantSessionException, "", time.Time{}, now)
				i := len(st.Grants)
				st.Grants = append(st.Grants, g)
				queue(sigGrant, g.fields(g.SessionID), func(sig string) { st.Grants[i].Sig = sig }, label+" as an exception for this session")
			case grantOnce:
				if token == "" {
					if token, err = newContinuation(); err != nil {
						return err
					}
				}
				g := newGrant(f, grantOnce, decide.ContinuationHash(token), onceExpires, now)
				i := len(st.Grants)
				st.Grants = append(st.Grants, g)
				queue(sigGrant, g.fields(g.SessionID), func(sig string) { st.Grants[i].Sig = sig }, label+": let this one action through")
				onceDecisions[f.DecisionID] = true
			case grantSuppression:
				sp := storedSuppression{RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, Repo: f.Repo, Path: f.Path,
					CheckKind: f.CheckKind, Fingerprint: f.Fingerprint, FindingID: f.FindingID, CreatedAt: now}
				i := len(st.Suppressions)
				st.Suppressions = append(st.Suppressions, sp)
				queue(sigSuppression, sp.fields(), func(sig string) { st.Suppressions[i].Sig = sig },
					label+" as wrong: this match in "+f.Path+" passes from now on")
			}
			ack := Acknowledgement{AcknowledgementID: uuid.NewString(), RequestID: req.RequestID, FindingID: f.FindingID,
				SessionID: req.SessionID, Label: f.Label, Path: f.Path, Type: it.Type, Grant: grant,
				FeedbackLabel: it.FeedbackLabel, Reason: req.Reason, Channel: req.Channel, At: now}
			st.Acknowledgements = append(st.Acknowledgements, ack)
			resp.Acknowledgements = append(resp.Acknowledgements, client.AckOutcome{FindingID: f.FindingID,
				AcknowledgementID: ack.AcknowledgementID, Type: it.Type, Grant: grant})
		}
		if err := sealConfirmed("Acknowledge "+strings.Join(granted, "; "), recs, setSig); err != nil {
			return err
		}
		if len(onceDecisions) == 0 {
			return nil
		}
		if token == "" {
			// A replay whose first response was lost: hand it a fresh
			// continuation for the decision's live once grants.
			var err error
			if token, err = newContinuation(); err != nil {
				return err
			}
		}
		// One retry presents one continuation: every live once grant of each
		// decision points at the newest one. Only a grant whose signature
		// checks is moved, and it keeps the expiry its own reply set, so a
		// later reply never lengthens an earlier grant. The continuation
		// lasts as long as the longest-lived grant it carries.
		hash := decide.ContinuationHash(token)
		var until time.Time
		for i := range st.Grants {
			g := &st.Grants[i]
			if g.Kind != grantOnce || !g.ConsumedAt.IsZero() || !onceDecisions[g.DecisionID] || g.SessionID != req.SessionID ||
				!g.live(req.SessionID, now) {
				continue
			}
			if g.ContinuationHash != hash {
				// Moving a confirmed grant to the new continuation grants
				// nothing new, so it is signed again without asking.
				moved := *g
				moved.ContinuationHash = hash
				sig, err := approvalsig.Reseal(sigGrant, g.fields(req.SessionID), g.Sig, moved.fields(req.SessionID))
				if err != nil {
					return fmt.Errorf("local acknowledgements: move the once grant to the new continuation: %w", err)
				}
				moved.Sig = sig
				*g = moved
			}
			if g.ExpiresAt.After(until) {
				until = g.ExpiresAt
			}
		}
		if !until.IsZero() {
			resp.Continuation, resp.ContinuationExpiresAt = token, until.Format(time.RFC3339Nano)
		}
		return nil
	})
	if err != nil {
		return client.AckResponse{}, err
	}
	return resp, nil
}

// classify decides what one reply to a stored finding earns.
func classify(f *storedFinding, it client.AckItem, sessionID, reason string) (string, error) {
	if f.SessionID != sessionID {
		return "", refuse(403, "session_mismatch", f.FindingID)
	}
	if it.Type == replyFeedback {
		if it.FeedbackLabel != "valid" && it.FeedbackLabel != "wrong" {
			return "", refuse(400, "feedback_label_required", f.FindingID)
		}
		return grantNone, nil
	}
	if it.FeedbackLabel != "" {
		return "", refuse(400, "feedback_label_only_for_feedback", f.FindingID)
	}
	if it.Type != decide.ReplyException && it.Type != decide.ReplyWrong {
		return "", refuse(400, "unknown_type", f.FindingID)
	}
	if it.Type == decide.ReplyWrong && f.OnViolation == decide.ActionBlock && f.Result == decide.FindingViolation {
		// A blocking rule cannot be answered away; the developer's view that
		// it is wrong is kept as feedback.
		return grantNone, nil
	}
	if !f.Unresolved || f.Approver != decide.ApproverSelf {
		return "", refuse(403, "not_self_acknowledgeable", f.FindingID)
	}
	if f.ReasonPolicy == "required" && strings.TrimSpace(reason) == "" {
		return "", refuse(422, "reason_required", f.FindingID)
	}
	if it.Type == decide.ReplyException {
		if f.Result == decide.FindingUnavailable {
			return grantOnce, nil // an unperformed check: this one action only
		}
		return grantSessionException, nil
	}
	if f.Result != decide.FindingViolation {
		return "", refuse(403, "wrong_needs_a_performed_check", f.FindingID)
	}
	if f.Fingerprint != "" && f.Path != "" {
		return grantSuppression, nil
	}
	// Nothing exact to suppress: one continuation for this action.
	return grantOnce, nil
}

// newGrant is an unsigned grant of kind for the finding's session.
func newGrant(f *storedFinding, kind, continuationHash string, expires, now time.Time) storedGrant {
	g := storedGrant{GrantID: uuid.NewString(), Kind: kind, SessionID: f.SessionID, DecisionID: f.DecisionID,
		FindingID: f.FindingID, RuleUID: f.RuleUID, RuleRevisionUID: f.RuleRevisionUID, CreatedAt: now}
	if kind == grantOnce {
		g.InputDigest, g.Path, g.Fingerprint = f.InputDigest, f.Path, f.Fingerprint
		g.ContinuationHash, g.ExpiresAt = continuationHash, expires
	}
	return g
}

// sealConfirmed signs one reply's queued records after the developer
// confirmed summary, and stores each signature with its setter. With no
// records it asks nothing. In a process that cannot confirm it returns the
// *approvalsig.NeedsConfirmation unchanged.
func sealConfirmed(summary string, recs []approvalsig.LastingRecord, set []func(string)) error {
	if len(recs) == 0 {
		return nil
	}
	if r := []rune(summary); len(r) > maxAckSummary {
		summary = string(r[:maxAckSummary-1]) + "…"
	}
	sigs, err := approvalsig.SealConfirmedAll(summary, recs...)
	if errors.Is(err, approvalsig.ErrNeedsConfirmation) {
		return err
	}
	if err != nil {
		return fmt.Errorf("local acknowledgements: sign the acknowledgement: %w", err)
	}
	for i, sig := range sigs {
		set[i](sig)
	}
	return nil
}

// quoted is a finding's label in quotes, shortened to keep a summary short.
func quoted(label string) string {
	label = strings.Join(strings.Fields(label), " ")
	if r := []rune(label); len(r) > 60 {
		label = string(r[:59]) + "…"
	}
	return `"` + label + `"`
}

func newContinuation() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("local acknowledgements: continuation: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// lookupFinding finds the finding id names: signed is the one whose
// signature checks (nil when none does), and rec is the first record that
// names id, signed or not (nil when none does), so a caller can tell a
// finding that is gone from one it must not trust.
func lookupFinding(st *ackState, id string) (signed, rec *storedFinding) {
	for i := range st.Findings {
		f := &st.Findings[i]
		if f.FindingID != id {
			continue
		}
		if rec == nil {
			rec = f
		}
		if f.signed() {
			return f, rec
		}
	}
	return nil, rec
}

func priorAck(st *ackState, requestID, findingID string) *Acknowledgement {
	for i := range st.Acknowledgements {
		if a := &st.Acknowledgements[i]; a.RequestID == requestID && a.FindingID == findingID {
			return a
		}
	}
	return nil
}

// grantFor reports whether the developer already earned a grant or a
// suppression for the finding, spent or not. A record whose signature does
// not check was never earned, so it does not stand in the way of a reply.
func grantFor(st *ackState, findingID string) bool {
	for _, g := range st.Grants {
		if g.FindingID == findingID && approvalsig.Valid(sigGrant, g.fields(g.SessionID), g.Sig) {
			return true
		}
	}
	for _, sp := range st.Suppressions {
		if sp.FindingID == findingID && sp.valid() {
			return true
		}
	}
	return false
}
