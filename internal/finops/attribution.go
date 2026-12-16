package finops

import (
	"encoding/json"
	"fmt"
	"strings"
)

func oneOf(v string, values ...string) bool {
	for _, s := range values {
		if s == v {
			return true
		}
	}
	return false
}
func validType(v string) bool {
	return oneOf(v, "feature", "bugfix", "docs", "style", "refactor", "test", "other", "unknown")
}
func validActivity(v string) bool {
	return oneOf(v, "investigate", "implement", "test", "document", "review", "rework", "mixed", "unknown")
}
func validTitle(v string) bool {
	return strings.TrimSpace(v) != "" && len(v) <= 240 && !strings.ContainsAny(v, "\x00\r\n")
}
func newPatch() patch {
	return patch{Bindings: map[string]*Allocation{}, SessionItems: map[string]*string{}, Items: map[string]*WorkItem{}, Allocations: map[string]*Allocation{}}
}
func beforePatch(st state, p patch) patch {
	before := newPatch()
	for id := range p.Items {
		if v, ok := st.Items[id]; ok {
			copy := v
			before.Items[id] = &copy
		} else {
			before.Items[id] = nil
		}
	}
	for id := range p.Allocations {
		if v, ok := st.Allocations[id]; ok {
			copy := v
			before.Allocations[id] = &copy
		} else {
			before.Allocations[id] = nil
		}
	}
	for key := range p.Bindings {
		if v, ok := st.Head.Control.Bindings[key]; ok {
			before.Bindings[key] = &v
		} else {
			before.Bindings[key] = nil
		}
	}
	for key := range p.SessionItems {
		if v, ok := st.Head.Control.SessionItems[key]; ok {
			before.SessionItems[key] = &v
		} else {
			before.SessionItems[key] = nil
		}
	}
	return before
}
func (s *Store) Mutate(req Mutation) (MutationResult, error) {
	var out MutationResult
	err := s.withLock(func() error {
		created, err := s.materialize()
		if err != nil {
			return err
		}
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		c := st.Head.Control
		req.Epoch = adoptFreshEpoch(created, req.Epoch, c.Epoch)
		if req.Epoch != c.Epoch {
			return ErrEpoch
		}
		if !validID(req.OperationID) {
			return ErrInvalid
		}
		if result, ok := st.Operations[req.OperationID]; ok {
			out = result
			out.Duplicate = true
			return nil
		}
		if req.ExpectedRevision != c.Revision {
			return ErrConflict
		}
		if req.SessionRef != "" && (!validSessionRef(req.SessionRef) || !validID(req.Provider)) {
			return ErrInvalid
		}
		if req.Title != nil && !validTitle(*req.Title) || req.Type != nil && !validType(*req.Type) || req.Activity != nil && !validActivity(*req.Activity) || req.Status != nil && !oneOf(*req.Status, "in_progress", "completed", "abandoned", "reopened") {
			return ErrInvalid
		}
		p := newPatch()
		now := s.now().UTC()
		item, exists := st.Items[req.WorkItemID]
		item = cloneWorkItem(item)
		if req.SessionRef != "" && exists && item.Project != req.Project {
			return ErrInvalid
		}
		if req.SessionRef != "" && oneOf(req.Action, "update", "unbind", "merge", "continuation", "split") {
			m, member := item.Memberships[req.SessionRef]
			if !exists || !member || m.Provider != req.Provider {
				return ErrInvalid
			}
		}
		if exists && item.AliasOf != "" {
			return fmt.Errorf("%w: use canonical work item %s", ErrConflict, item.AliasOf)
		}
		selected := map[string]Observation{}
		for _, id := range req.ObservationIDs {
			o, ok := st.Observations[id]
			if !ok {
				return fmt.Errorf("%w: observation missing", ErrInvalid)
			}
			if req.SessionRef != "" && (o.SessionRef != req.SessionRef || o.Provider != req.Provider || o.Project != req.Project) {
				return ErrInvalid
			}
			key := canonicalKey(o)
			if _, ok = selected[key]; ok {
				return fmt.Errorf("%w: duplicate selected unit", ErrInvalid)
			}
			selected[key] = o
		}
		destination := req.TargetID
		if destination == "" {
			destination = req.WorkItemID
		}
		switch req.Action {
		case "create", "split":
			if req.Title == nil || !validID(req.Project) {
				return ErrInvalid
			}
			if req.Action == "split" && len(selected) == 0 {
				return ErrInvalid
			}
			id := "work-" + digest([]byte(fmt.Sprintf("%d:%s", c.Epoch, req.OperationID)))[:24]
			typ := "unknown"
			if req.Type != nil {
				typ = *req.Type
			}
			status := "in_progress"
			if req.Status != nil {
				status = *req.Status
			}
			item = WorkItem{ID: id, Project: req.Project, Title: *req.Title, Type: typ, Status: status, Provenance: "developer", Revision: c.Revision + 1, CreatedAt: now, UpdatedAt: now, StatusAt: &now}
			p.Items[id] = &item
			destination = id
			out.WorkItemID = id
		case "bind", "unbind":
			if !exists || req.SessionRef == "" {
				return ErrInvalid
			}
			if req.Action == "bind" {
				bindSession(&item, req.SessionRef, req.Provider, "developer", now)
			} else {
				delete(item.Memberships, req.SessionRef)
				key := bindingKey(c.Epoch, req.Provider, req.Project, req.SessionRef, "")
				if c.SessionItems[key] == item.ID {
					p.SessionItems[key] = nil
				}
				prefix := bindingKey(c.Epoch, req.Provider, req.Project, req.SessionRef, "")
				for key, a := range c.Bindings {
					if strings.HasPrefix(key, prefix) && a.WorkItemID == item.ID {
						p.Bindings[key] = nil
					}
				}
			}
			item.UpdatedAt, item.Revision, item.Provenance = now, c.Revision+1, "developer"
			p.Items[item.ID] = &item
			out.WorkItemID = item.ID
		case "update":
			if !exists {
				return ErrInvalid
			}
			if req.Title != nil {
				item.Title, item.TitleSource, item.TitleAt = *req.Title, "", nil
			}
			if req.Type != nil {
				item.Type = *req.Type
			}
			if req.Status != nil {
				// Set even to the same status: re-saving it is how a developer
				// says "still open", which hides suggestions until new evidence.
				at := now
				item.Status, item.StatusAt = *req.Status, &at
			}
			item.Revision = c.Revision + 1
			item.UpdatedAt = now
			// A status alone leaves automatic work automatic, so the model can
			// still name it and duplicates can still fold into it.
			if req.Title != nil || req.Type != nil || req.Activity != nil || len(selected) > 0 {
				item.Provenance = "developer"
			}
			p.Items[item.ID] = &item
			out.WorkItemID = item.ID
			if req.Activity != nil {
				for key, a := range st.Allocations {
					if req.SessionRef != "" {
						o := st.Observations[a.ObservationID]
						if o.SessionRef != req.SessionRef || o.Provider != req.Provider {
							continue
						}
					}
					if a.WorkItemID == item.ID && (len(selected) == 0 || selected[key].ID != "") {
						a.Activity = *req.Activity
						a.Provenance = "developer"
						copy := a
						p.Allocations[key] = &copy
					}
				}
			}
		case "assign":
			if destination == "" || len(selected) == 0 {
				return ErrInvalid
			}
		case "unassign":
			if len(selected) == 0 {
				return ErrInvalid
			}
			for key, o := range selected {
				a := Allocation{ObservationID: o.ID, Activity: "unknown", Provenance: "developer"}
				p.Allocations[key] = &a
			}
		case "merge", "continuation":
			target, ok := st.Items[req.TargetID]
			if !exists || !ok || item.ID == target.ID || target.AliasOf != "" || item.Project != target.Project {
				return ErrInvalid
			}
			target = cloneWorkItem(target)
			for ref, membership := range item.Memberships {
				if _, ok := target.Memberships[ref]; !ok {
					if target.Memberships == nil {
						target.Memberships = map[string]SessionMembership{}
					}
					target.Memberships[ref] = membership
				}
			}
			item.AliasOf = target.ID
			item.Revision = c.Revision + 1
			item.UpdatedAt = now
			target.Partial = target.Partial || item.Partial
			target.Revision = c.Revision + 1
			target.UpdatedAt = now
			p.Items[item.ID] = &item
			p.Items[target.ID] = &target
			for key, a := range st.Allocations {
				if a.WorkItemID == item.ID {
					a.WorkItemID = target.ID
					a.Provenance = "developer"
					copy := a
					p.Allocations[key] = &copy
				}
			}
			out.WorkItemID = target.ID
		case "undo":
			old, ok := st.Corrections[req.UndoOperationID]
			if !ok {
				return ErrInvalid
			}
			if req.SessionRef != "" {
				allowed := false
				for _, entry := range correctionHistory(st)[req.SessionRef] {
					if entry.OperationID == old.ID {
						allowed = true
						break
					}
				}
				if !allowed {
					return ErrInvalid
				}
			}
			current := beforePatch(st, old.After)
			if !patchEqual(current, old.After) {
				return fmt.Errorf("%w: intervening edit prevents undo", ErrConflict)
			}
			p = clonePatch(old.Before)
			for _, v := range p.Items {
				if v != nil {
					v.Revision = c.Revision + 1
					v.UpdatedAt = now
				}
			}
		default:
			return ErrInvalid
		}
		if req.Action == "create" || req.Action == "split" || req.Action == "assign" {
			target, ok := st.Items[destination]
			if v := p.Items[destination]; v != nil {
				target = *v
				ok = true
			}
			if !ok || target.AliasOf != "" || req.SessionRef != "" && target.Project != req.Project {
				return ErrInvalid
			}
			target = cloneWorkItem(target)
			if req.SessionRef != "" {
				bindSession(&target, req.SessionRef, req.Provider, "developer", now)
			}
			activity := "unknown"
			if req.Activity != nil {
				activity = *req.Activity
			}
			for key, o := range selected {
				if o.Project != target.Project {
					return fmt.Errorf("%w: cross-project assignment", ErrInvalid)
				}
				if req.Action == "split" && req.WorkItemID != "" && st.Allocations[key].WorkItemID != req.WorkItemID {
					return ErrConflict
				}
				bindSession(&target, o.SessionRef, o.Provider, "developer", now)
				a := Allocation{ObservationID: o.ID, WorkItemID: destination, Activity: activity, Provenance: "developer"}
				p.Allocations[key] = &a
			}
			target.UpdatedAt, target.Revision = now, c.Revision+1
			p.Items[destination] = &target
			out.WorkItemID = destination
		}
		c.Revision++
		out.Epoch = c.Epoch
		out.Revision = c.Revision
		corr := correction{Action: req.Action, ID: req.OperationID, Before: beforePatch(st, p), After: p, At: now, Result: out}
		tx := transaction{Kind: "correction", Control: controlUpdate(c), Correction: &corr}
		b, _ := json.Marshal(tx)
		if len(b) > MaxRecordBytes-1024 {
			return fmt.Errorf("%w: correction too large", ErrInvalid)
		}
		_, err = s.append(st.Head, tx)
		return err
	})
	return out, err
}

func patchEqual(a, b patch) bool {
	aa, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(aa) == string(bb)
}
