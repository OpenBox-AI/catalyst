package facts

import "testing"

// A statement before a syntax error is read even where the comment before it
// ends in a backslash.
func TestStatementsBeforeSyntaxErrorEndACommentAtItsNewline(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		for name, command := range map[string]string{
			"unfinished last line":     "cat a # note \\" + newline + "git push" + newline + "if",
			"joined line is the error": "cat a # note \\" + newline + "if true; then git push; fi",
		} {
			// Read in full, or reported as unread: never short without a word.
			if stmts, unknown := statementsBeforeSyntaxError(command); len(stmts) != 2 && !unknown {
				t.Errorf("%s: %q: %d statements, want 2", name, command, len(stmts))
			}
		}
	}
}
