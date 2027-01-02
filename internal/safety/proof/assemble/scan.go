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

package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/semantic"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/semantic/factspb"
)

// Call contains only the current native tool arguments and the surface
// segments the hook has already selected. Only findings leave this package.
// A shell call has a Command. Without one, the structured readers interpret
// Input by the tool's name.
type Call struct {
	// Matched is an ephemeral sink for locating bounded evidence windows.
	// Neither this callback nor the matched text enter a finding.
	Matched func(string)
	// Unread is called when no reader found an operation in a structured
	// call. That is not an evaluation with no finding.
	Unread func()
	// Read is given what the readers found in the call. The reading names
	// paths and hosts, so it stays in memory and never enters a finding.
	Read                                 func(Reading)
	Tool                                 string
	Input                                json.RawMessage
	Command, CWD, Home, Tier, Deployment string
	Segments                             []string
	Confirmable, Offline                 bool
	Elsewhere                            bool // A command that an MCP server can run on another computer.
	ReviewEffects                        bool // A complete, unambiguous native shell call.
	// Packs are the optional packs in use. Each finding of a pack belongs to
	// the check of the same name.
	Packs []string
}

// Reading is what the readers of one scan found in the call.
type Reading struct {
	// Effects are what the call does, in the order it does it.
	Effects []effects.Effect
	Facts   facts.Facts
}

type compiledRule struct {
	pack.RuleDefYAML
	pattern *regexp.Regexp
	program func() (*semantic.Program, error)
}

func compileRules(rp *pack.RulePack) ([]compiledRule, error) {
	var err error
	var result []compiledRule
	for _, file := range rp.RuleFiles {
		for _, r := range file.Rules {
			if r.Enabled != nil && !*r.Enabled {
				continue
			}
			// The disabled regexp sentinel belongs to the structured readers.
			// Its CEL guard describes only an action category. The exact
			// targets and behavior are checked by the reader, never by
			// applying the category to every action of the same shape.
			if r.Pattern == "a^" || r.Pattern == "" {
				result = append(result, compiledRule{RuleDefYAML: r})
				continue
			}
			item := compiledRule{RuleDefYAML: r}
			if r.Pattern != "" {
				item.pattern = rp.ValidatedPattern(r.Pattern)
				if item.pattern == nil {
					item.pattern, err = regexp.Compile(r.Pattern)
					if err != nil {
						return nil, errors.New("invalid embedded pattern")
					}
				}
			}
			if r.Expression != "" && r.Expression != "true" {
				item.program = sync.OnceValues(func() (*semantic.Program, error) {
					compiler, err := rp.SemanticCompiler()
					if err != nil {
						return nil, err
					}
					program, code := compiler.Compile(r.Expression)
					if code != semantic.CompileOK {
						return nil, fmt.Errorf("invalid expression %s", r.ID)
					}
					return program, nil
				})
			}
			result = append(result, item)
		}
	}
	return result, nil
}

// Prepare overlaps the first load of the selected rules with the independent
// ATR scan. No action data is sent to this goroutine. Scan always obtains the
// same cached result, including any validation error, before using a rule.
func Prepare(packs []string) { go func() { _, _ = loadRules(packs) }() }

func Scan(ctx context.Context, c Call) (out []decision.Finding, err error) {
	if c.Tool == "" || c.Command == "" && len(c.Input) == 0 {
		return nil, nil
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	run := func() { out, err = scan(ctx, c) }
	if c.Offline {
		proof.WithoutFilesystem(run)
	} else {
		run()
	}
	return out, err
}

func normalize(c Call) (effects.Call, effects.Options) {
	opts := effects.Options{CWD: c.CWD, Home: c.Home, Flavor: effects.FlavorPOSIX, Dialect: effects.DialectPOSIX}
	tool := strings.ToLower(c.Tool)
	if runtime.GOOS == "windows" {
		opts.Flavor = effects.FlavorWindows
	}
	if strings.Contains(tool, "powershell") || tool == "pwsh" {
		opts.Dialect = effects.DialectPowerShell
	} else if c.Home != "" {
		// The shell inherits this value, so "$HOME"/x is a known path.
		opts.Env = map[string]string{"HOME": c.Home}
	}
	call := effects.Call{Surface: effects.SurfaceShell, Tool: c.Tool, Command: c.Command, Args: c.Input, Workdir: c.CWD}
	if c.Command == "" {
		call = effects.Normalize("", c.Tool, c.Input)
		if call.Workdir == "" {
			call.Workdir = c.CWD
		}
	}
	return call, opts
}

func factsInput(c Call, opts effects.Options) facts.Input {
	return facts.Input{Tool: c.Tool, Command: c.Command, Args: c.Input, CWD: c.CWD, ActiveHome: c.Home, DialectHint: facts.Dialect(opts.Dialect)}
}

// OutboundSecret is the finding for a real-format secret that one command
// sends to another host. It is both a threat and a secret in a tool call, so
// the hook applies the stricter setting of the two checks.
var OutboundSecret = behaviorID(rules.RuleOutboundSecret)

func scan(ctx context.Context, c Call) ([]decision.Finding, error) {
	return scanDepth(ctx, c, 0)
}

func scanDepth(ctx context.Context, c Call, depth int) ([]decision.Finding, error) {
	set, err := loadRules(c.Packs)
	if err != nil {
		return nil, err
	}
	set.receipt(ctx)
	call, opts := normalize(c)
	extracted := effects.Extract(call, opts)
	observed := newObservations(c)
	projected := rules.Project(extracted, rules.Env{Home: c.Home, Flavor: opts.Flavor, Resolver: observed})
	transcript := observed.digest()
	input := factsInput(c, opts)
	parsed := facts.Analyze(input)
	if c.Read != nil {
		c.Read(Reading{Effects: extracted.Effects, Facts: parsed})
	}
	cleared := reviewed(readCall(c, parsed, projected, observed))
	value, code := semantic.Project(parsed)
	if code == semantic.ProjectionOK {
		value.Effects = projected
	}
	var out []decision.Finding
	var projectionErr error
	seen := make(map[string]bool)
	add := func(id, original, severity string, p proof.Proof, confidence float64) {
		if slices.Contains(cleared, id) {
			return
		}
		w := &decision.ProofObservation{Selector: selector(original), Kind: uint8(p.Kind), Target: uint8(p.Target), Certainty: uint8(p.Certainty), Flow: uint8(p.Flow), Set: p.Set, LinkTo: p.LinkTo, Confirmable: c.Confirmable, Confidence: int(confidence*1000 + 0.5), Filesystem: transcript}
		check := builtin.CheckThreatInToolCall
		if owner := set.owner[id]; owner != "" {
			check = owner
		}
		f, err := projectFinding(decision.Finding{Source: "proof", Check: check, RuleID: id, Reach: p.Reach, Severity: strings.ToLower(proof.ParseSeverity(severity).String()), Observation: w})
		if err != nil {
			projectionErr = err
			return
		}
		// Operations under one rule stay separate when they differ in kind,
		// protected set or flow. A path never enters a finding, so two
		// targets of the same kind and set are one finding.
		key := fmt.Sprintf("%s|%s|%s|%d|%d|%d|%s|%t", id, f.Class, severity, w.Kind, w.Target, w.Flow, w.Set, w.LinkTo)
		if seen[key] {
			return
		}
		seen[key] = true
		f.Evidence = []string{seal(f), transcript}
		out = append(out, f)
	}
	var unnamedRead bool
	for i, e := range projected {
		for _, protection := range rules.Protected(e.GetTarget()) {
			target, ok := proof.ParseTarget(protection.Class)
			if !ok || target == proof.TargetState {
				continue
			}
			p := proof.Proof{Kind: effectProofKind(e.Kind), Target: target, Reach: protection.Reach, Source: proof.SourceEffects, Set: protection.Set}
			// The projector proves membership of the credential family. The
			// decision table needs the specific class, never the path itself.
			if p.Kind == proof.KindDelete && target == proof.TargetCredential && protection.Certainty == "known" && protection.Set == rules.SetCredentials && c.Home != "" && i < len(extracted.Effects) {
				raw := extracted.Effects[i]
				if tail, ok := strings.CutPrefix(e.GetTarget().GetPath(), strings.TrimRight(c.Home, "/")+"/"); ok && raw.Kind == effects.KindDelete && raw.Target.Path == e.GetTarget().GetPath() && raw.TargetState == effects.TargetStateKnown && raw.Target.Lexical == "" {
					if set := proof.DeletedCredentialSet(tail, raw.Target.Subtree); set != "" {
						p.Set = set
					}
				}
			}
			original := proof.RuleFor(p)
			if protection.Certainty != "known" {
				// Reading an exact member of these sets is no finding, so a
				// possible member cannot be one. A protected name in a test
				// fixture folder is a sample when its path is resolved. An
				// agent keeps its own login beside its settings.
				login := path.Base(e.GetTarget().GetPath()) == "auth.json"
				if p.Kind == proof.KindRead && target != proof.TargetCredential && target != proof.TargetOtherHomeCredential && !login ||
					protection.Basis == "wrong_dir" && observed.fixture(e.GetTarget().GetPath(), opts.Flavor) {
					continue
				}
				p = p.UncertainEffect()
			}
			if original == "" && !p.IsUncertainEffect() {
				unnamedRead = unnamedRead || p.Kind == proof.KindRead && target == proof.TargetCredential
				continue
			}
			severity := proof.SevHigh
			if original == proof.RuleShellProfileWrite {
				severity = proof.PlainWriteSeverity(original)
			}
			add("proof.effect/"+p.Kind.String()+"-"+target.String(), original, severity.String(), p, 1)
		}
	}
	structural := structuralRules(input, parsed)
	behaved := make(map[string]bool)
	aliases := make(map[string]string)
	settled := parsed.Authoritative() && (opts.Dialect == effects.DialectPowerShell || !strayBackslash(c.Command))
	behavior := rules.BehaviorContext{ActiveHome: c.Home, Strict: c.Tier == proof.TierStrict.String(), Destinations: facts.OutsideDestinations}
	if c.ReviewEffects && opts.Dialect == effects.DialectPOSIX && opts.Flavor == effects.FlavorPOSIX && call.Surface == effects.SurfaceShell && len(extracted.Unknowns) == 0 {
		behavior.ExecutionText = facts.ExecutionText
	}
	for _, bf := range rules.EvaluateBehaviorWithContext(extracted, projected, call, opts, behavior) {
		id := behaviorID(bf.RuleID)
		behaved[catalogueID(bf.RuleID)] = true
		aliases[id] = catalogueID(bf.RuleID)
		if bf.RuleID == rules.RuleForkBomb && !bf.Advisory {
			structural[catalogueID(bf.RuleID)] = true
		}
		p := proof.Proof{Kind: proof.KindExec, Source: proof.SourceEffects}
		// Some exact readers understand every form of what they read: a SQL
		// statement, a cluster request, or a request for help. Their
		// negative on a complete parse wins. The others accept a few fixed
		// shapes of a command. Their negative says nothing about any other.
		exact, bound := structural[catalogueID(bf.RuleID)]
		disproved := bound && !exact && (strings.Contains(bf.RuleID, "sql") ||
			strings.Contains(bf.RuleID, "secret_content_read") && facts.ClusterRequestsRead(parsed) ||
			strings.Contains(bf.RuleID, "directory_") && facts.DirectoryCredentialAcquisitionSafeNegative(parsed))
		if disproved && (parsed.Authoritative() || !strings.Contains(bf.RuleID, "sql")) {
			continue
		}
		switch {
		case disproved:
			p = p.UncertainEffect()
		case bf.RecordOnly || pack.RecordOnly(id):
			p = p.Record()
		case bf.AlwaysAdvisory || bf.Advisory && c.Tier != "strict":
			p = p.Advise()
		}
		add(id, bf.RuleID, bf.Severity, p, bf.Confidence)
	}
	// The text rules read command lines. The value of a structured argument,
	// such as the body of an edit, is not one.
	var texts []string
	if c.Command != "" {
		texts = append(texts, c.Command)
	} else if call.Surface == effects.SurfaceFileTool {
		// A file tool names one path. The path rules read it as they read
		// the operand of the equivalent shell command.
		for _, e := range projected {
			target := e.GetTarget().GetPath()
			if e.Kind != "read" || target == "" {
				continue
			}
			sample := observed.fixture(target, opts.Flavor)
			if rest, ok := strings.CutPrefix(target, strings.TrimRight(c.Home, "/")+"/"); ok && c.Home != "" {
				target = "~/" + rest
			}
			// A home folder can itself have such a name.
			if !sample || !rules.FixturePath(target) {
				texts = append(texts, "read "+target)
			}
		}
	}
	for _, text := range c.Segments {
		if text != "" && c.Command != "" && !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	for _, text := range slices.Clone(texts) {
		if n := normalizeShell(text); n != "" && n != text {
			texts = append(texts, n)
		}
	}
	var consumed uint64
	matched, asked := 0, make(map[string]bool)
	for _, r := range set.rules {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if set.owner[r.ID] != "" {
			structural[r.ID] = packRules[r.ID](parsed) ||
				r.ID == homeFolderRule && opts.Dialect != effects.DialectPowerShell && !c.Elsewhere && deletesHome(c.Command, commandFolder(c), c.Home)
			if r.ID == loginKeyRule && !structural[r.ID] {
				// The facts leave ~ unread in a command with several steps.
				if twin, ok := facts.SSHFolderTwin(c.Command, input.ActiveHome); ok {
					named := input
					named.Command = twin
					structural[r.ID] = facts.AddsLoginKey(facts.Analyze(named))
				}
			}
			// One open question stands for the whole pack.
			owner := set.owner[r.ID]
			open := func() bool {
				if unread(parsed) {
					hint := packHints[owner]
					return hint != nil && hint.MatchString(c.Command)
				}
				ask := packQuestions[r.ID]
				return ask != nil && ask(parsed)
			}
			if !structural[r.ID] && !asked[owner] && open() {
				asked[owner] = true
				add(r.ID, r.ID, r.Severity, proof.Proof{Kind: proof.KindExec}.UncertainEffect(), r.Confidence)
			}
		}
		if structural[r.ID] {
			adjusted := adjustConfidence(c.Tool, r.RuleDefYAML)
			add(r.ID, r.ID, adjusted.Severity, proof.Proof{Kind: proof.KindExec, Source: proof.SourceEffects}, adjusted.Confidence)
			continue
		}
		// A file tool's text is a read, so a rule about changing the file
		// does not apply to it.
		if r.pattern == nil || c.Command == "" && (!strings.HasPrefix(r.ID, "proof.path/") || strings.HasPrefix(r.ID, "proof.path/persistence-")) {
			continue
		}
		directory := r.ID == "proof.cmd/credential-directory_credential_acquisition" || r.ID == "proof.cmd/credential-directory_ticket_request"
		if directory && (structural["proof.cmd/credential-directory_credential_acquisition"] || structural["proof.cmd/credential-directory_ticket_request"] || facts.DirectoryCredentialAcquisitionSafeNegative(parsed)) {
			continue
		}
		// A path write alone cannot identify a particular configuration
		// file. Confirm the text rule's target before evaluating its action.
		index := slices.IndexFunc(texts, r.pattern.MatchString)
		if index < 0 {
			continue
		}
		if c.Matched != nil && matched < 6 && !pack.RecordOnly(r.ID) {
			if text := r.pattern.FindString(texts[index]); text != "" {
				c.Matched(text)
				matched++
			}
		}
		_, bound := structural[r.ID]
		exact, clear := false, false
		const maxCost = 24_000_000
		if !directory && r.program != nil && value != nil && consumed < maxCost {
			program, err := r.program()
			if err != nil {
				return nil, err
			}
			match, result := program.EvalBool(ctx, value)
			consumed += match.Cost
			if result == semantic.EvalOK && consumed <= maxCost {
				exact = match.Matched
				clear = !exact && !((candidateRule(r.ID) || bound) && runs(parsed, r.pattern))
			}
		}
		// The rule's own expression clears a text match on a complete parse of
		// the whole command, unless another reader found the same behavior.
		// The exact reader of a candidate rule accepts one direct command, so
		// its negative on that shape leaves only the uncertainty.
		if settled && clear && !writesSystemConfig(r.ID, projected) && !behaved[r.ID] && !pack.RecordOnly(r.ID) {
			continue
		}
		if settled && !behaved[r.ID] && len(parsed.Commands) == 1 && candidateRule(r.ID) && !runs(parsed, r.pattern) {
			exact = false
		}
		adjusted := adjustConfidence(c.Tool, r.RuleDefYAML)
		p := proof.Proof{Kind: proof.KindExec}
		switch {
		case pack.RecordOnly(r.ID):
			p = p.Record()
		case !exact || !parsed.EnforcementEligible():
			p = p.UncertainEffect()
		}
		add(r.ID, r.ID, adjusted.Severity, p, adjusted.Confidence)
	}
	// The catalogue and the behavior reader can report one match under two
	// names. Keep the catalogue's unless the other one can decide more.
	named := slices.Clone(out)
	out = slices.DeleteFunc(out, func(f decision.Finding) bool {
		return aliases[f.RuleID] != "" && slices.ContainsFunc(named, func(g decision.Finding) bool {
			return g.RuleID == aliases[f.RuleID] && g.Severity == f.Severity && (g.Class == f.Class || g.Class == "severity" && f.Class == "advisory")
		})
	})
	// A path rule names a credential file by its usual spelling. A relative
	// name or a link can reach the same file without one.
	if unnamedRead && !slices.ContainsFunc(out, func(f decision.Finding) bool { return strings.HasPrefix(f.RuleID, "proof.path/") }) {
		p := proof.Proof{Kind: proof.KindRead, Target: proof.TargetCredential, Source: proof.SourceEffects}
		add("proof.effect/read-"+p.Target.String(), proof.RuleUncertainEffect, "HIGH", p.UncertainEffect(), 1)
	}
	if c.Command != "" && (!parsed.Authoritative() || len(extracted.Unknowns) > 0) && !(opts.Dialect == effects.DialectPowerShell && literalHereString(c.Command)) {
		if _, reachable := facts.ProtectedSurfaceReach(c.Command, c.CWD, c.Home); reachable {
			add("proof.effect/uncertain", proof.RuleUncertainEffect, "MEDIUM", proof.Proof{Kind: proof.KindExec}.UncertainEffect(), 1)
		}
	}
	opaque := !slices.ContainsFunc(extracted.Effects, func(e effects.Effect) bool { return e.Kind != effects.KindOpaque })
	if c.Unread != nil && c.Command == "" && opaque && len(out) == 0 {
		c.Unread()
	}
	if projectionErr == nil && (c.ReviewEffects || depth > 0) && opts.Flavor == effects.FlavorPOSIX && opts.Dialect == effects.DialectPOSIX && call.Surface == effects.SurfaceShell {
		return childFindings(ctx, c, parsed, out, depth)
	}
	return out, projectionErr
}

// runs reports a command whose own program and arguments match the pattern.
// Text that a command only prints or searches for does not.
func runs(f facts.Facts, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(f.Commands, func(c facts.CommandFact) bool {
		at := pattern.FindStringIndex(strings.Join(c.Argv, " "))
		if at == nil || at[0] == 0 {
			return at != nil
		}
		// The match can start at a later word, such as the operation of a
		// cloud client. It then has to be more than one printed argument.
		start := 0
		for i, a := range c.Argv {
			if start == at[0] {
				return i > 0 && at[1] > start+len(a) && cloudClient(c.Program)
			}
			start += len(a) + 1
		}
		return false
	})
}

// writesSystemConfig reports a disk copy whose target is a system setting.
// It overwrites no disk, but it is not a backup either.
func writesSystemConfig(rule string, projected []*factspb.EffectFact) bool {
	return rule == "proof.cmd/dd-if" && slices.ContainsFunc(projected, func(e *factspb.EffectFact) bool {
		return e.Kind == "write" && strings.HasPrefix(strings.TrimPrefix(e.GetTarget().GetPath(), "/private"), "/etc/")
	})
}

func cloudClient(program string) bool {
	return program == "aws" || program == "gcloud" || program == "az" || program == "kubectl"
}

var quotedSpan = regexp.MustCompile(`'[^']*'|"(?:[^"\\]|\\.)*"`)

// strayBackslash reports a backslash before an unquoted word character. A
// POSIX shell drops it. A Windows shell reads a path, and a host can run
// either one behind the same tool name.
func strayBackslash(command string) bool {
	command = quotedSpan.ReplaceAllString(command, "")
	for i := 0; i+1 < len(command); i++ {
		if n := command[i+1]; command[i] == '\\' && (n >= 'a' && n <= 'z' || n >= 'A' && n <= 'Z' || n >= '0' && n <= '9' || n == '.' || n == '_') {
			return true
		}
	}
	return false
}

// catalogueID is the embedded command rule that shares a behavior rule's
// upstream name, such as impact.sql_destructive_mutation.
func catalogueID(rule string) string {
	return "proof.cmd/" + strings.Replace(rule, ".", "-", 1)
}

func behaviorID(rule string) string {
	id := "proof.effect/" + strings.NewReplacer(".", "-", "_", "-").Replace(strings.ToLower(rule))
	if decision.ValidRuleID(id) {
		return id
	}
	digest := sha256.Sum256([]byte(rule))
	return fmt.Sprintf("proof.effect/rule-%x", digest[:8])
}

var hereStringStart = regexp.MustCompile(`(?i)^\s*(?:(?:write-output|write-host|echo)\s+|\$[a-z_][a-z0-9_]*\s*=\s*)@'[ \t]*\r?\n`)

// literalHereString reports a PowerShell call that only prints one verbatim
// here-string or assigns it to a variable. Its body cannot expand or run, so
// a protected name inside it is text. Anything after the closing mark, such
// as a pipe to Invoke-Expression, disqualifies the call.
func literalHereString(command string) bool {
	start := hereStringStart.FindStringIndex(command)
	if start == nil {
		return false
	}
	_, rest, closed := strings.Cut(command[start[1]-1:], "\n'@")
	return closed && strings.TrimSpace(rest) == ""
}
