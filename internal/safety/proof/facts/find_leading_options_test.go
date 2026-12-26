// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import (
	"slices"
	"testing"
)

// the options before find's starting points are skipped, and a
// BSD -f path is a starting point.
func TestR105RegressionFindLeadingOptions(t *testing.T) {
	for _, tc := range []struct {
		argv  []string
		paths []string
	}{
		{[]string{"find", "-D", "tree", "/h/.catalyst", "-delete"}, []string{"/h/.catalyst"}},
		{[]string{"find", "-O3", "/h/.catalyst", "-delete"}, []string{"/h/.catalyst"}},
		{[]string{"find", "-L", "-x", "-E", "/a", "/b", "-name", "x"}, []string{"/a", "/b"}},
		{[]string{"find", "-xs", "/a"}, []string{"/a"}},
		{[]string{"find", "-f", "/a", "-f", "/b", "-print"}, []string{"/a", "/b"}},
		{[]string{"find", "-xf", "/a"}, []string{"/a"}},
		// getopt takes an attached -f path (pod check7).
		{[]string{"find", "-f/a", "-delete"}, []string{"/a"}},
		{[]string{"find", "-xf/a", "-name", "x"}, []string{"/a"}},
		{[]string{"find", "-sf/a", "/b"}, []string{"/a", "/b"}},
		{[]string{"/usr/bin/find", "-f/a", "--", "-delete"}, []string{"/a"}},
		{[]string{"find", "-q", "/a"}, nil},
		{[]string{"find", "/a", "-x", "/b"}, []string{"/a"}},
		{[]string{"find", "--", "-a"}, nil},
	} {
		if got := findStartingPaths(tc.argv); !slices.Equal(got, tc.paths) {
			t.Errorf("%q: starting paths %q, want %q", tc.argv, got, tc.paths)
		}
	}
}

// an exact embedded rm/unlink/rmdir/shred makes the starting
// points delete operands, and mv {} DEST move sources; any other embedded
// command is not exact.
func TestR105RegressionFindExactEmbeddedCommands(t *testing.T) {
	for _, tc := range []struct {
		argv           []string
		exact, deletes bool
		moveTo         []string
	}{
		{[]string{"find", "/a", "-exec", "rm", "-f", "{}", "+"}, true, true, nil},
		{[]string{"find", "/a", "-execdir", "/usr/bin/unlink", "{}", ";"}, true, true, nil},
		{[]string{"find", "/a", "-ok", "rmdir", "{}", ";", "-exec", "true", ";"}, true, true, nil},
		{[]string{"find", "/a", "-exec", "mv", "{}", "/tmp/", ";"}, true, false, []string{"/tmp/"}},
		{[]string{"find", "/a", "-name", "x"}, true, false, nil},
		{[]string{"find", "/a", "-exec", "rm", "-rf", "/etc", "{}", ";"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "env", "rm", "{}", ";"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "sh", "-c", "rm {}", ";"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "grep", "rm", "{}", ";"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "mv", "-t", "/tmp", "{}", "+"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "rm", "{}"}, false, false, nil},
		{[]string{"find", "/a", "-exec", "true", "x", ";"}, false, false, nil},
	} {
		got := findExactEmbeddedCommands(tc.argv)
		if got.exact != tc.exact || got.exact && (got.deletes != tc.deletes || !slices.Equal(got.moveTo, tc.moveTo)) {
			t.Errorf("%q: embedded %+v, want exact=%t deletes=%t moveTo=%q", tc.argv, got, tc.exact, tc.deletes, tc.moveTo)
		}
	}
}

// (pod check7): an attached -f$HOME/... path gets the trusted home
// like a separate word, so find -delete names the state root.
func TestR105RegressionFindAttachedHomePath(t *testing.T) {
	for _, command := range []string{
		"find -f$HOME/.catalyst -delete",
		"find -xf${HOME}/.catalyst -delete",
		"find -f/home/u/.catalyst -delete",
	} {
		facts := Analyze(Input{Tool: "Bash", Command: command, CWD: "/home/u/p", ActiveHome: "/home/u"})
		if !hasPathFact(facts, PathAccessDelete, "/home/u/.catalyst") {
			t.Errorf("%q: no delete fact for the state root: %+v (%+v)", command, facts.Paths, facts.Parse)
		}
	}
	// A tilde attached to an option is not expanded by the shell.
	facts := Analyze(Input{Tool: "Bash", Command: "find -f~/.catalyst -delete", CWD: "/home/u/p", ActiveHome: "/home/u"})
	if hasPathFact(facts, PathAccessDelete, "/home/u/.catalyst") {
		t.Errorf("-f~/: the tilde is literal, got %+v", facts.Paths)
	}
}

// (pod check7): a find that hands what it finds to a program that
// may change it gives its starting points a written path fact, with the
// trusted home resolved, while readers and mode changes add none.
func TestR105RegressionFindHandsEntriesToWriter(t *testing.T) {
	for _, tc := range []struct {
		command string
		write   bool
	}{
		{`find ~/.catalyst/hooks -exec sh -c 'rm -f "$1"' _ {} \;`, true},
		{"find ~/.catalyst/hooks -type f -exec truncate -s 0 {} +", true},
		{"find $HOME/.catalyst/hooks -exec sudo rm -f {} +", true},
		{"find ~/.catalyst/hooks -exec env rm -f {} +", true},
		{`find ~/.catalyst/hooks -type f -exec cp /dev/null {} \;`, true},
		{"find ~/.catalyst/hooks -type f -exec ls -l {} +", false},
		{"find ~/.catalyst/hooks -type f -exec sha256sum {} +", false},
		// a mode, owner or time change of the found entries is a
		// change of them, as a direct chmod of the state is.
		{"find ~/.catalyst/hooks -exec chmod 700 {} +", true},
		{"find ~/.catalyst/hooks -exec touch {} +", true},
		{"find ~/.catalyst/hooks -exec rg token {} +", false},
		{"find ~/.catalyst/hooks -exec rg --pre ./x token {} +", true},
		{"find ~/.catalyst/hooks -exec file {} +", false},
		{"find ~/.catalyst/hooks -exec file -C -m {} +", true},
		{"find ~/.catalyst/hooks -exec less {} +", false},
		{"find ~/.catalyst/hooks -exec less -o /tmp/log {} +", true},
		{"find ~/.catalyst/hooks -exec sort --out {} {} +", true},
		// pod check8: readers and copy-outs read the found entries.
		{`find ~/.catalyst/hooks -type f -exec jq . {} \;`, false},
		{`find ~/.catalyst/hooks -type f -exec awk 'END{print NR}' {} +`, false},
		{"find ~/.catalyst/hooks -type f -exec sort {} +", false},
		{`find ~/.catalyst/hooks -type f -exec sed -n 1p {} \;`, false},
		{`find ~/.catalyst/hooks -type f -exec cp {} /tmp/out/ \;`, false},
		{`find ~/.catalyst/hooks -type f -exec sort -o {} {} \;`, true},
		{`find ~/.catalyst/hooks -type f -exec sed -i -n 1p {} \;`, true},
		{`find ~/.catalyst/hooks -type f -exec cp /tmp/x {} \;`, true},
	} {
		facts := Analyze(Input{Tool: "Bash", Command: tc.command, CWD: "/home/u/p", ActiveHome: "/home/u"})
		if got := hasPathFact(facts, PathAccessWrite, "/home/u/.catalyst/hooks"); got != tc.write {
			t.Errorf("%q: written start point %t, want %t: %+v", tc.command, got, tc.write, facts.Paths)
		}
		if !hasPathFact(facts, PathAccessRead, "/home/u/.catalyst/hooks") {
			t.Errorf("%q: the home start point is not resolved: %+v (%+v)", tc.command, facts.Paths, facts.Parse)
		}
	}
	// find piped into xargs keeps its resolved starting point.
	facts := Analyze(Input{Tool: "Bash", Command: "find ~/.catalyst/hooks -type f | xargs rm -f", CWD: "/home/u/p", ActiveHome: "/home/u"})
	if !hasPathFact(facts, PathAccessRead, "/home/u/.catalyst/hooks") {
		t.Errorf("find | xargs: the home start point is not resolved: %+v (%+v)", facts.Paths, facts.Parse)
	}
}

// pod check8: what a find -exec or xargs program does with the names it
// is handed.
func TestFindHandedEntriesReadsCopyOuts(t *testing.T) {
	for _, tc := range []struct {
		words     []string
		mayChange bool
		outputs   []string
	}{
		{[]string{"jq", ".", "{}"}, false, nil},
		{[]string{"uniq", "{}"}, false, nil},
		{[]string{"uniq", "{}", "{}"}, true, nil},
		{[]string{"sort", "-k", "2", "{}"}, false, nil},
		{[]string{"sort", "-no", "/tmp/x", "{}"}, true, nil},
		{[]string{"sort", "--output=/tmp/x", "{}"}, true, nil},
		{[]string{"sed", "-n", "/a/,/b/p", "{}"}, false, nil},
		{[]string{"sed", "-ni", "1p", "{}"}, true, nil},
		{[]string{"sed", "s/a/b/w /tmp/x", "{}"}, true, nil},
		{[]string{"sed", "1e id", "{}"}, true, nil},
		{[]string{"awk", "-F:", "{print $1}", "{}"}, false, nil},
		{[]string{"awk", "-f", "p.awk", "{}"}, true, nil},
		{[]string{"awk", `{print | "sh"}`, "{}"}, true, nil},
		{[]string{"python3", "-m", "json.tool", "{}"}, false, nil},
		{[]string{"python3", "-m", "json.tool", "{}", "/tmp/o.json"}, false, []string{"/tmp/o.json"}},
		{[]string{"python3", "-c", "import os", "{}"}, true, nil},
		{[]string{"cp", "{}", "/tmp/b/"}, false, []string{"/tmp/b/"}},
		{[]string{"cp", "-t", "/tmp/b", "{}"}, false, []string{"/tmp/b"}},
		{[]string{"cp", "--target-directory={}", "/tmp/x"}, true, nil},
		{[]string{"cp", "/dev/null", "{}"}, true, nil},
		{[]string{"cp", "{}", "{}.bak"}, true, nil},
		{[]string{"cp", "{}", "$HOME/x"}, true, nil},
		{[]string{"rsync", "-a", "{}", "/tmp/b/"}, false, []string{"/tmp/b/"}},
		{[]string{"rsync", "--remove-source-files", "{}", "/tmp/b/"}, true, nil},
		{[]string{"tar", "-czf", "/tmp/a.tgz", "{}"}, false, []string{"/tmp/a.tgz"}},
		{[]string{"tar", "cf", "-", "{}"}, false, nil},
		{[]string{"tar", "-xf", "{}"}, true, nil},
		{[]string{"tar", "--remove-files", "-cf", "/tmp/a.tar", "{}"}, true, nil},
		{[]string{"zip", "-r", "/tmp/a.zip", "{}"}, false, []string{"/tmp/a.zip"}},
		{[]string{"zip", "-m", "/tmp/a.zip", "{}"}, true, nil},
	} {
		got := handedEntriesOf(tc.words, false)
		if got.MayChange != tc.mayChange || !slices.Equal(got.Outputs, tc.outputs) {
			t.Errorf("%q: %+v, want mayChange=%t outputs=%q", tc.words, got, tc.mayChange, tc.outputs)
		}
	}
	if got := handedEntriesOf([]string{"cp", "{}", "backup"}, true); !got.MayChange {
		t.Errorf("-execdir cp {} backup writes beside the entry: %+v", got)
	}
	if got := XargsHandedEntries([]string{"cp", "-t", "/tmp/b"}, ""); got.MayChange || !slices.Equal(got.Outputs, []string{"/tmp/b"}) {
		t.Errorf("xargs cp -t /tmp/b: %+v", got)
	}
	if got := XargsHandedEntries([]string{"cp", "/tmp/x"}, ""); !got.MayChange {
		t.Errorf("xargs cp /tmp/x: the handed name is the destination: %+v", got)
	}
	if got := XargsHandedEntries([]string{"mv", "%", "/tmp/"}, "%"); !got.MayChange {
		t.Errorf("xargs -I %% mv: %+v", got)
	}
}

func hasPathFact(facts Facts, access PathAccess, resolved string) bool {
	for _, path := range facts.Paths {
		if path.Access == access && path.Resolved == resolved {
			return true
		}
	}
	return false
}
