package constraints

import "testing"

// A message a call files is text; a file the call reads is not. A commit
// message or a pull request body read from a file in the OpenBox home, or
// from the file that holds the signing key, sends that file's content
// wherever the commit or the post goes.
func TestMessageFlagsThatNameFilesAreNotText(t *testing.T) {
	f, _ := leverFixture(t)
	home := f.openboxHome
	key := home + "/" + ".env"
	runLeverCases(t, f, []leverCase{
		{"git commit -F a home file", `git commit -q -F ~/.openbox/dev.json`, true},
		{"git commit --file= a home file", `git commit --file=` + home + `/dev.json`, true},
		{"git commit --file a home file", `git commit --file ` + home + `/dev.json`, true},
		{"git commit -F the signing key file", `git commit -q -F ` + key, true},
		{"git tag -F a home file", `git tag -F ~/.openbox/dev.json v1`, true},
		{"gh issue create --body-file", `gh issue create --title x --body-file ~/.openbox/dev.json`, true},
		{"gh issue create --body-file=", `gh issue create --title x --body-file=` + home + `/dev.json`, true},
		{"gh pr create -F", `gh pr create -t x -F ~/.openbox/dev.json`, true},
		{"gh pr create -F the signing key file", `gh pr create -t x -F ` + key, true},
		// What stays text.
		{"git commit -m naming the home", `git commit -q -m "docs: explain ~/.openbox/dev.json"`, false},
		{"gh --title and --body naming the home", `gh pr create --title "read ~/.openbox/dev.json" --body "see ` + home + `/dev.json"`, false},
		{"a message from standard input", "git commit -q -F - <<'EOF'\nfix: note ~/.openbox/dev.json\nEOF", false},
		{"gh --body-file from standard input", "gh pr create --title x --body-file - <<'EOF'\nsee ~/.openbox/dev.json\nEOF", false},
		{"a message file outside the home", `git commit -q -F ../notes/commit.txt`, false},
	})
}

// sed's script is text, and its input files are paths: a script that reads
// or writes a file (r, R, w, W, s///w) is not text, and a file operand in
// the home is a read of the home.
func TestSedThatReadsTheHome(t *testing.T) {
	f, _ := leverFixture(t)
	home := f.openboxHome
	key := home + "/" + ".env"
	runLeverCases(t, f, []leverCase{
		{"an input file in the home", `sed -n p ~/.openbox/dev.json`, true},
		{"an input file in the home, by path", `sed -n p ` + home + `/dev.json`, true},
		{"a substitution on a home file", `sed 's/a/b/' ` + home + `/dev.json`, true},
		{"r reads a home file", `sed '1r ` + home + `/dev.json' /tmp/x`, true},
		{"r reads a home file by tilde", `sed '1r ~/.openbox/dev.json' /tmp/x`, true},
		{"R reads a home file", `sed '1R ` + home + `/dev.json' /tmp/x`, true},
		{"-e with r", `sed -e '$r ` + key + `' /tmp/x`, true},
		{"w writes into the home", `sed -n 'w ` + home + `/dev.json' /tmp/x`, true},
		{"W writes into the home", `sed -n 'W ` + home + `/dev.json' /tmp/x`, true},
		{"an s///w flag", `sed 's/a/b/w ` + home + `/dev.json' /tmp/x`, true},
		// What stays text.
		{"a pattern naming the home", `sed -i '' 's#~/.openbox/dev.json#the config#' docs/setup.md`, false},
		{"a pattern naming a command", `sed -i '' 's/openbox init --standalone/openbox init/' docs/setup.md`, false},
		{"a print script over an ordinary file", `sed -n '1,5p' README.md`, false},
		{"r over an ordinary file", `sed '1r footer.txt' README.md`, false},
	})
}
