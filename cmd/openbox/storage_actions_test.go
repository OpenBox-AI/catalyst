//go:build darwin || linux

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

func TestStorageDeveloperAction(t *testing.T) {
	run, _, _, _ := storageApp(t)
	key := storage.Key("codex", "thr-1")
	code, out, errs := run("preview", "--json", "keep", key)
	var p storage.ActionPreview
	if code != exitOK || json.Unmarshal([]byte(out), &p) != nil || p.SchemaVersion != 1 || len(p.Token) != 64 || p.Key != key || p.Action != "keep" {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if code, _, _ := run("apply", "keep", key, ""); code == exitOK {
		t.Fatal("empty token")
	}
	if code, _, errs := run("apply", "keep", key, p.Token, "--json"); code != exitOK {
		t.Fatal(errs)
	}
	for _, marker := range governedSessionMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			for _, verb := range []string{"preview", "apply", "config", "purge", "empty", "restore"} {
				if code, _, errs := run(verb, "keep", key); code == exitOK || !strings.Contains(errs, "governed agent session") {
					t.Fatalf("%s %s", verb, errs)
				}
			}
		})
	}
}

func TestStorageThresholdsAndManualCollection(t *testing.T) {
	run, st, _, _ := storageApp(t)
	if code, _, errs := run("config", "--session-gib", "1", "--total-gib", "3", "--critical-gib", "7", "--free-percent", "14"); code != exitOK {
		t.Fatal(errs)
	}
	cfg, err := st.LoadConfig()
	if err != nil || cfg.SessionGiB != 1 || cfg.TotalGiB != 3 || cfg.CriticalGiB != 7 || cfg.FreePercent != 14 {
		t.Fatalf("%+v %v", cfg, err)
	}
	for _, args := range [][]string{{"--session-gib", "0"}, {"--total-gib", "-1"}, {"--free-percent", "101"}, {"--critical-gib", "1048577"}} {
		if code, _, _ := run("config", args[0], args[1]); code == exitOK {
			t.Fatalf("accepted %v", args)
		}
	}
	t.Setenv(governedSessionMarkers[0], "1")
	if code, _, errs := run("collect", "--provider", "codex", "--session", "thr-1"); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("manual collect bypassed guard: %s", errs)
	}
}
