//go:build darwin || linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// storageTrashID matches a trash item id; its random half is renumbered in
// the goldens.
var storageTrashID = regexp.MustCompile(`(\d{8}T\d{6}Z)-[0-9a-f]{8}`)

// storageNormalize makes a storage document stable: the temporary folder
// becomes /tmp/openbox-storage, and each trash id's random half is numbered
// in the order it first appears.
func storageNormalize(t *testing.T, out, base string) string {
	t.Helper()
	// The resolved form first: on macOS it is /private plus base.
	bases := []string{base}
	if resolved, err := filepath.EvalSymlinks(base); err == nil && resolved != base {
		bases = []string{resolved, base}
	}
	for _, b := range bases {
		out = strings.ReplaceAll(out, b, "/tmp/openbox-storage")
	}
	out = regexp.MustCompile(`openbox-scratch-\d+`).ReplaceAllString(out, "openbox-scratch-501")
	seen := map[string]string{}
	return storageTrashID.ReplaceAllStringFunc(out, func(id string) string {
		if v, ok := seen[id]; ok {
			return v
		}
		v := fmt.Sprintf("%s-%08x", storageTrashID.FindStringSubmatch(id)[1], len(seen)+1)
		seen[id] = v
		return v
	})
}

// storageGoldenClock is a clock that moves one second each time it is read, so
// trash items made in one call still sort in a fixed order.
func storageGoldenClock() func() time.Time {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	return func() time.Time {
		at = at.Add(time.Second)
		return at
	}
}

// The documents the desktop's Storage page reads and runs, pinned byte for
// byte; desktop/scripts/sync-fixtures.sh copies them into the UI's tests.
func TestStorageJSONGoldens(t *testing.T) {
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") != "1" {
		t.Setenv("OPENBOX_UPDATE_GOLDENS", "")
	}
	run, _, _, _, base := storageAppWith(t, storageGoldenClock())
	golden := func(name string, args ...string) string {
		t.Helper()
		code, out, errs := run(args...)
		if code != exitOK {
			t.Fatalf("%v = %d %q", args, code, errs)
		}
		got := storageNormalize(t, out, base)
		todayGolden(t, "storage/"+name+".json.golden", got)
		return out
	}

	golden("status-open", "status", "--json")
	if code, _, errs := run("collect", "--provider", "codex", "--session", "thr-1", "--json"); code != exitOK {
		t.Fatalf("collect = %d %q", code, errs)
	}
	out := golden("status", "status", "--json")
	ids := storageTrashID.FindAllString(out, -1)
	if len(ids) < 2 {
		t.Fatalf("status has %d trash ids: %s", len(ids), out)
	}
	golden("restore", "restore", ids[0], "--json")
	golden("empty", "empty", "--all", "--json")
	golden("config", "config", "--retention-days", "14", "--json")
}
