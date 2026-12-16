package finops

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// OutcomeScanLimit bounds how many commits are read from one checkout.
const OutcomeScanLimit = 2000

// landingBudget bounds one checkout's landing check.
var landingBudget = 5 * time.Second

// OutcomeNote is stated with every outcome so a reader never takes the count
// for all the work done.
const OutcomeNote = "Only commits stamped with an OpenBox-Session trailer during a governed session are linked; commits made without one are not counted."

// maxSubjectBytes bounds one commit subject in the document.
const maxSubjectBytes = 256

// Reasons a recorded checkout could not be read.
const (
	CheckoutMissing    = "missing"
	CheckoutUnreadable = "unreadable"
	// CheckoutNotRepository is a project that is a plain directory, so it
	// has no commits to link.
	CheckoutNotRepository = "not_a_repository"
)

// countedUnit is the SQL condition for usage that counts as a task's work:
// raw, additive coding usage filed under a task.
const countedUnit = "aggregated=0 AND accounting='additive' AND purpose<>'openbox_analysis' AND item<>''"

// codingActivity is the SQL condition for usage that shows a developer
// working on a task, raw or folded into daily totals: what task costs count.
const codingActivity = "purpose<>'openbox_analysis' AND accounting NOT IN ('uncertain','session_aggregate')"

// Outcome is the document `openbox finops outcome` prints: the commits a task
// produced, found locally from the OpenBox-Session trailers of the checkouts
// its sessions recorded. Commit subjects stay on this machine.
type Outcome struct {
	Version    int    `json:"version"`
	Epoch      uint64 `json:"epoch"`
	Revision   uint64 `json:"revision"`
	Sequence   uint64 `json:"sequence"`
	WorkItemID string `json:"work_item_id"`
	// Since is the task's first activity, where the scan starts; nil when the
	// task has no usage.
	Since   *time.Time     `json:"since,omitempty"`
	Commits []LinkedCommit `json:"commits"`
	Linked  int            `json:"linked"`
	Totals  CommitTotals   `json:"totals"`
	Note    string         `json:"note"`
	// ScanLimit is the most commits read from one checkout; BoundReached says
	// at least one checkout held more.
	ScanLimit               int                   `json:"scan_limit"`
	BoundReached            bool                  `json:"bound_reached"`
	Checkouts               []CheckoutScan        `json:"checkouts"`
	UnavailableCheckouts    []UnavailableCheckout `json:"unavailable_checkouts"`
	SessionsWithoutCheckout []OutcomeSession      `json:"sessions_without_checkout"`
	// DetailExpired says some of the task's usage is past raw retention and
	// kept only as daily totals, which no longer name a session, so commits
	// from those sessions cannot be linked.
	DetailExpired bool `json:"detail_expired"`
	// Suggestion proposes a status change; nil when there is none.
	Suggestion *Suggestion `json:"suggestion,omitempty"`
}

// LinkedCommit is one commit credited to the task.
type LinkedCommit struct {
	SHA          string    `json:"sha"`
	Subject      string    `json:"subject"`
	AuthorTime   time.Time `json:"author_time"`
	LinesAdded   int64     `json:"lines_added"`
	LinesRemoved int64     `json:"lines_removed"`
	Checkout     string    `json:"checkout"`
	// Landed says whether one of the checkout's base branches holds the
	// commit or the same patch; nil when the checkout has no base or git
	// could not tell.
	Landed *bool `json:"landed,omitempty"`
}

type CommitTotals struct {
	LinesAdded   int64 `json:"lines_added"`
	LinesRemoved int64 `json:"lines_removed"`
}

// CheckoutScan is one checkout whose history was read.
type CheckoutScan struct {
	Path         string `json:"path"`
	Scanned      int    `json:"scanned"`
	BoundReached bool   `json:"bound_reached"`
	// Bases are the base branches its linked commits were checked against;
	// MissingBases are configured ones that name no commit.
	Bases        []string `json:"bases,omitempty"`
	MissingBases []string `json:"missing_bases,omitempty"`
}

type UnavailableCheckout struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// OutcomeSession is a task session whose commits were not checked because
// none of its records names a checkout.
type OutcomeSession struct {
	Provider   string `json:"provider"`
	SessionID  string `json:"session_id"`
	SessionRef string `json:"session_ref,omitempty"`
}

// HistoryCommit is a non-merge commit carrying OpenBox-Session trailers.
type HistoryCommit struct {
	SHA        string
	Subject    string
	AuthorTime time.Time
	Sessions   []string
}

// CommitLines is a commit's lines added and removed.
type CommitLines struct {
	Added   int64
	Removed int64
}

// CommitHistory reads a checkout's git history for Outcome. It must never
// fetch or write: no ref, no note, no lock.
type CommitHistory interface {
	// Project is ProjectID of the checkout.
	Project(ctx context.Context, checkout string) (string, error)
	// Stamped returns the stamped commits among at most limit non-merge
	// commits committed at or after since, how many commits it read, and
	// whether more remained.
	Stamped(ctx context.Context, checkout string, since time.Time, limit int) ([]HistoryCommit, int, bool, error)
	Lines(ctx context.Context, checkout string, shas []string) (map[string]CommitLines, error)
	// Landed checks shas against the checkout's base branches.
	Landed(ctx context.Context, checkout string, shas []string) (Landing, error)
}

// Landing is what one checkout's base branches say about its linked commits.
// With no Bases, Commits is empty: landing cannot be judged.
type Landing struct {
	Bases   []string
	Missing []string
	Commits map[string]bool
}

// sessionWork is one counted use of a session, for crediting a commit.
type sessionWork struct {
	at   time.Time
	item string
}

// outcomeScope is what the ledger says about a task before git is read.
type outcomeScope struct {
	project string
	since   time.Time
	// last is the task's latest usage across its whole history, whatever
	// period a list shows; zero when it has none.
	last      time.Time
	sessions  map[string]bool
	checkouts []string
	missing   []OutcomeSession
	work      map[string][]sessionWork // by session, oldest first
	expired   bool
}

// Outcome returns the commits credited to a work item. A commit belongs to a
// task's session when one of its OpenBox-Session trailers names the session's
// native id and its repository resolves to the task's project. A commit is
// credited to one task only: the one with the latest counted work, in any
// session the commit names, at or before the commit's author time.
func (s *Store) Outcome(ctx context.Context, workItemID string, history CommitHistory) (Outcome, error) {
	if !validID(workItemID) || workItemID == "unassigned" || history == nil {
		return Outcome{}, ErrInvalid
	}
	v, err := s.projection(Query{})
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{Version: Version, Epoch: v.meta.Head.Control.Epoch, Revision: v.meta.Head.Control.Revision, Sequence: v.meta.Head.Sequence, WorkItemID: workItemID, Commits: []LinkedCommit{}, Note: OutcomeNote, ScanLimit: OutcomeScanLimit, Checkouts: []CheckoutScan{}, UnavailableCheckouts: []UnavailableCheckout{}, SessionsWithoutCheckout: []OutcomeSession{}}
	item, ok := v.meta.Items[workItemID]
	if !ok {
		v.close()
		return out, ErrInvalid
	}
	task := survivingItem(v.meta.Items, item.ID)
	taskItem := cloneWorkItem(v.meta.Items[task])
	project := taskItem.Project
	// The projection lease is released before git runs.
	scope, err := v.outcomeScope(task, project)
	v.close()
	if err != nil {
		return out, err
	}
	out.SessionsWithoutCheckout = append(out.SessionsWithoutCheckout, scope.missing...)
	out.DetailExpired = scope.expired
	// Work with no usage has done nothing since its status was set; UpdatedAt
	// would also move when a fold or a retitle touches it.
	last := scope.last
	if last.IsZero() {
		last = taskItem.StatusSince()
	}
	if scope.since.IsZero() {
		out.Suggestion = suggestFor(taskItem, last, out, s.now())
		return out, nil
	}
	since := scope.since
	out.Since = &since

	seen := map[string]bool{}
	for _, checkout := range scope.checkouts {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !filepath.IsAbs(checkout) {
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: CheckoutUnreadable})
			continue
		}
		if _, err := os.Stat(checkout); err != nil {
			reason := CheckoutUnreadable
			if errors.Is(err, fs.ErrNotExist) {
				reason = CheckoutMissing
			}
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: reason})
			continue
		}
		repoProject, err := history.Project(ctx, checkout)
		if err != nil {
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: CheckoutUnreadable})
			continue
		}
		if repoProject != scope.project {
			continue // another project's repository: its commits are not this task's
		}
		if !strings.HasPrefix(repoProject, "git:") {
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: CheckoutNotRepository})
			continue
		}
		commits, scanned, bounded, err := history.Stamped(ctx, checkout, scope.since, OutcomeScanLimit)
		if err != nil {
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: CheckoutUnreadable})
			continue
		}
		out.Checkouts = append(out.Checkouts, CheckoutScan{Path: checkout, Scanned: scanned, BoundReached: bounded})
		out.BoundReached = out.BoundReached || bounded
		linked := []LinkedCommit{}
		for _, c := range commits {
			if seen[c.SHA] || !scope.credits(task, c) {
				continue
			}
			seen[c.SHA] = true
			linked = append(linked, LinkedCommit{SHA: c.SHA, Subject: boundedSubject(c.Subject), AuthorTime: c.AuthorTime.UTC(), Checkout: checkout})
		}
		if len(linked) == 0 {
			continue
		}
		shas := make([]string, len(linked))
		for i, c := range linked {
			shas[i] = c.SHA
		}
		lines, err := history.Lines(ctx, checkout, shas)
		if err != nil {
			for _, c := range linked {
				delete(seen, c.SHA)
			}
			out.UnavailableCheckouts = append(out.UnavailableCheckouts, UnavailableCheckout{Path: checkout, Reason: CheckoutUnreadable})
			continue
		}
		// The landing check has its own budget so it can never cost the commits
		// their answer: one that fails or runs out leaves landing unknown.
		landCtx, cancel := context.WithTimeout(ctx, landingBudget)
		landing, err := history.Landed(landCtx, checkout, shas)
		cancel()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return out, ctxErr
			}
			landing = Landing{}
		}
		scan := &out.Checkouts[len(out.Checkouts)-1]
		scan.Bases, scan.MissingBases = landing.Bases, landing.Missing
		for _, c := range linked {
			c.LinesAdded, c.LinesRemoved = lines[c.SHA].Added, lines[c.SHA].Removed
			if landed, ok := landing.Commits[c.SHA]; ok && len(landing.Bases) > 0 {
				c.Landed = &landed
			}
			out.Totals.LinesAdded += c.LinesAdded
			out.Totals.LinesRemoved += c.LinesRemoved
			out.Commits = append(out.Commits, c)
		}
	}
	sort.Slice(out.Commits, func(i, j int) bool {
		if out.Commits[i].AuthorTime.Equal(out.Commits[j].AuthorTime) {
			return out.Commits[i].SHA < out.Commits[j].SHA
		}
		return out.Commits[i].AuthorTime.After(out.Commits[j].AuthorTime)
	})
	out.Linked = len(out.Commits)
	out.Suggestion = suggestFor(taskItem, last, out, s.now())
	return out, nil
}

// credits reports whether a commit goes to task: among the counted work, at
// or before the commit's author time, of every session the commit names, the
// latest is the task's. Author time has whole-second resolution, so work
// within that second counts as before it.
func (sc outcomeScope) credits(task string, c HistoryCommit) bool {
	names := false
	for _, session := range c.Sessions {
		if sc.sessions[session] {
			names = true
			break
		}
	}
	if !names {
		return false
	}
	limit := c.AuthorTime.Add(time.Second)
	var best sessionWork
	for _, session := range c.Sessions {
		work := sc.work[session]
		i := sort.Search(len(work), func(i int) bool { return !work[i].at.Before(limit) })
		if i == 0 {
			continue
		}
		w := work[i-1]
		if best.item == "" || w.at.After(best.at) || w.at.Equal(best.at) && w.item < best.item {
			best = w
		}
	}
	return best.item == task
}

// outcomeScope reads the task's sessions, the checkouts any record of those
// sessions names, and the counted work of the task's project from the task's
// first activity on. Earlier work cannot outrank the task's own, so it is
// never needed to credit a commit.
func (v *view) outcomeScope(task, project string) (outcomeScope, error) {
	sc := outcomeScope{project: project, sessions: map[string]bool{}, work: map[string][]sessionWork{}}
	var first, latest sql.NullString
	var expired int
	// Last activity is coding usage, daily totals included; analysis and
	// uncertain records are not the developer working on the task.
	if err := v.db.QueryRow("SELECT MIN(source_time),MAX(CASE WHEN "+codingActivity+" THEN source_time END),COALESCE(MAX(aggregated),0) FROM finops_units WHERE item=?", task).Scan(&first, &latest, &expired); err != nil {
		return sc, err
	}
	sc.expired = expired == 1
	if latest.Valid {
		last, err := time.Parse(time.RFC3339Nano, latest.String)
		if err != nil {
			return sc, err
		}
		sc.last = last
	}
	if !first.Valid {
		return sc, nil
	}
	since, err := time.Parse(time.RFC3339Nano, first.String)
	if err != nil {
		return sc, err
	}
	sc.since = since

	rows, err := v.db.Query("SELECT DISTINCT session FROM finops_units WHERE item=? AND "+countedUnit, task)
	if err != nil {
		return sc, err
	}
	var sessions []any
	for rows.Next() {
		var session string
		if err = rows.Scan(&session); err != nil {
			rows.Close()
			return sc, err
		}
		sc.sessions[session] = true
		sessions = append(sessions, session)
	}
	if err = closeRows(rows); err != nil {
		return sc, err
	}
	if len(sessions) == 0 {
		return sc, nil
	}

	in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(sessions)), ",") + ")"
	rows, err = v.db.Query("SELECT session,provider,COALESCE(json_extract(data,'$.checkout'),''),COALESCE(json_extract(data,'$.session_ref'),'') FROM finops_units WHERE aggregated=0 AND session IN "+in+" ORDER BY session,provider", sessions...)
	if err != nil {
		return sc, err
	}
	checkouts, located := map[string]bool{}, map[string]bool{}
	unlocated := map[string]OutcomeSession{}
	for rows.Next() {
		var session, provider, checkout, ref string
		if err = rows.Scan(&session, &provider, &checkout, &ref); err != nil {
			rows.Close()
			return sc, err
		}
		if checkout != "" {
			checkouts[checkout], located[session] = true, true
			continue
		}
		if s, ok := unlocated[session]; !ok || s.SessionRef == "" && ref != "" {
			unlocated[session] = OutcomeSession{Provider: provider, SessionID: session, SessionRef: ref}
		}
	}
	if err = closeRows(rows); err != nil {
		return sc, err
	}
	for checkout := range checkouts {
		sc.checkouts = append(sc.checkouts, checkout)
	}
	sort.Strings(sc.checkouts)
	for session, s := range unlocated {
		if !located[session] {
			sc.missing = append(sc.missing, s)
		}
	}
	sort.Slice(sc.missing, func(i, j int) bool { return sc.missing[i].SessionID < sc.missing[j].SessionID })

	rows, err = v.db.Query("SELECT session,source_time,item FROM finops_units WHERE "+countedUnit+" AND project=? AND source_time>=? ORDER BY source_time,item", project, sqlTime(since))
	if err != nil {
		return sc, err
	}
	for rows.Next() {
		var session, at, item string
		if err = rows.Scan(&session, &at, &item); err != nil {
			rows.Close()
			return sc, err
		}
		t, e := time.Parse(time.RFC3339Nano, at)
		if e != nil {
			rows.Close()
			return sc, e
		}
		sc.work[session] = append(sc.work[session], sessionWork{at: t, item: item})
	}
	return sc, closeRows(rows)
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if e := rows.Close(); err == nil {
		err = e
	}
	return err
}

// boundedSubject keeps a subject within maxSubjectBytes without splitting a
// character.
func boundedSubject(s string) string {
	if len(s) <= maxSubjectBytes {
		return s
	}
	cut := maxSubjectBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
