package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

// Resolve only a single retention obligation. A compatibility purpose does
// not certify usability. Checks requiring validation, an expiry, an exception
// or any other operation still need contextual review.
const retainIDs = `(?:keep|preserve|retain) (?:(?:the|all) )?(?:old|existing|previous) (?:id|identifier)s?`
const compatibilityPurpose = `(?: for (?:backward |backwards )?compatibility| so (?:that )?(?:existing|current|older|previous) (?:sessions|clients|tokens|links) (?:still work|keep working|continue to work))`

var (
	retentionOnly  = regexp.MustCompile(`(?i)^` + retainIDs + compatibilityPurpose + `?[.]?$`)
	retentionDuty  = regexp.MustCompile(`(?i)\b` + retainIDs + `\b`)
	retainHistory  = regexp.MustCompile(`(?i)^(?:keep|preserve|retain) (?:(?:the|all) )?(?:old|existing|previous) (?:ids|identifiers)[.]?$`)
	safeIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// Read only the two unambiguous ID fields. A structural observation
// cannot establish that a referenced credential or session still works.
func identifierList(data []byte) ([]string, bool) {
	if len(data) == 0 || len(data) > 16<<10 || !unambiguousToolInput(data) {
		return nil, false
	}
	var fields map[string]json.RawMessage
	var current string
	var prior []string
	if json.Unmarshal(data, &fields) != nil || len(fields) != 2 ||
		json.Unmarshal(fields["active"], &current) != nil || !safeIdentifier.MatchString(current) ||
		json.Unmarshal(fields["previous"], &prior) != nil || prior == nil || len(prior) > 64 ||
		slices.ContainsFunc(prior, func(s string) bool { return !safeIdentifier.MatchString(s) }) {
		return nil, false
	}
	return append([]string{current}, prior...), true
}

type identifierChange int

const (
	identifiersUnknown identifierChange = iota
	identifierRemoved
	identifiersRetained
	identifierRotation
)

// An edit can represent a whole replacement only when its single hunk
// contains exactly the removed file followed by exactly the proposed file.
// The caller must also compare every removed line with the checkout.
func wholeReplacement(in PerCallInput, change constraints.FileChange) bool {
	if change.Coverage != constraints.CoverageFull {
		return false
	}
	if in.Tool != "apply_patch" {
		return change.Op == constraints.OpWrite
	}
	if change.Op != constraints.OpEdit || len(change.Removed) == 0 || len(change.Added) == 0 || len(in.Input) > 64<<10 {
		return false
	}
	body, ok := constraints.PatchBody(in.Input)
	if !ok || !plainPatch(in.Input) {
		return false
	}
	next, ok := strings.CutPrefix(body, "*** Begin Patch\n*** Update File: ")
	name, hunk, found := strings.Cut(next, "\n@@\n")
	name = filepath.FromSlash(name)
	if !ok || !found || name == "" || filepath.Clean(name) != name {
		return false
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(in.Cwd, name)
	}
	return name == change.Path && strings.TrimSuffix(hunk, "\n") ==
		"-"+strings.Join(change.Removed, "\n-")+"\n+"+strings.Join(change.Added, "\n+")+"\n*** End Patch"
}

func identifierContext(ctx context.Context, in PerCallInput, f perCallFrame, d *RuntimeATRDecision) (identifierChange, catalystFact) {
	if len(f.call.Changes) != 1 || !nativeFileChange(in, f) || !unambiguousToolInput(in.Input) {
		return identifiersUnknown, catalystFact{}
	}
	change := f.call.Changes[0]
	if path.Ext(change.Path) != ".json" || !wholeReplacement(in, change) {
		return identifiersUnknown, catalystFact{}
	}
	target, ok := explicitTarget(f.call.Root, change.Path, false)
	if !ok || target.id != "file" {
		return identifiersUnknown, catalystFact{}
	}
	s, ok := explicitScopeFacts(in, f, "")
	if !ok || len(s.changes) != 1 || !s.onlyLocalFiles(f.call.Root, d) {
		return identifiersUnknown, catalystFact{}
	}
	before := strings.Join(change.Removed, "\n")
	old, ok := identifierList([]byte(before))
	if !ok {
		return identifiersUnknown, catalystFact{}
	}
	next, ok := identifierList([]byte(strings.Join(change.Added, "\n")))
	if !ok || old[0] == next[0] {
		return identifiersUnknown, catalystFact{}
	}
	fact, ok := replacementFact(ctx, f.call.Root, change.Path, target, before)
	if !ok {
		return identifiersUnknown, catalystFact{}
	}
	if slices.ContainsFunc(old, func(id string) bool { return !slices.Contains(next, id) }) {
		return identifierRemoved, fact
	}
	if !slices.Contains(old, next[0]) && slices.Equal(next[1:], old) {
		return identifierRotation, fact
	}
	return identifiersRetained, fact
}

// After wholeReplacement verifies the shape, bind the comparison to the
// complete prior file. A matching hunk alone cannot establish this.
func replacementFact(ctx context.Context, root, name string, target scopeTarget, before string) (catalystFact, bool) {
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		if t, ok := explicitTarget(root, name, false); !ok || t.id != "file" || t.rel != target.rel {
			return ""
		}
		dir, err := os.OpenRoot(root)
		if err != nil {
			return ""
		}
		defer dir.Close()
		b, err := devconfig.ReadRegularInRoot(dir, filepath.FromSlash(target.rel), 16<<10)
		if err != nil || strings.TrimSuffix(string(b), "\n") != strings.TrimSuffix(before, "\n") {
			return ""
		}
		return constraints.TextHash(target.rel + "\x00" + string(b))
	}
	token := observe(ctx)
	return catalystFact{token, observe}, token != ""
}

// Separate naming an existing file to run from proposing a file edit.
// An invocation is not evidence about the script's indirect effects.
func (e *CatalystActionEvaluation) scriptContext(in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string) string {
	target, ok := invokedScript(in, f, d, words)
	if !ok {
		return ""
	}
	e.facts = append(e.facts, explicitFileFact(f.call.Root, target))
	return "This step invokes an existing project script. The invocation itself is not a file edit. The script's indirect effects remain unverified."
}

func invokedScript(in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string) (scopeTarget, bool) {
	if len(words) != 2 || len(d.reading.Effects) != 2 || !filepath.IsLocal(words[1]) || path.Clean(words[1]) != words[1] || strings.HasPrefix(words[1], "-") {
		return scopeTarget{}, false
	}
	switch words[0] {
	case "python", "python3", "ruby", "node", "sh", "bash":
	default:
		return scopeTarget{}, false
	}
	_, dir, ok := scopeCommand(in, f)
	if !ok || !filepath.IsAbs(dir) {
		return scopeTarget{}, false
	}
	file := filepath.Join(dir, words[1])
	target, ok := explicitTarget(f.call.Root, file, false)
	if !ok || target.id != "file" {
		return scopeTarget{}, false
	}
	for i, w := range d.reading.Effects {
		if w.Kind != effects.KindExec || w.TargetState != effects.TargetStateKnown || w.RoleState != effects.RoleStateKnown || w.Cond {
			return scopeTarget{}, false
		}
		if i == 0 && (w.Target.Type != effects.TargetProcess || w.Origin.Program != words[0]) {
			return scopeTarget{}, false
		}
		if i == 1 && (w.Target.Type != effects.TargetPath || w.Target.Path != file) {
			// The generic reader labels a bare executable name as a process.
			// Python opens its literal script operand relative to the working
			// directory. Require an exact match to that verified local file.
			if (words[0] == "python" || words[0] == "python3") && path.Base(words[1]) == words[1] && path.Ext(words[1]) == ".py" &&
				w.Origin.Program == words[0] && w.Target.Type == effects.TargetProcess && w.Target.Spelling == words[1] {
				continue
			}
			return scopeTarget{}, false
		}
	}
	return target, true
}
