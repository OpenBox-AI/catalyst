package snapshot

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// The outcome records which files the command named, as paths from the
// repository root, and the whole-tree forms as such.
func TestOutcomeRecordsThePathsTheCommandNames(t *testing.T) {
	work, _ := twoCommits(t)
	snap := Snapshot{IndexTree: git(t, work, "write-tree")}
	head := git(t, work, "rev-parse", "HEAD^{tree}")
	prev := git(t, work, "rev-parse", "HEAD~1^{tree}")
	other := git(t, work, "rev-parse", "other^{tree}")
	sub := work + "/dir"
	for name, c := range map[string]struct {
		dir      string
		discards [][]string
		want     Outcome
	}{
		"checkout paths from a branch": {work, [][]string{{"git", "checkout", "other", "--", "a.txt"}},
			Outcome{Tree: other, Paths: []string{"a.txt"}}},
		"checkout paths without --": {work, [][]string{{"git", "checkout", "other", "a.txt", "dir/b.txt"}},
			Outcome{Tree: other, Paths: []string{"a.txt", "dir/b.txt"}}},
		"checkout paths from the index": {work, [][]string{{"git", "checkout", "--", "a.txt"}},
			Outcome{Tree: snap.IndexTree, Paths: []string{"a.txt"}}},
		"restore from a source": {work, [][]string{{"git", "restore", "--source=HEAD~1", "--", "a.txt"}},
			Outcome{Tree: prev, Removes: true, Paths: []string{"a.txt"}}},
		"restore from the index": {work, [][]string{{"git", "restore", "a.txt"}},
			Outcome{Tree: snap.IndexTree, Paths: []string{"a.txt"}}},
		"rm one file":                  {work, [][]string{{"git", "rm", "-f", "c.txt"}}, Outcome{Removes: true, Paths: []string{"c.txt"}}},
		"rm a directory":               {work, [][]string{{"git", "rm", "-rf", "dir/"}}, Outcome{Removes: true, Paths: []string{"dir"}}},
		"rm after --":                  {work, [][]string{{"git", "rm", "-f", "--", "-odd"}}, Outcome{Removes: true, Paths: []string{"-odd"}}},
		"two rm commands":              {work, [][]string{{"git", "rm", "-f", "c.txt"}, {"git", "rm", "-f", "a.txt"}}, Outcome{Removes: true, Paths: []string{"a.txt", "c.txt"}}},
		"rm of a path and of the tree": {work, [][]string{{"git", "rm", "-f", "c.txt"}, {"git", "rm", "-rf", "."}}, Outcome{Removes: true, Whole: true}},
		"rm then clean":                {work, [][]string{{"git", "rm", "-f", "c.txt"}, {"git", "clean", "-fd"}}, Outcome{Removes: true, Paths: []string{"c.txt"}}},
		"a path twice":                 {work, [][]string{{"git", "rm", "-f", "c.txt", "./c.txt"}}, Outcome{Removes: true, Paths: []string{"c.txt"}}},
		// From inside dir/, operands are that directory's.
		"relative operand in a subdirectory": {sub, [][]string{{"git", "checkout", "other", "--", "b.txt"}}, Outcome{Tree: other, Paths: []string{"dir/b.txt"}}},
		"dot in a subdirectory":              {sub, [][]string{{"git", "restore", "--source=HEAD", "."}}, Outcome{Tree: head, Removes: true, Paths: []string{"dir"}}},
		"dotdot out of a subdirectory":       {sub, [][]string{{"git", "rm", "-f", "../c.txt"}}, Outcome{Removes: true, Paths: []string{"c.txt"}}},
		"dotdot to the top":                  {sub, [][]string{{"git", "rm", "-rf", ".."}}, Outcome{Removes: true, Whole: true}},
		"top-level magic":                    {sub, [][]string{{"git", "checkout", "other", "--", ":/"}}, Outcome{Tree: other, Whole: true}},
		// The whole-tree forms.
		"reset --hard":              {work, [][]string{{"git", "reset", "--hard", "HEAD~1"}}, Outcome{Tree: prev, Removes: true, Whole: true}},
		"checkout -f a branch":      {work, [][]string{{"git", "checkout", "-f", "other"}}, Outcome{Tree: other, Removes: true, Whole: true}},
		"rm -r -f .":                {work, [][]string{{"git", "rm", "-r", "-f", "."}}, Outcome{Removes: true, Whole: true}},
		"checkout other -- .":       {work, [][]string{{"git", "checkout", "other", "--", "."}}, Outcome{Tree: other, Whole: true}},
		"restore --source=X .":      {work, [][]string{{"git", "restore", "--source=HEAD~1", "."}}, Outcome{Tree: prev, Removes: true, Whole: true}},
		"restore with the index .":  {work, [][]string{{"git", "restore", "."}}, Outcome{Tree: snap.IndexTree, Whole: true}},
		"dot with another path":     {work, [][]string{{"git", "checkout", "other", "--", "a.txt", "."}}, Outcome{Tree: other, Whole: true}},
		"checkout . from the index": {work, [][]string{{"git", "checkout", "."}}, Outcome{Tree: snap.IndexTree, Whole: true}},
		// The call's directory already has -C applied: argv still carries it.
		"dot after -C": {sub, [][]string{{"git", "-C", "dir", "restore", "."}}, Outcome{Tree: snap.IndexTree, Paths: []string{"dir"}}},
	} {
		o := resolveOutcome(context.Background(), work, c.dir, snap, c.discards)
		if o == nil || !reflect.DeepEqual(*o, c.want) {
			t.Errorf("%s: outcome = %+v, want %+v", name, o, c.want)
		}
	}
}

// Pathspecs that are not plain paths leave the outcome unknown.
func TestOutcomeIsUnknownForPathspecsItCannotMatchExactly(t *testing.T) {
	work, _ := twoCommits(t)
	snap := Snapshot{IndexTree: git(t, work, "write-tree")}
	for name, discards := range map[string][][]string{
		"a glob":                        {{"git", "checkout", "other", "--", "*.txt"}},
		"a glob in a directory":         {{"git", "checkout", "other", "--", "dir/*"}},
		"a question mark":               {{"git", "restore", "--source=HEAD~1", "a.tx?"}},
		"a character class":             {{"git", "rm", "-f", "a.tx[t]"}},
		"an escape":                     {{"git", "rm", "-f", `a\.txt`}},
		"glob magic":                    {{"git", "checkout", "other", "--", ":(glob)**/b.txt"}},
		"exclude magic":                 {{"git", "restore", "--source=HEAD~1", ":!dir"}},
		"top magic with a path":         {{"git", "rm", "-f", ":/c.txt"}},
		"icase magic":                   {{"git", "rm", "-f", ":(icase)C.TXT"}},
		"an absolute path":              {{"git", "rm", "-f", work + "/c.txt"}},
		"a path outside the work tree":  {{"git", "rm", "-f", "../elsewhere"}},
		"a pathspec file":               {{"git", "restore", "--source=HEAD~1", "--pathspec-from-file=list.txt"}},
		"a nul pathspec file":           {{"git", "rm", "--pathspec-from-file=list.txt", "--pathspec-file-nul"}},
		"checkout pathspec file":        {{"git", "checkout", "other", "--pathspec-from-file=list.txt"}},
		"an empty operand":              {{"git", "rm", "-f", ""}},
		"rm with no operand":            {{"git", "rm", "-f"}},
		"a glob among plain paths":      {{"git", "rm", "-f", "c.txt", "*.log"}},
		"one command unknown of two":    {{"git", "rm", "-f", "c.txt"}, {"git", "rm", "-f", "*.txt"}},
		"a glob then a whole-tree form": {{"git", "rm", "-f", "*.txt"}, {"git", "rm", "-rf", "."}},
	} {
		if o := resolveOutcome(context.Background(), work, work, snap, discards); o != nil {
			t.Errorf("%s: outcome = %+v", name, o)
		}
	}
}

// What is added to the JSON is the pathspec: "paths" for a command that names
// files, "whole" for one that reaches the whole tree. Nothing is renamed.
func TestOutcomeJSONGainsPathsAndWhole(t *testing.T) {
	work, home := twoCommits(t)
	s := takeForCommand(t, work, home, "checkout", "other", "--", "a.txt", "./dir")
	raw, err := json.Marshal(s.Outcome)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if got, ok := m["paths"].([]any); !ok || !reflect.DeepEqual(got, []any{"a.txt", "dir"}) {
		t.Fatalf("paths = %v in %s", m["paths"], raw)
	}
	if _, ok := m["whole"]; ok || m["tree"] == nil {
		t.Fatalf("outcome = %s", raw)
	}

	work, home = twoCommits(t)
	s = takeForCommand(t, work, home, "reset", "--hard", "HEAD~1")
	raw, _ = json.Marshal(s.Outcome)
	m = nil
	_ = json.Unmarshal(raw, &m)
	if m["whole"] != true || m["removes"] != true || m["tree"] == nil || m["paths"] != nil {
		t.Fatalf("outcome = %s", raw)
	}
}
