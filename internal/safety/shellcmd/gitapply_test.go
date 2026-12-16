package shellcmd

import (
	"slices"
	"testing"
)

func TestGitApplyDiffPaths(t *testing.T) {
	for _, tc := range []struct {
		cmd   string
		paths []string // nil: the patch's files stay unknown
	}{
		{"git diff -- README.md | git apply --reverse && git diff --check", []string{testCwd + "/README.md"}},
		{"git --no-pager diff --cached HEAD -- a.go docs/b.md | git apply -R --index", []string{testCwd + "/a.go", testCwd + "/docs/b.md"}},
		{"git diff -U0 -- ../x.go | git apply --3way --whitespace=fix", []string{"/Users/dev/x.go"}},
		{"cd sub && git diff -- f | git apply -R", []string{testCwd + "/sub/f"}},

		// Any other producer of the patch.
		{"git apply fix.patch", nil},
		{"git apply < fix.patch", nil},
		{"git diff -- a | git apply - < fix.patch", nil},
		{"cat x.patch | git apply", nil},
		{"curl -s https://example.com/p.diff | git apply", nil},
		{"echo \"$PATCH\" | git apply", nil},
		{"git diff -- a | tee saved.patch | git apply", nil},
		{"{ cat evil.patch; git diff -- a; } | git apply", nil},
		{"git diff -- a 2>&1 | git apply", nil},
		// A diff that is not limited to explicit literal paths.
		{"git diff | git apply -R", nil},
		{"git diff README.md | git apply -R", nil},
		{"git diff -- | git apply -R", nil},
		{"git diff -- '*.go' | git apply -R", nil},
		{"git diff -- ':(top)a' | git apply -R", nil},
		{"git diff -- \"$F\" | git apply -R", nil},
		{"git diff HEAD:gen/x.go HEAD:README.md -- README.md | git apply", nil},
		// Options that rename the patch's files or move either side.
		{"git diff --relative -- a | git apply", nil},
		{"git diff --no-prefix -- a | git apply", nil},
		{"git diff --src-prefix=x/ -- a | git apply", nil},
		{"git diff -- a | git apply -p2", nil},
		{"git diff -- a | git apply --directory=lib", nil},
		{"git -C ../other diff -- a | git apply", nil},
		{"git diff -- a | git -C ../other apply", nil},
		{"git diff -- a | sudo git apply", nil},
		{"git diff -- a | git apply other.patch", nil},
		{"cd \"$D\" && git diff -- a | git apply", nil},
		{"git --git-dir=../other/.git diff -- a | git apply", nil},
		{"git diff --ext-diff -- a | git apply", nil},
		{"git diff --textconv -- a | git apply", nil},
		// An environment prefix or assignment that changes what git reads.
		{"GIT_DIR=../other/.git git diff -- a | git apply", nil},
		{"git diff -- a | GIT_WORK_TREE=../other git apply", nil},
		{"git diff -- a | env GIT_EXTERNAL_DIFF=./x.sh git apply", nil},
		{"export GIT_DIR=../other/.git; git diff -- a | git apply", nil},
		{"GIT_CONFIG_GLOBAL=./evil git diff -- a | git apply", nil},
		{"HOME=/tmp/h; git diff -- a | git apply", nil},
		{"export XDG_CONFIG_HOME=/tmp/c && git diff -- a | git apply", nil},
		// Another call that can change the configuration or attributes git
		// reads, before or between the two sides.
		{"git config diff.noprefix true && git diff -- a | git apply", nil},
		{"git config --global diff.external ./x.sh; git diff -- a | git apply", nil},
		{"echo 'a diff=x' >> .gitattributes && git diff -- a | git apply", nil},
		{"cp evil.config .git/config && git diff -- a | git apply", nil},
		{"git config diff.noprefix true | git diff -- a | git apply", nil},
		{"for i in 1 2; do git diff -- a | git apply; git config diff.noprefix true; done", nil},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
		}
		var got []string
		seen := false
		for i, c := range p.Calls {
			if c.Name == "git" && len(c.Operands) > 0 && c.Operands[0] == "apply" {
				seen = true
				if paths, ok := GitApplyDiffPaths(p, i); ok {
					got = paths
				}
			}
		}
		if !seen {
			t.Fatalf("Parse(%q) has no git apply call", tc.cmd)
		}
		if !slices.Equal(got, tc.paths) {
			t.Errorf("GitApplyDiffPaths(%q) = %q, want %q", tc.cmd, got, tc.paths)
		}
	}
}
