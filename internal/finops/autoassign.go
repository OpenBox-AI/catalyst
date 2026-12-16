package finops

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Every counted coding prompt ends up in a work item without a developer
// step. A confident classification names the work; anything else (abstained,
// failed, stale, capture off) joins the session's current work item, or a new
// one named from the prompt when the session has none. All of it is
// provisional, so a later confident result for the same turn still replaces
// it, and a developer allocation is never touched.

const (
	maxFallbackTitleRunes = 80
	// A fallback title must also fit validTitle's byte limit.
	maxFallbackTitleBytes = 200
	retiredTitle          = "Expired work item"
	// fallbackPrefix marks work named without the model. Such titles (a first
	// prompt line, a project and date) say nothing about the work's identity,
	// so this work is never joined or folded by title.
	fallbackPrefix = "auto-"
	// assignSettle keeps the catch-up pass off usage whose prompt job may not
	// have been queued yet.
	assignSettle = 2 * time.Minute
	// Each transaction must stay under MaxRecordBytes: a batch of allocations
	// and bindings is cut at assignBudget bytes of JSON, leaving room for the
	// work item and the record envelope.
	assignBudget = 24 << 10
	// A catch-up pass takes the store lock once per transaction and stops
	// after this many, so hooks never wait long and a backlog clears over
	// several passes.
	maxAssignTxPerRun = 16
)

// sessionTarget is the canonical work item a session is bound to, reading the
// pending patch before the stored state, or "" when it has none.
func sessionTarget(st state, p patch, key string) string {
	id := st.Head.Control.SessionItems[key]
	if v, ok := p.SessionItems[key]; ok {
		id = ""
		if v != nil {
			id = *v
		}
	}
	id = survivingItem(st.Items, id)
	if item, ok := st.Items[id]; ok && item.AliasOf == "" {
		return id
	}
	if v, ok := p.Items[id]; ok && v != nil {
		return id
	}
	return ""
}

// normalTitle folds case, punctuation at the ends, and runs of whitespace,
// so two suggestions naming the same work compare equal.
func normalTitle(s string) string {
	s = strings.Join(strings.Fields(strings.ToLower(s)), " ")
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
}

// joinable is work a new result may join or fold into: canonical, still live.
func joinable(item WorkItem) bool {
	return item.AliasOf == "" && !item.Partial && item.Title != retiredTitle && normalTitle(item.Title) != "" && !strings.HasPrefix(item.ID, fallbackPrefix)
}

// sameTitleItem is the oldest live canonical item in project with this title.
func sameTitleItem(st state, p patch, project, title string) (WorkItem, bool) {
	want := normalTitle(title)
	var best WorkItem
	found := false
	consider := func(item WorkItem) {
		if item.Project != project || !joinable(item) || normalTitle(item.Title) != want {
			return
		}
		if !found || item.CreatedAt.Before(best.CreatedAt) || item.CreatedAt.Equal(best.CreatedAt) && item.ID < best.ID {
			best, found = item, true
		}
	}
	for id, item := range st.Items {
		if v, ok := p.Items[id]; ok {
			if v == nil {
				continue
			}
			item = *v
		}
		consider(item)
	}
	for id, item := range p.Items {
		if _, ok := st.Items[id]; !ok && item != nil {
			consider(*item)
		}
	}
	return best, found
}

// fallbackTitle names work the model could not classify: the first line of
// the developer's prompt that has a word in it, else the project and the
// local date and time of the work, so work started on one day stays distinct.
func fallbackTitle(prompt, project string, at time.Time) string {
	title, _ := fallbackNamed(prompt, project, at)
	return title
}

// fallbackNamed is fallbackTitle with its TitleSource, "prompt" or "date".
func fallbackNamed(prompt, project string, at time.Time) (string, string) {
	for _, line := range strings.FieldsFunc(prompt, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line = strings.Join(strings.Fields(line), " ")
		if !worded(line) || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			continue
		}
		if utf8.RuneCountInString(line) > maxFallbackTitleRunes || len(line) > maxFallbackTitleBytes {
			cut := clipRunes(line, maxFallbackTitleRunes, maxFallbackTitleBytes)
			if i := strings.LastIndex(cut, " "); i > len(cut)/2 {
				cut = cut[:i]
			}
			line = strings.TrimRight(cut, " ,.;:-") + "…"
		}
		return line, "prompt"
	}
	if project == "" || project == "Project" {
		project = "Coding"
	}
	suffix := " work, " + at.Format("Jan 2, 3:04 PM")
	project = strings.TrimSpace(clipRunes(project, maxFallbackTitleRunes-utf8.RuneCountInString(suffix), maxFallbackTitleBytes-len(suffix)))
	return project + suffix, "date"
}

// provisionalTitle reports work still named without the model, which the
// model may name: automatic, canonical, whole, and titled from a prompt line
// or a date.
func provisionalTitle(item WorkItem) bool {
	return item.AliasOf == "" && !item.Partial && item.Provenance == "provisional" && strings.HasPrefix(item.ID, fallbackPrefix) && oneOf(item.TitleSource, "prompt", "date")
}

// worded reports whether s has a letter or digit: a line of fences, rules or
// shell symbols names nothing.
func worded(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) >= 0
}

// clipRunes cuts s at a rune boundary to at most runes runes and bytes bytes.
func clipRunes(s string, runes, bytes int) string {
	r := []rune(s)
	for len(r) > 0 && (len(r) > runes || len(string(r)) > bytes) {
		r = r[:len(r)-1]
	}
	return string(r)
}

func localTime(c control, at time.Time) time.Time {
	if loc, err := time.LoadLocation(c.Settings.Timezone); err == nil && c.Settings.Timezone != "" {
		return at.In(loc)
	}
	return at.Local()
}

// ensureSessionItem returns the session's canonical work item, creating one
// named title when the session has none. It never reuses an item the session
// is not a member of, so a developer's unbind stays in force and an item a
// developer named is never overwritten.
//
// A new date title (at is the time it names) never repeats a live one. New
// work has type typ, or General ("other") when typ is empty.
func (s *Store) ensureSessionItem(st state, p *patch, epoch uint64, provider, project, ref, native, seed, title, source, typ string, at time.Time) string {
	key := bindingKey(epoch, provider, project, scopedSession(ref, native), "")
	if id := sessionTarget(st, *p, key); id != "" {
		return id
	}
	id := fallbackID(seed)
	if v, ok := p.Items[id]; ok && v != nil {
		return id
	}
	if old, exists := st.Items[id]; exists {
		_, member := old.Memberships[ref]
		if old.AliasOf != "" || old.Partial || old.Provenance != "provisional" || ref == "" || !member {
			id = fallbackID(seed + "\x00" + old.ID + "\x00" + st.Head.Hash)
		}
	}
	now := s.now().UTC()
	item, ok := st.Items[id]
	if ok {
		item = cloneWorkItem(item)
	} else {
		if typ == "" {
			typ = "other"
		}
		item = WorkItem{ID: id, Project: project, Title: title, Type: typ, Status: "in_progress", Provenance: "provisional", Revision: st.Head.Control.Revision, CreatedAt: now, TitleSource: source}
		if source == "date" {
			at = at.UTC()
			item.Title, item.TitleAt = uniqueTitle(st, *p, projectLabels(st), project, id, title), &at
		}
	}
	item.UpdatedAt = now
	bindSession(&item, ref, provider, "provisional", now)
	p.Items[id] = &item
	p.SessionItems[key] = &id
	return id
}

func fallbackID(seed string) string { return fallbackPrefix + digest([]byte(seed))[:24] }

// session identifies the native session whose usage is being assigned. With
// adopt, the session's usage recorded with project "unknown" (no checkout
// resolved) belongs to it too: project is the one known project the session
// has. That usage keeps its own project field.
type session struct {
	epoch                          uint64
	provider, project, ref, native string
	adopt                          bool
}

func (v session) key(turn string) string {
	return bindingKey(v.epoch, v.provider, v.project, scopedSession(v.ref, v.native), turn)
}

func (v session) owns(o Observation) bool {
	return o.Epoch == v.epoch && o.Purpose == "coding" && o.Provider == v.provider && (o.Project == v.project || v.adopt && o.Project == "unknown") && o.SessionRef == v.ref && o.SessionID == v.native
}

// assign attaches unallocated, counted coding observations of the session
// that match keep to target with activity, and binds their turns so late
// usage follows, until the batch reaches budget bytes. Adopted usage of
// project "unknown" binds no turn: its turn key names its own project, which
// late usage of that turn would not match. Developer allocations and bindings
// are never replaced.
func assign(st state, p *patch, v session, target, activity string, keep func(Observation) bool, budget int) int {
	ids := make([]string, 0)
	for id, o := range st.Observations {
		if v.owns(o) && keep(o) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	size := func(key string, a *Allocation) int {
		k, _ := json.Marshal(key)
		b, _ := json.Marshal(a)
		return len(k) + len(b) + 2
	}
	n, used := 0, 0
	for _, id := range ids {
		o := st.Observations[id]
		key := canonicalKey(o)
		if _, ok := p.Allocations[key]; ok {
			continue
		}
		if _, ok := st.Allocations[key]; ok {
			continue
		}
		a := &Allocation{ObservationID: o.ID, WorkItemID: target, Activity: activity, Provenance: "provisional"}
		cost := size(key, a)
		turn := ""
		if o.TurnID != "" && o.Project == v.project {
			turn = v.key(o.TurnID)
			_, pending := p.Bindings[turn]
			_, stored := st.Head.Control.Bindings[turn]
			if pending || stored {
				turn = ""
			} else {
				cost += size(turn, &Allocation{WorkItemID: target, Activity: activity, Provenance: "provisional"})
			}
		}
		if used+cost > budget {
			break
		}
		used += cost
		p.Allocations[key] = a
		if turn != "" {
			p.Bindings[turn] = &Allocation{WorkItemID: target, Activity: activity, Provenance: "provisional"}
		}
		n++
	}
	return n
}

// newerJob reports whether a later prompt of the same session is queued: its
// result binds the session, so this job adds nothing.
func newerJob(st state, j Job) bool {
	for _, other := range st.Jobs {
		if other.ID != j.ID && other.Epoch == j.Epoch && other.Provider == j.Provider && other.Project == j.Project && other.SessionID == j.SessionID && other.SessionRef == j.SessionRef && other.InputRevision > j.InputRevision {
			return true
		}
	}
	return false
}

// fallbackPatch assigns a job's own prompt when classification produced no
// work item. A title the model wrote while abstaining names new work, and
// renames the work this job's own earlier failure named; otherwise the
// prompt line or date does. Earlier prompts of the session are left to the
// catch-up pass so one transaction stays small.
//
// typ and activity are what an abstaining classifier still said, "" when
// nothing classified the prompt. A labelled type types General work the
// usage joins, and a labelled activity labels the usage; otherwise both are
// inferred (relabel.go), and stay General or unknown when nothing fits.
func (s *Store) fallbackPatch(st state, j Job, modelTitle, typ, activity string) patch {
	p := newPatch()
	if newerJob(st, j) {
		return p
	}
	v := session{epoch: j.Epoch, provider: j.Provider, project: j.Project, ref: j.SessionRef, native: j.SessionID}
	label := projectLabels(st)[j.Project]
	title, source := fallbackNamed(j.Context, label, localTime(st.Head.Control, j.CreatedAt))
	// A model title that only repeats the prompt line, or names nothing
	// beyond the project, names nothing new.
	if validTitle(modelTitle) && normalTitle(modelTitle) != normalTitle(title) && !uninformativeTitle(modelTitle, label) {
		title, source = modelTitle, "model"
	}
	target := s.ensureSessionItem(st, &p, j.Epoch, j.Provider, j.Project, j.SessionRef, j.SessionID, j.ID, title, source, "", j.CreatedAt)
	item, ok := st.Items[target]
	if pending := p.Items[target]; pending != nil {
		item, ok = *pending, true
	}
	if source == "model" && target == fallbackID(j.ID) && ok && provisionalTitle(item) {
		item = cloneWorkItem(item)
		item.Title, item.TitleSource, item.TitleAt = title, source, nil
		p.Items[target] = &item
	}
	x := newLabelIndex(st)
	sess := labelSession(j.Provider, j.SessionRef, j.SessionID)
	prompt := gatedPrompt(j)
	if ok && retypable(item, correctedItems(st)) {
		if t := x.workType(typ, target, item.Project, x.sessions(target, sess), label, item.Title, prompt); t != "" {
			item = retyped(item, t, suggestedTitles(st))
			p.Items[target] = &item
		}
	}
	if j.TurnID == "" {
		return p
	}
	activity = x.activity(activity, target, sess, item.Type, label, item.Title, prompt)
	turn := v.key(j.TurnID)
	if old, ok := st.Head.Control.Bindings[turn]; !ok || old.Provenance != "developer" {
		p.Bindings[turn] = &Allocation{WorkItemID: target, Activity: activity, Provenance: "provisional"}
	}
	assign(st, &p, v, target, activity, func(o Observation) bool { return o.TurnID == j.TurnID }, assignBudget)
	return p
}

// AssignUnattributed is the catch-up pass. It finishes classification jobs
// no worker will ever finish, folds automatic work items that share a title
// into the oldest, types General automatic work and labels provisional usage
// that has no single activity (relabel.go), then gives counted coding usage
// that still has no work item one. Each transaction is one job, one fold, one
// labelling batch or one session's batch, under its own hold of the store
// lock. Sessions with a prompt still being classified are left to that
// result. It returns the number of jobs finished, items folded or typed, and
// observations labelled or assigned.
func (s *Store) AssignUnattributed(epoch uint64) (int, error) {
	changed := 0
	skip := map[string]bool{}
	for range maxAssignTxPerRun {
		n, err := s.assignStep(epoch, skip)
		if err != nil {
			return 0, err
		}
		if n == 0 {
			break
		}
		changed += n
	}
	return changed, nil
}

// minAssignBudget is the smallest batch a patch that does not fit a record
// is retried with before its work is skipped for the pass.
const minAssignBudget = 512

// fitPatch builds a batch at assignBudget bytes and, while the patch would
// not fit a record (the work item it carries counts too), rebuilds it at half
// the budget. ok is false when not even minAssignBudget fits.
func fitPatch(build func(budget int) (patch, int)) (patch, int, bool) {
	for budget := assignBudget; budget >= minAssignBudget; budget /= 2 {
		p, n := build(budget)
		if n == 0 {
			return p, 0, true
		}
		if raw, err := json.Marshal(p); err == nil && len(raw) <= MaxRecordBytes/2 {
			return p, n, true
		}
	}
	return patch{}, 0, false
}

// assignStep writes the next finished job, fold, labelling batch or session
// batch, skipping (for the rest of the pass) any whose patch would not fit a
// record. It returns 0 when there is nothing left to do.
func (s *Store) assignStep(epoch uint64, skip map[string]bool) (int, error) {
	changed := 0
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		write := func(id string, p patch, n int) (bool, error) {
			raw, e := json.Marshal(p)
			if e != nil || len(raw) > MaxRecordBytes/2 {
				skip[id] = true
				return false, nil
			}
			if _, e = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p}); e != nil {
				return false, e
			}
			changed = n
			return true, nil
		}
		if done, e := s.finishDeadJob(st); done || e != nil {
			changed = 1
			return e
		}
		for _, f := range s.foldPatches(st) {
			if skip[f.id] {
				continue
			}
			if done, e := write(f.id, f.patch, 1); done || e != nil {
				return e
			}
		}
		x := newLabelIndex(st)
		for _, step := range []struct {
			id    string
			build func(int) (patch, int)
		}{
			{"\x00retype", func(budget int) (patch, int) { return retypePatch(st, x, budget) }},
			{"\x00relabel", func(budget int) (patch, int) { return relabelPatch(st, x, budget) }},
		} {
			if skip[step.id] {
				continue
			}
			p, n, ok := fitPatch(step.build)
			if !ok || n == 0 {
				skip[step.id] = true
				continue
			}
			if done, e := write(step.id, p, n); done || e != nil {
				return e
			}
		}
		busy := map[string]bool{}
		queued := map[string]bool{}
		latest := map[string]Job{}
		for _, j := range st.Jobs {
			key := bindingKey(j.Epoch, j.Provider, j.Project, scopedSession(j.SessionRef, j.SessionID), "")
			queued[key] = true
			if oneOf(j.State, "pending", "running") {
				busy[key] = true
			}
			if old, ok := latest[key]; j.Context != "" && (!ok || j.InputRevision > old.InputRevision) {
				latest[key] = j
			}
		}
		// Usage with no resolved checkout joins its session's work when the
		// session has exactly one known project.
		projects := map[string]map[string]bool{}
		for _, o := range st.Observations {
			if o.Epoch == epoch && o.Purpose == "coding" && o.Project != "" && o.Project != "unknown" {
				k := o.Provider + "\x00" + o.SessionRef + "\x00" + o.SessionID
				if projects[k] == nil {
					projects[k] = map[string]bool{}
				}
				projects[k][o.Project] = true
			}
		}
		known := func(o Observation) string {
			if ps := projects[o.Provider+"\x00"+o.SessionRef+"\x00"+o.SessionID]; len(ps) == 1 {
				for p := range ps {
					return p
				}
			}
			return ""
		}
		todo := map[string]session{}
		first := map[string]time.Time{}
		// The settle window waits for a prompt job that may not be queued
		// yet; a session that already has work or a job needs no wait.
		exempt := map[string]bool{}
		cutoff := s.now().UTC().Add(-assignSettle)
		for _, o := range st.Observations {
			if o.Epoch != epoch || o.Purpose != "coding" || o.Project == "" {
				continue
			}
			if _, ok := st.Allocations[canonicalKey(o)]; ok {
				continue
			}
			project := o.Project
			if project == "unknown" {
				if project = known(o); project == "" {
					continue
				}
			}
			key := bindingKey(epoch, o.Provider, project, scopedSession(o.SessionRef, o.SessionID), "")
			if busy[key] || skip[key] {
				continue
			}
			if queued[key] || sessionTarget(st, newPatch(), key) != "" {
				exempt[key] = true
			} else if !o.SourceTime.Before(cutoff) {
				continue
			}
			v := session{epoch: epoch, provider: o.Provider, project: project, ref: o.SessionRef, native: o.SessionID}
			v.adopt = known(o) == project
			todo[key] = v
			if at, ok := first[key]; !ok || o.SourceTime.Before(at) {
				first[key] = o.SourceTime
			}
		}
		keys := make([]string, 0, len(todo))
		for key := range todo {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		labels := projectLabels(st)
		for _, key := range keys {
			v := todo[key]
			keep := func(o Observation) bool { return exempt[key] || o.SourceTime.Before(cutoff) }
			sess := labelSession(v.provider, v.ref, v.native)
			label := labels[v.project]
			prompt := gatedPrompt(latest[key])
			p, n, ok := fitPatch(func(budget int) (patch, int) {
				p := newPatch()
				title, source := fallbackNamed(latest[key].Context, label, localTime(st.Head.Control, first[key]))
				typ := x.workType("", "", v.project, []string{sess}, label, title, prompt)
				target := s.ensureSessionItem(st, &p, epoch, v.provider, v.project, v.ref, v.native, key, title, source, typ, first[key])
				item := st.Items[target]
				if pending := p.Items[target]; pending != nil {
					item = *pending
				}
				activity := x.activity("unknown", target, sess, item.Type, label, item.Title, prompt)
				return p, assign(st, &p, v, target, activity, keep, budget)
			})
			if !ok || n == 0 {
				skip[key] = true
				continue
			}
			if done, e := write(key, p, n); done || e != nil {
				return e
			}
		}
		return nil
	})
	return changed, err
}

type fold struct {
	id    string
	patch patch
}

// foldPatches lists, one per patch, each automatic work item that shares a
// project and title with an older live item, aliased to that item. Usage
// keeps its allocation and counts under the survivor through alias
// resolution, so a fold never rewrites allocations. Work a developer named is
// never aliased.
func (s *Store) foldPatches(st state) []fold {
	groups := map[string][]WorkItem{}
	for _, item := range st.Items {
		if joinable(item) {
			k := item.Project + "\x00" + normalTitle(item.Title)
			groups[k] = append(groups[k], item)
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	now := s.now().UTC()
	var out []fold
	for _, k := range keys {
		group := groups[k]
		if len(group) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			if !group[i].CreatedAt.Equal(group[j].CreatedAt) {
				return group[i].CreatedAt.Before(group[j].CreatedAt)
			}
			return group[i].ID < group[j].ID
		})
		for _, item := range group[1:] {
			// Work whose status a developer set keeps it: folding it away would
			// drop that status. It can still be the oldest, which others join.
			if item.Provenance != "provisional" || item.StatusAt != nil {
				continue
			}
			p := newPatch()
			target := cloneWorkItem(group[0])
			item = cloneWorkItem(item)
			for ref, m := range item.Memberships {
				if _, ok := target.Memberships[ref]; !ok {
					if target.Memberships == nil {
						target.Memberships = map[string]SessionMembership{}
					}
					target.Memberships[ref] = m
				}
			}
			item.AliasOf = target.ID
			item.UpdatedAt = now
			target.UpdatedAt = now
			p.Items[item.ID] = &item
			p.Items[target.ID] = &target
			for key, id := range st.Head.Control.SessionItems {
				if id == item.ID {
					to := target.ID
					p.SessionItems[key] = &to
				}
			}
			out = append(out, fold{item.ID, p})
		}
	}
	return out
}
