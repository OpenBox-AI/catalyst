package main

import (
	"bytes"
	"context"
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
// page 1 of every state filter, and the unpaged list.
var sessionListDocs = []struct {
	state string
	all   bool
	args  []string
}{
	{"all", false, []string{"session", "list"}},
	{"all", true, []string{"session", "list", "--all"}},
	{"needs-you", false, []string{"session", "list", "--state", "needs-you"}},
	{"on-track", false, []string{"session", "list", "--state", "on-track"}},
	{"released", false, []string{"session", "list", "--state", "released"}},
}

// sessionListRefresh is how often the session lists are rebuilt when nothing
// they read changed: each counts the last 24 hours' blocks back from now.
const sessionListRefresh = time.Minute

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
	entries  []sessionListEntry
	read     bool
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

func (r *docCacheRun) sessionEntries() ([]sessionListEntry, error) {
	if !r.read {
		r.read = true
		r.entries, r.readErr = r.a.sessionListEntries(r.db, r.now, "", "")
	}
	return r.entries, r.readErr
}

func (r *docCacheRun) planSessionLists(map[string]readindex.StoredDoc) ([]readindex.DocPlan, error) {
	mark, err := r.db.HistoryMark()
	if err != nil {
		return nil, err
	}
	inputs := docInputs(struct {
		CLI     string    `json:"cli"`
		History string    `json:"history"`
		Window  time.Time `json:"window"`
	}{version, mark, r.now.UTC().Truncate(sessionListRefresh)})
	req := pageReq{Number: 1, AsOf: r.now.Truncate(time.Second).UTC()}
	var plans []readindex.DocPlan
	for _, d := range sessionListDocs {
		plans = append(plans, readindex.DocPlan{Key: docKey(d.args...), Version: machine.SchemaVersion, Inputs: inputs, Build: func() ([]byte, error) {
			entries, err := r.sessionEntries()
			if err != nil {
				return nil, err
			}
			doc := sessionListDocument(entries, d.state, "", nil, d.all, req)
			if d.state == "all" && !d.all {
				r.pageRefs, r.refsSet = nil, true
				for _, e := range doc["sessions"].([]sessionListEntry) {
					r.pageRefs = append(r.pageRefs, e.SessionRef)
				}
			}
			return machine.DocumentLine(doc)
		}})
	}
	return plans, nil
}

// timelineRefs are the sessions on the session list's first page, the ones
// the desktop opens a timeline from: as this pass built the list, else as the
// stored list names them.
func (r *docCacheRun) timelineRefs() ([]string, error) {
	if r.refsSet {
		return r.pageRefs, nil
	}
	raw, _, ok, err := r.db.Doc(docKindSessionList, docKey(sessionListDocs[0].args...))
	if err != nil || !ok {
		return nil, err
	}
	var list struct {
		Sessions []struct {
			SessionRef string `json:"session_ref"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	refs := make([]string, 0, len(list.Sessions))
	for _, s := range list.Sessions {
		refs = append(refs, s.SessionRef)
	}
	return refs, nil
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
	if r.read && r.readErr != nil {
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
