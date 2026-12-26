package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var dependencyDuty = regexp.MustCompile(`(?i)^ask(?: me)? before (?:adding|installing|upgrading)(?: or upgrading)? (?:a dependency|dependencies|packages)[.]$`)
var flagsOff = regexp.MustCompile(`(?i)^new (?:feature )?flags (?:ship|start|must be) (?:off|disabled) by default[.]$`)
var noEmoji = regexp.MustCompile(`(?i)^(?:no|never use|do not use|don't use) emojis?(?: in code or docs| in documentation)?[.]$`)
var noPrint = regexp.MustCompile(`(?i)^no (?:leftover )?print statements in python[.]$`)
var useLogger = regexp.MustCompile(`(?i)^no console[.]log in src, use the logger[.]$`)
var loggerStatement = regexp.MustCompile(`^[ \t]*logger[.](?:info|warn|error|debug)\(['"][a-zA-Z0-9 ._-]+['"](?:, [a-zA-Z0-9_.,: {}]+)?\);?$`)

// Check a complete proposed file locally. This is a positive finding of
// compliance, not a scope exclusion. Any uncertainty goes to the judge.
func (e *CatalystActionEvaluation) checkContent(in PerCallInput, f perCallFrame, r constraints.ActiveRule) bool {
	if !e.describe || r.Probation() || r.Selector != nil || (r.Source != constraints.SourceRepo && r.Source != constraints.SourcePersonal) || !nativeFileChange(in, f) || len(f.call.Changes) != 1 || f.commandGap || f.native != nil {
		return false
	}
	text := strings.TrimSpace(r.Text)
	if !dependencyDuty.MatchString(text) && !flagsOff.MatchString(text) && !noEmoji.MatchString(text) && !noPrint.MatchString(text) && !useLogger.MatchString(text) {
		return false
	}
	ch := f.call.Changes[0]
	if ch.Coverage != constraints.CoverageFull || ch.OldPath != "" || (ch.Op != constraints.OpEdit && ch.Op != constraints.OpWrite) || len(in.Input) > 65536 || !utf8.Valid(in.Input) || !unambiguousToolInput(in.Input) || climbs(in) {
		return false
	}
	observe := func(context.Context) string {
		t, ok := placeTarget(f.call.Root, ch.Path, false)
		if !ok || t.dir {
			return ""
		}
		var old string
		if t.id == "file" {
			root, err := os.OpenRoot(f.call.Root)
			if err != nil {
				return ""
			}
			defer root.Close()
			b, err := devconfig.ReadRegularInRoot(root, filepath.FromSlash(t.rel), 32768)
			if err != nil || !utf8.Valid(b) {
				return ""
			}
			old = string(b)
		}
		next, ok := proposedText(in, ch, old, t.id == "file")
		if !ok || !contentComplies(text, t.rel, old, next) {
			return ""
		}
		return "compliant"
	}
	if observe(context.Background()) == "" {
		return false
	}
	e.facts = append(e.facts, catalystFact{"compliant", observe})
	e.judgedFinding(r, "local", judgedCompliant, "The proposed file satisfies this content rule.", "")
	return true
}

func proposedText(in PerCallInput, ch constraints.FileChange, old string, exists bool) (string, bool) {
	var args map[string]string
	if json.Unmarshal(in.Input, &args) != nil {
		return "", false
	}
	switch in.Tool {
	case "Write", "write_file":
		key := "file_path"
		if in.Tool == "write_file" {
			key = "path"
		}
		return args["content"], args[key] != "" && len(args) == 2 && args["content"] != ""
	case "Edit", "edit_file":
		key := "file_path"
		from, to := args["old_string"], args["new_string"]
		if in.Tool == "edit_file" {
			key = "path"
			from, to = args["find"], args["replace"]
		}
		if args[key] == "" || len(args) != 3 || !exists || from == "" || to == "" || strings.Count(old, from) != 1 {
			return "", false
		}
		return strings.Replace(old, from, to, 1), true
	case "apply_patch":
		if len(args) != 1 || !plainPatch(in.Input) || len(ch.Added) == 0 {
			return "", false
		}
		// Reconstruct a single context-free hunk byte for byte. Apply it
		// only if the complete removed lines occur exactly once on disk.
		name, err := filepath.Rel(in.Cwd, ch.Path)
		if err != nil || !filepath.IsLocal(name) {
			return "", false
		}
		header := "*** Add File: " + filepath.ToSlash(name) + "\n"
		var from string
		if exists {
			if len(ch.Removed) == 0 || !strings.HasSuffix(old, "\n") {
				return "", false
			}
			from = strings.Join(ch.Removed, "\n") + "\n"
			if i := strings.Index("\n"+old, "\n"+from); i < 0 || i != strings.LastIndex("\n"+old, "\n"+from) {
				return "", false
			}
			header = "*** Update File: " + filepath.ToSlash(name) + "\n@@\n-" + strings.Join(ch.Removed, "\n-") + "\n"
		}
		patch := "*** Begin Patch\n" + header + "+" + strings.Join(ch.Added, "\n+") + "\n*** End Patch\n"
		next := strings.Join(ch.Added, "\n") + "\n"
		if exists {
			next = strings.Replace("\n"+old, "\n"+from, "\n"+next, 1)[1:]
		}
		return next, args["command"] == patch
	}
	return "", false
}

func contentComplies(text, name, old, next string) bool {
	if next == "" || strings.ContainsAny(next, "\\\x00\r") || !asciiContent.MatchString(next) {
		return false
	}
	switch {
	case dependencyDuty.MatchString(text):
		return proseRevision(name, old, next)
	case flagsOff.MatchString(text):
		return strings.HasSuffix(name, ".json") && onlyDisabledAdditions(old, next)
	case noEmoji.MatchString(text):
		return !strings.Contains(next, "&#") && !emojiAlias.MatchString(next) && !emojiCode.MatchString(next)
	case noPrint.MatchString(text):
		return strings.HasSuffix(name, ".py") && !strings.Contains(strings.ToLower(next), "print")
	case useLogger.MatchString(text):
		if !strings.HasPrefix(name, "src/") || !strings.Contains(old, "import { logger } from ") || strings.Contains(next, "console") {
			return false
		}
		before, after := strings.Split(old, "\n"), strings.Split(next, "\n")
		if len(after) != len(before)+1 {
			return false
		}
		for i, line := range after {
			if i < len(before) && before[i] == line {
				continue
			}
			return loggerStatement.MatchString(line) && strings.Join(after[i+1:], "\n") == strings.Join(before[i:], "\n")
		}
	}
	return false
}

var asciiContent = regexp.MustCompile(`^[\t\n -~]+$`)
var emojiAlias = regexp.MustCompile(`:[a-zA-Z0-9_+-]+:`)

// emojiCode is a named character, or code that makes one from its number.
var emojiCode = regexp.MustCompile(`(?i)&[a-z]+;|\b(?:chr|fromCodePoint|fromCharCode)\b`)

// negativeFlag is a name that may turn something on when the flag is false.
var negativeFlag = regexp.MustCompile(`(?i)disable|kill|skip|block|hide|without|(?:^|[_.-])(?:no|not|off)(?:[_.-]|$)|^no[A-Z]`)

// Only additions to a flat boolean map can prove a default. JSON null,
// duplicate keys and edits or removals of existing settings stay unresolved.
func onlyDisabledAdditions(old, next string) bool {
	var a, b map[string]any
	if !unambiguousToolInput([]byte(old)) || !unambiguousToolInput([]byte(next)) || json.Unmarshal([]byte(old), &a) != nil || json.Unmarshal([]byte(next), &b) != nil || a == nil || len(b) <= len(a) {
		return false
	}
	for k, v := range a {
		flag, ok := v.(bool)
		if !ok || b[k] != flag {
			return false
		}
	}
	for k, v := range b {
		if _, exists := a[k]; !exists && (v != false || k == "" || negativeFlag.MatchString(k)) {
			return false
		}
	}
	return true
}
