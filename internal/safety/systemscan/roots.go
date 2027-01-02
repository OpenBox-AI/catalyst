package systemscan

import (
	"errors"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
)

func (r *SafeReader) loadInventory(dir string) (*inventory.Inventory, SkipReason) {
	if dir == "" {
		return nil, Absent
	}
	raw := r.readFile(inventory.Path(dir), true, false)
	if raw.reason != "" {
		return nil, raw.reason
	}
	inv, err := inventory.DecodeBounded(raw.data, r.limits.StructuredBytes)
	if errors.Is(err, devconfig.ErrTooLarge) {
		return nil, Oversize
	}
	if err != nil {
		return nil, Malformed
	}
	return inv, ""
}

// knownRoots is the projects of the inventory, then the recent ones, in the order given.
// A recent project that is gone is nothing left to check; an inventory one is reported.
func (r *SafeReader) knownRoots(inv *inventory.Inventory, recent []string) (roots []string, omitted int, issues []SkipReason) {
	if inv == nil {
		inv = &inventory.Inventory{}
	}
	candidates := make(map[string]struct{})
	add := func(path string) {
		if path != "" {
			candidates[filepath.Clean(path)] = struct{}{}
		}
	}
	for _, server := range inv.Servers {
		if server != nil {
			add(server.ProjectRoot)
		}
	}
	for _, skill := range inv.Skills {
		if skill != nil {
			add(skill.ProjectRoot)
		}
	}
	paths := sortedKeys(candidates)
	recorded := len(paths)
	for _, path := range recent {
		if path = filepath.Clean(path); !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	for i, path := range paths {
		if len(roots) == r.limits.Roots {
			omitted = len(paths) - i
			break
		}
		if r.ctx.Err() != nil {
			issues = append(issues, TimeBudget)
			break
		}
		if !filepath.IsAbs(path) || path == filepath.VolumeName(path)+string(filepath.Separator) {
			issues = append(issues, UnsupportedSurface)
			continue
		}
		dir, err := r.open(path, true, false)
		if err != nil {
			if reason := reasonFor(err); i < recorded || reason != Absent {
				issues = append(issues, reason)
			}
			continue
		}
		dir.Close()
		roots = append(roots, path)
	}
	if omitted > 0 {
		issues = append(issues, RootBudget)
	}
	return roots, omitted, issues
}

func sortedKeys[V any](items map[string]V) []string {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
