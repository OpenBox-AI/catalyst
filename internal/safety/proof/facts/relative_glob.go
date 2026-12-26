// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import (
	"path"
	"slices"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/bounded"
	shellparse "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/shell"
)

const (
	// maxStateGlobMatches bounds the words one pattern may expand to.
	maxStateGlobMatches = 64
)

// RelativeGlobTwinsNamed returns the POSIX readings of command in which
// every unquoted relative pathname pattern is replaced by one of the names of
// names it may match, as if each existed in the folder the command runs in:
// names are relative spellings (credentials, .ssh/id_rsa, .aws/credentials),
// and a pattern of more components than a name keeps its leading components
// as written (alice/.ssh/id_* may be alice/.ssh/id_rsa). A component is
// matched as the shell matches it (stateGlobComponentMatch: a leading
// wildcard does not select a name that starts with a dot). Reading i spells
// match i of each pattern (its last one when it has fewer), so every reading
// keeps the words of the call (base64 reads one file). It is the reading of a
// call whose folder is not known: nothing is listed, and a gateway judges
// the readings as it judges the literal spellings. A
// pattern with no literal character in any component (*, */*, ./*) names
// nothing, as the hook-path walk reads a pattern in a folder it cannot list
// (GlobHasLiteral). None when no pattern matched a name.
//
// A pattern that may match more than maxStateGlobMatches names is read as
// its first maxStateGlobMatches matches and the result is truncated
// (bounded.Items, the one bound rule): the caller judges what was read and
// gives the call at least the unknown tier, never "names nothing"
// .
func RelativeGlobTwinsNamed(command, activeHome string, names []string) RelativeGlobTwins {
	if len(names) == 0 || !strings.ContainsAny(command, "*?[") {
		return RelativeGlobTwins{}
	}
	home, _ := normalizeActiveHome(activeHome)
	home = strings.TrimRight(home, "/")
	if home == "" || !posixShellHome(home) || strings.ContainsAny(home, "\x00\r\n") {
		return RelativeGlobTwins{}
	}
	var trunc bounded.Truncated
	var capped []string
	edits, ok := globWordEdits(command, home, func(pattern string) []string {
		if strings.HasPrefix(pattern, "/") || DriveSlashPath(pattern) {
			// A home word (~, $HOME) or an absolute pattern: its folder is
			// known, so it is no pattern of an unknown folder.
			return nil
		}
		components := strings.Split(strings.TrimSuffix(pattern, "/"), "/")
		if !slices.ContainsFunc(components, func(component string) bool {
			// . and .. are steps between folders, not names.
			return component != "." && component != ".." && GlobHasLiteral(component)
		}) {
			return nil
		}
		var matches []string
		for _, name := range names {
			parts := strings.Split(name, "/")
			lead := len(components) - len(parts)
			if lead < 0 {
				continue
			}
			matched := true
			for index, part := range parts {
				matched = matched && stateGlobComponentMatch(components[lead+index], part)
			}
			if !matched {
				continue
			}
			match := name
			if lead > 0 {
				prefix := slices.Clone(components[:lead])
				for index, component := range prefix {
					if literal, isLiteral := stateGlobLiteral(component); isLiteral {
						prefix[index] = literal
					}
				}
				match = strings.Join(append(prefix, name), "/")
			}
			if slices.Contains(matches, match) {
				continue
			}
			if !trunc.Within(bounded.Items, len(matches)+1, maxStateGlobMatches) {
				capped = append(capped, matches...)
				break
			}
			matches = append(matches, match)
		}
		return matches
	})
	if !ok {
		return RelativeGlobTwins{}
	}
	count := 0
	for _, change := range edits {
		count = max(count, len(change.words))
	}
	twins := make([]string, 0, count)
	for index := range count {
		twins = append(twins, applyGlobWordEdits(command, edits, func(words []string) string {
			return globQuotedWord(words[min(index, len(words)-1)])
		}))
	}
	return RelativeGlobTwins{Twins: twins, Truncated: trunc.Set(), Capped: capped}
}

// RelativeGlobTwins is the reading RelativeGlobTwinsNamed gives a command.
type RelativeGlobTwins struct {
	// Twins are the readings, one per match.
	Twins []string
	// Truncated is bounded.Items when a pattern may match more names than
	// maxStateGlobMatches: Twins spell its first maxStateGlobMatches
	// matches only.
	Truncated bounded.CapSet
	// Capped are the words a capped pattern is read as in Twins, so a caller
	// can tell the operand the cap cut short from the other words.
	Capped []string
}

// globWordEdit is one pathname pattern word of a command (its byte span)
// and the words it is read as.
type globWordEdit struct {
	start, end int
	words      []string
}

// globWordTwin is command with every word that is an unquoted pathname
// pattern (statePatternWord, home for its home words) replaced by all the
// words expand gives for it, each quoted; a pattern expand gives nothing for
// stays as written. ok is false when no word was replaced.
func globWordTwin(source, home string, expand func(pattern string) []string) (string, bool) {
	edits, ok := globWordEdits(source, home, expand)
	if !ok {
		return "", false
	}
	return applyGlobWordEdits(source, edits, func(words []string) string {
		quoted := make([]string, 0, len(words))
		for _, word := range words {
			quoted = append(quoted, globQuotedWord(word))
		}
		return strings.Join(quoted, " ")
	}), true
}

// globWordEdits are the pathname pattern words of source (statePatternWord,
// home for its home words) that expand gives words for, sorted by place, each
// with those words sorted. ok is false when there is none, or the words
// overlap.
func globWordEdits(source, home string, expand func(pattern string) []string) (edits []globWordEdit, ok bool) {
	defer func() {
		if recover() != nil {
			edits, ok = nil, false
		}
	}()
	file, parsed := shellparse.Parse(source)
	if !parsed {
		return nil, false
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		word, isWord := node.(*syntax.Word)
		if !isWord {
			return true
		}
		pattern, literal := statePatternWord(word, home)
		if !literal || !strings.ContainsAny(pattern, "*?[") {
			return false
		}
		matches := expand(pattern)
		if len(matches) == 0 {
			return false
		}
		sort.Strings(matches)
		start, end := int(word.Pos().Offset()), int(word.End().Offset())
		if start >= 0 && end > start && end <= len(source) {
			edits = append(edits, globWordEdit{start: start, end: end, words: matches})
		}
		return false
	})
	if len(edits) == 0 {
		return nil, false
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	for index := 1; index < len(edits); index++ {
		if edits[index].start < edits[index-1].end {
			return nil, false
		}
	}
	return edits, true
}

// applyGlobWordEdits writes source with each edit's span replaced by the
// text spell gives for its words.
func applyGlobWordEdits(source string, edits []globWordEdit, spell func(words []string) string) string {
	var out strings.Builder
	last := 0
	for _, change := range edits {
		out.WriteString(source[last:change.start])
		out.WriteString(spell(change.words))
		last = change.end
	}
	out.WriteString(source[last:])
	return out.String()
}

// globQuotedWord is a word in single quotes, which the shell reads as written.
func globQuotedWord(word string) string {
	return "\x27" + strings.ReplaceAll(word, "\x27", "\x27\\\x27\x27") + "\x27"
}

// GlobHasLiteral reports whether a pattern component keeps a literal
// character outside *, ? and bracket expressions.
func GlobHasLiteral(component string) bool {
	for i := 0; i < len(component); i++ {
		switch component[i] {
		case '*', '?':
		case '\\':
			return true
		case '[':
			if end := strings.IndexByte(component[i+1:], ']'); end >= 0 {
				i += end + 1
				continue
			}
			return true
		default:
			return true
		}
	}
	return false
}

// statePatternWord returns the pathname pattern of a word: unquoted
// literal text keeps its pattern characters, quoted text is matched as
// written, and a leading ~ or ~/ and a plain $HOME or ${HOME} name the
// active home. ok is false for any other expansion or an escape.
func statePatternWord(word *syntax.Word, home string) (string, bool) {
	if word == nil || len(word.Parts) == 0 {
		return "", false
	}
	escape := func(text string) string {
		var out strings.Builder
		for _, char := range text {
			if strings.ContainsRune("*?[]\\", char) {
				out.WriteRune(92)
			}
			out.WriteRune(char)
		}
		return out.String()
	}
	homeParam := func(part syntax.WordPart) bool {
		param, isParam := part.(*syntax.ParamExp)
		return isParam && param.Param != nil && param.Param.Value == "HOME" && param.Exp == nil &&
			param.Repl == nil && param.Slice == nil && param.Index == nil && !param.Length &&
			!param.Width && !param.Excl && !param.IsSet && param.Names == 0 &&
			param.NestedParam == nil && len(param.Modifiers) == 0
	}
	var text strings.Builder
	for index, part := range word.Parts {
		switch typed := part.(type) {
		case *syntax.Lit:
			value := typed.Value
			if strings.Contains(value, "\\") {
				return "", false
			}
			if index == 0 && (value == "~" || strings.HasPrefix(value, "~/")) {
				text.WriteString(escape(home))
				value = value[1:]
			}
			text.WriteString(value)
		case *syntax.SglQuoted:
			text.WriteString(escape(typed.Value))
		case *syntax.ParamExp:
			if !homeParam(typed) {
				return "", false
			}
			text.WriteString(escape(home))
		case *syntax.DblQuoted:
			for _, inner := range typed.Parts {
				switch innerTyped := inner.(type) {
				case *syntax.Lit:
					text.WriteString(escape(innerTyped.Value))
				case *syntax.ParamExp:
					if !homeParam(innerTyped) {
						return "", false
					}
					text.WriteString(escape(home))
				default:
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	return text.String(), true
}

// stateGlobComponentMatch matches one path component as the shell does: a
// leading wildcard does not match a name that starts with a dot (dotglob
// is off by default).
func stateGlobComponentMatch(pattern, name string) bool {
	if strings.HasPrefix(name, ".") && pattern != "" && strings.ContainsRune("*?[", rune(pattern[0])) {
		return false
	}
	matched, err := path.Match(pattern, name)
	return err == nil && matched
}

// stateGlobLiteral returns the name a component without an unescaped
// wildcard stands for.
func stateGlobLiteral(component string) (string, bool) {
	var out strings.Builder
	for index := 0; index < len(component); index++ {
		char := component[index]
		if char == 92 && index+1 < len(component) {
			index++
			out.WriteByte(component[index])
			continue
		}
		if char == 42 || char == 63 || char == 91 {
			return "", false
		}
		out.WriteByte(char)
	}
	return out.String(), true
}
