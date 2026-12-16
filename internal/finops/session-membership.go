package finops

import (
	"encoding/hex"
	"maps"
	"strings"
	"time"
)

func validSessionRef(ref string) bool {
	if !strings.HasPrefix(ref, "sref1_") || len(ref) != 70 {
		return false
	}
	_, err := hex.DecodeString(ref[6:])
	return err == nil && strings.ToLower(ref) == ref
}
func cloneWorkItem(item WorkItem) WorkItem {
	item.Memberships = maps.Clone(item.Memberships)
	return item
}
func clonePatch(p patch) patch {
	copy := newPatch()
	for id, item := range p.Items {
		if item != nil {
			v := cloneWorkItem(*item)
			copy.Items[id] = &v
		} else {
			copy.Items[id] = nil
		}
	}
	for id, a := range p.Allocations {
		if a != nil {
			v := *a
			copy.Allocations[id] = &v
		} else {
			copy.Allocations[id] = nil
		}
	}
	for key, a := range p.Bindings {
		if a == nil {
			copy.Bindings[key] = nil
		} else {
			v := *a
			copy.Bindings[key] = &v
		}
	}
	for key, item := range p.SessionItems {
		if item == nil {
			copy.SessionItems[key] = nil
		} else {
			v := *item
			copy.SessionItems[key] = &v
		}
	}
	return copy
}
func bindSession(item *WorkItem, ref, provider, provenance string, now time.Time) {
	if ref == "" {
		return
	}
	if item.Memberships == nil {
		item.Memberships = map[string]SessionMembership{}
	}
	m, exists := item.Memberships[ref]
	if !exists {
		m = SessionMembership{Provider: provider, Provenance: provenance, CreatedAt: now}
	}
	if provenance == "developer" {
		m.Provenance = provenance
	}
	m.UpdatedAt = now
	item.Memberships[ref] = m
}

// Legacy keys stay readable. New bindings cannot cross canonical session scopes.
func scopedSession(ref, native string) string {
	if ref != "" {
		return ref
	}
	return native
}

// Work with no measurements uses membership activity; measurement-only filters
// cannot claim to match a model or activity that has never been recorded.
func membershipEligible(item WorkItem, q Query) bool {
	if q.Model != "" || q.Activity != "" || q.Purpose != "" || q.SessionID != "" || q.WorkItemID != "" && q.WorkItemID != item.ID {
		return false
	}
	matches := func(at time.Time) bool {
		return (q.Start == nil || !at.Before(*q.Start)) && (q.End == nil || at.Before(*q.End))
	}
	for ref, m := range item.Memberships {
		if (q.SessionRef == "" || ref == q.SessionRef) && (q.Provider == "" || m.Provider == q.Provider) && matches(m.UpdatedAt) {
			return true
		}
	}
	return q.SessionRef == "" && q.Provider == "" && matches(item.UpdatedAt)
}

func hasRecentMembership(item WorkItem, cutoff time.Time) bool {
	for _, m := range item.Memberships {
		if !m.UpdatedAt.Before(cutoff) {
			return true
		}
	}
	return false
}

// DispatchKey isolates worker ordering and leases even when providers reuse IDs.
func DispatchKey(ref, provider, project, native string) string {
	if ref != "" {
		return ref
	}
	return "legacy-" + digest([]byte(provider+"\x00"+project+"\x00"+native))
}
