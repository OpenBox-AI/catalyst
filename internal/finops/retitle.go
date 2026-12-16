package finops

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// TitleCandidate is automatic work still named by a prompt line or a date,
// for the default model to describe.
type TitleCandidate struct {
	ItemID   string
	Project  string
	Provider string
	// Title is the title read. ApplyTitle replaces only this title.
	Title  string
	Source string
	// Text is the redacted prompt text to describe: the prompt of the job
	// whose fallback named the work, else the session's latest prompt, else
	// the prompt-derived title itself.
	Text string
	at   time.Time
}

// TitleCandidates lists provisional work the model may still name, newest
// first. Work a developer named or touched, aliases, partial work and a
// date title with no prompt text to describe are never listed.
func (s *Store) TitleCandidates(epoch uint64) ([]TitleCandidate, error) {
	var out []TitleCandidate
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		out = titleCandidates(st)
		return nil
	})
	return out, err
}

func titleCandidates(st state) []TitleCandidate {
	own := map[string]Job{}
	latest := map[string]Job{}
	for _, j := range st.Jobs {
		if j.Context == "" {
			continue
		}
		own[fallbackID(j.ID)] = j
		key := bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), "")
		if old, ok := latest[key]; !ok || j.InputRevision > old.InputRevision {
			latest[key] = j
		}
	}
	sessions := map[string][]string{}
	for key, id := range st.Head.Control.SessionItems {
		sessions[id] = append(sessions[id], key)
	}
	named := suggestedTitles(st)
	corrected := correctedItems(st)
	labels := projectLabels(st)
	var out []TitleCandidate
	for _, item := range st.Items {
		if item.TitleSource == "" {
			item.TitleSource = legacyTitleSource(item, named)
		}
		if !provisionalTitle(item) || item.Title == retiredTitle || corrected[item.ID] {
			continue
		}
		j, found := own[item.ID]
		if !found {
			keys := sessions[item.ID]
			sort.Strings(keys)
			for _, key := range keys {
				if next, ok := latest[key]; ok && (!found || next.InputRevision > j.InputRevision) {
					j, found = next, true
				}
			}
		}
		// A prompt describes prompt-named work only when it still produces
		// the title; a later prompt of the session ("ok commit it") does
		// not, and the title itself is described instead.
		if item.TitleSource == "prompt" && found && fallbackTitle(j.Context, labels[item.Project], j.CreatedAt) != item.Title {
			j = Job{}
		}
		c := TitleCandidate{ItemID: item.ID, Project: item.Project, Provider: j.Provider, Title: item.Title, Source: item.TitleSource, Text: j.Context, at: item.UpdatedAt}
		if c.Text == "" && c.Source == "prompt" {
			c.Text = item.Title
		}
		if c.Text == "" {
			continue
		}
		if c.Provider == "" {
			c.Provider = memberProvider(item)
		}
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].at.Equal(out[b].at) {
			return out[a].at.After(out[b].at)
		}
		return out[a].ItemID < out[b].ItemID
	})
	return out
}

// correctedItems lists work a live developer correction wrote. Renaming it
// would make that correction impossible to undo, so it waits until the
// correction expires.
func correctedItems(st state) map[string]bool {
	out := map[string]bool{}
	for _, c := range st.Corrections {
		for id := range c.After.Items {
			out[id] = true
		}
	}
	return out
}

// suggestedTitles keys each work item and title a classification wrote.
func suggestedTitles(st state) map[string]bool {
	named := map[string]bool{}
	for _, sg := range st.Suggestions {
		if sg.WorkItemID != "" {
			named[sg.WorkItemID+"\x00"+sg.Title] = true
		}
	}
	return named
}

// legacyTitleSource classifies automatic work named before sources were
// recorded. A fallback names such work with
// type "other"; only a classification renames it, and records a suggestion
// with that title. So work of that type with no such suggestion was named
// by a date, or else by its prompt. Anything else keeps an empty source.
func legacyTitleSource(item WorkItem, named map[string]bool) string {
	if item.Type != "other" || named[item.ID+"\x00"+item.Title] || strings.ContainsAny(item.Title, "\r\n") {
		return ""
	}
	if dated, _ := dateTitleShape(item.Title); dated {
		return "date"
	}
	return "prompt"
}

// dateTitleShape reports whether title is a project-and-date title, with or
// without the time of day older builds left out, and whether it has the time.
// A uniqueness suffix such as " (2)" is part of the shape.
func dateTitleShape(title string) (dated, timed bool) {
	i := strings.LastIndex(title, " work, ")
	if i <= 0 {
		return false, false
	}
	rest := title[i+len(" work, "):]
	if j := strings.LastIndex(rest, " ("); j > 0 && strings.HasSuffix(rest, ")") {
		if _, err := strconv.Atoi(rest[j+2 : len(rest)-1]); err == nil {
			rest = rest[:j]
		}
	}
	if _, err := time.Parse("Jan 2, 3:04 PM", rest); err == nil {
		return true, true
	}
	if _, err := time.Parse("Jan 2", rest); err == nil {
		return true, false
	}
	return false, false
}

func timedDateTitle(title string) bool {
	_, timed := dateTitleShape(title)
	return timed
}

// genericTitleWords say nothing about which work a title names.
var genericTitleWords = map[string]bool{"work": true, "task": true, "session": true}

func titleWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// uninformativeTitle reports a title that names nothing beyond its project
// label and generic words ("Openbox shift-left work"). Such a title is no
// better than no title at all.
func uninformativeTitle(title, label string) bool {
	project := map[string]bool{}
	for _, w := range titleWords(label) {
		project[w] = true
	}
	for _, w := range titleWords(title) {
		if !project[w] && !genericTitleWords[w] {
			return false
		}
	}
	return true
}

// renamable reports work a fallback or the model may rename: work still named
// by a prompt line or a date, and automatic work the model named with a title
// that says nothing.
func renamable(item WorkItem, label string) bool {
	if provisionalTitle(item) {
		return true
	}
	return item.AliasOf == "" && !item.Partial && item.Provenance == "provisional" && item.TitleSource == "model" && uninformativeTitle(item.Title, label)
}

// needsDate reports work whose title is repaired to the project-and-date
// title without asking the model: a date title without its time, one dated
// before times were recorded, or one naming a later time than usage now on
// the ledger shows (at); and a model title that says nothing. A prompt line
// is dated only once the model has had its attempts, by ApplyDateTitle.
func needsDate(item WorkItem, label string, at time.Time) bool {
	switch item.TitleSource {
	case "date":
		return !timedDateTitle(item.Title) || item.TitleAt == nil || at.Before(*item.TitleAt)
	case "model":
		return uninformativeTitle(item.Title, label)
	}
	return false
}

// firstUses maps each work item to its earliest allocated coding usage,
// aliases counted under the work they were folded into.
func firstUses(st state) map[string]time.Time {
	out := map[string]time.Time{}
	for _, a := range st.Allocations {
		o, ok := st.Observations[a.ObservationID]
		if !ok || o.Purpose != "coding" {
			continue
		}
		id := survivingItem(st.Items, a.WorkItemID)
		if at, seen := out[id]; !seen || o.SourceTime.Before(at) {
			out[id] = o.SourceTime
		}
	}
	return out
}

// titleTime is when item's work was done: its first coding usage, else when
// it was created.
func titleTime(first map[string]time.Time, item WorkItem) time.Time {
	if at, ok := first[item.ID]; ok {
		return at
	}
	return item.CreatedAt
}

// uniqueTitle is base, with " (2)", " (3)" ... added while another live item
// whose project has the same label already has it: two checkouts of one
// repository are different projects with one label. Titles pending in p
// count as taken.
func uniqueTitle(st state, p patch, labels map[string]string, project, id, base string) string {
	label := labels[project]
	taken := map[string]bool{}
	take := func(other WorkItem) {
		if other.ID != id && other.AliasOf == "" && labels[other.Project] == label {
			taken[strings.ToLower(other.Title)] = true
		}
	}
	for key, other := range st.Items {
		if pending, ok := p.Items[key]; ok {
			if pending == nil {
				continue
			}
			other = *pending
		}
		take(other)
	}
	for key, other := range p.Items {
		if _, ok := st.Items[key]; !ok && other != nil {
			take(*other)
		}
	}
	title := base
	for n := 2; taken[strings.ToLower(title)]; n++ {
		title = base + " (" + strconv.Itoa(n) + ")"
	}
	return title
}

// datedTitle is item's unique project-and-date title for at, in the ledger's
// time zone.
func datedTitle(st state, p patch, labels map[string]string, item WorkItem, at time.Time) string {
	return uniqueTitle(st, p, labels, item.Project, item.ID, fallbackTitle("", labels[item.Project], localTime(st.Head.Control, at)))
}

type titleRepair struct {
	item WorkItem
	at   time.Time
}

// dueTitleRepairs lists the work RepairTitles dates, in the order it dates
// it: by when the work was done, then by ID, so suffixes never depend on map
// order.
func dueTitleRepairs(st state) []titleRepair {
	labels := projectLabels(st)
	corrected := correctedItems(st)
	named := suggestedTitles(st)
	first := firstUses(st)
	var due []titleRepair
	for _, item := range st.Items {
		if item.TitleSource == "" {
			item.TitleSource = legacyTitleSource(item, named)
		}
		at := titleTime(first, item)
		if !corrected[item.ID] && renamable(item, labels[item.Project]) && needsDate(item, labels[item.Project], at) {
			due = append(due, titleRepair{item, at})
		}
	}
	sort.Slice(due, func(a, b int) bool {
		if !due[a].at.Equal(due[b].at) {
			return due[a].at.Before(due[b].at)
		}
		return due[a].item.ID < due[b].item.ID
	})
	return due
}

func memberProvider(item WorkItem) string {
	refs := make([]string, 0, len(item.Memberships))
	for ref := range item.Memberships {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		if p := item.Memberships[ref].Provider; p != "" {
			return p
		}
	}
	return ""
}

// ApplyTitle names provisional work with a model-written title, only while
// the work still carries the title the caller read and nothing but a
// fallback has named it: a developer rename, a classification or another
// pass in between wins. A title that only repeats the one read, or names
// nothing beyond the project, is refused. It reports whether the title was
// written. The work keeps its place in the list: a new name is not new
// activity. General work whose new title names a type (keywords.go) takes
// it, still provisional.
func (s *Store) ApplyTitle(epoch uint64, id, read, title string) (bool, error) {
	if !validTitle(title) || normalTitle(title) == normalTitle(read) {
		return false, ErrInvalid
	}
	return s.renameProvisional(epoch, id, read, func(_ state, _ patch, labels map[string]string, item WorkItem) (WorkItem, error) {
		if uninformativeTitle(title, labels[item.Project]) {
			return item, ErrInvalid
		}
		item.Title, item.TitleSource, item.TitleAt = title, "model", nil
		// renameProvisional already refuses work a live correction wrote.
		if retypable(item, nil) {
			if t := keywordType(labels[item.Project], title); t != "" {
				item.Type = t
			}
		}
		return item, nil
	})
}

// ApplyDateTitle gives work the model could not name the project-and-date
// title, under the same conditions as ApplyTitle, so no raw prompt line, no
// untimed date and no model title that says nothing stays a title.
func (s *Store) ApplyDateTitle(epoch uint64, id, read string) (bool, error) {
	return s.renameProvisional(epoch, id, read, func(st state, p patch, labels map[string]string, item WorkItem) (WorkItem, error) {
		at := titleTime(firstUses(st), item)
		if item.TitleSource != "prompt" && !needsDate(item, labels[item.Project], at) {
			return item, nil
		}
		at = at.UTC()
		item.Title, item.TitleSource, item.TitleAt = datedTitle(st, p, labels, item, at), "date", &at
		return item, nil
	})
}

// RepairTitles dates, without asking the model, every piece of work whose
// title is an untimed date or a model title that says nothing, in a few
// bounded transactions. A repaired title matches neither case, so a second
// run writes nothing. It returns the number of items renamed.
func (s *Store) RepairTitles(epoch uint64) (int, error) {
	total := 0
	for range maxAssignTxPerRun {
		n, err := s.repairTitlesStep(epoch)
		if err != nil {
			return total, err
		}
		total += n
		if n == 0 {
			break
		}
	}
	return total, nil
}

func (s *Store) repairTitlesStep(epoch uint64) (int, error) {
	n := 0
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		labels := projectLabels(st)
		due := dueTitleRepairs(st)
		p := newPatch()
		used := 0
		for _, d := range due {
			item, at := cloneWorkItem(d.item), d.at.UTC()
			item.Title, item.TitleSource, item.TitleAt = datedTitle(st, p, labels, item, at), "date", &at
			raw, e := json.Marshal(item)
			if e != nil {
				return e
			}
			if used > 0 && used+len(raw) > assignBudget {
				break
			}
			used += len(raw)
			p.Items[item.ID] = &item
			n++
		}
		if n == 0 {
			return nil
		}
		_, err = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p})
		return err
	})
	return n, err
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// renameProvisional writes name's title while the work still carries the
// title read and only a fallback, or a model title that says nothing, named
// it. An empty name writes nothing.
func (s *Store) renameProvisional(epoch uint64, id, read string, name func(state, patch, map[string]string, WorkItem) (WorkItem, error)) (bool, error) {
	applied := false
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		item, ok := st.Items[id]
		if !ok || item.Title != read {
			return nil
		}
		if item.TitleSource == "" {
			item.TitleSource = legacyTitleSource(item, suggestedTitles(st))
		}
		labels := projectLabels(st)
		if !renamable(item, labels[item.Project]) || correctedItems(st)[id] {
			return nil
		}
		p := newPatch()
		renamed, err := name(st, p, labels, cloneWorkItem(item))
		if err != nil || renamed.Title == "" || renamed.Title == item.Title && renamed.TitleSource == item.TitleSource && sameTime(renamed.TitleAt, item.TitleAt) {
			return err
		}
		p.Items[id] = &renamed
		if _, err = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p}); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}
