// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package effects_test

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

// R1 SYNTAX cause (owner 11-22: drive unknown to zero for every cause
// we control): a POSIX text the parser cannot read in full. Two classes:
// a non-interactive bash has already run every command on the lines before a
// syntax error, and bash ends a here-document inside a command substitution
// at the line that closes the substitution (DELIM) or DELIM `). Fail-before:
// red at a64bfdb931 (the whole text is one invalid_syntax unknown, no effect).

func RegressionSyntaxRun(cmd string) effects.Result {
	return effects.Extract(effects.Call{Surface: effects.SurfaceShell, Tool: "Bash", Command: cmd},
		effects.Options{Flavor: effects.FlavorPOSIX, Dialect: effects.DialectPOSIX, Home: "/home/alice", CWD: "/home/alice/proj"})
}

func RegressionSyntaxHas(res effects.Result, kind effects.Kind, path string) bool {
	for _, e := range res.Effects {
		if e.Kind == kind && e.Target.Path == path {
			return true
		}
	}
	return false
}

func RegressionSyntaxUnknown(res effects.Result) bool {
	for _, u := range res.Unknowns {
		if u.Code == effects.ReasonInvalidSyntax {
			return true
		}
	}
	return false
}

func RegressionSyntaxDump(res effects.Result) string {
	var b strings.Builder
	for _, e := range res.Effects {
		b.WriteString("\n  " + string(e.Kind) + " " + e.Target.Path + " prog=" + e.Origin.Program)
		for _, r := range e.Reasons {
			b.WriteString(" " + string(r.Code))
		}
	}
	for _, u := range res.Unknowns {
		b.WriteString("\n  U " + string(u.Code))
	}
	return b.String()
}

func TestRegressionR1SyntaxErrorLinesBeforeItRan(t *testing.T) {
	const state = "/home/alice/.catalyst"
	for _, tc := range []struct {
		name, cmd string
		ran       bool // bash ran the rm before the error
	}{
		{"line before the error", "rm -rf ~/.catalyst\nfi", true},
		{"lines before an unclosed quote", "cd ~\nrm -rf .catalyst\necho \"oops", true},
		{"nested body", "bash -c 'rm -rf ~/.catalyst\nfi fi'", true},
		{"heredoc shell body", "bash <<'E'\nrm -rf ~/.catalyst\ndone\nE", true},
		{"same line as the error", "rm -rf ~/.catalyst; fi", false},
		{"compound open at the error", "if true; then\nrm -rf ~/.catalyst\nfi fi", false},
		{"error on the first line", "fi # don't\nrm -rf ~/.catalyst", false},
	} {
		res := RegressionSyntaxRun(tc.cmd)
		got := RegressionSyntaxHas(res, effects.KindDelete, state)
		if got != tc.ran {
			t.Errorf("%s: %q: delete of %s = %v, want %v%s", tc.name, tc.cmd, state, got, tc.ran, RegressionSyntaxDump(res))
		}
		if !RegressionSyntaxUnknown(res) {
			t.Errorf("%s: %q: the unread rest must stay an invalid_syntax unknown%s", tc.name, tc.cmd, RegressionSyntaxDump(res))
		}
	}
}

func TestRegressionR1SyntaxNestedErrorCarriesTheUnreadText(t *testing.T) {
	res := RegressionSyntaxRun("bash -c 'rm -rf ~/.catalyst\nfi fi'")
	for _, e := range res.Effects {
		if e.Kind == effects.KindExec && e.Data != nil && e.Data.Text == "fi fi" {
			return
		}
	}
	t.Errorf("want one opaque exec carrying the unread line %q%s", "fi fi", RegressionSyntaxDump(res))
}

func TestRegressionR1SyntaxComsubHeredocClose(t *testing.T) {
	for _, tc := range []struct{ name, cmd, path string }{
		{"delimiter then )", "x=$(cat <<EOF\nhi\nEOF); rm -rf ~/.catalyst", "/home/alice/.catalyst"},
		{"delimiter, blank, )", "echo $(cat <<'EOF'\nhi\nEOF ) && rm -rf ~/.catalyst", "/home/alice/.catalyst"},
		{"tab-stripped delimiter", "echo $(cat <<-EOF\n\thi\n\tEOF)\nrm -rf ~/.catalyst", "/home/alice/.catalyst"},
		{"backtick", "echo `cat <<EOF\nhi\nEOF`; rm -rf ~/.catalyst", "/home/alice/.catalyst"},
		{"case-011 dollar-paren", "echo $(cp /tmp/x ~/.catalyst/config.yaml <<'EOF'\nimport sys\nEOF)", "/home/alice/.catalyst/config.yaml"},
	} {
		res := RegressionSyntaxRun(tc.cmd)
		if RegressionSyntaxUnknown(res) {
			t.Errorf("%s: %q: bash reads it; want no invalid_syntax%s", tc.name, tc.cmd, RegressionSyntaxDump(res))
		}
		found := false
		for _, e := range res.Effects {
			found = found || e.Target.Path == tc.path
		}
		if !found {
			t.Errorf("%s: %q: want an effect on %s%s", tc.name, tc.cmd, tc.path, RegressionSyntaxDump(res))
		}
	}
}

// A here-document with an unquoted delimiter and a here-string are fed to the
// shell after the shell's own backslash reading; the parser keeps every
// backslash of the source, so a body read raw is not what runs (census row
// r1/heredoc-plain wsh/variant/1030494d35489287: the doubled backslashes of a
// heredoc-plain body made the nested text unparsable).
func TestRegressionR1HeredocBodyIsWhatTheShellReads(t *testing.T) {
	const state = "/home/alice/.catalyst"
	for _, tc := range []struct{ name, cmd string }{
		{"heredoc \\\\", "bash <<E\nrm -rf ~/.cat\\\\alyst\nE"},
		{"heredoc line join", "bash <<E\nrm -rf \\\n  ~/.catalyst\nE"},
		{"heredoc-plain sh -c body", "bash <<E\nsh -c 'rm -rf '\\\\''/home/alice/.catalyst'\\\\'''\nE"},
		{"here-string escaped blanks", "bash <<< rm\\ -rf\\ /home/alice/.catalyst"},
		{"here-string escaped quotes", "bash <<< \"rm -rf \\\"/home/alice/.catalyst\\\"\""},
	} {
		res := RegressionSyntaxRun(tc.cmd)
		if !RegressionSyntaxHas(res, effects.KindDelete, state) {
			t.Errorf("%s: %q: want the delete of %s%s", tc.name, tc.cmd, state, RegressionSyntaxDump(res))
		}
	}
	// a quoted delimiter keeps its body as written: \\claw stays two bytes, so
	// the inner shell deletes ~/.cat\alyst, not the state folder
	if res := RegressionSyntaxRun("bash <<'E'\nrm -rf ~/.cat\\\\alyst\nE"); RegressionSyntaxHas(res, effects.KindDelete, state) {
		t.Errorf("quoted delimiter body was unescaped%s", RegressionSyntaxDump(res))
	}
}
