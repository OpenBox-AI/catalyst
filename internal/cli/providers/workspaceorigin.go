package providers

import (
	"context"
	"path/filepath"
	"strings"

	claudecode "github.com/openbox-ai/openbox-shift-left/internal/adapters/claude-code"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/sessionorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A reader receives only unambiguous, retained session IDs and their exact
// checkouts. Return positive matches only. Unsupported metadata, read errors
// and ambiguous client modes leave the row available under Unconfirmed.
type conversationReader func(map[string]string) map[string]bool

func externalReader(tool string) conversationReader {
	switch provider.Name(tool) {
	case provider.ClaudeCode:
		return claudecode.ExternalConversations
	case provider.Codex:
		return CodexExternalConversations
	case provider.Muse:
		return muse.ExternalConversations
	}
	return nil
}

// DeliveredPrompt is how a provider's own session record says that a prompt
// was written by the app or another agent, or nil for a provider that keeps no
// such record. Codex names a subagent in the hook input itself, and Muse
// records no origin for a prompt.
func DeliveredPrompt(tool string) func(ctx context.Context, session, id, text string) bool {
	if provider.Name(tool) == provider.ClaudeCode {
		return claudecode.DeliveredPrompt
	}
	return nil
}

// WorkspaceOrigins joins only unambiguous live identities to the provider's
// current metadata. A retained send belongs to its own scope and survives a
// failed lookup. Archive rows never cause a native database or spool read.
func WorkspaceOrigins(entries []sessionorigin.Evidence, hooks func(string, func(trace.Record))) []sessionorigin.Result {
	return workspaceOrigins(entries, hooks, externalReader)
}

func workspaceOrigins(entries []sessionorigin.Evidence, hooks func(string, func(trace.Record)), reader func(string) conversationReader) []sessionorigin.Result {
	type native struct{ tool, id string }
	live := make(map[native]*sessionorigin.Evidence)
	byRef := make(map[string]*sessionorigin.Evidence)
	for i := range entries {
		e := &entries[i]
		if e.Archive != "" || e.ID == "" || e.Ref == "" || e.Profile == "" {
			continue
		}
		k := native{e.Provider, e.ID}
		if _, exists := live[k]; exists {
			live[k] = nil
		} else {
			live[k] = e
		}
		byRef[e.Ref] = e
	}
	var threads []string
	tools := map[string]bool{}
	for k, e := range live {
		if e == nil {
			continue
		}
		tools[k.tool] = true
		switch provider.Name(k.tool) {
		case provider.Codex:
			threads = append(threads, k.id)
		case provider.Muse:
			if parent := MuseSessionParent(k.id); parent != "" {
				e.Add(sessionorigin.Fact{Kind: sessionorigin.Child, Parent: parent})
			}
		}
	}
	CodexThreadOrigins(threads, func(id, source, parent string) {
		e := live[native{string(provider.Codex), id}]
		if e == nil {
			return
		}
		// The generic user bucket includes headless exec runs. Only
		// provider-confirmed internal purposes and child links are decisive.
		switch source {
		case "security_scan":
			e.Add(sessionorigin.Fact{Kind: sessionorigin.Background})
		case "subagent":
			if strings.TrimSpace(parent) == parent {
				e.Add(sessionorigin.Fact{Kind: sessionorigin.Child, Parent: parent})
			}
		}
	})
	if hooks != nil {
		for tool := range tools {
			hooks(tool, func(r trace.Record) {
				if r.Provider != tool {
					return
				}
				owner := byRef[r.SessionRef]
				if r.SessionRef != "" && (owner == nil || owner.Provider != tool || owner.ID != r.SessionID) {
					return
				}
				if r.SessionRef == "" {
					owner = live[native{tool, r.SessionID}]
				}
				if owner == nil {
					return
				}
				id, parent, observer := SessionOriginEvidence(tool, r)
				if id == "" || id != strings.TrimSpace(id) {
					return
				}
				child := live[native{tool, id}]
				if child == nil || child.Profile != owner.Profile {
					return
				}
				if observer {
					child.Add(sessionorigin.Fact{Kind: sessionorigin.Background})
				} else {
					child.Add(sessionorigin.Fact{Kind: sessionorigin.Child, Parent: parent})
				}
			})
		}
	}
	// Match the profile which owns the current local provider store. Never
	// join an archived or ambiguous native ID to a different user's history.
	for tool := range tools {
		lookup := reader(tool)
		if lookup == nil {
			continue
		}
		var profile string
		candidates := make(map[string]string)
		for k, e := range live {
			if k.tool != tool || e == nil || !e.NeedsExternalEvidence() || !filepath.IsAbs(e.Checkout) {
				continue
			}
			if profile == "" {
				profile = devconfig.ResolveAgentIDFor(tool)
				if profile == "" {
					profile = sessionstate.UnregisteredAgent
				}
			}
			if e.Profile == profile {
				candidates[k.id] = e.Checkout
			}
		}
		if len(candidates) == 0 {
			continue
		}
		confirmed := lookup(candidates)
		for id := range candidates {
			if confirmed[id] {
				live[native{tool, id}].Add(sessionorigin.Fact{Kind: sessionorigin.ProviderUser})
			}
		}
	}
	return sessionorigin.Resolve(entries)
}
