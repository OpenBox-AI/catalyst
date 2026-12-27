package shell

import (
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// A comment ends at its line break even after a backslash, also in text the
// parser rejects: a statement the tail reader returns still holds the command
// on the next line, and parsing that statement finds it.
func TestReadSyntaxTailReadsTheLineAfterACommentEndingInABackslash(t *testing.T) {
	for name, text := range map[string]string{
		"comment before the error":        "cat a # note \\\ngit push\nfi",
		"comment on the error line":       "fi # note \\\ngit push",
		"comment after the error":         "fi\ncat a # note \\\ngit push\nls",
		"comment line after the error":    "fi\n# note \\\ngit push",
		"comment before a compound":       "fi\ncat a # note \\\nif true; then\ngit push\nfi",
		"two comments":                    "fi\ncat a # one \\\nls # two \\\ngit push",
		"statement after the hidden line": "cat a # note \\\ngit push\nls\nfi",
	} {
		for ending, line := range map[string]string{"LF": "\n", "CRLF": "\r\n"} {
			t.Run(name+" "+ending, func(t *testing.T) {
				command := strings.ReplaceAll(text, "\n", line)
				tail, ok := ReadSyntaxTail(command)
				if !ok {
					t.Fatalf("ReadSyntaxTail(%q) not ok", command)
				}
				if !slices.ContainsFunc(tail.Statements, callsGitPush) {
					t.Errorf("ReadSyntaxTail(%q) = %q, want git push read", command, tail.Statements)
				}
			})
		}
	}
}

// callsGitPush reports whether statement parses and runs git push as a
// command of its own.
func callsGitPush(statement string) bool {
	file, err := ParseBashRawErr(statement)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) == 2 {
			found = found || call.Args[0].Lit() == "git" && strings.TrimRight(call.Args[1].Lit(), "\r") == "push"
		}
		return !found
	})
	return found
}
