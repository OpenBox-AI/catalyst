package main

// workspaceEntries selects the only rows allowed to participate in search,
// totals, paging and ancestor context. A child follows its verified root's
// view. Pending decisions additionally appear in Chats without changing origin.
func workspaceEntries(entries []sessionListEntry, view, agent string) []sessionListEntry {
	// The complete projection already has the full parent context.
	if view == "all" && agent == "" {
		return entries
	}
	byRef := make(map[string]*sessionListEntry, len(entries))
	for i := range entries {
		e := &entries[i]
		if agent == "" || e.Tool == agent {
			byRef[e.SessionRef] = e
		}
	}
	// Memoize whole chains so children may precede parents without repeated
	// walks. A missing parent or cycle cannot establish a chat.
	views := make(map[string]string, len(byRef))
	var viewOfRef func(string) string
	viewOfRef = func(ref string) string {
		if v, ok := views[ref]; ok {
			return v
		}
		e := byRef[ref]
		if e == nil {
			return "unconfirmed"
		}
		views[ref] = "unconfirmed"
		switch e.Origin {
		case "user":
			views[ref] = "chats"
		case "background":
			views[ref] = "background"
		case "subagent":
			if e.ParentSessionRef != "" {
				views[ref] = viewOfRef(e.ParentSessionRef)
			}
		}
		return views[ref]
	}
	eligible := func(ref string) bool {
		e := byRef[ref]
		return e != nil && (view == "all" || (view == "chats" && e.PendingQuestion) || viewOfRef(ref) == view)
	}
	out := make([]sessionListEntry, 0, len(byRef))
	for _, e := range entries {
		if !eligible(e.SessionRef) {
			continue
		}
		if e.ParentSessionRef != "" && !eligible(e.ParentSessionRef) {
			e.ParentSessionRef = ""
		}
		out = append(out, e)
	}
	return out
}
