package finops

import (
	"encoding/json"
	"sort"
)

// Automatic labelling fills, best effort, the type of General work and the
// activity of unlabelled usage from what the ledger already knows: labels the
// same work or session already carries, the words of a title or captured
// prompt (keywords.go), and the activity a type implies. Every label it
// writes is provisional, so a later confident classification or any
// developer action replaces it, and a developer value is never touched. The
// catch-up pass applies it to usage already recorded, not only to new usage.

var (
	activityRank = []string{"investigate", "implement", "test", "document", "review", "rework"}
	typeRank     = []string{"feature", "bugfix", "docs", "style", "refactor", "test"}
)

// labelIndex counts the labels automatic labelling inherits: the labelled
// activities of each work item's and each session's allocations, and the
// work each session's usage went to.
type labelIndex struct {
	items           map[string]WorkItem
	itemActivity    map[string]map[string]int
	sessionActivity map[string]map[string]int
	sessionItems    map[string]map[string]bool
	itemSessions    map[string]map[string]bool
}

// labelSession identifies a native session whatever project its usage has.
func labelSession(provider, ref, native string) string {
	return provider + "\x00" + scopedSession(ref, native)
}

func newLabelIndex(st state) labelIndex {
	x := labelIndex{items: st.Items, itemActivity: map[string]map[string]int{}, sessionActivity: map[string]map[string]int{}, sessionItems: map[string]map[string]bool{}, itemSessions: map[string]map[string]bool{}}
	link := func(session, item string) {
		if x.sessionItems[session] == nil {
			x.sessionItems[session] = map[string]bool{}
		}
		if x.itemSessions[item] == nil {
			x.itemSessions[item] = map[string]bool{}
		}
		x.sessionItems[session][item], x.itemSessions[item][session] = true, true
	}
	count := func(m map[string]map[string]int, key, activity string) {
		if m[key] == nil {
			m[key] = map[string]int{}
		}
		m[key][activity]++
	}
	for _, a := range st.Allocations {
		if a.WorkItemID == "" {
			continue
		}
		item := survivingItem(st.Items, a.WorkItemID)
		o, seen := st.Observations[a.ObservationID]
		session := ""
		if seen {
			session = labelSession(o.Provider, o.SessionRef, o.SessionID)
			link(session, item)
		}
		if !labelledActivity(a.Activity) {
			continue
		}
		count(x.itemActivity, item, a.Activity)
		if session != "" {
			count(x.sessionActivity, session, a.Activity)
		}
	}
	for id, item := range st.Items {
		for ref, m := range item.Memberships {
			link(labelSession(m.Provider, ref, ""), survivingItem(st.Items, id))
		}
	}
	return x
}

// dominant is the key with the highest count, ties going to the earlier key
// in rank, or "" when none has a count.
func dominant(counts map[string]int, rank []string) string {
	best, n := "", 0
	for _, k := range rank {
		if counts[k] > n {
			best, n = k, counts[k]
		}
	}
	return best
}

// sessions lists the sessions whose usage went to item, plus extra.
func (x labelIndex) sessions(item string, extra ...string) []string {
	out := append([]string{}, extra...)
	for s := range x.itemSessions[item] {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// activity labels usage of item in session: the given activity when it is
// labelled; else the work item's dominant labelled activity, then the
// session's (this is also how "mixed" resolves); else the activity texts
// name; else the one the work's type implies; else "unknown".
func (x labelIndex) activity(given, item, session, workType, label string, texts ...string) string {
	if labelledActivity(given) {
		return given
	}
	if a := dominant(x.itemActivity[item], activityRank); a != "" {
		return a
	}
	if a := dominant(x.sessionActivity[session], activityRank); a != "" {
		return a
	}
	if a := keywordActivity(label, texts...); a != "" {
		return a
	}
	if a := typeActivity(workType); a != "" {
		return a
	}
	return "unknown"
}

// workType types item, work of project: the given type when it is labelled;
// else the type the other work of its sessions in the project dominantly
// has; else the type texts name; else "", which leaves the work General.
func (x labelIndex) workType(given, item, project string, sessions []string, label string, texts ...string) string {
	if labelledType(given) {
		return given
	}
	counts := map[string]int{}
	seen := map[string]bool{item: true}
	for _, s := range sessions {
		for id := range x.sessionItems[s] {
			if seen[id] {
				continue
			}
			seen[id] = true
			if w, ok := x.items[id]; ok && w.AliasOf == "" && w.Project == project && labelledType(w.Type) {
				counts[w.Type]++
			}
		}
	}
	if t := dominant(counts, typeRank); t != "" {
		return t
	}
	return keywordType(label, texts...)
}

// retypable reports General automatic work automatic labelling may type:
// canonical, whole, live, never typed or touched by a developer. A live
// developer correction keeps it as written, so the correction can be undone.
func retypable(item WorkItem, corrected map[string]bool) bool {
	return item.AliasOf == "" && !item.Partial && item.Provenance == "provisional" && item.Title != retiredTitle && !labelledType(item.Type) && !corrected[item.ID]
}

// retyped is item with type typ. Work named before title sources were
// recorded has its source written first: legacyTitleSource reads a fallback
// title from type "other", which the work no longer has.
func retyped(item WorkItem, typ string, named map[string]bool) WorkItem {
	item = cloneWorkItem(item)
	if item.TitleSource == "" {
		item.TitleSource = legacyTitleSource(item, named)
	}
	item.Type = typ
	return item
}

// itemPrompts maps work to the captured prompt of its latest job: the job
// whose fallback named it, else the latest job of a session bound to it.
// Only capture-permitted prompt text is read.
func itemPrompts(st state) map[string]string {
	own := map[string]Job{}
	bySession := map[string]Job{}
	for _, j := range st.Jobs {
		if gatedPrompt(j) == "" {
			continue
		}
		if old, ok := own[fallbackID(j.ID)]; !ok || j.InputRevision > old.InputRevision {
			own[fallbackID(j.ID)] = j
		}
		key := bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), "")
		if old, ok := bySession[key]; !ok || j.InputRevision > old.InputRevision {
			bySession[key] = j
		}
	}
	best := map[string]Job{}
	for key, id := range st.Head.Control.SessionItems {
		if j, ok := bySession[key]; ok {
			if old, seen := best[id]; !seen || j.CreatedAt.After(old.CreatedAt) {
				best[id] = j
			}
		}
	}
	for id, j := range own {
		best[id] = j
	}
	out := make(map[string]string, len(best))
	for id, j := range best {
		out[id] = j.Context
	}
	return out
}

// sessionPrompts maps each session to its latest captured prompt.
func sessionPrompts(st state) map[string]string {
	latest := map[string]Job{}
	for _, j := range st.Jobs {
		if gatedPrompt(j) == "" {
			continue
		}
		key := labelSession(j.Provider, j.SessionRef, j.SessionID)
		if old, ok := latest[key]; !ok || j.CreatedAt.After(old.CreatedAt) {
			latest[key] = j
		}
	}
	out := make(map[string]string, len(latest))
	for key, j := range latest {
		out[key] = j.Context
	}
	return out
}

// retypePatch types General automatic work, in ID order, until the batch
// reaches budget bytes. Work nothing fits stays General and is not written.
func retypePatch(st state, x labelIndex, budget int) (patch, int) {
	corrected := correctedItems(st)
	named := suggestedTitles(st)
	labels := projectLabels(st)
	prompts := itemPrompts(st)
	ids := make([]string, 0, len(st.Items))
	for id, item := range st.Items {
		if retypable(item, corrected) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	p := newPatch()
	n, used := 0, 0
	for _, id := range ids {
		item := st.Items[id]
		typ := x.workType("", id, item.Project, x.sessions(id), labels[item.Project], item.Title, prompts[id])
		if typ == "" {
			continue
		}
		next := retyped(item, typ, named)
		raw, err := json.Marshal(next)
		if err != nil {
			continue
		}
		if used+len(raw) > budget {
			break
		}
		used += len(raw)
		p.Items[id] = &next
		n++
	}
	return p, n
}

// relabelPatch labels provisional allocations and turn bindings that have no
// single activity, in key order, until the batch reaches budget bytes.
// Developer allocations and bindings are never read for rewriting, and usage
// nothing labels stays as it is.
func relabelPatch(st state, x labelIndex, budget int) (patch, int) {
	labels := projectLabels(st)
	prompts := sessionPrompts(st)
	p := newPatch()
	n, used := 0, 0
	add := func(key string, a Allocation, to map[string]*Allocation) bool {
		k, _ := json.Marshal(key)
		b, _ := json.Marshal(a)
		if used+len(k)+len(b)+2 > budget {
			return false
		}
		used += len(k) + len(b) + 2
		to[key] = &a
		n++
		return true
	}
	keys := make([]string, 0, len(st.Allocations))
	for key, a := range st.Allocations {
		if a.Provenance == "provisional" && a.WorkItemID != "" && !labelledActivity(a.Activity) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	// Every unlabelled allocation of one work item in one session gets the
	// same label: work it out once.
	decided := map[string]string{}
	for _, key := range keys {
		a := st.Allocations[key]
		o, ok := st.Observations[a.ObservationID]
		if !ok {
			continue
		}
		id := survivingItem(st.Items, a.WorkItemID)
		session := labelSession(o.Provider, o.SessionRef, o.SessionID)
		activity, seen := decided[id+"\x00"+session]
		if !seen {
			item := st.Items[id]
			activity = x.activity("unknown", id, session, item.Type, labels[item.Project], item.Title, prompts[session])
			decided[id+"\x00"+session] = activity
		}
		if !labelledActivity(activity) {
			continue
		}
		a.Activity = activity
		if !add(key, a, p.Allocations) {
			return p, n
		}
	}
	keys = keys[:0]
	for key, b := range st.Head.Control.Bindings {
		if b.Provenance == "provisional" && b.WorkItemID != "" && !labelledActivity(b.Activity) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		b := st.Head.Control.Bindings[key]
		id := survivingItem(st.Items, b.WorkItemID)
		item := st.Items[id]
		activity := x.activity(b.Activity, id, "", item.Type, labels[item.Project], item.Title)
		if !labelledActivity(activity) {
			continue
		}
		b.Activity = activity
		if !add(key, b, p.Bindings) {
			break
		}
	}
	return p, n
}
