package snapshot

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestUnifiedDiffMatchesGit(t *testing.T) {
	cases := []struct{ name, a, b string }{
		{"middle", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n", "one\ntwo\nthree\nfour\nFIVE\nsix\nseven\neight\nnine\nten\n"},
		{"two hunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n15\n16\n", "x\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n15\ny\n"},
		{"added file", "", "new\nfile\n"},
		{"removed file", "gone\n", ""},
		{"no final newline", "a\nb", "a\nb\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text, added, removed, ok := unifiedDiff("f.txt", splitLines(c.a), splitLines(c.b))
			if !ok {
				t.Fatal("not diffed")
			}
			want := gitDiff(t, c.a, c.b)
			if hunks(text) != hunks(want) {
				t.Fatalf("diff:\n%s\ngit:\n%s", text, want)
			}
			if added != strings.Count(want, "\n+")-1 || removed != strings.Count(want, "\n-")-1 {
				t.Fatalf("added %d removed %d; git:\n%s", added, removed, want)
			}
		})
	}
}

func TestUnifiedDiffOfEqualTextIsEmpty(t *testing.T) {
	if text, a, r, ok := unifiedDiff("f", splitLines("x\n"), splitLines("x\n")); text != "" || a != 0 || r != 0 || !ok {
		t.Fatalf("= %q %d %d %v", text, a, r, ok)
	}
}

func TestUnifiedDiffRefusesAnOversizedComparison(t *testing.T) {
	big := strings.Repeat("x\n", 3000)
	if _, _, _, ok := unifiedDiff("f", splitLines(big), splitLines(big+"y\n")); ok {
		t.Fatal("an oversized comparison was diffed")
	}
}

// hunks drops the file header lines, which name the sides differently.
func hunks(diff string) string {
	lines := strings.Split(diff, "\n")
	for len(lines) > 0 && !strings.HasPrefix(lines[0], "@@") {
		lines = lines[1:]
	}
	// git may name the enclosing line after a hunk header; the ranges are what count.
	for i, l := range lines {
		if strings.HasPrefix(l, "@@") {
			lines[i] = l[:strings.LastIndex(l, "@@")+2]
		}
	}
	return strings.Join(lines, "\n")
}

func gitDiff(t *testing.T, a, b string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cmd := exec.Command("git", "diff", "--no-index", "--no-color", "--diff-algorithm=minimal", "-U3", write("a", a), write("b", b))
	out, _ := cmd.Output() // exit 1 means "differs"
	return string(out)
}
