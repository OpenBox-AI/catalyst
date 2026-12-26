//go:build darwin || linux

package main

import (
	"os"
	"testing"
)

func TestStorageCollectGenerationArguments(t *testing.T) {
	run, st, made, note := storageApp(t)
	args := []string{"collect", "--provider", "codex", "--session", "thr-1"}
	for _, extra := range [][]string{
		{}, {"--generation"}, {"--generation="}, {"--generation", "0"},
		{"--generation", "-1"}, {"--generation", "0x1"},
		{"--generation", "18446744073709551616"},
		{"--generation=1", "--generation=2"}, {"unexpected", "--generation=2"},
	} {
		if code, _, _ := run(append(args, extra...)...); code == exitOK {
			t.Fatalf("accepted invalid arguments %q", extra)
		}
	}
	// A valid but nonmatching generation must never fall back to manual collection.
	run(append(args, "--generation", "18446744073709551615")...)
	sess, err := st.Session("codex", "thr-1")
	if err != nil || sess == nil || sess.EndedAt != nil {
		t.Fatalf("invalid or stale generation ended the session: %v", err)
	}
	for _, path := range []string{made, note} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, stderr := run(append(args, "--generation=1")...); code != exitOK {
		t.Fatalf("matching generation: %d %s", code, stderr)
	}
}
