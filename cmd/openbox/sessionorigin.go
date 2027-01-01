package main

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/sessionorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type originKey struct{ tool, id string }

// Native IDs can repeat across profiles and imports. Never choose between
// conflicting parents or use the current machine's metadata for a backup.
func annotateSessionOrigins(db *readindex.DB, list []sessionListEntry) {
	unique := map[originKey]*sessionListEntry{}
	for i := range list {
		e := &list[i]
		k := originKey{e.Tool, e.SessionID}
		if _, seen := unique[k]; seen || e.Archived || e.BackupID != "" || e.SessionID == "" {
			unique[k] = nil
		} else {
			unique[k] = e
		}
	}
	parents := map[originKey]string{}
	link := func(k originKey, parent string) {
		if parent == "" || parent == k.id || unique[k] == nil {
			return
		}
		if prior, seen := parents[k]; seen && prior != parent {
			parent = ""
		}
		parents[k] = parent
	}
	var ids []string
	tools := map[string]bool{}
	for k, e := range unique {
		if e == nil {
			continue
		}
		tools[k.tool] = true
		switch k.tool {
		case "codex":
			ids = append(ids, k.id)
		case "muse":
			link(k, providers.MuseSessionParent(k.id))
		}
	}
	providers.CodexThreadOrigins(ids, func(id, source, parent string) {
		k := originKey{"codex", id}
		e := unique[k]
		if e == nil {
			return
		}
		switch source {
		case "user":
			e.Origin = "user"
		case "security_scan":
			e.Origin = "background"
		case "subagent":
			link(k, parent)
		}
	})
	if db != nil {
		for tool := range tools {
			db.SubagentHooks(tool, func(r trace.Record) {
				child, parent, background := providers.SessionOriginEvidence(tool, r)
				k := originKey{tool, child}
				if e := unique[k]; e != nil && background && e.Origin != "user" {
					e.Origin = "background"
				}
				link(k, parent)
			})
		}
	}
	for k, id := range parents {
		e, p := unique[k], unique[originKey{k.tool, id}]
		if id != "" && p != nil && e.Origin == "" {
			e.Origin = "subagent"
			e.ParentSessionRef = p.SessionRef
		}
	}
}

// annotateWorkspaceOrigins is separate from legacy list annotation because
// an unverified origin must be explicit, even in retained or imported history.
func annotateWorkspaceOrigins(db *readindex.DB, list []sessionListEntry) {
	entries := make([]sessionorigin.Evidence, len(list))
	for i, e := range list {
		archive := e.BackupID
		if e.Archived && archive == "" {
			archive = "archived"
		}
		entries[i].Identity = sessionorigin.Identity{Provider: e.Tool, Profile: e.agentID, Archive: archive, Ref: e.SessionRef, ID: e.SessionID, Checkout: e.ProjectRoot}
		switch e.workspaceInteraction {
		case "launch":
			entries[i].Add(sessionorigin.Fact{Kind: sessionorigin.Launch})
		case "adoption":
			entries[i].Add(sessionorigin.Fact{Kind: sessionorigin.Adoption})
		}
	}
	var hooks func(string, func(trace.Record))
	if db != nil {
		hooks = db.SubagentHooks
	}
	for i, r := range providers.WorkspaceOrigins(entries, hooks) {
		list[i].Origin, list[i].OriginReason, list[i].ParentSessionRef = r.Origin, r.Reason, r.ParentRef
		if e := list[i]; e.cloudThread && r.Origin == "unknown" {
			// Only a thread's own hook reports through the link; this computer
			// has no transcript of it to read.
			list[i].Origin, list[i].OriginReason = "user", "provider_user"
		}
	}
}
