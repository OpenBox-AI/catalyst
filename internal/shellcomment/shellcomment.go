// Package shellcomment ends each comment of a shell text at its newline, as
// a shell does, for the readers that parse the text with the syntax package.
// It does no I/O and imports nothing but that package.
package shellcomment

import (
	"errors"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// candidate finds a line that may hold a comment ending in a backslash. Most
// commands have none and are parsed once.
var candidate = regexp.MustCompile(`#[^\n]*\\\r?\n`)

// Max bounds the comments End corrects, each of which costs a parse.
const Max = 32

// ErrTooMany is End's error for a text with more such comments than Max.
var ErrTooMany = errors.New("too many comments end in a backslash")

// End is src with the backslash that ends a comment blanked. A shell ends a
// comment at the newline even after a backslash, but the syntax package
// reads that pair as a line continuation and joins the next line to the
// command before the comment. The package keeps the pair in the comment's
// text, so its own lexer says which backslashes are comment text; each is
// blanked in place, which keeps every offset. A correction can change how the
// text after it is read (a here-document starts at the restored newline), so
// the first is made before the next is looked for.
//
// parse reads a text with its comments kept, and is not called for a text
// that can hold no such comment. Its error is returned with the text as far
// as it was corrected.
func End(src string, parse func(string) (*syntax.File, error)) (string, error) {
	// Looked for first because it is far cheaper than the pattern.
	if !strings.Contains(src, "\\\n") && !strings.Contains(src, "\\\r\n") || !candidate.MatchString(src) {
		return src, nil
	}
	for n := 0; ; n++ {
		f, err := parse(src)
		if err != nil {
			return src, err
		}
		hash := -1
		syntax.Walk(f, func(node syntax.Node) bool {
			if c, ok := node.(*syntax.Comment); ok && strings.HasSuffix(c.Text, "\\\n") {
				if at := int(c.Hash.Offset()); hash < 0 || at < hash {
					hash = at
				}
			}
			return true
		})
		if hash < 0 {
			return src, nil
		}
		if n == Max {
			return src, ErrTooMany
		}
		line, _, _ := strings.Cut(src[hash:], "\n")
		at := hash + len(strings.TrimSuffix(line, "\r")) - 1
		if src[at] != '\\' {
			return src, errors.New("comment end not found")
		}
		src = src[:at] + " " + src[at+1:]
	}
}
