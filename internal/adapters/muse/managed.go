package muse

import (
	"bytes"
	"fmt"
)

// Muse reads admin-owned hooks from a managed hooks document where an admin
// lane exists (on Windows, %ProgramFiles%\muse\hooks.json; see
// devconfig.ManagedHooksFileFor). It runs managed hooks, then user hooks, so a
// handler left in the user's settings.json would run a second time; the hook
// runtime makes such a handler stand down (ManagedHookArg). The install never
// sets extensions.hooks.allowed_sources, so the developer's own Muse hooks keep
// running beside these.

// MergeManagedHooks returns the managed hooks document with OpenBox's handlers
// for engine (and home, when it is not the default) in place of any earlier
// ones. Every other handler and key keeps its bytes. A document Muse could not
// read is refused, never rewritten.
func MergeManagedHooks(before []byte, engine, home string) ([]byte, error) {
	existed := len(bytes.TrimSpace(before)) > 0
	if existed {
		if _, err := ValidateSettings(before); err != nil {
			return nil, fmt.Errorf("the managed hooks file is not a document Muse can read; fix it first: %w", err)
		}
	}
	out, err := mergeHooksDoc(before, existed, engine, home, true)
	if err != nil {
		return nil, err
	}
	if err := verifyHooksDoc(out, engine, home, true); err != nil {
		return nil, fmt.Errorf("the merged managed hooks do not read back: %w", err)
	}
	return out, nil
}

// RemoveManagedHooks takes OpenBox's handlers out of the managed hooks
// document and reports what it removed.
func RemoveManagedHooks(before []byte) (out []byte, removed []string, err error) {
	if len(bytes.TrimSpace(before)) == 0 {
		return before, nil, nil
	}
	if _, err := ValidateSettings(before); err != nil {
		return nil, nil, fmt.Errorf("the managed hooks file is not a document Muse can read; fix it by hand: %w", err)
	}
	return removeOwnedDoc(before)
}

// ManagedHookEngines returns the engine path of every OpenBox handler in a
// hooks document, onFailure successors included, each once and in document
// order: what the hooks run. A document Muse could not read has none.
func ManagedHookEngines(doc []byte) []string {
	parsed, err := parseSettings(doc)
	if err != nil {
		return nil
	}
	var engines []string
	seen := map[string]bool{}
	add := func(engine string) {
		if !seen[engine] {
			seen[engine] = true
			engines = append(engines, engine)
		}
	}
	for _, h := range parsed.Handlers {
		if h.Owned {
			add(h.Invocation.Engine)
		}
		if s := h.OnFailure; s != nil && s.Owned {
			add(s.Invocation.Engine)
		}
	}
	return engines
}

// ManagedHooksInstalled reports whether a managed hooks document holds
// OpenBox's complete managed install for home.
func ManagedHooksInstalled(doc []byte, home string) bool {
	parsed, err := parseSettings(doc)
	if err != nil {
		return false
	}
	a := auditDoc(parsed, home)
	if len(a.Problems()) > 0 || len(a.Owned) == 0 {
		return false
	}
	for _, o := range a.Owned {
		if !o.Managed {
			return false
		}
	}
	return true
}
