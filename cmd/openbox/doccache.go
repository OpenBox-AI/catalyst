package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

// The documents the desktop reads straight from the store
// (docs/architecture.md). Each is the exact line
// the CLI prints for one read the desktop makes, built here by the same code
// the command runs. A document's key is the desktop's CLI arguments without
// --json and --no-ingest, joined by NUL; a read that sends stdin appends NUL
// and the stdin object as compact JSON with its keys sorted.
const (
	docKindSessionList   = "session_list"
	docKindTimelineList  = "timeline_list"
	docKindFinopsSummary = "finops_summary"
)

// docKindVersion is the version a kind's documents are stored under: the
// version field the document itself carries.
func docKindVersion(kind string) int {
	switch kind {
	case docKindSessionList:
		return machine.SchemaVersion
	case docKindTimelineList:
		return timeline.ProjectionVersion
	case docKindFinopsSummary:
		return finops.Version
	}
	return 0
}

// docKey is a document's key: args joined by NUL.
func docKey(args ...string) string { return strings.Join(args, "\x00") }

// sessionListDocs are the session lists the desktop's screens open with:
// page 1 of every state filter, and the unpaged list. The Rune desktop cuts
// its lists from every activity in one.
var sessionListDocs = []struct {
	view  string
	state string
	all   bool
	args  []string
}{
	{"", "all", false, []string{"session", "list"}},
	{"", "all", true, []string{"session", "list", "--all"}},
	{"", "needs-you", false, []string{"session", "list", "--state", "needs-you"}},
	{"", "on-track", false, []string{"session", "list", "--state", "on-track"}},
	{"", "released", false, []string{"session", "list", "--state", "released"}},
	{"all", "all", true, allActivityArgs},
}

var allActivityArgs = []string{"session", "list", "--workspace-view", "all", "--all"}

// sessionListRefresh is how often the session lists are rebuilt when nothing
// they read changed: each counts the last 24 hours' blocks back from now.
const sessionListRefresh = time.Minute

// sessionListLag is how long a stored session list may trail the recorded
// one in nothing but when its sessions were last active. A working agent
// moves that time with every action, and a list names every session, so
// without this each pass would write all the lists to disk again.
var sessionListLag = 10 * time.Second

// rebuildDocCache brings the desktop's documents up to date after an ingest
// that wrote the heartbeat. A document is rebuilt only when what it is built
// from changed; when nothing did, the pass reads a few counters and marks
// each document current in one transaction.
func rebuildDocCache(db *readindex.DB, home string, now time.Time) (readindex.DocStats, error) {
	if db == nil {
		return readindex.DocStats{}, errors.New("doc cache: no store")
	}
	r := &docCacheRun{a: &app{stdout: io.Discard, stderr: io.Discard, getenv: os.Getenv}, db: db, home: home, now: now}
	defer r.close()
	return db.RefreshDocs([]readindex.DocBuilder{
		{Kind: docKindSessionList, Plan: r.planSessionLists},
		{Kind: docKindTimelineList, Plan: r.planTimelines, Budget: timelineDocBudget},
		{Kind: docKindFinopsSummary, Plan: r.planFinops},
	}, now)
}

// timelineDocBudget bounds the timeline work one pass starts: checking a
// session's timeline reads every row it owns, so with new evidence arriving
// each tick the rest wait for the next pass instead of slowing the tick.
var timelineDocBudget = 100 * time.Millisecond

// docCacheRun is one rebuild pass. The session list's entries are read at
// most once, and only when a list is rebuilt.
type docCacheRun struct {
	a        *app
	db       *readindex.DB
	home     string
	now      time.Time
	recorded []sessionListEntry            // of every session
	entries  map[string][]sessionListEntry // by Workspace view
	visible  map[string]bool               // the sessions a list without a view shows
	readErr  error
	pageRefs []string
	refsSet  bool
	finops   *finops.Store
}

func (r *docCacheRun) close() {
	if r.finops != nil {
		_ = r.finops.Close()
	}
}

func docInputs(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("doc cache: inputs: %v", err)) // only plain values are marshalled
	}
	return string(b)
}

func (r *docCacheRun) sessionEntries(view string) ([]sessionListEntry, error) {
	if entries, read := r.entries[view]; read || r.readErr != nil {
		return entries, r.readErr
	}
	if r.entries == nil {
		sessions := listBrowseSessions(r.db)
		if r.recorded, r.readErr = recordedEntries(r.db, r.now, sessions, ""); r.readErr != nil {
			return nil, r.readErr
		}
		r.visible = make(map[string]bool, len(sessions))
		for _, s := range visibleSessions(r.db, sessions) {
			r.visible[s.token()] = true
		}
		r.entries = make(map[string][]sessionListEntry)
	}
	entries := slices.Clone(r.recorded)
	if view == "" {
		entries = slices.DeleteFunc(entries, func(e sessionListEntry) bool { return !r.visible[e.SessionRef] })
	}
	entries = listedEntries(r.db, entries, view, "")
	r.entries[view] = entries
	return entries, nil
}

// sessionListInputs are a session list's inputs. Content is what the list
// says, apart from the times its sessions were last active.
type sessionListInputs struct {
	CLI     string    `json:"cli"`
	History string    `json:"history"`
	Window  time.Time `json:"window"`
	Content string    `json:"content"`
}

func (r *docCacheRun) planSessionLists(stored map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
	mark, err := r.db.HistoryMark()
	if err != nil {
		return nil, err
	}
	now := sessionListInputs{CLI: version, History: mark, Window: r.now.UTC().Truncate(sessionListRefresh)}
	req := pageReq{Number: 1, AsOf: r.now.Truncate(time.Second).UTC()}
	contents := map[string]string{}
	var plans []readindex.DocPlan
	for _, d := range sessionListDocs {
		key := docKey(d.args...)
		var was sessionListInputs
		prev, exists := stored[key]
		exists = exists && json.Unmarshal([]byte(prev.Inputs), &was) == nil
		inputs := now
		if inputs.Content = was.Content; !exists || inputs != was {
			content, read := contents[d.view]
			if !read {
				if content, err = r.sessionListContent(d.view); err != nil {
					return nil, err
				}
				contents[d.view] = content
			}
			inputs.Content = content
		}
		plans = append(plans, readindex.DocPlan{Key: key, Version: machine.SchemaVersion, Inputs: docInputs(inputs), Verify: func() bool {
			age := r.now.Sub(prev.BuiltAt)
			return was.CLI == now.CLI && was.Content == inputs.Content && age >= 0 && age < sessionListLag
		}, Build: func() ([]byte, error) {
			entries, err := r.sessionEntries(d.view)
			if err != nil {
				return nil, err
			}
			doc := sessionListDocument(entries, d.state, "", nil, d.all, req)
			if d.view != "" {
				doc["workspace_view"], doc["origin_version"] = d.view, 1
				r.pageRefs, r.refsSet = firstChats(entries), true
			}
			return machine.DocumentLine(doc)
		}})
	}
	return plans, nil
}

// sessionListContent is a digest of a view's sessions that stays the same
// while they only become active again, in whatever order.
func (r *docCacheRun) sessionListContent(view string) (string, error) {
	entries, err := r.sessionEntries(view)
	if err != nil {
		return "", err
	}
	if view != "" {
		r.pageRefs, r.refsSet = firstChats(entries), true
	}
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b sessionListEntry) int { return strings.Compare(a.SessionRef, b.SessionRef) })
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	for _, e := range entries {
		e.UpdatedAt = time.Time{}
		if err := enc.Encode(e); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// firstChats are the sessions the desktop opens a timeline from: the first page
// of confirmed chats, filled up with the newest other activity.
func firstChats(entries []sessionListEntry) []string {
	var refs []string
	for _, list := range [][]sessionListEntry{workspaceEntries(entries, "chats", ""), entries} {
		for _, e := range list {
			if len(refs) < pageSize && !slices.Contains(refs, e.SessionRef) {
				refs = append(refs, e.SessionRef)
			}
		}
	}
	return refs
}

// timelineRefs are the first chats as this pass built the list, else as the
// stored list names them.
func (r *docCacheRun) timelineRefs() ([]string, error) {
	if r.refsSet {
		return r.pageRefs, nil
	}
	raw, _, ok, err := r.db.Doc(docKindSessionList, docKey(allActivityArgs...))
	if err != nil || !ok {
		return nil, err
	}
	var list struct {
		Sessions []sessionListEntry `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return firstChats(list.Sessions), nil
}

// timelineInputs are a timeline document's inputs: the CLI that built it and
// the snapshot boundary up to which it is known to be current.
type timelineInputs struct {
	CLI string `json:"cli"`
	readindex.Boundary
}

// planTimelines keeps the newest page of each listed session's timeline. A
// document built at an older watermark stays while the trace rows since add
// nothing its list could show (the check the desktop's snapshot poll makes);
// its snapshot stays valid for the reads that page on from it.
func (r *docCacheRun) planTimelines(stored map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
	if r.readErr != nil {
		return nil, r.readErr
	}
	refs, err := r.timelineRefs()
	if err != nil {
		return nil, err
	}
	boundary, err := r.db.TimelineBoundary()
	if err != nil {
		return nil, err
	}
	now := timelineInputs{CLI: version, Boundary: boundary}
	inputs := docInputs(now)
	dir := resolveTraceDir(os.Getenv)
	var plans []readindex.DocPlan
	for _, ref := range refs {
		key := docKey("timeline", "--session-ref", ref, "--from-end")
		plans = append(plans, readindex.DocPlan{Key: key, Version: timeline.ProjectionVersion, Inputs: inputs,
			Verify:      func() bool { return r.timelineCurrent(key, ref, stored[key], now) },
			Build:       func() ([]byte, error) { return r.timelineDocument(dir, ref) },
			Unbuildable: func(failed string) bool { return timelineStillOverBudget(failed, now) }})
	}
	// The pass's budget goes first to the documents found current longest
	// ago, so under steady new evidence every session's turn comes round.
	slices.SortStableFunc(plans, func(a, b readindex.DocPlan) int {
		pa, okA := stored[a.Key]
		pb, okB := stored[b.Key]
		switch {
		case !okA || !okB:
			return cmpBool(okA, okB)
		default:
			return pa.CheckedAt.Compare(pb.CheckedAt)
		}
	})
	return plans, nil
}

// timelineStillOverBudget reports whether a timeline whose read ran out of a
// budget under failed inputs would again under now: the same CLI over the
// same cache and trace epoch. Within an epoch trace rows are only added
// (every deletion advances it), so a session's rows, links and bytes, which
// each budget counts, can only have grown.
func timelineStillOverBudget(failed string, now timelineInputs) bool {
	var was timelineInputs
	return json.Unmarshal([]byte(failed), &was) == nil && was.CLI == now.CLI && was.CacheID == now.CacheID && was.Epoch == now.Epoch
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	}
	return 1
}

// timelineCurrent reports whether a stored timeline built under prev still
// lists what a read at now would.
func (r *docCacheRun) timelineCurrent(key, ref string, prev readindex.StoredDoc, now timelineInputs) bool {
	var was timelineInputs
	if json.Unmarshal([]byte(prev.Inputs), &was) != nil || was.CLI != now.CLI || was.CacheID != now.CacheID || was.Epoch != now.Epoch {
		return false
	}
	raw, _, ok, err := r.db.Doc(docKindTimelineList, key)
	if err != nil || !ok {
		return false
	}
	var doc struct {
		Snapshot string `json:"snapshot"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Snapshot == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status, err := r.db.CheckSnapshot(ctx, ref, doc.Snapshot)
	return err == nil && status.Valid && !status.HasNewEvidence
}

// timelineDocument is `openbox timeline --json --session-ref ref --from-end`.
func (r *docCacheRun) timelineDocument(dir, ref string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snapshot, result, err := r.db.ReadTimeline(ctx, dir, ref, "", timeline.Filters{}, "", true)
	if err != nil {
		return nil, err
	}
	doc := newTimelineDocument("list", ref)
	setTimelineList(doc, snapshot, result)
	return timelineDocumentLine(doc)
}

// finopsSummaryQuery is the query the desktop's FinOps screen opens with:
// today in zone, grouped by work type, sorted by cost, nothing filtered. Its
// keys are sorted, as a document key carries stdin.
func finopsSummaryQuery(now time.Time, zone string, loc *time.Location) string {
	y, m, d := now.In(loc).Date()
	iso := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	return docInputs(map[string]string{
		"start": iso(time.Date(y, m, d, 0, 0, 0, 0, loc)), "end": iso(time.Date(y, m, d+1, 0, 0, 0, 0, loc)), "timezone": zone,
		"provider": "", "work_type": "", "project": "", "model": "", "group_by": "work_type", "sort": "cost",
	})
}

// planFinops keeps today's FinOps summary in the zone the projection was last
// built in: the desktop's own, once it has opened FinOps. Any other zone would
// rebuild the projection on every pass and the desktop's next read.
func (r *docCacheRun) planFinops(map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
	if !finops.Exists(r.home) {
		return nil, nil
	}
	store, err := openFinopsStore(r.home)
	if err != nil {
		return nil, err
	}
	r.finops = store
	zone, err := store.ProjectionTimezone()
	if err != nil {
		return nil, err
	}
	if zone == "" || zone == "Local" {
		return nil, nil
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, nil
	}
	status, err := store.Status()
	if err != nil {
		return nil, err
	}
	query := finopsSummaryQuery(r.now, zone, loc)
	inputs := docInputs(struct {
		CLI      string `json:"cli"`
		Epoch    uint64 `json:"epoch"`
		Revision uint64 `json:"revision"`
		Sequence uint64 `json:"sequence"`
		Timezone string `json:"timezone"`
	}{version, status.Epoch, status.Revision, status.Sequence, zone})
	return []readindex.DocPlan{{Key: docKey("finops", "summary", "--query-stdin", query), Version: finops.Version, Inputs: inputs, Build: func() ([]byte, error) {
		var q finops.Query
		if err := readFinopsInput(bytes.NewReader([]byte(query)), &q); err != nil {
			return nil, err
		}
		summary, err := store.Summary(q)
		if err != nil {
			return nil, err
		}
		return finopsDocumentLine("summary", summary)
	}}}, nil
}
