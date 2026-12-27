// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package shell

import (
	"errors"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/workcount"
	"github.com/openbox-ai/openbox-shift-left/internal/shellcomment"
)

// ErrParserFault is the error of a recovering parse that the shell parser
// could not finish: it failed internally instead of returning a tree or a
// syntax error.
var ErrParserFault = errors.New("shellparse: the recovering shell parser failed internally")

// ParseRecovering parses command with the Bash grammar and the parser's
// error recovery (syntax.RecoverErrors(maxErrors)), so a command with
// syntax errors still yields the calls and redirects the parser could read.
// It is the only recovering parse of hook commands.
//
// The recovering mode of mvdan.cc/sh (v3.13.1, and still v3.14.1) has two
// faults on agent-chosen text. Both are contained here:
//
//   - It can index past the current word: after it recovers an error inside
//     an assignment's $((arithmetic, the '=' offset of the assignment word
//     is left set for the next, shorter word, and Parser.hasValidIdent /
//     getAssign slice with it. The panic is recovered.
//   - It can loop forever: its lexer records "invalid UTF-8 encoding" as the
//     parse error but keeps lexing, the recovery resets the token, and the
//     command loop reports the same token again without consuming it, a
//     no-op once an error is recorded. The loop reads
//     no input and calls nothing of ours, so no reader, context or time
//     bound can stop it once it has started. The bound is therefore on the
//     input: text that is not valid UTF-8 never gets a recovering parse.
//     Hook, inspect and approval text arrives as JSON, which decodes to
//     valid UTF-8 only; other text can come from a reader that cut a string
//     inside a rune.
//
// Either fault is reported as ErrParserFault with no tree, and marked on
// trunc as a reading that stopped in the parse (bounded.Nodes). A caller
// judges such a command as one that could not be parsed safely: a block in
// every pack, never a reading it can bound. So is a command with more
// comments ending in a backslash than shellcomment.End corrects. trunc
// may be nil.
func ParseRecovering(command string, maxErrors int, trunc *bounded.Truncated) (*syntax.File, error) {
	if !utf8.ValidString(command) {
		if trunc != nil {
			trunc.Hit(bounded.Nodes)
		}
		return nil, ErrParserFault
	}
	return containParse(trunc, func() (*syntax.File, error) {
		command, err := endCommentsRecovering(command, maxErrors)
		if errors.Is(err, shellcomment.ErrTooMany) {
			if trunc != nil {
				trunc.Hit(bounded.Nodes)
			}
			return nil, ErrParserFault
		}
		return syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.RecoverErrors(maxErrors)).Parse(Reader(command), "")
	})
}

// maxCommentErrors bounds the syntax errors EndCommentsBeforeError recovers.
const maxCommentErrors = 16

// EndCommentsBeforeError is shellcomment.End for a command that has a
// syntax error, for a reader that parses it statement by statement. ok is
// false when a comment may still hide the line after it.
func EndCommentsBeforeError(command string) (ended string, ok bool) {
	// Invalid UTF-8 never gets a recovering parse (ParseRecovering).
	if !utf8.ValidString(command) {
		_, err := endComments(0, command, Reader)
		return command, err == nil
	}
	if _, err := containParse(nil, func() (*syntax.File, error) {
		var err error
		ended, err = endCommentsRecovering(command, maxCommentErrors)
		return nil, err
	}); err != nil {
		return command, false
	}
	// A comment past an error the parser could not recover is in no tree. The
	// text is ended when none can be left, or when it now parses.
	_, err := endComments(0, ended, Reader)
	return ended, err == nil
}

// endCommentsRecovering is endComments for a text with syntax errors: it
// takes the tree the recovering parser read up to an error it could not
// recover, whose comments its lexer had already found.
func endCommentsRecovering(command string, maxErrors int) (string, error) {
	return shellcomment.End(command, func(text string) (*syntax.File, error) {
		workcount.AddLarge(workcount.LargeParse, len(text))
		file, err := syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true), syntax.RecoverErrors(maxErrors)).Parse(Reader(text), "")
		if file != nil {
			err = nil
		}
		return file, err
	})
}

// containParse runs one parse and turns a parser fault into ErrParserFault.
func containParse(trunc *bounded.Truncated, parse func() (*syntax.File, error)) (file *syntax.File, err error) {
	defer func() {
		if recover() != nil {
			file, err = nil, ErrParserFault
			if trunc != nil {
				trunc.Hit(bounded.Nodes)
			}
		}
	}()
	return parse()
}
