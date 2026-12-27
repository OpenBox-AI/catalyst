package shellcmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/shellcomment"
)

func commandLines(p Parsed) []string {
	var out []string
	for _, c := range p.Calls {
		out = append(out, strings.Join(c.Argv, " "))
	}
	return out
}

// A shell ends a comment at the newline, whatever stands before it, so the
// line after a comment is a command of its own.
func TestParseEndsACommentAtItsNewline(t *testing.T) {
	cases := []struct {
		name, cmd string
		want      []string
	}{
		{"after a command", "cat docs/guide.md # note \\\ngit push", []string{"cat docs/guide.md", "git push"}},
		{"whole line", "# note \\\ngit push", []string{"git push"}},
		{"only a backslash", "cat a #\\\ngit push", []string{"cat a", "git push"}},
		{"two comments in a row", "cat a # one \\\n# two \\\ngit push", []string{"cat a", "git push"}},
		{"two commented commands", "cat a # one \\\ncat b # two \\\ngit push", []string{"cat a", "cat b", "git push"}},
		{"several backslashes", "cat a # note \\\\\\\ngit push", []string{"cat a", "git push"}},
		{"backslashes inside the comment", "cat a # C:\\dir\\ \\x \\\ngit push", []string{"cat a", "git push"}},
		{"non-ASCII text before it", "echo 'é＠' # ghi chú é \\\ngit push", []string{"echo é＠", "git push"}},
		{"after an operator", "cat a && # note \\\ngit push", []string{"cat a", "git push"}},
		{"after a semicolon", "cat a; # note \\\ngit push", []string{"cat a", "git push"}},
		{"compound command", "if true; then # note \\\ngit push\nfi", []string{"true", "git push"}},
		{"subshell", "(cat a # note \\\ngit push)", []string{"cat a", "git push"}},
		{"nested script", "bash -c 'cat a # note \\\ngit push'", []string{"cat a", "git push"}},
		{"nested twice", "sh -c \"bash -c 'cat a # note \\\\\ngit push'\"", []string{"cat a", "git push"}},
		{"eval", "eval 'cat a # note \\\ngit push'", []string{"cat a", "git push"}},
		{"quoted here-document script", "bash <<'EOF'\ncat a # note \\\ngit push\nEOF", []string{"cat a", "git push"}},
		{"zsh qualifier line", "ls -d models(N) # note \\\ncat b", []string{"ls -d models", "cat b"}},
	}
	for _, c := range cases {
		for ending, cmd := range map[string]string{"LF": c.cmd, "CRLF": strings.ReplaceAll(c.cmd, "\n", "\r\n")} {
			t.Run(c.name+" "+ending, func(t *testing.T) {
				p := Parse(cmd, testCwd, testHome)
				if p.Unavailable {
					t.Fatalf("not read: %s", p.Reason)
				}
				var got []string
				for _, line := range commandLines(p) {
					// The outer shell of a nested script may be listed too.
					if !strings.HasPrefix(line, "bash") && !strings.HasPrefix(line, "sh ") {
						got = append(got, line)
					}
				}
				if !slices.Equal(got, c.want) {
					t.Fatalf("calls %q, want %q", got, c.want)
				}
			})
		}
	}
}

// Where joining the lines leaves text that does not parse, the command is
// reported as unread rather than read without its second line.
func TestParseReportsACommentItCannotCorrect(t *testing.T) {
	for name, cmd := range map[string]string{
		"closing word":     "if true; then\ngit push # note \\\nfi",
		"here-document":    "cat <<EOF # note \\\nbody\nEOF\ngit push",
		"too many of them": strings.Repeat("cat a # note \\\n", shellcomment.Max+1) + "git push",
	} {
		for _, text := range []string{cmd, strings.ReplaceAll(cmd, "\n", "\r\n")} {
			if p := Parse(text, testCwd, testHome); !p.Unavailable || p.Reason != ReasonParseFailure {
				t.Errorf("%s: calls %q, unavailable %v %q", name, commandLines(p), p.Unavailable, p.Reason)
			}
		}
	}
}

// A comment is found wherever the grammar takes one.
func TestParseFindsCommentsInEveryConstruct(t *testing.T) {
	for _, cmd := range []string{
		"a=(x # note \\\ny)\ngit push",
		"a=(x # note \\\n)\ngit push",
		"for i in a b # note \\\ndo git push; done",
		"for i in a; do # note \\\ngit push\ndone",
		"while true # note \\\ndo git push; done",
		"case x in # note \\\nx) git push;; esac",
		"case x in x) # note \\\ngit push;; esac",
		"case x in x) cat a;; # note \\\ny) git push;; esac",
		"f() # note \\\n{ git push; }",
		"f() { # note \\\ngit push\n}",
		"cat a | # note \\\ngit push",
		"cat a || # note \\\ngit push",
		"[[ -f a && # note \\\n-f b ]]\ngit push",
		"[[ -f a ]] # note \\\ngit push",
		"(( 1 )) # note \\\ngit push",
		"cat a > b # note \\\ngit push",
		"cat a & # note \\\ngit push",
		"export A=b # note \\\ngit push",
		"x=1 # note \\\ngit push",
		"{ cat a # note \\\ngit push\n}",
		"cat <<EOF\n$(cat a # note \\\ngit push\n)\nEOF",
		"echo ${x:-$(cat a # note \\\ngit push\n)}",
		"time cat a # note \\\ngit push",
		"! cat a # note \\\ngit push",
	} {
		p := Parse(cmd, testCwd, testHome)
		if !p.Unavailable && !slices.Contains(commandLines(p), "git push") {
			t.Errorf("%q: calls %q, want git push among them", cmd, commandLines(p))
		}
	}
}

// A shell passes a here-document on as written when its delimiter is quoted,
// and otherwise drops a backslash only before $, `, \ and a newline.
func TestHeredocKeepsItsBackslashes(t *testing.T) {
	const body = "a \\\nb \\\\ \\$x \\n \\\" 'c'\n~/d*\n"
	for delimiter, want := range map[string]string{
		"'EOF'":   body,
		"\"EOF\"": body,
		"\\EOF":   body,
		"EOF":     "a b \\ $x \\n \\\" 'c'\n~/d*\n",
	} {
		p := Parse("cat <<"+delimiter+"\n"+body+"EOF", testCwd, testHome)
		if p.Unavailable || len(p.Calls) != 1 || p.Calls[0].Heredoc != want {
			t.Errorf("<<%s: %+v, want body %q", delimiter, p, want)
		}
	}
	// An expanded script loses the newline before the inner shell reads it,
	// so the comment does run on to the next line.
	p := Parse("bash <<EOF\ncat a # note \\\ngit push\nEOF", testCwd, testHome)
	if got := commandLines(p); p.Unavailable || !slices.Equal(got, []string{"bash", "cat a"}) {
		t.Errorf("expanded here-document: calls %q, unavailable %v", got, p.Unavailable)
	}
}

// Command substitutions hold comments of their own.
func TestParseEndsACommentInsideASubstitution(t *testing.T) {
	for _, cmd := range []string{
		"echo $(cat a # note \\\ngit push\n)",
		"echo \"$(cat a # note \\\ngit push\n)\"",
		"echo `cat a # note \\\ngit push\n`",
		"cat <(cat a # note \\\ngit push\n)",
	} {
		p := Parse(cmd, testCwd, testHome)
		if got := commandLines(p); !p.Unavailable && !slices.Contains(got, "git push") {
			t.Errorf("%q: calls %q, want git push among them", cmd, got)
		}
	}
}

// A # that starts no comment leaves the escaped newline after it alone.
func TestParseStillJoinsContinuedLines(t *testing.T) {
	cases := []struct {
		name, cmd string
		want      []string
	}{
		{"plain", "git \\\npush", []string{"git push"}},
		{"inside a word", "git pu\\\nsh", []string{"git push"}},
		{"hash in single quotes", "echo '# a' \\\ngit push", []string{"echo # a git push"}},
		{"hash in double quotes", "echo \"# a\" \\\ngit push", []string{"echo # a git push"}},
		{"continued inside double quotes", "echo \"# a \\\ngit push\"", []string{"echo # a git push"}},
		{"hash in a word", "echo a#b \\\ngit push", []string{"echo a#b git push"}},
		{"hash after a quoted part", "echo 'a'#b \\\ngit push", []string{"echo a#b git push"}},
		{"escaped hash", "echo \\# b \\\ngit push", []string{"echo # b git push"}},
		{"length expansion", "echo ${#x} \\\ngit push", []string{"echo ${#x} git push"}},
		{"argument count", "echo $# \\\ngit push", []string{"echo $# git push"}},
		{"prefix removal", "echo ${x#a} \\\ngit push", []string{"echo ${x#a} git push"}},
		{"plain comment", "cat a # note\ngit \\\npush", []string{"cat a", "git push"}},
		{"comment marker ends the text", "cat a # note \\", []string{"cat a"}},
	}
	for _, c := range cases {
		for ending, cmd := range map[string]string{"LF": c.cmd, "CRLF": strings.ReplaceAll(c.cmd, "\n", "\r\n")} {
			t.Run(c.name+" "+ending, func(t *testing.T) {
				p := Parse(cmd, testCwd, testHome)
				if got := commandLines(p); p.Unavailable || !slices.Equal(got, c.want) {
					t.Fatalf("calls %q (unavailable %v %s), want %q", got, p.Unavailable, p.Reason, c.want)
				}
			})
		}
	}
}

// The offsets of a later call still point into the text the shell was given.
func TestParseKeepsOffsetsAfterACommentEndingInABackslash(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		cmd := "cat a # é \\" + newline + "tee out <<'EOF'\nbody\\\nEOF"
		p := Parse(cmd, testCwd, testHome)
		if p.Unavailable || len(p.Calls) != 2 {
			t.Fatalf("%q: calls %q, unavailable %v", cmd, commandLines(p), p.Unavailable)
		}
		c := p.Calls[1]
		if got := cmd[c.DirectNameStart:c.DirectNameEnd]; got != "tee" {
			t.Errorf("name span %q, want tee", got)
		}
		if c.Heredoc != "body\\\n" {
			t.Errorf("here-document %q", c.Heredoc)
		}
	}
}
