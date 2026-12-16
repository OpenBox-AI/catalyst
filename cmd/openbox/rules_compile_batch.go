package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

type compileFileResult struct {
	RemainingUnknown    bool `json:"remaining_unknown,omitempty"`
	providerUnavailable bool

	File      string   `json:"file"`
	Compiled  []string `json:"compiled"`
	Failed    []string `json:"failed,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	Cancelled []string `json:"cancelled,omitempty"`
	Skipped   []string `json:"skipped,omitempty"`
	Note      string   `json:"note,omitempty"`
	Remaining int      `json:"remaining_unchecked"`
}

type compileSource struct {
	file       string
	opts       rulefile.Options
	resolveErr error
	// home is the OpenBox home, where rule classes are stored.
	home string
}

func (a *app) compileAllContext(ctx context.Context, root, home string, stream bool) int {
	results := []compileFileResult{}
	writer := machine.NewWriter(a.stdout)
	failed, remaining := false, 0
	providerUnavailable := false
	repoFile, repoErr := localcore.RepoRulePath(root)
	for _, source := range []compileSource{
		{file: repoFile, resolveErr: repoErr, home: home},
		{file: filepath.Join(home, localcore.UserRuleFile), opts: localcore.UserRuleOptions(home), home: home},
	} {
		result, include, sourceFailed := a.compileSourceContext(ctx, root, source, stream, writer, providerUnavailable)
		providerUnavailable = providerUnavailable || result.providerUnavailable
		if !include {
			continue
		}
		failed = failed || sourceFailed
		remaining += result.Remaining
		results = append(results, result)
	}
	if stream {
		if err := writer.Result(!failed, map[string]any{"kind": "rule_compilation", "files": results, "remaining_unchecked": remaining, "cancelled": ctx.Err() != nil, "model": rulesModelID(a)}); err != nil {
			return a.errorf("%v", err)
		}
	} else if code := a.printJSONArray(results); code != exitOK {
		return code
	}
	if failed {
		return exitError
	}
	return exitOK
}

func (a *app) compileSourceContext(ctx context.Context, root string, source compileSource, stream bool, writer *machine.Writer, providerUnavailable bool) (compileFileResult, bool, bool) {
	result := compileFileResult{File: source.file, Compiled: []string{}}
	if source.resolveErr != nil {
		result.Note = source.resolveErr.Error()
		result.RemainingUnknown = true
		return result, true, true
	}
	raw, err := os.ReadFile(source.file)
	if errors.Is(err, os.ErrNotExist) {
		return result, false, false
	}
	if err != nil {
		result.Note = err.Error()
		result.RemainingUnknown = true
		return result, true, true
	}

	rules, err := rulefile.ParseWith(raw, source.opts)
	if err != nil {
		result.Note = err.Error()
		result.RemainingUnknown = true
		return result, true, true
	}

	result.providerUnavailable = providerUnavailable
	failed := a.compileLeasedRules(ctx, root, source, rules, stream, writer, &result)
	remaining, err := remainingUncheckedRules(source)
	if err != nil {
		result.RemainingUnknown = true
		result.Note = "could not refresh remaining rule count"
		failed = true
	} else {
		result.Remaining = remaining
	}
	return result, true, failed
}

func (a *app) compileLeasedRules(ctx context.Context, root string, source compileSource, rules []rulefile.FileRule, stream bool, writer *machine.Writer, result *compileFileResult) bool {
	release, err := compilationLease(source.file)
	if err != nil {
		result.Note = err.Error()
		return true
	}
	defer release()

	failed := false
	stopReason := ""
	if result.providerUnavailable {
		stopReason = "selected model unavailable"
	}
	for _, original := range rules {
		if original.Format != 2 || !rulefile.Checked(original.Status) {
			result.Skipped = append(result.Skipped, original.Label)
			continue
		}
		if ctx.Err() != nil {
			result.Cancelled = append(result.Cancelled, original.Label)
			failed = true
			continue
		}
		if stopReason != "" {
			result.Skipped = append(result.Skipped, original.Label+": "+stopReason)
			continue
		}

		fr, err := readCompileRule(source.file, source.opts, original.Label)
		if err != nil {
			result.Conflicts = append(result.Conflicts, original.Label+": "+err.Error())
			failed = true
			continue
		}
		if !rulefile.Checked(fr.Status) {
			result.Skipped = append(result.Skipped, fr.Label)
			continue
		}

		lockPath := rulelock.PathFor(source.file)
		lock, err := rulelock.Read(lockPath)
		if err != nil {
			result.Note = err.Error()
			return true
		}
		if _, fresh := lock.Lookup(fr); fresh {
			// A rule compiled under an earlier prompt keeps its lock entry;
			// only its class is asked for, once per prompt version.
			if _, err := a.classifyFreshRule(ctx, root, source.home, source, fr, lock); err != nil && ctx.Err() == nil {
				result.Note = joinNote(result.Note, fr.Label+": class not stored: "+err.Error())
				if isUnavailableModelError(err) {
					stopReason = "selected model unavailable"
					result.providerUnavailable = true
				}
			}
			result.Skipped = append(result.Skipped, fr.Label)
			continue
		}

		revision := ruleRevision(fr, lock)
		operation := ctx
		if stream {
			operation = a.compileProgress(ctx, source.file, fr.Label)
		}
		out, err := compileRuleContext(operation, a, root, compileRequest{Text: fr.Instruction, Scope: &ruleScope{Paths: fr.Trigger.Paths}})
		if err != nil {
			failed = true
			if ctx.Err() != nil {
				result.Cancelled = append(result.Cancelled, fr.Label)
				continue
			}
			result.Failed = append(result.Failed, fr.Label+": "+err.Error())
			if isUnavailableModelError(err) {
				stopReason = "selected model unavailable"
				result.providerUnavailable = true
			}
			continue
		}

		if stream {
			_ = writer.Event("compilation", map[string]any{"kind": "rule_compilation", "file": source.file, "id": fr.Label, "model": out.Model, "progress": map[string]any{"state": "saving"}})
		}
		conflict, judgedBlock := false, false
		var saved rulefile.FileRule
		err = rulelock.UpdateContext(ctx, lockPath, func(current *rulelock.File) error {
			latest, readErr := readCompileRule(source.file, source.opts, fr.Label)
			saved = latest
			if readErr != nil {
				conflict = true
				return readErr
			}
			if ruleRevision(latest, *current) != revision {
				conflict = true
				return fmt.Errorf("rule or check changed while compiling; retry it")
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			// A rule set to block whose check is judged keeps the check: it
			// asks until the developer changes it (FileRule.JudgedAsks), and
			// is not compiled again on every batch while it waits.
			judgedBlock = !latest.OnViolationDefault && judgedBlocks(latest.OnViolation, out.Method)
			return current.Put(latest, rulelock.Entry{Method: out.Method, Check: out.Check, Explanation: out.Explanation}, out.Model, rulesCompilePromptVersion)
		})
		if err == nil {
			if classErr := storeRuleClass(ctx, source.home, source.file, ruleFileScope(source.home, source.file), saved, out); classErr != nil {
				result.Note = joinNote(result.Note, fr.Label+": class not stored: "+classErr.Error())
			}
		}
		switch {
		case err == nil && judgedBlock:
			result.Failed = append(result.Failed, fr.Label+": "+errJudgedBlockBatch)
			failed = true
		case err == nil:
			result.Compiled = append(result.Compiled, fr.Label)
		case ctx.Err() != nil:
			result.Cancelled = append(result.Cancelled, fr.Label)
			failed = true
		case conflict:
			result.Conflicts = append(result.Conflicts, fr.Label+": "+err.Error())
			failed = true
		default:
			result.Failed = append(result.Failed, fr.Label+": "+err.Error())
			failed = true
			stopReason = "rule storage unavailable"
		}
		if stream {
			result.Remaining, err = remainingUncheckedRules(source)
			result.RemainingUnknown = err != nil
			_ = writer.Event("compilation_file", map[string]any{"kind": "rule_compilation", "file": result})
		}
	}
	return failed
}

// errJudgedBlockBatch is what a batch says of a block or approve rule whose
// check compiled as judged: what to change, since it asks until then.
const errJudgedBlockBatch = "AI-judged rules can warn or ask, not block: change When broken to Warn or Ask Me"

func isUnavailableModelError(err error) bool {
	var modelErr *lms.Error
	if !errors.As(err, &modelErr) {
		return false
	}
	return modelErr.Code == lms.CodeModelNotReady ||
		modelErr.Code == lms.CodeIntelligenceDisabled ||
		modelErr.Code == lms.CodeDeviceNotEligible
}

// Re-read after partial success or cancellation; never report the old count.
func remainingUncheckedRules(source compileSource) (int, error) {
	raw, err := os.ReadFile(source.file)
	if err != nil {
		return 0, err
	}
	rules, err := rulefile.ParseWith(raw, source.opts)
	if err != nil {
		return 0, err
	}
	lock, err := rulelock.Read(rulelock.PathFor(source.file))
	if err != nil {
		return 0, err
	}

	remaining := 0
	for _, fr := range rules {
		if fr.Format == 2 && rulefile.Checked(fr.Status) {
			if _, fresh := lock.Lookup(fr); !fresh {
				remaining++
			}
		}
	}
	return remaining, nil
}
