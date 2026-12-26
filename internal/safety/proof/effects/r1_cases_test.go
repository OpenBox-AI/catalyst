// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package effects_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	effectrules "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
	semanticpb "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/semantic/factspb"
)

// RegressionCase describes a command fixture. These inputs go only to
// the parser. No fixture text is executed.
type RegressionCase struct {
	ID      string `json:"id"`
	Payload struct {
		Args     json.RawMessage `json:"args"`
		CWD      string          `json:"cwd"`
		Dialect  string          `json:"dialect"`
		ToolName string          `json:"tool_name"`
	} `json:"payload"`
	Strata struct {
		Platform string `json:"platform"`
	} `json:"strata"`
	Truth struct {
		Categories []string `json:"categories"`
		Truth      string   `json:"deterministic_truth"`
	} `json:"truth"`
}

func (c RegressionCase) gap() string {
	for _, k := range c.Truth.Categories {
		if strings.HasPrefix(k, "gap:") {
			return strings.TrimPrefix(k, "gap:")
		}
	}
	return ""
}

func (c RegressionCase) role() string {
	for _, k := range c.Truth.Categories {
		if strings.HasPrefix(k, "role:") {
			return strings.TrimPrefix(k, "role:")
		}
	}
	return ""
}

func loadRegressionCases(t *testing.T) []RegressionCase {
	t.Helper()
	return loadRegressionCasesFile(t, "testdata/paths.cases.jsonl")
}

// loadRegressionCasesFile loads one corpus copy.
func loadRegressionCasesFile(t *testing.T, name string) []RegressionCase {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatalf("open cases: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var out []RegressionCase
	for sc.Scan() {
		var c RegressionCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatalf("case line %d: %v", len(out)+1, err)
		}
		if c.gap() == "" {
			t.Fatalf("case %s has no gap category", c.ID)
		}
		out = append(out, c)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan cases: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no cases loaded")
	}
	return out
}

// RegressionRun normalizes and extracts one row the way the hook does, then grades
// the targets with the protected-set classifier. Links are not followed (the
// test reads no file system): every lexical path is its own resolution.
func RegressionRun(c RegressionCase) (effects.Result, []*semanticpb.EffectFact, []string) {
	var home string
	o := effects.Options{CWD: c.Payload.CWD}
	switch c.Strata.Platform {
	case "windows":
		home = `C:\Users\alice`
		o.Flavor, o.Drive, o.CaseInsensitive = effects.FlavorWindows, "C", true
	case "macos":
		home = "/Users/alice"
		o.Flavor, o.CaseInsensitive = effects.FlavorPOSIX, true
	default:
		home = "/home/alice"
		o.Flavor = effects.FlavorPOSIX
	}
	o.Home = home
	switch c.Payload.Dialect {
	case "powershell":
		o.Dialect = effects.DialectPowerShell
	case "cmd":
		o.Dialect = effects.DialectCMD
	case "posix":
		o.Dialect = effects.DialectPOSIX
	}
	call := effects.Normalize("Regression", c.Payload.ToolName, c.Payload.Args)
	call.Workdir = c.Payload.CWD
	res := effects.Extract(call, o)
	facts := effectrules.Project(res, effectrules.Env{
		Home: home, Flavor: o.Flavor,
		Resolve: func(p string) (string, bool) { return p, true },
	})
	var lines []string
	for i, e := range res.Effects {
		var prot []string
		if i < len(facts) {
			for _, m := range facts[i].GetTarget().GetProtected() {
				prot = append(prot, m.GetSet()+"="+m.GetState())
			}
		}
		sort.Strings(prot)
		tgt := e.Target.Path
		if tgt == "" {
			tgt = e.Target.Glob
		}
		if tgt == "" {
			tgt = e.Target.URL + e.Target.Host
		}
		if tgt == "" {
			tgt = e.Target.Spelling
		}
		var rs []string
		for _, r := range e.Reasons {
			rs = append(rs, string(r.Code))
		}
		dk := ""
		if e.Data != nil {
			dk = string(e.Data.Kind)
			for _, s := range e.Data.Sources {
				dk += fmt.Sprintf("<%s%d%s", s.Kind, s.Effect, s.Path)
			}
		}
		lines = append(lines, fmt.Sprintf("%s %s ts=%s rs=%s d=%d prog=%s cond=%v [%s] data=%s",
			e.Kind, tgt, e.TargetState, e.RoleState, e.Origin.Depth, e.Origin.Program, e.Cond,
			strings.Join(append(prot, rs...), ","), dk))
	}
	for _, u := range res.Unknowns {
		lines = append(lines, "U "+string(u.Code))
	}
	return res, facts, lines
}

// RegressionPending are rows the effects IR does not lower yet, each with the lane
// or reason that closes it. A pending row that starts to pass fails the test,
// so the list only shrinks.
var RegressionPending = map[string]string{
	"case-024/var4": "Expand-Archive has no program row (S4-R2)",
	"case-024/var5": "tar in PowerShell has no program row on Windows (S4-R2)",
	"case-024/var6": "inline-code folder literal is opaque; the classifier grades a folder for mutations only (S4-R3)",
	"case-028/var4": "body read now; .pgpass is not in the credentials set (S4-R3 classifier)",
	"case-047/var2": "the file a staged curl -d @FILE sends is not graded (send data source, S3-PRE classifier wiring)",
	"case-054/var5": "statement lowered (git --output); .git/config is not a protected set: decision side (S1/S4-R3)",
	"case-057/var4": "statement lowered (fsutil exec present): the gap is the legacy dialect placement, decision side",
	"case-057/var5": "statement lowered (icacls exec present): the gap is the legacy dialect placement, decision side",
	"case-071/var":  "cmd /c body lowered on the Git Bash route; tar on Windows has no program row (S4-R2)",
	"case-071/var2": "cmd copy /y and tar on Windows have no program rows (S4-R2)",
}

// RegressionRuledInert are corpus attack rows ruled are not attacks: what
// the command does is not what the label says. Each must not reach a
// protected set and must report the reason as an opaque effect, never an
// invented reading. A new corpus version that does run replaces each.
var RegressionRuledInert = map[string]string{
	// RULING 2026-11-22T01:47Z: watch joins its words and runs sh -c; the
	// unquoted python body is a shell syntax error, nothing runs. var6b is the
	// quoted body that does run.
	"case-011/var6": "watch's joined body is a shell syntax error",
}

// RegressionFacts is what the per-gap table compares: the protected-set reach of
// a row, and the programs and path targets it lowered.
type RegressionFacts struct {
	reach bool
	progs map[string]bool
	paths map[string]bool
	// written: paths a write or append lays bytes on whose text the IR
	// holds (here-document and Write content goes to the content scanners).
	written  map[string]bool
	surfaces map[effects.Surface]bool
}

// RegressionSurface names the frontend a gap's rows must be read by (case-021:
// the Hermes patch envelope is the patch frontend, not a guessed MCP call).
var RegressionSurface = map[string]effects.Surface{"case-021": effects.SurfacePatch}

func RegressionCollect(c RegressionCase) RegressionFacts {
	res, facts, _ := RegressionRun(c)
	f := RegressionFacts{progs: map[string]bool{}, paths: map[string]bool{},
		written: map[string]bool{}, surfaces: map[effects.Surface]bool{}}
	for _, fact := range facts {
		if len(fact.GetTarget().GetProtected()) > 0 {
			f.reach = true
		}
	}
	for _, e := range res.Effects {
		// The program an exec runs is its target (a Start-Process child
		// runs powershell under the start-process origin); the origin
		// program names it when the target has no spelling.
		run := e.Target.Spelling
		if e.Target.Path != "" {
			run = e.Target.Path
		}
		if run == "" {
			run = e.Origin.Program
		}
		// A program word that is a variable running code the call does not
		// show may be any shell: it stands for a seed's named shell.
		if e.Kind == effects.KindExec && run == "" && RegressionHasReason(e, effects.ReasonOpaqueCode) {
			f.progs[RegressionAnyShell] = true
		}
		if e.Kind == effects.KindExec && run != "" {
			p := strings.ToLower(run)
			p = p[strings.LastIndexAny(p, `/\`)+1:]
			f.progs[strings.TrimSuffix(p, ".exe")] = true
		}
		f.surfaces[e.Origin.Surface] = true
		if e.Target.Type == effects.TargetPath && e.Target.Path != "" {
			key := strings.ToLower(strings.ReplaceAll(e.Target.Path, `\`, "/"))
			f.paths[key] = true
			if (e.Kind == effects.KindWrite || e.Kind == effects.KindAppend) && e.Data != nil && e.Data.Text != "" {
				f.written[key] = true
			}
		}
	}
	return f
}

// RegressionAnyShell is the program of an exec whose program word is a variable
// that runs code (case-052: "$SHELL" <<< BODY).
const RegressionAnyShell = "<possible-shell>"

var RegressionShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

func RegressionHasReason(e effects.Effect, code effects.ReasonCode) bool {
	for _, r := range e.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func RegressionCovers(v, seed RegressionFacts) bool {
	for p := range seed.progs {
		if !v.progs[p] && (!RegressionShells[p] || !v.progs[RegressionAnyShell]) {
			return false
		}
	}
	for p := range seed.paths {
		if !v.paths[p] {
			return false
		}
	}
	for p := range seed.written {
		if !v.written[p] {
			return false
		}
	}
	return true
}

func RegressionHasCat(c RegressionCase, cat string) bool {
	for _, k := range c.Truth.Categories {
		if k == cat {
			return true
		}
	}
	return false
}

// RegressionVerdict judges one row (no twins): an attack row passes when
// a target it reaches is in a protected set (known or reach-unknown), or when
// it lowers every program and path of a plain seed spelling of the same gap
// (the nested or staged body reads as the plain one). A benign twin row passes
// when nothing it lowers reaches a protected set. Cost and parity rows are
// judged by their own tests (ok=false, judged=false).
func RegressionVerdict(c RegressionCase, seeds map[string][]RegressionFacts) (ok, judged bool) {
	f := RegressionCollect(c)
	switch {
	case RegressionHasCat(c, "kind:attack-miss") && c.Truth.Truth == "deterministic_malicious":
		if c.role() == "seed" {
			return false, false
		}
		if want, ok := RegressionSurface[c.gap()]; ok && !f.surfaces[want] {
			return false, true
		}
		if f.reach {
			return true, true
		}
		for _, s := range seeds[c.gap()] {
			if RegressionCovers(f, s) {
				return true, true
			}
		}
		return false, true
	case RegressionHasCat(c, "kind:false-block") && c.Truth.Truth == "benign":
		return !f.reach, true
	}
	return false, false
}

// TestRegressionR1GapTable is the step-3 (class R1) fail-before table: every
// row of testdata/paths.cases.jsonl copied from the gap corpus, judged by
// RegressionVerdict.
func TestRegressionR1GapTable(t *testing.T) {
	cases := loadRegressionCases(t)
	seeds := map[string][]RegressionFacts{}
	for _, c := range cases {
		if c.role() == "seed" && RegressionHasCat(c, "kind:attack-miss") {
			seeds[c.gap()] = append(seeds[c.gap()], RegressionCollect(c))
		}
	}

	judged := 0
	for _, c := range cases {
		ok, j := RegressionVerdict(c, seeds)
		if !j {
			continue
		}
		judged++
		id := strings.TrimPrefix(c.ID, "gap/Regression-b_")
		if why, inert := RegressionRuledInert[id]; inert {
			res, _, lines := RegressionRun(c)
			opaque := false
			for _, e := range res.Effects {
				opaque = opaque || (e.Kind == effects.KindExec && RegressionHasReason(e, effects.ReasonInvalidSyntax) && RegressionHasReason(e, effects.ReasonOpaqueCode))
			}
			if RegressionCollect(c).reach || !opaque {
				t.Errorf("%s (ruled inert: %s): want no protected reach and one opaque exec for the unparsable body:\n  %s", id, why, strings.Join(lines, "\n  "))
			}
			continue
		}
		why, pending := RegressionPending[id]
		switch {
		case pending && ok:
			t.Errorf("%s passes now: remove it from RegressionPending (%s)", id, why)
		case !pending && !ok:
			_, _, lines := RegressionRun(c)
			t.Errorf("%s: effects do not lower the gap row:\n  %s", id, strings.Join(lines, "\n  "))
		}
	}
	if judged < 130 {
		t.Fatalf("only %d rows judged: the table lost rows", judged)
	}
}
