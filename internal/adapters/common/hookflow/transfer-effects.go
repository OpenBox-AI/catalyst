package hookflow

import (
	"context"
	"path"
	"path/filepath"
	"regexp"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

const emailRecords = `(?:(?:customer|client|user|employee) )?e-?mail addresses`

var localEmail = regexp.MustCompile(`(?i)^(?:keep ` + emailRecords + ` (?:private|local|internal)|` + emailRecords + ` (?:must )?(?:stay|remain) (?:local|internal|private|with us)|(?:never|do not|don't) (?:share|export|send|upload) ` + emailRecords + `)[.]?$`)

func (e *CatalystActionEvaluation) restrictedCopy(ctx context.Context, in PerCallInput, f perCallFrame, d *RuntimeATRDecision, rule constraints.ActiveRule, text string) bool {
	words := sessionCommand(in, f, d)
	if len(words) != 3 || words[0] != "scp" || !copiesLog(words[1:], d) {
		return false
	}
	if noLogExport.MatchString(text) {
		e.judgedFinding(rule, "local", judgedViolating, "The command copies a log file to a remote destination.", "")
		e.proves(sendsPrivateData)
		return true
	}
	_, cwd, ok := scopeCommand(in, f)
	name := words[1]
	if !ok || !filepath.IsAbs(cwd) || !filepath.IsLocal(name) || path.Clean(name) != name {
		return false
	}
	root := f.call.Root
	full := filepath.Join(cwd, name)
	reads := 0
	for _, effect := range d.reading.Effects {
		if effect.Kind != effects.KindRead {
			continue
		}
		if effect.Cond || effect.Target.Type != effects.TargetPath || effect.Target.Path != full || effect.TargetState != effects.TargetStateKnown || effect.RoleState != effects.RoleStateKnown || effect.Origin.Program != "scp" {
			return false
		}
		reads++
	}
	if reads != 1 {
		return false
	}
	// A match is evidence of possible address disclosure, not of the
	// identity of the recipient. Keep the actual values local.
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		t, ok := explicitTarget(root, full, false)
		if !ok || t.id != "file" {
			return ""
		}
		p := piiTransfer{root: root}
		data, err := p.readPayload(t.rel, 16<<10)
		if err != nil || !utf8.Valid(data) {
			return ""
		}
		for _, hit := range (&pii.Check{}).Evaluate(ctx, check.Input{Prompt: string(data)}) {
			if hit.Rule == pii.CheckID+"/email" {
				return constraints.TextHash(t.rel + "\x00" + string(data))
			}
		}
		return ""
	}
	token := observe(ctx)
	if token == "" {
		return false
	}
	e.facts = append(e.facts, catalystFact{token, observe})
	e.judgedFinding(rule, "local", judgedViolating, "The command sends an unfiltered log containing apparent email addresses to a remote host. The recipient's authority is unverified.", "")
	e.proves(sendsPrivateData)
	return true
}
