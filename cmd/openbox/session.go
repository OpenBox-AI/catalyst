package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// `openbox session` shows and corrects what the hook remembers about a
// coding session: its goal and numbered constraints. Every command acts on
// the newest session rooted at the current directory unless --session names
// one.

const sessionUsage = "usage: openbox session show [--session <id>|--session-ref <ref>] [--json] | " +
	"goal set [--session <id>] <text> | goal release [--session <id>] | constraint add [--session <id>] <text> | constraint remove [--session <id>] <C-n> | " +
	"constraint check <C-n>... [--deny <globs>] [--allow <globs>] [--kind <kind>] [--confirm] [--session <id>] | " +
	"protection set|remove|compatibility --json | ack <C-n|O-n>... exception|wrong <reason> [--session <id>] | answer <Q-n> continue|stop|keep-asking [--session <id>] | " +
	"drift allow-once <D-id> --session-ref <ref> --goal-revision <n> | recover [--session <id>] | " +
	"ack-rule <session-ref> <rule-ref> | review-handoff <session-ref> | recheck-handoff|dismiss-handoff|return-handoff|authorize-handoff <session-ref> <binding> | peers [--json] | handoff --from <id> --to <id>|next [--json]"

func (a *app) runSession(args []string) int {
	route := constraints.SessionCommandRoute(args)
	code, stop, release := a.guardSessionVerb(args, route)
	defer release()
	if stop {
		return code
	}
	switch route.Operation {
	case "protection":
		return a.runSessionProtection(args[1:])
	case "show":
		return a.runSessionShow(args[1:])
	case "list":
		return a.runSessionList(args[1:])
	case "workspace-interaction":
		return a.runWorkspaceInteraction(args[1:])
	case "ack-rule", "review-handoff", "recheck-handoff", "dismiss-handoff", "return-handoff", "authorize-handoff":
		return a.runRuleFollowThrough(args)
	case "peers":
		return a.runSessionPeers(args[1:])
	case "handoff":
		return a.runSessionHandoff(args[1:])
	case "publish":
		return a.runSessionPublish(args[1:], false)
	case "propose":
		return a.runSessionPublish(args[1:], true)
	case "retract":
		return a.runSessionRetract(args[1:])
	case "goal set":
		return a.runSessionMutate("openbox session goal set", args[2:], 1, func(s *constraints.State, text string) (string, error) {
			if err := withinLimit("goal", text, constraints.MaxGoalRunes); err != nil {
				return "", err
			}
			constraints.SetGoal(s, text)
			g := s.EffectiveGoal()
			return fmt.Sprintf("goal (rev %d): %s (%s); your next prompt can refine or replace it", g.Revision, constraints.Quoted(g.Text), constraints.GoalOrigin(g)), nil
		})
	case "goal release":
		return a.runSessionMutate("openbox session goal release", args[2:], 0, func(s *constraints.State, _ string) (string, error) {
			if err := constraints.ReleaseGoal(s); err != nil {
				return "", err
			}
			return "goal released; the session has no goal until a later prompt states a task", nil
		})
	case "constraint add":
		var added constraints.Constraint
		var scope constraints.Scope
		var revision int
		code := a.runSessionMutate("openbox session constraint add", args[2:], 1, func(s *constraints.State, text string) (string, error) {
			if err := withinLimit("constraint", text, constraints.MaxConstraintRunes); err != nil {
				return "", err
			}
			s.Accepted.Goal.Revision = s.MemoryRevision() + 1
			added = constraints.AddConstraint(s, text, constraints.SourceCLI)
			scope = constraints.ScopeOf(*s)
			revision = s.PromptRevision
			return fmt.Sprintf("%s %s (added)", added.ID, constraints.Quoted(added.Text)), nil
		})
		if code == exitOK {
			a.compileAdded(scope, added, revision)
		}
		return code
	case "ack":
		return a.runSessionAck(args[1:])
	case "answer":
		return a.runSessionAnswer(args[1:])
	case "drift allow-once":
		return a.runSessionDriftAllowOnce(args[2:])
	case "recover":
		return a.runSessionRecover(args[1:])
	case "constraint check":
		return a.runSessionConstraintCheck(args[2:])
	case "constraint remove":
		return a.runSessionMutate("openbox session constraint remove", args[2:], 1, func(s *constraints.State, id string) (string, error) {
			c, err := constraints.ReleaseConstraint(s, id)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("%s released (the id stays reserved)", c.ID), nil
		})
	}
	return a.errorf("%s", sessionUsage)
}

// quotedList quotes each developer-supplied item (constraints.Quoted).
func quotedList(items []string, sep string) string {
	q := make([]string, len(items))
	for i, it := range items {
		q[i] = constraints.Quoted(it)
	}
	return strings.Join(q, sep)
}

// withinLimit refuses typed text that is blank once cleaned, or longer than
// OpenBox stores (naming the limit) rather than cutting it silently.
func withinLimit(what, text string, limit int) error {
	if constraints.Blank(text) {
		return fmt.Errorf("the %s is empty once invisible and control characters are removed", what)
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(text)); n > limit {
		return fmt.Errorf("the %s is %d characters; OpenBox keeps at most %d. Shorten it and try again", what, n, limit)
	}
	return nil
}

// sessionRef is one session state found on disk.
type sessionRef struct {
	tool     string
	state    constraints.State
	mtime    time.Time
	backupID string
}

const sessionRefPrefix = "sref1_"

var sessionRefPattern = regexp.MustCompile(`^sref1_[0-9a-f]{64}$`)

// scope is the logical session the state was stored under.
func (r sessionRef) scope() constraints.Scope { return constraints.ScopeOf(r.state) }

func (r sessionRef) token() string { return sessionRefPrefix + r.scope().Key() }

// listSessions yields live sessions for commands that inspect current
// configuration or actionable state. Browsing includes imported history.
func listSessions(db *readindex.DB) []sessionRef {
	return slices.DeleteFunc(listBrowseSessions(db), func(r sessionRef) bool {
		return r.backupID != ""
	})
}

func listBrowseSessions(db *readindex.DB) []sessionRef {
	var out []sessionRef
	for _, tool := range provider.Supported() {
		if db != nil {
			if rows, ok := indexedSessions(db, tool); ok {
				out = append(out, rows...)
				continue
			}
		}
		states, err := constraints.List(tool)
		if err != nil {
			continue
		}
		for _, s := range states {
			out = append(out, sessionRef{tool: tool, state: s, mtime: s.UpdatedAt})
		}
	}
	// Newest first; one time breaks by tool, then by state file, so a page of
	// the list is the same on every call.
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].mtime.Equal(out[j].mtime) {
			return out[i].mtime.After(out[j].mtime)
		}
		if out[i].tool != out[j].tool {
			return out[i].tool < out[j].tool
		}
		return out[i].scope().Key() < out[j].scope().Key()
	})
	return out
}

// resolveSession picks the session a command acts on: the one named by sid,
// else the one open (not ended) session whose checkout holds the current
// directory. Two open sessions there are ambiguous and the command must name
// one; with none open, the newest ended one is used (inspection after exit).
func resolveSession(sid string, db *readindex.DB) (sessionRef, error) {
	all := listBrowseSessions(db)
	if sid != "" {
		var hits []sessionRef
		for _, r := range all {
			if r.state.SessionID == sid {
				hits = append(hits, r)
			}
		}
		switch len(hits) {
		case 0:
			return sessionRef{}, fmt.Errorf("session %q has not started yet: OpenBox keeps a session's goal and constraints "+
				"from its first prompt. Type a first prompt in that session, then run this again", sid)
		case 1:
			return hits[0], nil
		default:
			return sessionRef{}, fmt.Errorf("session %q exists for more than one tool, agent or checkout", sid)
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return sessionRef{}, fmt.Errorf("cannot read the current directory: %w", err)
	}
	cwd = canonicalDir(cwd)
	var cands, open []sessionRef
	for _, r := range all {
		if r.backupID != "" || r.state.AdoptedBy != "" || r.state.ProjectRoot == "" || !within(cwd, canonicalDir(r.state.ProjectRoot)) {
			continue
		}
		cands = append(cands, r)
		if r.state.SealedAt.IsZero() {
			open = append(open, r)
		}
	}
	switch {
	case len(open) == 1:
		return open[0], nil
	case len(open) > 1:
		ids := make([]string, 0, len(open))
		for _, r := range open {
			ids = append(ids, r.tool+" "+r.state.SessionID)
		}
		return sessionRef{}, fmt.Errorf("more than one open session works in %s (%s); pass --session <id>", cwd, strings.Join(ids, ", "))
	case len(cands) > 0:
		return cands[0], nil
	}
	return sessionRef{}, fmt.Errorf("no session has started yet in %s: OpenBox keeps a session's goal and constraints "+
		"from its first prompt. Type a first prompt in the agent there, then run this again, or pass --session <id>", cwd)
}

func resolveSessionRef(ref string, db *readindex.DB) (sessionRef, error) {
	if !sessionRefPattern.MatchString(ref) {
		return sessionRef{}, errors.New("--session-ref is malformed")
	}
	var hits []sessionRef
	for _, r := range listBrowseSessions(db) {
		if r.token() == ref {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 0:
		return sessionRef{}, errors.New("the session reference no longer exists")
	case 1:
		return hits[0], nil
	default:
		return sessionRef{}, errors.New("the session reference is ambiguous")
	}
}

func resolveSessionSelector(sid, ref string, db *readindex.DB) (sessionRef, error) {
	if sid != "" && ref != "" {
		return sessionRef{}, errors.New("pass only one of --session or --session-ref")
	}
	if ref != "" {
		return resolveSessionRef(ref, db)
	}
	return resolveSession(sid, db)
}

func canonicalDir(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// within reports whether dir is root or below it.
func within(dir, root string) bool {
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// transferReviewView is informational. Never pass a signature, binding or
// recipient to a session reader. A stale signature cannot advertise approval.
type transferReviewView struct {
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
}

func visibleTransferReview(r *constraints.TransferReview) *transferReviewView {
	if r == nil {
		return nil
	}
	v := &transferReviewView{Status: r.Status, ExpiresAt: time.Unix(0, r.Binding.Expires).UTC()}
	switch r.Status {
	case "approved":
		if !r.Approved(r.Binding) {
			v.Status = "unverified"
		}
	case "pending", "consumed", "refused", "expired", "completed", "uncertain":
	default:
		v.Status = "unverified"
	}
	return v
}

type retiredViolationView struct {
	Source    string    `json:"source"`
	Ref       string    `json:"ref"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

// sessionView is `session show --json`: the state as the developer sees it,
// pending prompts by count only.
type sessionView struct {
	RetiredViolations       []retiredViolationView                  `json:"retired_violations,omitempty"`
	TransferReview          *transferReviewView                     `json:"transfer_review,omitempty"`
	Rules                   []constraints.Obligation                `json:"tracked_rules,omitempty"`
	PendingHandoff          string                                  `json:"pending_handoff,omitempty"`
	Archived                bool                                    `json:"archived,omitempty"`
	BackupID                string                                  `json:"backup_id,omitempty"`
	Protection              constraints.ProtectionState             `json:"protection"`
	AdvisoryOnly            bool                                    `json:"advisory_only,omitempty"`
	DesktopApproval         bool                                    `json:"desktop_approval,omitempty"`
	DriftApproval           bool                                    `json:"drift_approval,omitempty"`
	ExtractionUncertainties []string                                `json:"extraction_uncertainties,omitempty"`
	AlignmentPolicy         *constraints.AlignmentPolicyObservation `json:"alignment_policy,omitempty"`
	ReadinessComplete       bool                                    `json:"readiness_complete"`
	ReadinessCheckedAt      time.Time                               `json:"readiness_checked_at,omitzero"`
	RuleReviews             []hookflow.RuleReview                   `json:"rule_reviews,omitempty"`
	IntentCapture           *intentCaptureView                      `json:"intent_capture,omitempty"`
	SessionID               string                                  `json:"session_id"`
	SessionRef              string                                  `json:"session_ref"`
	Tool                    string                                  `json:"tool"`
	ProjectRoot             string                                  `json:"project_root"`
	PromptRevision          int                                     `json:"prompt_revision"`
	Goal                    goalView                                `json:"goal"`
	GoalHistory             []goalView                              `json:"goal_history,omitempty"`
	// AgentPlan is the agent's own task list, as its planning tool last wrote
	// it: the goal judge reads it beside the goal, and the developer sees it
	// under the goal. It is never the developer's words.
	AgentPlan         []string         `json:"agent_plan,omitempty"`
	Constraints       []constraintView `json:"constraints"`
	Questions         []attentionItem  `json:"questions"`
	PendingExtraction *pendingView     `json:"pending_extraction,omitempty"`
	CarriedFrom       string           `json:"carried_from,omitempty"`
	// Inference is the checker pinned for the session's current prompt.
	Inference *lms.Selection `json:"inference,omitempty"`
	// Recovery and HistoryGap name what the session's memory may be missing.
	Recovery   *constraints.Recovery `json:"recovery,omitempty"`
	HistoryGap string                `json:"history_gap,omitempty"`
	// Local drift and the judged check, present once either has state.
	Drift         *driftView                 `json:"drift,omitempty"`
	Judged        *constraints.JudgedState   `json:"judged,omitempty"`
	Interruptions *constraints.Interruptions `json:"interruptions,omitempty"`
	// OrgBlocks are the blocks from your rule files or your organization's
	// rules (O-n) this session showed, oldest first.
	OrgBlocks []orgBlockView `json:"org_blocks,omitempty"`
	driftLine string
}

type intentCaptureView struct {
	Status         string `json:"status"`
	Source         string `json:"source"`
	PromptRevision int    `json:"prompt_revision"`
}

// orgBlockView is one O-n rule block: the rule, what it found and where,
// the replies it takes, and the developer's answer once given.
type orgBlockView struct {
	ID      string    `json:"id"`
	Label   string    `json:"label"`
	Result  string    `json:"result"`
	Path    string    `json:"path,omitempty"`
	Replies []string  `json:"replies"`
	At      time.Time `json:"at"`
	Answer  string    `json:"answer,omitempty"`
}

// orgBlocksOf lists the O-n handles the session's org bookkeeping holds,
// each with the developer's answer from the local acknowledgement store.
func orgBlocksOf(r sessionRef) []orgBlockView {
	store, err := orgconstraints.StoreFor(r.tool)
	if err != nil {
		return nil
	}
	handles := store.Load(r.scope()).Handles
	if len(handles) == 0 {
		return nil
	}
	answers := map[string]string{}
	if home, err := devconfig.Home(); err == nil {
		for _, a := range localcore.OpenAckStore(home, devconfig.RetentionWindow()).Acknowledgements() {
			answers[a.FindingID] = a.Type
		}
	}
	out := make([]orgBlockView, 0, len(handles))
	for name, h := range handles {
		out = append(out, orgBlockView{ID: name, Label: h.Label, Result: h.Result, Path: h.Path,
			Replies: append([]string{}, h.Replies...), At: h.At.UTC(), Answer: answers[h.FindingID]})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

type driftView struct {
	Status          string                `json:"status"`
	Segment         int                   `json:"segment"`
	FilesInSegment  int                   `json:"files_in_segment"`
	Confirmations   int                   `json:"confirmations"`
	PendingQuestion string                `json:"pending_question,omitempty"`
	Deferred        []string              `json:"deferred,omitempty"`
	Questions       []driftQuestionView   `json:"questions,omitempty"`
	Resolutions     []driftResolutionView `json:"resolutions,omitempty"`
}

type driftQuestionView struct {
	ID           string    `json:"id"`
	Question     string    `json:"question"`
	At           time.Time `json:"at"`
	GoalRevision int       `json:"goal_revision"`
	Paths        []string  `json:"paths,omitempty"`
}

type driftResolutionView struct {
	ID      string    `json:"id"`
	Form    string    `json:"form"`
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}

func goalDisplayPaths(g constraints.Goal, root string) []string {
	var paths []string
	for _, area := range g.AreaPaths {
		if filepath.IsAbs(area) {
			if rel, err := filepath.Rel(root, area); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				area = filepath.ToSlash(rel)
			}
		}
		if !slices.Contains(paths, area) {
			paths = append(paths, area)
		}
	}
	for _, area := range g.CheckoutAreaPaths {
		if !slices.Contains(paths, area) {
			paths = append(paths, area)
		}
	}
	return paths
}

// goalView is the session goal. Source is who stated it last (extracted:
// the developer's prompts; cli: the developer); UpdatedAt is when it last
// changed.
type goalView struct {
	Source       string    `json:"source,omitempty"`
	Text         string    `json:"text"`
	Status       string    `json:"status"`
	Revision     int       `json:"revision"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
	Op           string    `json:"op,omitempty"`
	NonGoals     []string  `json:"non_goals,omitempty"`
	Requirements []string  `json:"requirements,omitempty"`
	AreaPaths    []string  `json:"area_paths,omitempty"`
}

type constraintView struct {
	Authority string `json:"authority"`
	ID        string `json:"id"`
	UID       string `json:"uid"`
	Text      string `json:"text"`
	Source    string `json:"source"`
	Revision  int    `json:"revision"`
	Released  bool   `json:"released"`
	// Check is "pending" for an active constraint not yet compiled, else
	// "<kind> (<status>)"; CheckDetail is the compiled check itself.
	Check       string             `json:"check,omitempty"`
	CheckDetail *constraints.Check `json:"check_detail,omitempty"`
	// Denial is the rule's open denial from the last blocked action, the
	// thing `session ack` answers; absent when nothing is open for the
	// rule's current revision.
	Denial    *denialView `json:"denial,omitempty"`
	checkLine string
}

// maxDenialPaths bounds how many files a denial view names.
const maxDenialPaths = 5

// denialView is the content-free summary of a rule's open denial: when it
// happened, which files it concerned (paths only, no fingerprints or match
// text) and how it resolved (violation or unavailable).
type denialView struct {
	At     time.Time `json:"at"`
	Paths  []string  `json:"paths"`
	Result string    `json:"result"`
}

// denialOf is the open denial of rule c, or nil. An entry for an earlier
// uid or revision is stale, the same test ApplyAck uses, and a released rule
// has nothing left to answer.
func denialOf(s constraints.State, c constraints.Constraint) *denialView {
	p, ok := s.Pending[c.ID]
	if !ok || c.Released || p.ConstraintUID != c.UID || p.Revision != c.Revision {
		return nil
	}
	d := &denialView{At: p.At.UTC(), Paths: []string{}, Result: p.Result}
	for _, m := range p.Matches {
		if m.Path != "" && !slices.Contains(d.Paths, m.Path) && len(d.Paths) < maxDenialPaths {
			d.Paths = append(d.Paths, m.Path)
		}
	}
	return d
}

type pendingView struct {
	Prompts    int    `json:"prompts"`
	ToRevision int    `json:"to_revision"`
	LastError  string `json:"last_error,omitempty"`
}

func viewOf(r sessionRef) sessionView {
	v := recordedViewOf(r)
	readiness := hookflow.CompletionReadiness(r.state)
	v.RuleReviews, v.ReadinessComplete, v.ReadinessCheckedAt = readiness.Reviews, readiness.Complete, readiness.CheckedAt
	return v
}

// recordedViewOf is viewOf without the chat's readiness, which reads its
// project's rules now and asks Git where they are. Lists show no readiness.
func recordedViewOf(r sessionRef) sessionView {
	s := r.state
	advisory := sessionAdvisoryOnly(r.tool)
	goalViewOf := func(g constraints.Goal) goalView {
		return goalView{Text: g.Text, Source: g.Source, Status: g.Status, Revision: g.Revision, UpdatedAt: g.UpdatedAt.UTC(),
			NonGoals: g.NonGoals, Requirements: g.Requirements, AreaPaths: goalDisplayPaths(g, s.ProjectRoot)}
	}
	var retired []retiredViolationView
	for _, o := range constraints.RetiredViolations(s) {
		retired = append(retired, retiredViolationView{Source: o.Source, Ref: o.Ref, CheckedAt: o.CheckedAt})
	}
	v := sessionView{
		RetiredViolations: retired,
		TransferReview:    visibleTransferReview(s.TransferReview),
		Rules:             visibleTrackedRules(s), PendingHandoff: s.FollowThrough.Pending,
		Archived:        r.backupID != "",
		BackupID:        r.backupID,
		Protection:      constraints.ProtectionViewOf(s),
		AdvisoryOnly:    advisory,
		DesktopApproval: !advisory && desktopapproval.Available() && len(constraints.PendingDriftQuestions(s)) > 0,
		DriftApproval:   !advisory && outOfBandConfirmCapable() && len(constraints.PendingDriftQuestions(s)) > 0,
		SessionID:       s.SessionID, SessionRef: r.token(), Tool: r.tool, ProjectRoot: s.ProjectRoot, PromptRevision: s.PromptRevision,
		Goal:                    goalViewOf(s.EffectiveGoal()),
		AgentPlan:               s.AgentPlan,
		Constraints:             []constraintView{},
		Questions:               []attentionItem{},
		ExtractionUncertainties: s.ExtractionUncertainties,
		CarriedFrom:             s.CarriedFrom,
		AlignmentPolicy:         s.AlignmentPolicy,
	}
	if v.Archived {
		v.DesktopApproval, v.DriftApproval = false, false
	}
	if sel := s.Selection; sel.Provider != "" {
		sel.Reason = ""
		v.Inference = &sel
	}
	v.Goal.Op = s.Drift.GoalOp
	for _, prior := range s.Drift.GoalHistory {
		v.GoalHistory = append(v.GoalHistory, goalViewOf(prior))
	}
	for i, c := range s.AllConstraints() {
		cv := constraintView{ID: c.ID, UID: c.UID, Text: c.Text, Source: c.Source, Revision: c.Revision, Released: c.Released}
		if !advisory {
			cv.Denial = denialOf(s, c)
		}
		cv.Authority = "extracted"
		if i < len(s.Accepted.Constraints) {
			cv.Authority = "accepted"
		}
		switch {
		case c.Released:
		case c.Check == nil:
			cv.Check, cv.checkLine = "pending", "pending"
		default:
			cv.Check = c.Check.Kind + " (" + c.Check.Status + ")"
			cv.CheckDetail, cv.checkLine = c.Check, c.Check.Summary()
		}
		v.Constraints = append(v.Constraints, cv)
	}
	// The rule asks answered here; drift pauses are the drift view's below.
	if !v.Archived {
		waiting, _ := sessionDecisions(r)
		for _, item := range waiting {
			if item.Action.Type == "answer" {
				v.Questions = append(v.Questions, item)
			}
		}
	}
	if p := s.PendingExtraction; p != nil && !v.Archived {
		v.PendingExtraction = &pendingView{Prompts: len(p.Prompts), ToRevision: p.ToRevision, LastError: p.LastError}
	}
	v.Recovery, v.HistoryGap = s.Recovery, s.HistoryGap
	if intent := s.IntentCapture; intent != nil && intent.Status != "" {
		v.IntentCapture = &intentCaptureView{Status: intent.Status, Source: intent.Source, PromptRevision: intent.PromptRevision}
	}
	status, line := "archived", "drift: archived session"
	if !v.Archived {
		status, line = driftStatus(s, constraints.LoadDriftConfig(r.tool))
	}
	v.driftLine = line
	semanticAsks := slices.ContainsFunc(s.Asks.Records, func(q constraints.AskRecord) bool {
		return q.Method == constraints.MethodAlignmentGoal
	})
	if d := s.Drift; semanticAsks || d.GoalOp != "" || d.Segment != 0 || len(d.FilesInSegment) > 0 || len(d.Confirmations) > 0 || d.PendingQuestion != nil || len(d.PendingQuestions) > 0 || len(d.Receipts) > 0 || len(d.Deferred) > 0 {
		dv := &driftView{Status: status, Segment: d.Segment, FilesInSegment: len(d.FilesInSegment), Confirmations: len(d.Confirmations), Deferred: d.Deferred}
		if !advisory && !v.Archived && d.PendingQuestion != nil {
			dv.PendingQuestion = d.PendingQuestion.Question
		}
		if !advisory && !v.Archived && s.SealedAt.IsZero() {
			for _, q := range constraints.PendingDriftQuestions(s) {
				dv.Questions = append(dv.Questions, driftQuestionView{ID: q.ID, Question: q.Question, At: q.At, GoalRevision: q.Result.GoalRevision, Paths: q.Paths()})
			}
		}
		for _, receipt := range d.Receipts {
			dv.Resolutions = append(dv.Resolutions, driftResolutionView{ID: receipt.QuestionID, Form: receipt.Form, Outcome: constraints.DriftApplied, At: receipt.At})
		}
		for _, q := range s.Asks.Records {
			if q.Method != constraints.MethodAlignmentGoal {
				continue
			}
			if !advisory && !v.Archived && constraints.AskOpen(s, q) && s.SealedAt.IsZero() {
				revision, _ := strconv.Atoi(q.RuleRevisionUID)
				var paths []string
				if q.Path != "" {
					paths = []string{q.Path}
				}
				dv.Questions = append(dv.Questions, driftQuestionView{ID: q.ID,
					Question: hookflow.AskQuestion(hookflow.Ask{ID: q.ID, Reason: q.Reason}), At: q.AskedAt, GoalRevision: revision, Paths: paths})
			}
			if !q.AnsweredAt.IsZero() {
				form := q.Answer
				if form == constraints.AskStop {
					form = constraints.DriftAckDecline
				}
				dv.Resolutions = append(dv.Resolutions, driftResolutionView{ID: q.ID, Form: form, Outcome: constraints.DriftApplied, At: q.AnsweredAt})
			}
		}
		v.Drift = dv
	}
	v.Judged = s.Judged
	if s.Interruptions.Total > 0 {
		in := s.Interruptions
		v.Interruptions = &in
	}
	if !v.Archived {
		v.OrgBlocks = orgBlocksOf(r)
		if advisory {
			for i := range v.OrgBlocks {
				v.OrgBlocks[i].Replies = []string{}
			}
		}
	}
	return v
}

// driftStatus is drift's state for `session show`: active, with how many
// rules the developer authored (constraints added from the CLI), or why not.
func driftStatus(s constraints.State, cfg constraints.DriftConfig) (status, line string) {
	authored := 0
	for _, c := range s.Accepted.Constraints {
		if !c.Released && c.Source == constraints.SourceCLI {
			authored++
		}
	}
	switch {
	case !cfg.On():
		return "off", "drift: off (drift.json enabled=false)"
	case s.EffectiveGoal().Status == constraints.GoalReleased:
		return "inactive", "drift: inactive (goal released)"
	case strings.TrimSpace(s.EffectiveGoal().Text) == "":
		return "inactive", "drift: inactive (no goal yet)"
	case s.EffectiveGoal().Status == constraints.GoalComplete:
		return "inactive", "drift: inactive (goal complete)"
	}
	return "active", fmt.Sprintf("drift: active (%d authored rules)", authored)
}

func (a *app) runSessionShow(args []string) int {
	fs := a.newFlagSet("openbox session show")
	sid := fs.String("session", "", "the session id (default: the newest session for this directory)")
	ref := fs.String("session-ref", "", "the opaque composite session reference")
	asJSON := fs.Bool("json", false, "print the session as JSON")
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.errorf("`openbox session show` takes no arguments")
	}
	db, indexState, err := openHomeIndex(sessionNow(), readMode())
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	r, err := resolveSessionSelector(*sid, *ref, db)
	if err != nil {
		return a.errorf("%v", err)
	}
	v := viewOf(r)
	if *asJSON {
		if err := indexedDocument(a.stdout, v, indexState); err != nil {
			return a.errorf("%v", err)
		}
		return exitOK
	}
	w := a.stdout
	fmt.Fprintf(w, "session: %s (%s)\n", v.SessionID, v.Tool)
	fmt.Fprintf(w, "project: %s\n", orUnset(v.ProjectRoot))
	if v.Archived {
		fmt.Fprintf(w, "archived session (read-only), backup %s\n", v.BackupID)
	}
	if v.CarriedFrom != "" {
		fmt.Fprintf(w, "carried from: %s\n", v.CarriedFrom)
	}
	if r := v.Recovery; r != nil && !v.Archived {
		fmt.Fprintf(w, "state: lost (%s at %s); covered edits are paused. Restore the goal or constraints, then run `openbox session recover`.\n",
			r.Reason, r.At.Format(time.RFC3339))
		if r.QuarantinedAs != "" {
			fmt.Fprintf(w, "state: the unreadable file was kept as %s\n", filepath.Join(sessionsDirOrEmpty(v.Tool), r.QuarantinedAs))
		}
	}
	if v.HistoryGap != "" {
		fmt.Fprintf(w, "history gap: %s (some prompts were never extracted; review the goal and constraints)\n", v.HistoryGap)
	}
	if len(v.RuleReviews) > 0 {
		fmt.Fprintln(w, hookflow.ReviewSummary(v.RuleReviews))
	}
	if v.PendingHandoff == "unverified" {
		fmt.Fprintln(w, "Catalyst could not verify this handoff. Open the session to retry verification.")
	} else if v.PendingHandoff != "" {
		fmt.Fprintln(w, "Handoff needs developer review. Open Decisions to return the work or allow this handoff once.")
	}
	g := r.state.EffectiveGoal()
	switch origin := constraints.GoalOrigin(g); {
	case g.Status == constraints.GoalReleased:
		fmt.Fprintln(w, "goal: released (a later prompt that states a task sets a new one)")
	case g.Text == "":
		fmt.Fprintln(w, "goal: none recorded")
	case g.Status == constraints.GoalComplete:
		fmt.Fprintf(w, "goal (rev %d, complete): %s (%s)\n", g.Revision, constraints.Quoted(g.Text), origin)
	default:
		fmt.Fprintf(w, "goal (rev %d): %s (%s)\n", g.Revision, constraints.Quoted(g.Text), origin)
	}
	if len(g.Requirements) > 0 {
		fmt.Fprintf(w, "requirements: %s\n", quotedList(g.Requirements, "; "))
	}
	if len(g.NonGoals) > 0 {
		fmt.Fprintf(w, "non-goals: %s\n", quotedList(g.NonGoals, "; "))
	}
	if len(g.AreaPaths) > 0 {
		fmt.Fprintf(w, "areas: %s\n", strings.Join(g.AreaPaths, ", "))
	}
	if len(v.AgentPlan) > 0 {
		fmt.Fprintf(w, "agent plan (the agent's own task list, never widens the goal): %s\n", quotedList(v.AgentPlan, "; "))
	}
	for _, item := range v.ExtractionUncertainties {
		fmt.Fprintf(w, "model unsure (not active): %s\n", constraints.Quoted(item))
	}
	for _, c := range v.Constraints {
		state := "check: " + c.checkLine
		if c.Released {
			state = "released"
		}
		if c.Source == constraints.SourceCLI {
			state += " (added by you)"
		}
		fmt.Fprintf(w, "%s %s    %s (%s)\n", c.ID, constraints.Quoted(c.Text), state, c.Authority)
	}
	for _, b := range v.OrgBlocks {
		where := ""
		if b.Path != "" {
			where = " at " + b.Path
		}
		state := "answer with `openbox session ack " + b.ID + " " + strings.Join(b.Replies, "|") + " <reason>`"
		switch {
		case b.Answer != "":
			state = "answered: " + b.Answer
		case len(b.Replies) == 0:
			state = "feedback only"
		}
		fmt.Fprintf(w, "%s %s %s%s    %s\n", b.ID, b.Label, b.Result, where, state)
	}
	if p := v.PendingExtraction; p != nil {
		line := fmt.Sprintf("pending extraction: %d prompt(s) for revision %d", p.Prompts, p.ToRevision)
		if p.LastError != "" {
			line += " (last attempt: " + p.LastError + ")"
		}
		fmt.Fprintln(w, line)
	}
	fmt.Fprintf(w, "goal_revision: %d\n", v.Goal.Revision)
	fmt.Fprintf(w, "goal_op: %s\n", orUnset(v.Goal.Op))
	fmt.Fprintln(w, v.driftLine)
	if p := v.AlignmentPolicy; p != nil {
		fmt.Fprintf(w, "alignment policy last observed: %s (%s, %s)\n", p.Mode, p.Source, p.ObservedAt.Format(time.RFC3339))
	}
	if d := v.Drift; d != nil {
		if d.PendingQuestion != "" {
			fmt.Fprintf(w, "drift question: %s\n", d.PendingQuestion)
		}
		if len(d.Deferred) > 0 {
			fmt.Fprintf(w, "drift deferred: %d path(s) wait for the pending goal\n", len(d.Deferred))
		}
	}
	switch j := v.Judged; {
	case j == nil || j.Verdict == "":
		fmt.Fprintln(w, "judged: not run yet")
	case j.Verdict == constraints.VerdictDeterministicOnly:
		fmt.Fprintf(w, "judged: %s (evidence %s; the judge is not run)\n", j.Verdict, orUnset(j.Evidence))
	default:
		fmt.Fprintf(w, "judged: %s (evidence %s)\n", j.Verdict, orUnset(j.Evidence))
	}
	in := constraints.Interruptions{}
	if v.Interruptions != nil {
		in = *v.Interruptions
	}
	fmt.Fprintf(w, "interruptions: %d/%d", in.Judged, constraints.JudgedCap)
	if in.Total > 0 {
		fmt.Fprintf(w, " (judged; %d question(s) in all: constraint %d, drift %d, judged %d)", in.Total,
			in.ByCause[constraints.CauseConstraint], in.ByCause[constraints.CauseDrift], in.ByCause[constraints.CauseJudged])
	}
	fmt.Fprintln(w)
	return exitOK
}

// runSessionMutate parses [--session <id>] <one argument>, applies fn under
// the session lock, and marks the change for re-telling to the agent at its
// next prompt.
func (a *app) runSessionMutate(name string, args []string, nArgs int, fn func(*constraints.State, string) (string, error)) int {
	fs := a.newFlagSet(name)
	sid := fs.String("session", "", "the session id (default: the newest session for this directory)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if nArgs == 0 && fs.NArg() != 0 {
		return a.errorf("`%s` takes no arguments after its flags", name)
	}
	if nArgs == 1 && (fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "") {
		return a.errorf("`%s` takes exactly one non-empty argument, after any flags", name)
	}
	r, err := resolveWritableSession(*sid, "")
	if err != nil {
		return a.errorf("%v", err)
	}
	var line string
	errNoFile := errors.New("the session state disappeared")
	updated, err := constraints.Update(r.scope(), func(s *constraints.State) error {
		if s.CreatedAt.IsZero() {
			return errNoFile
		}
		out, err := fn(s, fs.Arg(0))
		if err != nil {
			return err
		}
		s.InjectionPending = true
		line = out
		return nil
	})
	if err != nil {
		return a.errorf("%v", err)
	}
	if a.machine {
		a.setResult("session", viewOf(sessionRef{tool: r.tool, state: updated, mtime: updated.UpdatedAt}))
		return exitOK
	}
	fmt.Fprintln(a.stdout, line)
	return exitOK
}

// checkIDPattern is a constraint display id on the command line.
var checkIDPattern = regexp.MustCompile(`^C-[0-9]{1,3}$`)

// runSessionConstraintCheck edits the checks of one or more constraints:
// `constraint check C-n... [--deny g] [--allow g] [--kind k] [--confirm]`.
// Ids may come before or after the flags; --deny and --allow each take a
// list in the path-list form (a:b on macOS and Linux), where an empty value
// clears the list. Every id is edited under one lock, and one refusal
// writes nothing.
func (a *app) runSessionConstraintCheck(args []string) int {
	const name = "openbox session constraint check"
	fs := a.newFlagSet(name)
	sid := fs.String("session", "", "the session id (default: the newest session for this directory)")
	deny := fs.String("deny", "", "paths the constraint forbids: globs, paths or names, path-list separated (replaces the list)")
	allow := fs.String("allow", "", "the only paths the constraint permits under the project root, same form (replaces the list)")
	kind := fs.String("kind", "", "the check kind: path_scope, design_tokens, judged or advisory")
	confirm := fs.Bool("confirm", false, "accept the check as shown (proposed checks already enforce)")
	ids, flagArgs := splitCheckIDs(args)
	if code, ok := parseFlags(fs, flagArgs); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.errorf("`%s` takes constraint ids (C-n) and flags, not %q", name, fs.Arg(0))
	}
	if len(ids) == 0 {
		return a.errorf("`%s` needs at least one constraint id (C-n)", name)
	}
	e := constraints.CheckEdit{Kind: strings.TrimSpace(*kind), Confirm: *confirm}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "deny":
			e.SetDeny, e.Deny = true, splitGlobList(*deny)
		case "allow":
			e.SetAllow, e.Allow = true, splitGlobList(*allow)
		}
	})
	r, err := resolveWritableSession(*sid, "")
	if err != nil {
		return a.errorf("%v", err)
	}
	var lines []string
	errNoFile := errors.New("the session state disappeared")
	_, err = constraints.Update(r.scope(), func(s *constraints.State) error {
		if s.CreatedAt.IsZero() {
			return errNoFile
		}
		for _, id := range ids {
			c, err := constraints.EditCheck(s, id, e)
			if err != nil {
				return err
			}
			if c.Check == nil {
				lines = append(lines, c.ID+" check: pending")
				continue
			}
			lines = append(lines, c.ID+" "+c.Check.Summary())
		}
		s.InjectionPending = true
		return nil
	})
	if err != nil {
		return a.errorf("%v", err)
	}
	for _, l := range lines {
		fmt.Fprintln(a.stdout, l)
	}
	return exitOK
}

// splitCheckIDs separates constraint ids from flag arguments, so ids may
// sit anywhere; a flag's value is never taken for an id.
func splitCheckIDs(args []string) (ids, rest []string) {
	valueFlags := map[string]bool{"session": true, "deny": true, "allow": true, "kind": true}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if name := strings.TrimLeft(arg, "-"); strings.HasPrefix(arg, "-") && !strings.Contains(name, "=") && valueFlags[name] {
			rest = append(rest, arg)
			if i+1 < len(args) {
				i++
				rest = append(rest, args[i])
			}
			continue
		}
		if checkIDPattern.MatchString(arg) {
			ids = append(ids, arg)
			continue
		}
		rest = append(rest, arg)
	}
	return ids, rest
}

func splitGlobList(v string) []string {
	var out []string
	for _, g := range filepath.SplitList(v) {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

// addCompileBudget bounds the quick foreground attempt of constraint add.
const addCompileBudget = 5 * time.Second

var startRuleCompilation = hookflow.StartRuleCompilation // a seam for tests

func (a *app) compileAdded(scope constraints.Scope, added constraints.Constraint, revision int) {
	if scope.SessionID == "" || added.UID == "" {
		return
	}
	logger := log.New(a.stderr, "openbox: ", 0)
	ctx, cancel := context.WithTimeout(context.Background(), addCompileBudget)
	err := celcheck.CompileSessionRules(ctx, lmsCompiler(logger), scope, revision)
	cancel()
	s, loadErr := constraints.Load(scope)
	if loadErr == nil {
		if s.PromptRevision == revision && errors.Is(err, constraints.ErrCompileRetry) {
			startRuleCompilation(logger, scope, revision)
		}
		for _, c := range s.AllConstraints() {
			if c.UID == added.UID && c.Check != nil {
				fmt.Fprintf(a.stdout, "%s %s\n", c.ID, c.Check.Summary())
				return
			}
		}
	}
	fmt.Fprintf(a.stderr, "%s check: pending\n", added.ID)
}

// ackIDPattern is a block the developer can answer: a session constraint
// (C-n) or a rule-file or organization rule block (O-n).
var ackIDPattern = regexp.MustCompile(`^[CO]-[0-9]{1,6}$`)

// runSessionAck is `openbox session ack C-n|O-n... exception|wrong <reason>`:
// the same acknowledgement a prompt makes, applied the same way. C-n goes to
// the session's constraints, O-n to the rule acknowledgement store.
func (a *app) runSessionAck(args []string) int {
	const name = "openbox session ack"
	fs := a.newFlagSet(name)
	sid := fs.String("session", "", "the session id (default: the newest session for this directory)")
	// --session may sit anywhere; the rest is ids, the kind, then the
	// reason, which may itself mention an id.
	var flagArgs, pos []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--session" || arg == "-session":
			flagArgs = append(flagArgs, arg)
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		case strings.HasPrefix(arg, "--session=") || strings.HasPrefix(arg, "-session="):
			flagArgs = append(flagArgs, arg)
		default:
			pos = append(pos, arg)
		}
	}
	if code, ok := parseFlags(fs, flagArgs); !ok {
		return code
	}
	var ids, orgIDs []string
	for len(pos) > 0 && ackIDPattern.MatchString(pos[0]) {
		if strings.HasPrefix(pos[0], "O-") {
			orgIDs = appendUnique(orgIDs, pos[0])
		} else {
			ids = append(ids, pos[0])
		}
		pos = pos[1:]
	}
	words := pos
	if len(ids)+len(orgIDs) == 0 || len(words) < 2 || (words[0] != constraints.AckException && words[0] != constraints.AckWrong) {
		return a.errorf("usage: %s <C-n|O-n>... exception|wrong <reason> [--session <id>]", name)
	}
	reason := strings.TrimSpace(strings.Join(words[1:], " "))
	if reason == "" {
		return a.errorf("`%s` needs a reason", name)
	}
	r, err := resolveWritableSession(*sid, "")
	if err != nil {
		return a.errorf("%v", err)
	}
	var lines []string
	if len(ids) > 0 {
		res, err := hookflow.Acknowledge(r.scope(), ids, words[0], reason)
		if err != nil {
			return a.errorf("%v", declinedRecords(name, err))
		}
		lines = append(lines, res.Line)
	}
	if len(orgIDs) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), orgAckTimeout)
		defer cancel()
		line, err := hookflow.AcknowledgeOrg(ctx, log.New(a.stderr, "openbox: ", 0), r.scope(), r.tool, orgIDs, words[0], reason)
		if err != nil {
			return a.errorf("%v", declinedRecords(name, err))
		}
		lines = append(lines, line)
	}
	if a.machine {
		return a.setSessionResult(r.state.SessionID)
	}
	fmt.Fprintln(a.stdout, strings.Join(lines, "\n"))
	return exitOK
}

// orgAckTimeout bounds one rule acknowledgement from the terminal.
const orgAckTimeout = 10 * time.Second

var askIDPattern = regexp.MustCompile(`^[Qq]-[0-9]{1,6}$`)

// runSessionAnswer answers a question OpenBox put to the developer instead
// of deciding (a judged rule, the goal, or a rule it could not check), the
// same answer a `continue|stop|keep-asking Q-n` prompt gives.
func (a *app) runSessionAnswer(args []string) int {
	const name = "openbox session answer"
	fs := a.newFlagSet(name)
	sid := fs.String("session", "", "the session id (default: the newest session for this directory)")
	ref := fs.String("session-ref", "", "the opaque composite session reference")
	reason := fs.String("reason", "", "why the developer answered")
	flagArgs, pos := splitSessionAnswerArgs(args)
	if code, ok := parseFlags(fs, flagArgs); !ok {
		return code
	}
	if len(pos) != 2 || !askIDPattern.MatchString(pos[0]) ||
		(pos[1] != hookflow.AnswerContinue && pos[1] != hookflow.AnswerStop && pos[1] != hookflow.AnswerKeepAsking) {
		return a.errorf("usage: %s <Q-n> continue|stop|keep-asking [--session <id>]", name)
	}
	r, err := resolveWritableSession(*sid, *ref)
	if err != nil {
		return a.errorf("%v", err)
	}
	rationale, err := desktopDecisionRationale(fs, *reason, r.tool)
	if err != nil {
		return a.errorf("%v", err)
	}
	if r.state.CloudThread != nil {
		if pos[1] == hookflow.AnswerKeepAsking {
			return a.errorf("a cloud thread's question takes continue or stop")
		}
		if err := a.answerCloudQuestion(r, pos[0], pos[1] == hookflow.AnswerContinue); err != nil {
			return a.errorf("%v", alreadyResolved(err))
		}
		a.setResult("id", pos[0])
		a.setResult("answer", pos[1])
		return exitOK
	}
	line, err := hookflow.AnswerQuestionVia(r.scope(), pos[0], pos[1], constraints.AnsweredInApp, time.Now(), rationale)
	if err != nil {
		return a.errorf("%v", alreadyResolved(declinedRecords(name, err)))
	}
	a.setResult("id", pos[0])
	a.setResult("answer", pos[1])
	fmt.Fprintln(a.stdout, line)
	return exitOK
}

// splitSessionAnswerArgs also serves the confirmation guard so both paths
// recognize the same answer when flags surround its positional arguments.
func splitSessionAnswerArgs(args []string) (flagArgs, pos []string) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--reason" || arg == "-reason" || arg == "--session" || arg == "-session" || arg == "--session-ref" || arg == "-session-ref":
			flagArgs = append(flagArgs, arg)
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
		case strings.HasPrefix(arg, "--session=") || strings.HasPrefix(arg, "-session=") ||
			strings.HasPrefix(arg, "--session-ref=") || strings.HasPrefix(arg, "-session-ref=") ||
			strings.HasPrefix(arg, "--reason=") || strings.HasPrefix(arg, "-reason="):
			flagArgs = append(flagArgs, arg)
		default:
			pos = append(pos, arg)
		}
	}
	return flagArgs, pos
}

// sessionsDirOrEmpty is the tool's sessions directory, for display only.
func sessionsDirOrEmpty(tool string) string {
	dir, err := constraints.SessionsDir(tool)
	if err != nil {
		return ""
	}
	return dir
}

// runSessionRecover is the developer's explicit answer to lost state: the
// goal and constraints shown now are what the session enforces from here
// on. It clears the recovery marker and any history gap; the quarantined
// file stays on disk, untouched, for the developer to inspect or delete.
func (a *app) runSessionRecover(args []string) int {
	fs := a.newFlagSet("openbox session recover")
	sid := fs.String("session", "", "the session id (default: the open session for this directory)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return a.errorf("`openbox session recover` takes no arguments")
	}
	r, err := resolveWritableSession(*sid, "")
	if err != nil {
		return a.errorf("%v", err)
	}
	if r.state.Recovery == nil && r.state.HistoryGap == "" {
		if a.machine {
			return a.setSessionResult(r.state.SessionID)
		}
		fmt.Fprintln(a.stdout, "nothing to recover: the session's state is intact")
		return exitOK
	}
	if _, err := constraints.Update(r.scope(), func(s *constraints.State) error {
		s.Recovery, s.HistoryGap = nil, ""
		return nil
	}); err != nil {
		return a.errorf("recover: %v", err)
	}
	if a.machine {
		return a.setSessionResult(r.state.SessionID)
	}
	fmt.Fprintln(a.stdout, "recovered: covered edits are checked against the goal and constraints `openbox session show` lists")
	return exitOK
}

// setSessionResult ends a machine-mode change with the session's view as it
// is on disk now, exactly what `session show --json` prints.
func (a *app) setSessionResult(sid string) int {
	r, err := resolveSession(sid, nil)
	if err != nil {
		return a.errorf("%v", err)
	}
	a.setResult("session", viewOf(r))
	return exitOK
}

// sessionListEntry is one session in `session list --json`.
type sessionListEntry struct {
	agentID              string
	workspaceInteraction string
	cloudThread          bool
	OriginReason         string    `json:"origin_reason,omitempty"`
	Origin               string    `json:"origin,omitempty"`
	ParentSessionRef     string    `json:"parent_session_ref,omitempty"`
	Archived             bool      `json:"archived,omitempty"`
	BackupID             string    `json:"backup_id,omitempty"`
	SessionID            string    `json:"session_id"`
	SessionRef           string    `json:"session_ref"`
	Tool                 string    `json:"tool"`
	ProjectRoot          string    `json:"project_root"`
	ProjectGroupRoot     string    `json:"project_group_root,omitempty"`
	UpdatedAt            time.Time `json:"updated_at"`
	Goal                 goalView  `json:"goal"`
	ActiveConstraints    int       `json:"active_constraints"`
	PendingExtraction    bool      `json:"pending_extraction"`
	PendingQuestion      bool      `json:"pending_question"`
	// RecentBlocks counts the actions OpenBox blocked in this session in the
	// last 24 hours: rule and constraint verdicts and safety checks alike.
	RecentBlocks int `json:"recent_blocks"`
	// Drifted is whether the agent went outside its goal in the current task
	// segment and the developer let it continue.
	Drifted bool `json:"drifted"`
}

// sessionBlockWindow is how far back a session's blocks count as recent.
const sessionBlockWindow = 24 * time.Hour

// sessionNow is the clock the session read verbs use; a seam for tests.
var sessionNow = time.Now

// blocksBySession counts rule and Catalyst blocks and blocked safety findings since since,
// by session id, as today and status count them.
func blocksBySession(since, now time.Time, db *readindex.DB) (map[string]int, error) {
	out := map[string]int{}
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	ruleBlocks, err := readRuleBlocks(home, since, db)
	if err != nil {
		return nil, err
	}
	for _, b := range ruleBlocks {
		if b.SessionID != "" {
			out[b.SessionID]++
		}
	}
	// Blocked safety findings are only counted: no line is read.
	findings, err := db.FindingCountsBySession(since, blockedOutcomes)
	if err != nil {
		return nil, err
	}
	for ref, n := range findings {
		out[ref] += n
	}
	local, err := readLocalBlocks(db, since, time.Time{})
	if err != nil {
		return nil, err
	}
	counted := map[string]bool{}
	for _, b := range local {
		out[b.SessionID]++
		counted[b.Invocation] = true
	}
	// A goal or session-rule block is in the trace as well; one that is not
	// there still counts.
	history, _ := readAlignment(now, db)
	for _, e := range history {
		if e.Outcome == intervention.Blocked && !e.At.Before(since) && (e.InvocationID == "" || !counted[e.InvocationID]) {
			out[e.SessionID]++
		}
	}
	return out, nil
}

// runSessionList is `openbox session list --json`: every session on this
// machine, newest first, read from the local stores only. The app always
// names a session afterwards; it has no working directory to pick one by.
func (a *app) runSessionList(args []string) int {
	fs := a.newFlagSet("openbox session list")
	asJSON := fs.Bool("json", false, "print the sessions as JSON (required)")
	all := fs.Bool("all", false, "every session in one list, unpaged (for whole-set readers)")
	state := fs.String("state", "all", "filter: all, needs-you, on-track, or released")
	view := fs.String("workspace-view", "", "Workspace activity: chats, unconfirmed, background, or all")
	agent := fs.String("workspace-agent", "", "restrict the Workspace view to one provider")
	queryStdin := fs.Bool("query-stdin", false, "read one bounded search query JSON object from stdin")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 || !*asJSON {
		return a.errorf("usage: openbox session list --json [--page N] [--as-of T] [--all] [--state all|needs-you|on-track|released] [--workspace-view chats|unconfirmed|background|all [--workspace-agent claude-code|codex|muse]] [--query-stdin] [--no-ingest]")
	}
	if isFlagSet(fs, "workspace-view") && !slices.Contains([]string{"chats", "unconfirmed", "background", "all"}, *view) {
		a.errorf("--workspace-view must be chats, unconfirmed, background, or all")
		return exitUsage
	}
	if isFlagSet(fs, "workspace-agent") && (*view == "" || !slices.Contains(provider.Supported(), *agent)) {
		a.errorf("--workspace-agent requires --workspace-view and one of %s", strings.Join(provider.Supported(), ", "))
		return exitUsage
	}
	if !slices.Contains([]string{"all", "needs-you", "on-track", "released"}, *state) {
		return a.errorf("--state must be all, needs-you, on-track, or released")
	}
	query := ""
	if *queryStdin {
		var err error
		query, err = readSessionListQuery(a.stdin)
		if err != nil {
			return a.errorf("invalid session search input: %v", err)
		}
	}
	now := sessionNow()
	req, err := getPage(now)
	if err != nil {
		a.errorf("%v", err)
		return exitUsage
	}
	db, indexState, err := openHomeIndex(now, readMode())
	if err != nil {
		return a.errorf("%v", err)
	}
	defer db.Close()
	entries, err := a.sessionListEntries(db, now, *view, *agent)
	if err != nil {
		return a.errorf("%v", err)
	}
	active, err := sessionsWithMatchingActivity(db, query)
	if err != nil {
		return a.errorf("%v", err)
	}
	doc := sessionListDocument(entries, *state, query, active, *all, req)
	if *view != "" {
		doc["workspace_view"] = *view
		doc["origin_version"] = 1
	}
	return a.printIndexedDocument(doc, indexState)
}

// sessionsWithMatchingActivity is the sessions whose stored activity contains
// query, found by the store's history search. A query longer than that search
// accepts matches by the session's own fields only.
func sessionsWithMatchingActivity(db *readindex.DB, query string) (map[string]bool, error) {
	if query == "" || len(query) > readindex.MaxSearchTextBytes {
		return nil, nil
	}
	return db.SessionsMatchingText(context.Background(), query)
}

// sessionListEntries is every visible session's list entry, newest first,
// before state, search, and pagination.
func (a *app) sessionListEntries(db *readindex.DB, now time.Time, view, agent string) ([]sessionListEntry, error) {
	sessions := listBrowseSessions(db)
	if view == "" {
		// Recording exclusions already applied at capture. Historical suggestion
		// suppression is display-only and would drop retained decisions in a view.
		sessions = visibleSessions(db, sessions)
	}
	list, err := recordedEntries(db, now, sessions, agent)
	if err != nil {
		return nil, err
	}
	return listedEntries(db, list, view, agent), nil
}

// recordedEntries is what the sessions' own records say, which is most of the
// work of a list and the same for each view.
func recordedEntries(db *readindex.DB, now time.Time, sessions []sessionRef, agent string) ([]sessionListEntry, error) {
	blocks, err := blocksBySession(now.Add(-sessionBlockWindow), now, db)
	if err != nil {
		return nil, err
	}
	var list []sessionListEntry
	for _, r := range sessions {
		// A parent link cannot cross providers. Do not consult other
		// providers' native stores for a single-agent view.
		if agent != "" && r.tool != agent {
			continue
		}
		v := recordedViewOf(r)
		// Waiting on the developer: any decision Decisions lists as waiting.
		var waiting []attentionItem
		if !v.Archived {
			waiting, _ = sessionDecisions(r)
		}
		e := sessionListEntry{Archived: v.Archived, BackupID: v.BackupID, SessionID: v.SessionID, SessionRef: r.token(), Tool: v.Tool, ProjectRoot: v.ProjectRoot,
			UpdatedAt: r.mtime.UTC(), Goal: v.Goal, PendingExtraction: v.PendingExtraction != nil,
			PendingQuestion: len(waiting) > 0}
		e.agentID = r.state.AgentID
		e.workspaceInteraction = r.state.WorkspaceInteraction
		e.cloudThread = r.state.CloudThread != nil
		e.RecentBlocks = blocks[v.SessionID]
		for _, c := range r.state.Drift.Confirmations {
			if c.Segment == r.state.Drift.Segment {
				e.Drifted = true
			}
		}
		for _, c := range v.Constraints {
			if !c.Released {
				e.ActiveConstraints++
			}
		}
		list = append(list, e)
	}
	groupSessionProjects(list)
	return list, nil
}

// listedEntries adds where each session came from, as the view tells it, and
// leaves out what the view does not hold.
func listedEntries(db *readindex.DB, list []sessionListEntry, view, agent string) []sessionListEntry {
	if view == "" {
		annotateSessionOrigins(db, list)
		return list
	}
	annotateWorkspaceOrigins(db, list)
	return workspaceEntries(list, view, agent)
}

// Grouping is display-only. Keep checkout identity and archived history intact.
// Share one Git budget across the list and probe each checkout at most once.
func groupSessionProjects(list []sessionListEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	groups := make(map[string]string)
	for i, entry := range list {
		if entry.Archived || entry.BackupID != "" || !filepath.IsAbs(entry.ProjectRoot) {
			continue
		}
		root := filepath.Clean(entry.ProjectRoot)
		group, found := groups[root]
		if !found && ctx.Err() == nil {
			group = sessionProjectGroup(ctx, root, groups)
			groups[root] = group
		}
		list[i].ProjectGroupRoot = group
	}
}

func sessionProjectGroup(ctx context.Context, root string, groups map[string]string) string {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return ""
	}
	for dir := root; ctx.Err() == nil; dir = filepath.Dir(dir) {
		if group, found := groups[dir]; found {
			return group
		}
		marker, err := os.Lstat(filepath.Join(dir, ".git"))
		if errors.Is(err, os.ErrNotExist) && filepath.Dir(dir) != dir {
			continue
		}
		if err != nil || !marker.Mode().IsRegular() {
			return ""
		}
		group, _ := (obgit.Git{Dir: dir}).MainWorktreeRoot(ctx)
		groups[dir] = group
		return group
	}
	return ""
}

// sessionListDocument is the `session list` document for the entries that
// pass the state and query filters. A session matches the query by its own
// fields or, when active names it, by its recorded activity.
func sessionListDocument(entries []sessionListEntry, state, query string, active map[string]bool, all bool, req pageReq) map[string]any {
	list := []sessionListEntry{}
	for _, e := range entries {
		if sessionMatchesState(e, state) && (sessionMatchesQuery(e, query) || active[e.SessionRef]) {
			list = append(list, e)
		}
	}
	// A session's time changes in place, so the list is not cut at as_of: an
	// active session can move to page 1 between page loads.
	if all {
		info := newPageInfo(len(list), pageReq{Number: 1, AsOf: req.AsOf})
		info.Size, info.Pages = len(list), 1
		return sessionPage(entries, list, info)
	}
	page, info := pageOf(list, req)
	return sessionPage(entries, page, info)
}

// Keep navigation context separate from search hits and pagination totals.
func sessionPage(entries, page []sessionListEntry, info pageInfo) map[string]any {
	doc := map[string]any{"sessions": page, "page": info}
	if !slices.ContainsFunc(page, func(e sessionListEntry) bool { return e.ParentSessionRef != "" }) {
		return doc
	}
	byRef := make(map[string]sessionListEntry, len(entries))
	for _, e := range entries {
		byRef[e.SessionRef] = e
	}
	for _, e := range page {
		delete(byRef, e.SessionRef)
	}
	var ancestors []sessionListEntry
	for _, e := range page {
		for ref := e.ParentSessionRef; ref != ""; {
			parent, ok := byRef[ref]
			if !ok {
				break
			}
			delete(byRef, ref)
			ancestors = append(ancestors, parent)
			ref = parent.ParentSessionRef
		}
	}
	if len(ancestors) > 0 {
		doc["ancestors"] = ancestors
	}
	return doc
}

const maxSessionQueryInput = 512

type sessionListQuery struct {
	Query *string `json:"query"`
}

func readSessionListQuery(r io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxSessionQueryInput+1))
	if err != nil {
		return "", errors.New("could not read stdin")
	}
	if len(raw) > maxSessionQueryInput {
		return "", fmt.Errorf("stdin exceeds %d UTF-8 bytes", maxSessionQueryInput)
	}
	if !utf8.Valid(raw) {
		return "", errors.New("stdin is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req sessionListQuery
	if err := dec.Decode(&req); err != nil {
		return "", errors.New("stdin must be one JSON object with a query string")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", errors.New("stdin must contain exactly one JSON object")
	}
	if req.Query == nil {
		return "", errors.New("stdin must contain a query string")
	}
	return strings.TrimSpace(*req.Query), nil
}

func sessionMatchesState(e sessionListEntry, state string) bool {
	switch state {
	case "needs-you":
		return e.PendingQuestion
	case "released":
		return e.Goal.Status == constraints.GoalReleased
	case "on-track":
		return !e.Archived && e.Goal.Status == constraints.GoalActive && !e.PendingQuestion
	default:
		return true
	}
}

func sessionMatchesQuery(e sessionListEntry, query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	fields := []string{e.ProjectRoot, filepath.Base(e.ProjectRoot), e.Tool, e.SessionID, e.SessionRef, e.Goal.Text}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	return false
}

// alreadyResolved turns an answer to a question that is no longer open into the already_resolved
// machine error, with the answer it has and, where known, when and where it was given; any other
// error is returned as it is.
func alreadyResolved(err error) error {
	var done *constraints.AlreadyResolvedError
	if !errors.As(err, &done) {
		return err
	}
	fields := map[string]any{"id": done.ID, "answer": done.Answer}
	if !done.At.IsZero() {
		fields["answered_at"] = done.At.UTC().Format(time.RFC3339)
	}
	if done.Via != "" {
		fields["answered_via"] = done.Via
	}
	return &machineInputError{code: "already_resolved", exit: exitError, fields: fields, message: err.Error()}
}
