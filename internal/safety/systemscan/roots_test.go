//go:build unix

package systemscan

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
)

func TestKnownRootsContractManifest(t *testing.T) {
	root := testRoot(t)
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, path := range []string{a, b} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	limits := DefaultLimits()
	limits.Roots = 1
	r := newSafeReader(context.Background(), limits)
	inv := &inventory.Inventory{Servers: map[string]*inventory.Server{
		"1": {ProjectRoot: b}, "2": {ProjectRoot: a}, "3": {ProjectRoot: filepath.Join(a, ".")},
		"4": {ProjectRoot: "relative"}, "5": {ProjectRoot: filepath.Join(root, "missing")},
	}}
	got, omitted, issues := r.knownRoots(inv, nil)
	if !reflect.DeepEqual(got, []string{a}) || omitted != 3 || len(issues) != 1 || issues[0] != RootBudget {
		t.Fatalf("%v %d %v", got, omitted, issues)
	}
	for _, tc := range []struct {
		name, data string
		reason     SkipReason
	}{
		{"missing", "", Absent}, {"corrupt", "{", Malformed}, {"oversize", string(make([]byte, 64)), Oversize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, tc.name)
			if tc.name != "missing" {
				putFile(t, inventory.Path(dir), tc.data)
			}
			limits.StructuredBytes = 32
			reader := newSafeReader(context.Background(), limits)
			_, reason := reader.loadInventory(dir)
			if reason != tc.reason {
				t.Fatalf("got %q want %q", reason, tc.reason)
			}
			if tc.name != "missing" {
				entries, err := os.ReadDir(dir)
				raw, readErr := os.ReadFile(inventory.Path(dir))
				if err != nil || readErr != nil || len(entries) != 1 || string(raw) != tc.data {
					t.Fatalf("inventory changed: %v %v %v", entries, err, readErr)
				}
			}
		})
	}
}
