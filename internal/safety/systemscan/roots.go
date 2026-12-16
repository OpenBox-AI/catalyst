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

func (r *SafeReader) knownRoots(inv *inventory.Inventory) (roots []string, omitted int, issues []SkipReason) {
	if inv == nil {
		return nil, 0, nil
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
			issues = append(issues, reasonFor(err))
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
