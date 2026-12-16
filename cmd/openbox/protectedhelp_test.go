package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestProtectedCommandHelpInsideAgent(t *testing.T) {
	home := isolateHomeOnly(t)
	t.Setenv("CLAUDECODE", "1")
	defer func(before int) {
		after, err := os.ReadDir(home)
		if err != nil || len(after) != before {
			t.Fatalf("help changed isolated state: entries %d to %d, err %v", before, len(after), err)
		}
	}(countHomeEntries(t, home))

	var output bytes.Buffer
	app := &app{stderr: &output, getenv: os.Getenv}
	sessionCode := app.runSession([]string{"--help"})
	if sessionCode != exitError || !strings.Contains(output.String(), sessionUsage) {
		t.Errorf("session help = %d, %q", sessionCode, output.String())
	}

	output.Reset()
	safetyCode := safetyDispatch([]string{"-h"}, &output)
	if safetyCode != exitUsage || !strings.Contains(output.String(), "usage: openbox safety") {
		t.Errorf("safety help = %d, %q", safetyCode, output.String())
	}
}

// -h or --help anywhere before "--" answers with the verb's usage and runs
// nothing else, whatever the other words say: self-protection relies on it
// to let such a command through.
func TestHelpAnywhereRunsNothing(t *testing.T) {
	home := isolateHomeOnly(t)
	t.Setenv("CLAUDECODE", "1")
	before := countHomeEntries(t, home)
	for _, args := range [][]string{
		{"session", "answer", "Q-1", "continue", "--help"},
		{"session", "goal", "set", "-h", "a new goal"},
		{"safety", "preset", "relaxed", "--help"},
		{"rules", "set", "--text", "x", "-h"},
	} {
		var stdout, stderr bytes.Buffer
		a := &app{stdout: &stdout, stderr: &stderr, getenv: os.Getenv}
		code := a.dispatch(args)
		// safety writes its usage to the process's stderr and exits 2.
		if code != exitUsage && !strings.Contains(strings.ToLower(stdout.String()+stderr.String()), "usage") {
			t.Errorf("%v printed no usage: %q %q", args, stdout.String(), stderr.String())
		}
		if after := countHomeEntries(t, home); after != before {
			t.Fatalf("%v changed isolated state: entries %d to %d", args, before, after)
		}
	}
}

func countHomeEntries(t *testing.T, path string) int {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}
