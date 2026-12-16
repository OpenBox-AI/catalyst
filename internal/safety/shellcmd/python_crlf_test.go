package shellcmd

import (
	"slices"
	"testing"
)

// CPython reads \r\n and a lone \r as \n before it tokenizes, so a backslash
// before either continues the line inside a string too. The program below
// compiles; reading it as one that never compiles makes it read as a program
// that does nothing (readInline), whatever it writes.
func TestPythonStringContinuedAcrossCRLFCompilesAndIsRead(t *testing.T) {
	for name, code := range map[string]string{
		"CRLF":      "x = 'a\\\r\nb'\nopen('/w/x', 'w')\n",
		"lone CR":   "x = 'a\\\rb'\nopen('/w/x', 'w')\n",
		"CRLF file": "x = 'a\\\r\nb'\r\nopen('/w/x', 'w')\r\n",
		"double":    "x = \"a\\\r\nb\"\nopen('/w/x', 'w')\n",
	} {
		t.Run(name, func(t *testing.T) {
			if neverCompiles(code) {
				t.Fatal("a string continued across a line ending is reported as never compiling")
			}
			if _, ok := lexPython(code); !ok {
				t.Fatal("the program cannot be lexed")
			}
		})
	}
	// A string that is really open stays open, with either line ending.
	for name, code := range map[string]string{
		"LF":   "x = 'a\nopen('/w/x', 'w')\n",
		"CRLF": "x = 'a\r\nopen('/w/x', 'w')\r\n",
		"CR":   "x = 'a\ropen('/w/x', 'w')\r",
	} {
		t.Run("open string, "+name, func(t *testing.T) {
			if !neverCompiles(code) {
				t.Fatal("a string left open at the end of its line compiles")
			}
		})
	}

	// Through the shell model: the write of a program with such a string is
	// found, where reading it as one that never compiles dropped it.
	t.Run("the write is found", func(t *testing.T) {
		cmd := "python3 -c $'s = \\'a\\\\\\r\\nb\\'\\nopen(\\'/w/x\\', \\'w\\')'"
		if got := renderChanges(effectOf(cmd)); !slices.Contains(got, "write:/w/x") {
			t.Fatalf("changes %q, want write:/w/x", got)
		}
	})
}
