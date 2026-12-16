package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesCandidatesRequireDeveloperAndRevalidate(t *testing.T) {
	root, _ := rulesFixture(t)
	prev := lmsGOOS
	lmsGOOS = "darwin"
	t.Cleanup(func() { lmsGOOS = prev })
	file := filepath.Join(root, "AGENTS.md")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("- New API endpoints need input validation")
	list := func() []any {
		t.Helper()
		v, code, errs := runRulesJSON(t, "", "candidates", "--provider", "codex", "--json")
		if code != 0 {
			t.Fatal(errs)
		}
		return v["candidates"].([]any)
	}
	id := list()[0].(map[string]any)["id"].(string)
	save := func(id string) (int, string) {
		_, code, errs := runRulesJSON(t, "", "candidates", "--provider", "codex", "--json", "--confirm", id)
		return code, errs
	}
	asked := fakeConfirm(t, nil)
	t.Run("agent refused", func(t *testing.T) {
		t.Setenv("CLAUDECODE", "1")
		if code, _ := save(id); code == 0 || len(*asked) != 0 {
			t.Fatal("agent allowed")
		}
	})
	t.Run("no native identity", func(t *testing.T) {
		fakeConfirm(t, errNoOutOfBandConfirm)
		if code, _ := save(id); code == 0 {
			t.Fatal("missing identity accepted")
		}
	})
	t.Run("changed during consent", func(t *testing.T) {
		old := confirmOutOfBand
		t.Cleanup(func() { confirmOutOfBand = old })
		confirmOutOfBand = func(io.Writer, string) error { write("- New APIs must use input validation"); return nil }
		if code, msg := save(id); code == 0 || !strings.Contains(msg, "changed") {
			t.Fatalf("%d %s", code, msg)
		}
	})
	if code, _ := save(id); code == 0 {
		t.Fatal("stale preview accepted")
	}
	c := list()[0].(map[string]any)
	id = c["id"].(string)
	if code, msg := save(id); code != 0 {
		t.Fatal(msg)
	}
	if len(list()) != 0 {
		t.Fatal("already managed instruction was reoffered")
	}
	write("- Always validate public API input")
	c = list()[0].(map[string]any)
	if c["replaces"] == nil || c["previous_text"] != "New APIs must use input validation" {
		t.Fatal(c)
	}
	if code, msg := save(c["id"].(string)); code != 0 {
		t.Fatal(msg)
	}
	if len(list()) != 0 || string(mustRead(t, file)) != "- Always validate public API input" {
		t.Fatal("unexpected enrollment or source change")
	}
}
