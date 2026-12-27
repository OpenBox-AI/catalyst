package shell

import (
	"slices"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// callNames are the first words of the calls in file, in source order.
func callNames(file *syntax.File) []string {
	if file == nil {
		return nil
	}
	var out []string
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && len(call.Args) > 0 {
			out = append(out, call.Args[0].Lit())
		}
		return true
	})
	return out
}

func treeOrNil(file *syntax.File, ok bool) *syntax.File {
	if !ok {
		return nil
	}
	return file
}

func treeOrError(file *syntax.File, err error) *syntax.File { return treeOrNil(file, err == nil) }

var commentReaders = map[string]func(string) *syntax.File{
	"Parse":                     func(s string) *syntax.File { return treeOrNil(Parse(s)) },
	"ParseWithComments":         func(s string) *syntax.File { return treeOrNil(ParseWithComments(s)) },
	"ParseMutable":              func(s string) *syntax.File { return treeOrNil(ParseMutable(s)) },
	"ParseBash":                 func(s string) *syntax.File { return treeOrNil(ParseBash(s)) },
	"ParseBashErr":              func(s string) *syntax.File { return treeOrError(ParseBashErr(s)) },
	"ParseBashMutable":          func(s string) *syntax.File { return treeOrError(ParseBashMutable(s)) },
	"ParseBashRawErr":           func(s string) *syntax.File { return treeOrError(ParseBashRawErr(s)) },
	"ParseBashWithCommentsErr":  func(s string) *syntax.File { return treeOrError(ParseBashWithCommentsErr(s)) },
	"ParsePOSIXErr":             func(s string) *syntax.File { return treeOrError(ParsePOSIXErr(s)) },
	"ParsePOSIXWithCommentsErr": func(s string) *syntax.File { return treeOrError(ParsePOSIXWithCommentsErr(s)) },
	"ParseRecovering":           func(s string) *syntax.File { return treeOrError(ParseRecovering(s, 8, nil)) },
}

// Every reader ends a comment at its newline, for short and large commands,
// and keeps the offsets of the text it was given.
func TestReadersEndACommentAtItsNewline(t *testing.T) {
	const line = "echo padding\n"
	padding := map[string]string{"short": "", "large": strings.Repeat(line, largeCommandMin/len(line)+1)}
	for size, pad := range padding {
		for ending, newline := range map[string]string{"LF": "\n", "CRLF": "\r\n"} {
			command := pad + "cat a # é \\" + newline + "tee out"
			for reader, read := range commentReaders {
				t.Run(size+" "+ending+" "+reader, func(t *testing.T) {
					file := read(command)
					names := callNames(file)
					if len(names) < 2 || !slices.Equal(names[len(names)-2:], []string{"cat", "tee"}) {
						t.Fatalf("last calls %q, want cat and tee", names[max(0, len(names)-2):])
					}
					last := file.Stmts[len(file.Stmts)-1]
					if got := command[last.Pos().Offset():last.End().Offset()]; got != "tee out" {
						t.Errorf("last statement spans %q, want %q", got, "tee out")
					}
				})
			}
		}
	}
}

func TestReadersEndACommentInsideACallScope(t *testing.T) {
	done := BeginCallScope()
	defer done()
	for range 2 { // the second reading is the scope's kept one
		for reader, read := range commentReaders {
			if names := callNames(read("cat a # note \\\ntee out")); !slices.Equal(names, []string{"cat", "tee"}) {
				t.Errorf("%s: calls %q, want cat and tee", reader, names)
			}
		}
	}
}

// A # that starts no comment leaves the escaped newline a continuation.
func TestReadersStillJoinContinuedLines(t *testing.T) {
	for _, command := range []string{"echo '# a' \\\ntee out", "echo a#b \\\ntee out", "echo \\# b \\\ntee out", "echo $# \\\ntee out"} {
		for reader, read := range commentReaders {
			if names := callNames(read(command)); !slices.Equal(names, []string{"echo"}) {
				t.Errorf("%s: %q: calls %q, want echo alone", reader, command, names)
			}
		}
	}
}

// A command with more such comments than are corrected is refused, never read
// without the lines they hide.
func TestReadersRefuseTooManyCommentsEndingInABackslash(t *testing.T) {
	command := strings.Repeat("cat a # note \\\n", 40) + "tee out"
	for reader, read := range commentReaders {
		if file := read(command); file != nil {
			t.Errorf("%s: read %q", reader, callNames(file))
		}
	}
	if _, ok := EndCommentsBeforeError(command + "\nif"); ok {
		t.Error("EndCommentsBeforeError reported the comments as ended")
	}
}

// Text that is not valid Unicode never reaches the recovering parser, which
// may not return on it.
func TestEndCommentsBeforeErrorRefusesInvalidText(t *testing.T) {
	if _, ok := EndCommentsBeforeError("cat a # \xff \\\ntee out\nif"); ok {
		t.Error("invalid text reported as ended")
	}
}
