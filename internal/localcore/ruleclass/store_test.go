package ruleclass

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestStoreRoundTripsAndBindsEveryKeyPart(t *testing.T) {
	home := filepath.Join(t.TempDir(), "openbox")
	k := Key{Source: "/repo/.git/openbox-rules/active/constraints.yaml", Rule: "repo:ask-pr", Text: "Ask before opening a pull request.", Version: "v3"}
	if _, ok := Lookup(home, k); ok {
		t.Fatal("a missing store has a class")
	}
	if err := Put(t.Context(), home, k, Entry{Class: Action, Triggers: []string{" gh  pr create ", "gh pr create", "hub pull-request"}}); err != nil {
		t.Fatal(err)
	}
	got, ok := Lookup(home, k)
	if !ok || got.Class != Action || len(got.Triggers) != 2 || got.Triggers[0] != "gh pr create" || got.Triggers[1] != "hub pull-request" {
		t.Fatalf("lookup = %+v %t", got, ok)
	}
	// Surrounding space is not a different text; any other change is.
	if _, ok := Lookup(home, Key{Source: k.Source, Rule: k.Rule, Text: "  " + k.Text + "\n", Version: k.Version}); !ok {
		t.Fatal("trimmed text missed its entry")
	}
	for name, other := range map[string]Key{
		"source":  {Source: "/other/constraints.yaml", Rule: k.Rule, Text: k.Text, Version: k.Version},
		"rule":    {Source: k.Source, Rule: "user:ask-pr", Text: k.Text, Version: k.Version},
		"text":    {Source: k.Source, Rule: k.Rule, Text: "Ask before merging.", Version: k.Version},
		"version": {Source: k.Source, Rule: k.Rule, Text: k.Text, Version: "v4"},
	} {
		if _, ok := Lookup(home, other); ok {
			t.Errorf("a different %s found the entry", name)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(Path(home))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("store mode: %v %v", info, err)
		}
	}
}

// A snapshot answers every lookup from one read of the file: a class stored
// after it was loaded is not in it, and the next load finds it.
func TestSnapshotReadsTheStoreOnce(t *testing.T) {
	home := t.TempDir()
	a := Key{Source: "s", Rule: "repo:a", Text: "Ask before opening a pull request.", Version: "v"}
	b := Key{Source: "s", Rule: "repo:b", Text: "Plan before implementing.", Version: "v"}
	if err := Put(t.Context(), home, a, Entry{Class: Action, Triggers: []string{"gh pr create"}}); err != nil {
		t.Fatal(err)
	}
	snap := Load(home)
	if err := Put(t.Context(), home, b, Entry{Class: Workflow}); err != nil {
		t.Fatal(err)
	}
	if got, ok := snap.Lookup(a); !ok || got.Class != Action || len(got.Triggers) != 1 || got.Triggers[0] != "gh pr create" {
		t.Fatalf("snapshot lookup = %+v %t", got, ok)
	}
	if _, ok := snap.Lookup(b); ok {
		t.Fatal("a snapshot saw a class stored after it was loaded")
	}
	if got, ok := Load(home).Lookup(b); !ok || got.Class != Workflow {
		t.Fatalf("a fresh load missed the new class: %+v %t", got, ok)
	}
	if err := os.Remove(Path(home)); err != nil {
		t.Fatal(err)
	}
	if _, ok := Load(home).Lookup(a); ok {
		t.Fatal("a fresh load of a removed store has a class")
	}
	if _, ok := (Snapshot{}).Lookup(a); ok {
		t.Fatal("an empty snapshot has a class")
	}
}

func TestOnlyAnActionRuleKeepsTriggers(t *testing.T) {
	home := t.TempDir()
	k := Key{Source: "s", Rule: "r", Text: "Plan before implementing.", Version: "v"}
	if err := Put(t.Context(), home, k, Entry{Class: Workflow, Triggers: []string{"git commit"}}); err != nil {
		t.Fatal(err)
	}
	if got, ok := Lookup(home, k); !ok || got.Class != Workflow || len(got.Triggers) != 0 {
		t.Fatalf("lookup = %+v %t", got, ok)
	}
}

func TestPutRefusesWhatCannotBeStoredFaithfully(t *testing.T) {
	home := t.TempDir()
	k := Key{Source: "s", Rule: "r", Text: "t", Version: "v"}
	for _, e := range []Entry{
		{Class: "maybe"},
		{Class: Action, Triggers: []string{"git push; rm -rf /"}},
		{Class: Action, Triggers: []string{"a", "b", "c", "d", "e"}},
		{Class: Action, Triggers: []string{"   "}},
	} {
		if err := Put(t.Context(), home, k, e); err == nil {
			t.Errorf("stored %+v", e)
		}
	}
	if _, err := os.Stat(Path(home)); !os.IsNotExist(err) {
		t.Fatalf("a refused entry wrote the store: %v", err)
	}
}

func TestDamagedStoreIsUnclassified(t *testing.T) {
	home := t.TempDir()
	k := Key{Source: "s", Rule: "r", Text: "t", Version: "v"}
	if err := Put(t.Context(), home, k, Entry{Class: Workflow}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(Path(home))
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"corrupt":                     raw[:len(raw)/2],
		"unknown version":             []byte(`{"version":99,"entries":{}}`),
		"unknown class":               []byte(`{"version":1,"entries":{"` + k.digest() + `":{"class":"skip"}}}`),
		"triggers on a workflow rule": []byte(`{"version":1,"entries":{"` + k.digest() + `":{"class":"workflow","triggers":["git push"]}}}`),
		"oversized":                   append([]byte(`{"version":1,"entries":{},"pad":"`), append(make([]byte, maxFileBytes), '"', '}')...),
	} {
		if err := os.WriteFile(Path(home), content, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, ok := Lookup(home, k); ok {
			t.Errorf("%s store gave %+v", name, got)
		}
	}
	// A corrupt store is replaced by the next write.
	if err := os.WriteFile(Path(home), raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Put(t.Context(), home, k, Entry{Class: Unclear}); err != nil {
		t.Fatal(err)
	}
	if got, ok := Lookup(home, k); !ok || got.Class != Unclear {
		t.Fatalf("after rewrite: %+v %t", got, ok)
	}
}

func TestSymlinkedStoreIsUnclassified(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	home, elsewhere := t.TempDir(), t.TempDir()
	k := Key{Source: "s", Rule: "r", Text: "t", Version: "v"}
	if err := Put(t.Context(), elsewhere, k, Entry{Class: Workflow}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path(elsewhere), Path(home)); err != nil {
		t.Fatal(err)
	}
	if _, ok := Lookup(home, k); ok {
		t.Fatal("a linked store was read")
	}
}

func TestConcurrentWritersKeepEveryEntry(t *testing.T) {
	home := t.TempDir()
	var wg sync.WaitGroup
	keys := make([]Key, 12)
	for i := range keys {
		keys[i] = Key{Source: "s", Rule: string(rune('a' + i)), Text: "t", Version: "v"}
		wg.Add(1)
		go func(k Key) {
			defer wg.Done()
			if err := Put(t.Context(), home, k, Entry{Class: Unclear}); err != nil {
				t.Error(err)
			}
		}(keys[i])
	}
	wg.Wait()
	for _, k := range keys {
		if _, ok := Lookup(home, k); !ok {
			t.Errorf("lost %s", k.Rule)
		}
	}
}

func TestStoreKeepsTheNewestEntriesWithinItsBound(t *testing.T) {
	entries := map[string]Entry{}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxEntries + 3 {
		entries[Key{Rule: string(rune(i))}.digest()] = Entry{Class: Unclear, Updated: base.Add(time.Duration(i) * time.Minute)}
	}
	prune(entries)
	if len(entries) != maxEntries {
		t.Fatalf("%d entries", len(entries))
	}
	for i := range 3 {
		if _, ok := entries[Key{Rule: string(rune(i))}.digest()]; ok {
			t.Errorf("kept old entry %d", i)
		}
	}
}
