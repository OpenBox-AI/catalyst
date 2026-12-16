//go:build darwin || linux

package storage

import (
	"os"
	"testing"
	"time"
)

// One session's end trashes several items in the same second; the listing
// orders them by path, not by the random half of their ids.
func TestItemsSameSecondSortByPath(t *testing.T) {
	s := Open(t.TempDir())
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, it := range []Item{
		{ID: "20261207T100000Z-ffffffff", OriginalPath: "/tmp/a", TrashedAt: at},
		{ID: "20261207T100000Z-00000000", OriginalPath: "/tmp/b", TrashedAt: at},
		{ID: "20261207T095959Z-ffffffff", OriginalPath: "/tmp/z", TrashedAt: at.Add(-time.Second)},
	} {
		dir := s.itemDir(it.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeItem(dir, it); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items()
	if err != nil || len(items) != 3 {
		t.Fatalf("items = %v, %v", items, err)
	}
	for i, want := range []string{"/tmp/z", "/tmp/a", "/tmp/b"} {
		if items[i].OriginalPath != want {
			t.Fatalf("item %d = %s, want %s", i, items[i].OriginalPath, want)
		}
	}
}
