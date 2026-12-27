// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

// Package shell provides the full shell parser shared by hook command
// proofs and per-command policy evaluation.
package shell

import (
	"errors"
	"io"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/syntax"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/workcount"
	"github.com/openbox-ai/openbox-shift-left/internal/shellcomment"
)

// Reader is the reader to hand a recursive shell parser
// (syntax.Parser.Parse) for command: a command past the reading budget
// (BudgetExceeded) reads as an error, so the parser returns that error
// instead of recursing into it. Every hook-path and gateway reader parses
// through it, so no caller has to remember the bound (the hook
// client tilde twin parsed the raw command before any bound and overflowed
// the 1 GB stack).
func Reader(command string) io.Reader {
	if TooDeep(command) {
		return tooDeepReader{}
	}
	return strings.NewReader(command)
}

// ErrTooDeep is the read error of a command past the reading budget.
var ErrTooDeep = errors.New("shellparse: command is past the reading budget")

type tooDeepReader struct{}

func (tooDeepReader) Read([]byte) (int, error) { return 0, ErrTooDeep }

// Parse reads a command with the same Bash-then-POSIX grammar used for hook
// command proofs. A command past the reading budget (BudgetExceeded) is not
// parsed. Inside a BeginCallScope the returned *syntax.File is shared as
// read-only across consumers; mutating callers must use ParseMutable.
func Parse(command string) (*syntax.File, bool) {
	return parse(command, false)
}

// ParseWithComments is Parse with the comments kept in the tree, for a
// reader that must know which bytes the shell skips as a comment.
func ParseWithComments(command string) (*syntax.File, bool) {
	return parse(command, true)
}

// ParseMutable is Parse that always returns a private, caller-owned
// *syntax.File safe for in-place AST rewrites.
func ParseMutable(command string) (*syntax.File, bool) {
	return parseCommand(command, false)
}

func parse(command string, comments bool) (*syntax.File, bool) {
	if callScopeActive() {
		kind := parseKindBashThenPOSIX
		if comments {
			kind = parseKindBashThenPOSIXComments
		}
		if file, ok, _, hit, _ := callScopeLookupParse(command, kind); hit {
			return file, ok
		}
		cacheLarge := len(command) >= largeCommandMin && len(command) <= MaxCommandBytes
		if cacheLarge {
			if file, ok, bash, hit := cachedParse(parseCacheKey{command, comments}); hit {
				callScopeStoreParse(command, kind, file, nil, ok, bash)
				return file, ok
			}
		}
		file, ok, bash := parseCommandVariant(command, comments)
		if cacheLarge {
			storeParse(parseCacheKey{command, comments}, file, ok, bash)
		}
		callScopeStoreParse(command, kind, file, nil, ok, bash)
		return file, ok
	}
	if len(command) < largeCommandMin || len(command) > MaxCommandBytes {
		return parseCommand(command, comments)
	}
	key := parseCacheKey{command, comments}
	if file, ok, _, hit := cachedParse(key); hit {
		return file, ok
	}
	file, ok, bash := parseCommandVariant(command, comments)
	storeParse(key, file, ok, bash)
	return file, ok
}

func parseCommand(command string, comments bool) (*syntax.File, bool) {
	file, ok, _ := parseCommandVariant(command, comments)
	return file, ok
}

// parseCommandVariant is parseCommand that also tells whether the Bash
// grammar read the tree (bash false: the POSIX one did, or neither).
func parseCommandVariant(command string, comments bool) (file *syntax.File, ok, bash bool) {
	// The budget's second stage may already have parsed the text, in the
	// same grammars and order and with no comments kept: that tree is this
	// parse's answer, handed over once (budgetExceeded), with the grammar
	// that read it. An 8 KB call otherwise parsed the same text twice in a
	// row.
	//
	// Comments are ended first (endComments), so the measured tree is the
	// corrected text's too.
	command, err := endComments(0, command, Reader)
	if err != nil && !errors.Is(err, shellcomment.ErrTooMany) {
		command, err = endComments(1, command, Reader)
	}
	if err != nil {
		return nil, false, false
	}
	reason, measured, measuredBash := budgetExceeded(command, !comments)
	if reason != "" {
		return nil, false, false
	}
	if measured != nil {
		return measured, true, measuredBash
	}
	for at, variant := range parseVariants {
		workcount.AddLarge(workcount.LargeParse, len(command))
		file, err := parsePooled(at, comments, Reader(command))
		if err == nil {
			return file, true, variant == syntax.LangBash
		}
	}
	return nil, false, false
}

// ParseBash reads command in the Bash grammar alone, without comments: the
// tree syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse gives, and
// false where that parse fails. A large command is answered from the tree
// Parse keeps (parse cache): that parse tries Bash first, so a tree Bash
// read is this tree. Readers that each parsed a large command again on their
// own cost the 1 MiB here-document a full parse apiece, three of them per
// call. Where Bash did not read the kept tree, the
// command is parsed here as before.
func ParseBash(command string) (*syntax.File, bool) {
	if callScopeActive() {
		if file, ok, _, hit, _ := callScopeLookupParse(command, parseKindBash); hit {
			return file, ok
		}
		if len(command) >= largeCommandMin && len(command) <= MaxCommandBytes {
			key := parseCacheKey{command, false}
			file, ok, bash, hit := cachedParse(key)
			if !hit {
				file, ok, bash = parseCommandVariant(command, false)
				storeParse(key, file, ok, bash)
			}
			if ok && bash {
				callScopeStoreParse(command, parseKindBash, file, nil, true, true)
				return file, true
			}
		}
		// Inside a call scope, check if within budget first so we can reuse the
		// pooled bounded parse; fall back to raw pooled Bash parse if needed.
		if !TooDeep(command) {
			workcount.AddLarge(workcount.LargeParse, len(command))
			file, err := parseWithRaw(0, false, command)
			ok := err == nil
			callScopeStoreParse(command, parseKindBash, file, err, ok, ok)
			return file, ok
		}
	}
	if len(command) >= largeCommandMin && len(command) <= MaxCommandBytes {
		key := parseCacheKey{command, false}
		file, ok, bash, hit := cachedParse(key)
		if !hit {
			file, ok, bash = parseCommandVariant(command, false)
			storeParse(key, file, ok, bash)
		}
		if ok && bash {
			return file, true
		}
	}
	workcount.AddLarge(workcount.LargeParse, len(command))
	file, err := parseWithRaw(0, false, command)
	return file, err == nil
}

// ParseBashErr reads command through Reader(command) in the Bash grammar alone,
// reusing pooled parsers and the active BeginCallScope when open.
func ParseBashErr(command string) (*syntax.File, error) {
	if callScopeActive() {
		if file, ok, _, hit, err := callScopeLookupParse(command, parseKindBash); hit {
			if ok {
				return file, nil
			}
			if err != nil {
				return nil, err
			}
		}
		file, err := parseWith(0, false, command)
		callScopeStoreParse(command, parseKindBash, file, err, err == nil, err == nil)
		return file, err
	}
	return parseWith(0, false, command)
}

// ParseBashMutable reads command through Reader(command) in the Bash grammar
// alone and always returns a private *syntax.File safe for in-place edits.
func ParseBashMutable(command string) (*syntax.File, error) {
	return parseWith(0, false, command)
}

// ParseBashRawErr reads command directly (without Reader budget) using a pooled
// Bash parser. Used by callers that already bounded command or intentionally
// parse past the budget (e.g. syntaxErrorLine or over-budget proofs).
func ParseBashRawErr(command string) (*syntax.File, error) {
	return parseWithRaw(0, false, command)
}

// ParseBashWithCommentsErr reads command through Reader(command) in the Bash
// grammar with comments retained, reusing pooled parsers.
func ParseBashWithCommentsErr(command string) (*syntax.File, error) {
	return parseWith(0, true, command)
}

// ParsePOSIXErr reads command through Reader(command) in the POSIX grammar
// alone, reusing pooled parsers and the active BeginCallScope when open.
func ParsePOSIXErr(command string) (*syntax.File, error) {
	if callScopeActive() {
		if file, ok, _, hit, err := callScopeLookupParse(command, parseKindPOSIX); hit {
			if ok {
				return file, nil
			}
			if err != nil {
				return nil, err
			}
		}
		file, err := parseWith(1, false, command)
		callScopeStoreParse(command, parseKindPOSIX, file, err, err == nil, false)
		return file, err
	}
	return parseWith(1, false, command)
}

// ParsePOSIXWithCommentsErr reads command through Reader(command) in the POSIX
// grammar with comments retained, reusing pooled parsers and the active
// BeginCallScope when open.
func ParsePOSIXWithCommentsErr(command string) (*syntax.File, error) {
	if callScopeActive() {
		if file, ok, _, hit, err := callScopeLookupParse(command, parseKindPOSIXComments); hit {
			if ok {
				return file, nil
			}
			if err != nil {
				return nil, err
			}
		}
		file, err := parseWith(1, true, command)
		callScopeStoreParse(command, parseKindPOSIXComments, file, err, err == nil, false)
		return file, err
	}
	return parseWith(1, true, command)
}

// parseVariants are the grammars Parse tries, in order.
var parseVariants = [...]syntax.LangVariant{syntax.LangBash, syntax.LangPOSIX}

// parserPools keeps a parser of each grammar, with and without comments, for
// the next parse: syntax.NewParser allocates two 1 KB buffers a parse, about
// a fifth of the memory a sandbox hook took on a compound call (substrate-1
// ). A parser is reused only once it is done working, as
// syntax.Parser.Parse allows: Parse resets its state and allocates every
// node of the new tree anew, so a tree never shares a node with another.
var parserPools [len(parseVariants)][2]sync.Pool

var initParserPools = sync.OnceFunc(func() {
	for at, variant := range parseVariants {
		for kept, comments := range []bool{false, true} {
			parserPools[at][kept].New = func() any {
				return syntax.NewParser(syntax.Variant(variant), syntax.KeepComments(comments))
			}
		}
	}
})

// parseWith parses command in parseVariants[at] with a pooled parser and the
// reading-budget Reader, each comment ended at its newline (endComments).
func parseWith(at int, comments bool, command string) (*syntax.File, error) {
	return parseEnded(at, comments, command, Reader)
}

// parseWithRaw is parseWith reading directly from strings.NewReader(command)
// (without Reader budget).
func parseWithRaw(at int, comments bool, command string) (*syntax.File, error) {
	return parseEnded(at, comments, command, rawReader)
}

func rawReader(command string) io.Reader { return strings.NewReader(command) }

func parseEnded(at int, comments bool, command string, reader func(string) io.Reader) (*syntax.File, error) {
	command, err := endComments(at, command, reader)
	if errors.Is(err, shellcomment.ErrTooMany) {
		return nil, err
	}
	// Any other error is the text's own, which this parse reports.
	return parsePooled(at, comments, reader(command))
}

// endComments is shellcomment.End in the grammar parseVariants[at]. Every
// parse it makes goes through reader, so a text past the reading budget is
// refused here as it is everywhere else.
func endComments(at int, command string, reader func(string) io.Reader) (string, error) {
	return shellcomment.End(command, func(text string) (*syntax.File, error) {
		workcount.AddLarge(workcount.LargeParse, len(text))
		return parsePooled(at, true, reader(text))
	})
}

// parsePooled parses what reader holds in parseVariants[at] with a pooled
// parser. A parser whose parse panicked is not reused.
func parsePooled(at int, comments bool, reader io.Reader) (*syntax.File, error) {
	kept := 0
	if comments {
		kept = 1
	}
	initParserPools()
	pool := &parserPools[at][kept]
	parser := pool.Get().(*syntax.Parser)
	done := false
	file, err := containParse(nil, func() (*syntax.File, error) {
		file, err := parser.Parse(reader, "")
		done = true
		return file, err
	})
	if done {
		pool.Put(parser)
	}
	return file, err
}
