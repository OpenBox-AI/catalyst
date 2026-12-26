package main

import (
	"path/filepath"
	"strings"
)

// Uninstall item outcomes, the typed half of each uninstall step event: the plan names every item
// with outcome planned (or retained, for one it will not touch), and the removal reports each
// again, by the same item id, as removed, retained or failed. The app links the two by item and
// shows an item planned but never reported as Unknown.
const (
	itemPlanned  = "planned"
	itemRemoved  = "removed"
	itemRetained = "retained"
	itemFailed   = "failed"
)

// uninstallItems types the uninstall's report rows while it runs (a.uninstallItems). An item is
// the first absolute path among a row's arguments; a row naming none carries no item.
type uninstallItems struct {
	planning bool
	kinds    map[string]string // item -> the kind the plan gave it
	// skipNext leaves the next row untyped: a row that lists a path with nothing there to remove.
	skipNext bool
}

func newUninstallItems() *uninstallItems {
	return &uninstallItems{planning: true, kinds: map[string]string{}}
}

// rowItem is the item a row names: the first argument that is an absolute path.
func rowItem(args []any) string {
	for _, arg := range args {
		if s, ok := arg.(string); ok && s != "" && filepath.IsAbs(s) {
			return filepath.Clean(s)
		}
	}
	return ""
}

// itemKind turns a row label into a kind: "app data" -> "app_data".
func itemKind(label string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(label)), " ", "_")
}

// rowOutcome is the outcome a removal row reports, from its label; "" for a row that reports none.
func rowOutcome(label, text string) string {
	switch {
	case strings.HasPrefix(label, "NOT "), strings.HasPrefix(text, "NOT "):
		return itemFailed
	}
	switch label {
	case "removed", "deleted", "restored":
		return itemRemoved
	case "kept", "left alone", "not removed", "not reached", "updated":
		return itemRetained
	}
	return ""
}

// fields are the typed step fields of one row, or nil when it names no item or reports no outcome.
func (u *uninstallItems) fields(label, text string, args []any) map[string]any {
	if u == nil {
		return nil
	}
	if u.skipNext {
		u.skipNext = false
		return nil
	}
	item := rowItem(args)
	if item == "" || label == "" {
		return nil
	}
	if u.planning {
		kind, outcome := itemKind(label), itemPlanned
		if label == "kept" {
			outcome = itemRetained
		}
		if _, seen := u.kinds[item]; !seen {
			u.kinds[item] = kind
		}
		return map[string]any{"item": item, "kind": kind, "outcome": outcome}
	}
	outcome := rowOutcome(label, text)
	if outcome == "" {
		return nil
	}
	kind, ok := u.kinds[item]
	if !ok {
		kind = itemKind(label)
	}
	return map[string]any{"item": item, "kind": kind, "outcome": outcome}
}
