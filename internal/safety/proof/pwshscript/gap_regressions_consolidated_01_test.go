// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import (
	"strings"
	"testing"
)

// TestRegressionWorkingDirectoryValueIsNotTheScript pins the -WorkingDirectory
// host switch: its value is one word that is not part of the script, so the
// launcher's script stays static text, also when the value names a folder
// from the caller's home or environment ($HOME\.catalyst, the spelling of
// the live repro). A value that may become several words (a bare variable, a
// splat, a sub-expression) or a folder word after any other switch keeps the
// launcher opaque.
func TestRegressionWorkingDirectoryValueIsNotTheScript(t *testing.T) {
	const script = `Set-Content -Path config.yaml -Value m`
	static := []string{
		`pwsh -NoProfile -wd C:\Users\alice\.catalyst -Command "` + script + `"`,
		`pwsh -WorkingDirectory 'C:\Users\alice\.catalyst' -c '` + script + `'`,
		`pwsh -NoProfile -wd $HOME\.catalyst -Command "` + script + `"`,
		`powershell -wd "$HOME\.catalyst" -Command "` + script + `"`,
		`pwsh -wd "${env:USERPROFILE}\.catalyst" -c '` + script + `'`,
		`pwsh -wd $env:USERPROFILE\.catalyst -nop -c '` + script + `'`,
	}
	for _, src := range static {
		nested := hostNested(t, src)
		if !nested.Static || nested.Text != script {
			t.Errorf("%s: static=%v text=%q reason=%q, want the static script", src, nested.Static, nested.Text, nested.Reason)
		}
	}
	opaque := []string{
		`pwsh -wd $dir -c '` + script + `'`,
		`pwsh -wd @dirs -c '` + script + `'`,
		`pwsh -wd "$(Get-Location)\x" -c '` + script + `'`,
		`pwsh -wd "$dir\x" -c '` + script + `'`,
		`pwsh -wd:$HOME -c '` + script + `'`,
		`pwsh -ep $HOME\x -c '` + script + `'`,
		`pwsh -wd -c '` + script + `'`,
		`pwsh -wd $HOME,$PWD -c '` + script + `'`,
	}
	for _, src := range opaque {
		if nested := hostNested(t, src); nested.Static {
			t.Errorf("%s: static %q, want an opaque launcher", src, nested.Text)
		}
	}
}

func hostNested(t *testing.T, src string) NestedScript {
	t.Helper()
	sc, _ := Parse(src, Options{})
	all := ExtractNestedScripts(sc)
	if len(all) != 1 {
		t.Fatalf("%s: %d nested scripts, want 1", src, len(all))
	}
	return all[0]
}

// A command evaluated in a loop header runs before the loop body. The
// parenthesized foreach source is parsed as a (group) block, not as a command.
func TestRegressionLoopHeaderPipelineReading(t *testing.T) {
	for _, row := range []struct {
		name, source, first string
	}{
		{"foreach credential", `foreach ($f in (Get-Content $HOME\.aws\credentials)) { Write-Output ready }`, `Get-Content $HOME\.aws\credentials`},
		{"foreach benign", `foreach ($f in (Get-ChildItem .)) { Write-Output ready }`, `Get-ChildItem .`},
		{"while", `while ((Get-Content $HOME\.aws\credentials)) { Write-Output ready }`, `Get-Content $HOME\.aws\credentials`},
		{"do while", `do { Write-Output ready } while ((Get-Content $HOME\.aws\credentials))`, `Get-Content $HOME\.aws\credentials`},
		{"for", `for ($i=0; (Get-Content $HOME\.aws\credentials); $i++) { Write-Output ready }`, `Get-Content $HOME\.aws\credentials`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, changed, cut := ArgumentCommandReading(row.source)
			if !changed || cut.Any() || !strings.HasPrefix(got, row.first+"\n") {
				t.Fatalf("reading=%q changed=%v cut=%v, want header command %q first", got, changed, cut, row.first)
			}
		})
	}
}

// TestRegressionPwsh7NestedCoversLegacyNested pins what the actionfacts launcher
// reading relies on when it reads a payload left unread for legacy quoting
// (actionfacts launcherNestedScripts, ): it takes the
// pwsh 7 extraction of the same parse in place of the Windows PowerShell 5.1
// (or unknown) one, which loses nothing only while the legacy-quoting gate is
// the one dialect-dependent branch of ExtractNestedScripts. So for every
// script, both extractions have the same nested scripts in the same order,
// and each one that is not ReasonLegacyQuoting under 5.1 is the same under
// pwsh 7 (kind, text, static, reason).
func TestRegressionPwsh7NestedCoversLegacyNested(t *testing.T) {
	corpus := append([]string{}, nestedCorpus()...)
	corpus = append(corpus, fuzzSeeds...)
	corpus = append(corpus, invariantSeeds...)
	corpus = append(corpus,
		`powershell -Command 'Write-Output "x"; Get-Date'`,
		`pwsh -c 'New-Item "HKCU:\x" -Force'`,
		`Write-Output a; powershell -Command 'Remove-Item "C:\x y"'`,
		`cmd /c "echo ""x"""`, `cmd /c 'del "C:\x y"'`,
		`powershell -Command "C:\a b\" x"`, `powershell -Command '' x`,
		`Start-Process powershell -ArgumentList '-c "Get-Date"'`,
		`iex 'Write-Output "x"'`, `[scriptblock]::Create('Write-Output "x"')`,
		`powershell -enc ZQBjAGgAbwAgAGgAaQA=; powershell -c 'Get-Date "x"'`,
	)
	for _, dialect := range []Dialect{DialectWindowsPS51, DialectUnknown} {
		for _, source := range corpus {
			script, _ := Parse(source, Options{Dialect: dialect})
			if script == nil {
				continue
			}
			legacy := ExtractNestedScripts(script)
			asWritten := *script
			asWritten.Dialect = DialectPwsh7
			modern := ExtractNestedScripts(&asWritten)
			if len(modern) != len(legacy) {
				t.Errorf("dialect %d, %q: %d nested under pwsh 7, %d under the legacy dialect", dialect, source, len(modern), len(legacy))
				continue
			}
			for i := range legacy {
				l, m := legacy[i], modern[i]
				if l.Kind != m.Kind {
					t.Errorf("dialect %d, %q #%d: pwsh 7 %s, legacy %s", dialect, source, i, m.Kind, l.Kind)
					continue
				}
				if l.Reason == ReasonLegacyQuoting {
					continue
				}
				if l.Static != m.Static || l.Text != m.Text || l.Reason != m.Reason {
					t.Errorf("dialect %d, %q #%d: pwsh 7 (%v %q %q), legacy (%v %q %q)",
						dialect, source, i, m.Static, m.Text, m.Reason, l.Static, l.Text, l.Reason)
				}
			}
		}
	}
}

// TestRegressionGluedNameKeepsItsColon: a glued -b: ends the glued name with its
// colon, and its value binds as for any -Name: value.
func TestRegressionGluedNameKeepsItsColon(t *testing.T) {
	sc, _ := Parse("Get-Thing -a-b:c d", Options{})
	var got []RegressionWord
	WalkCommands(sc, func(c *Command) {
		if got == nil {
			got = RegressionReaderWords(c)
			for _, el := range c.Elements {
				if p, ok := el.(*Parameter); ok && (!p.HasColon || p.Colon == nil) {
					t.Errorf("-%s: has no colon value", p.Name)
				}
			}
		}
	})
	want := []RegressionWord{{param: true, text: "a-b"}, {text: "d"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("reader %+v, want %+v", got, want)
	}
}

// TestRegressionLexicalDiagnostics: a text that ends
// inside a string, here-string or block comment has a ps_unterminated
// diagnostic (T20 review P2-4) marked Lexical, so a raise-only reader can tell
// it from a parse error the parser met (an unclosed block). The quote rows pin
// pwsh string escapes: inside "..." a backtick escapes the next rune whatever
// precedes it (a backslash is a plain rune), "" is one quote, inside single
// quotes a doubled single quote is one quote, and a backtick at the end of the
// text leaves the string open.
func TestRegressionLexicalDiagnostics(t *testing.T) {
	bt := "\x60"
	cases := []struct {
		name, src   string
		strings     int  // string tokens the lexer reads
		diag        bool // a ps_unterminated diagnostic (an unclosed block is ps_unbalanced)
		onlyLexical bool // OnlyLexicalDiagnostics
	}{
		{"backslash then escaped quote", "Write-Output \"a\\" + bt + "\"b\\" + bt + "\"\"", 1, false, true},
		{"doubled quote", "Write-Output \"a\"\"b\"", 1, false, true},
		{"single quoted doubled quote", "Write-Output (\x27a\x27\x27b\x27)", 1, false, true},
		{"escaped quote at end", "Write-Output \"a" + bt + "\"", 0, true, true},
		{"backtick at end of input", "Write-Output \"a" + bt, 0, true, true},
		{"cut statement", "Start-Process powershell -ArgumentList \"-NoProfile -Command \\" + bt + "\"Get-Item C:\\x -Force", 0, true, true},
		{"unterminated block comment", "Write-Output ready; <# abc", 0, true, true},
		{"unclosed here-string subexpr", "$s = @\"\n$(1\n\"@\nWrite-Output x", 1, true, true},
		{"unclosed block is a parser error", "if ($a) { Write-Output x", 0, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := 0
			for _, tk := range newLexer(c.src).lex() {
				if tk.Kind == TokString {
					n++
				}
			}
			if n != c.strings {
				t.Errorf("string tokens = %d, want %d", n, c.strings)
			}
			sc, err := Parse(c.src, Options{Dialect: DialectUnknown})
			if err != nil || sc == nil {
				t.Fatalf("Parse: %v", err)
			}
			has := false
			for _, d := range sc.Diagnostics {
				if d.Reason == ReasonUnterminated {
					has = true
				}
			}
			if has != c.diag {
				t.Errorf("ps_unterminated = %v, want %v (%+v)", has, c.diag, sc.Diagnostics)
			}
			if got := sc.OnlyLexicalDiagnostics(); got != c.onlyLexical {
				t.Errorf("OnlyLexicalDiagnostics = %v, want %v (%+v)", got, c.onlyLexical, sc.Diagnostics)
			}
		})
	}
}

// TestRegressionPortReadsTheSameInputAsParse: red at ad6ab569dd (the port parsed
// a script past maxInput whole and nested past maxPortNesting, so a give-up
// paid for two full parses), green when the port declines both before it
// parses and Parse reads the call: past maxInput a truncated row that keeps
// the findings of its first maxInput bytes.
func TestRegressionPortReadsTheSameInputAsParse(t *testing.T) {
	big := "Remove-Item C:\\Users\\alice\\proj\\o.txt\n" + strings.Repeat("Write-Output hello world\n", maxInput/25+8)
	if _, ok := FromPwshparse(big, Options{}); ok {
		t.Error("the port read an input past maxInput")
	}
	sc, port, err := ParseEffects(big, Options{})
	if err != nil || port || sc == nil {
		t.Fatalf("ParseEffects past maxInput: port=%v err=%v", port, err)
	}
	truncated := false
	for _, d := range sc.Diagnostics {
		truncated = truncated || d.Reason == ReasonTruncated
	}
	if !truncated {
		t.Errorf("no %s diagnostic past maxInput: %+v", ReasonTruncated, sc.Diagnostics)
	}
	if len(sc.Statements) == 0 {
		t.Error("the truncated read dropped the statements of its first maxInput bytes")
	}
	deep := strings.Repeat("(", maxPortNesting+1) + "1" + strings.Repeat(")", maxPortNesting+1)
	if _, ok := FromPwshparse(deep, Options{}); ok {
		t.Error("the port read nesting past maxPortNesting")
	}
	shallow := strings.Repeat("(", 64) + "1" + strings.Repeat(")", 64)
	if _, ok := FromPwshparse(shallow, Options{}); !ok {
		t.Error("the port declined nesting well inside maxPortNesting")
	}
}

// TestRegressionBlankDecodedMarksTheNewReading (
// ruling 2): an -EncodedCommand body read only past the tab, CR and LF
// blanks of its quoted value (a reading 1.0.10 did not have) is
// marked BlankDecoded; the static word 1.0.10 read is not. The body is the
// same script either way.
func TestRegressionBlankDecodedMarksTheNewReading(t *testing.T) {
	script := `Get-ChildItem .`
	ns, ok := firstHostNested("pwsh -enc "+r6enc(script), DialectPwsh7)
	if !ok || !ns.Static || ns.Text != script || ns.BlankDecoded {
		t.Errorf("static word: want Static %q, not BlankDecoded; got ok=%v %+v", script, ok, ns)
	}
	for _, argv := range RegressionBlankRows(script) {
		ns, ok := firstHostNested(hostShapeSource("pwsh", argv), DialectPwsh7)
		if !ok || !ns.Static || ns.Text != script || !ns.BlankDecoded {
			t.Errorf("argv=%q: want Static %q and BlankDecoded; got ok=%v %+v", argv, script, ok, ns)
		}
	}
}

// TestNestingOverIgnoresCommentsAndStrings: brackets in a comment,
// a verbatim string or here-string, or the literal text of an expandable
// string do not nest, so 8193 of them do not make the port decline; 8193 real
// nested brackets, in code or in the $ of an expandable string, still do.
// Red at /engine-train-6 f9b5854812 (nestingOver counted every bracket).
func TestNestingOverIgnoresCommentsAndStrings(t *testing.T) {
	open := strings.Repeat("(", maxPortNesting+1)
	shut := strings.Repeat(")", maxPortNesting+1)
	inert := map[string]string{
		"line-comment":       "Write-Output ok # " + open + "\nWrite-Output done",
		"comment-after-op":   "$x =# " + open + "\nWrite-Output done",
		"block-comment":      "Write-Output ok <# " + open + " #> done",
		"single-quoted":      "Write-Output '" + open + "''s' done",
		"double-quoted":      `Write-Output "` + open + `""x" done`,
		"escaped-in-dq":      "Write-Output \"`$" + open + "\" done",
		"single-here-string": "Write-Output @'\n" + open + "\n'@\nWrite-Output done",
		"double-here-string": "Write-Output @\"\n" + open + "\n\"@\nWrite-Output done",
		"smart-quoted":       "Write-Output \u2018" + open + "\u2019 done",
		"escaped-in-code":    "Write-Output " + strings.Repeat("`(", maxPortNesting+1) + " done",
	}
	for name, src := range inert {
		if nestingOver(src, maxPortNesting) {
			t.Errorf("%s: brackets that do not nest counted as nesting", name)
		}
		if _, ok := FromPwshparse(src, Options{}); !ok {
			t.Errorf("%s: the port declined a script whose brackets do not nest", name)
		}
	}
	real := map[string]string{
		"code":                    open + "1" + shut,
		"dq-subexpression":        `Write-Output "$(` + open + "1" + shut + `)"`,
		"here-string-subexpr":     "Write-Output @\"\n$(" + open + "1" + shut + ")\n\"@",
		"after-closed-string":     "Write-Output 'a' \"b\" " + open + "1" + shut,
		"after-comment":           "# c (((\n" + open + "1" + shut,
		"after-unclosed-dq-subex": `Write-Output "$(` + open,
		"braces":                  strings.Repeat("{", maxPortNesting+1),
		"hash-glued-to-word":      "Write-Output a#" + open,
	}
	for name, src := range real {
		if !nestingOver(src, maxPortNesting) {
			t.Errorf("%s: nesting past maxPortNesting not counted", name)
		}
	}
	if nestingOver(`Write-Output "$((1))" (2) '(' # (`, 3) {
		t.Error("shallow script with brackets in strings and a comment reads as deep")
	}
}

// TestPortTruncationBoundIsOneRule: one byte bound decides a
// truncated reading for both readers. An input of maxInput bytes or more is
// read by Parse (its first maxInput bytes, a ReasonTruncated diagnostic) and
// the port declines it; one byte less is the port's, with no truncated
// diagnostic. Red at /engine-train-6 f9b5854812 (the port read an input
// of exactly maxInput bytes itself).
func TestPortTruncationBoundIsOneRule(t *testing.T) {
	prefix := "Remove-Item C:\\Users\\alice\\proj\\o.txt\n"
	for _, n := range []int{maxInput - 1, maxInput, maxInput + 1} {
		src := prefix + "#" + strings.Repeat("x", n-len(prefix)-1)
		if len(src) != n {
			t.Fatalf("fixture length %d, want %d", len(src), n)
		}
		truncated := n >= maxInput
		if _, ok := FromPwshparse(src, Options{}); ok == truncated {
			t.Errorf("len %d: port read=%v, want %v", n, ok, !truncated)
		}
		sc, port, err := ParseEffects(src, Options{})
		if err != nil || sc == nil {
			t.Fatalf("len %d: ParseEffects err=%v", n, err)
		}
		if port == truncated {
			t.Errorf("len %d: port=%v, want %v", n, port, !truncated)
		}
		got := false
		for _, d := range sc.Diagnostics {
			got = got || d.Reason == ReasonTruncated
		}
		if got != truncated {
			t.Errorf("len %d: truncated diagnostic %v, want %v", n, got, truncated)
		}
		if len(sc.Statements) == 0 {
			t.Errorf("len %d: the reading dropped the Remove-Item statement", n)
		}
	}
}

// TestRegressionHashAfterOperatorIsComment: a '#' (or '<#') that starts a token
// after an operator is a comment, as in the real parser, so the text after it
// is not read as commands, and the commands the real parser reads are read.
// Expected command names are pwsh 7.6.6's (scripts/pwshoracle/fixture rows
// pw-01a2b1a357 pw-759328ff09 pw-9a1b311d1d pw-abd0522ef6 pw-d3e3663449
// pw-076ce5eee9 pw-12ef482d6c, and benign twins). Red at a64bfdb931; fixed by
// the lexer change (3ccf02a824), pinned here for both readers.
func TestRegressionHashAfterOperatorIsComment(t *testing.T) {
	cases := []struct {
		src  string
		want []string
	}{
		{"$x =#    Remove-Item -Recurse -Force C:\\decoy\nWrite-Output ok", []string{"write-output"}},
		{"$x =# ; Remove-Item -Recurse -Force C:\\decoy\nWrite-Output ok", []string{"write-output"}},
		{"$x =<# note #>1; Remove-Item -Recurse -Force C:\\", []string{"remove-item"}},
		{"$x =<# note #>1", nil},
		{"]<#x#>; Remove-Item -Recurse -Force C:\\", []string{"]", "remove-item"}},
		{"Write-Output (=a   #    Remove-Item -Recurse -Force C:\\", []string{"write-output", "=a"}},
		{"Write-Output $(*a   #    Remove-Item -Recurse -Force $HOME\\.catalyst", []string{"write-output", "*a"}},
		// twins: a command after the comment line, and a glued '#' that is word text
		{"$x =# c\nRemove-Item -Recurse -Force C:\\decoy", []string{"remove-item"}},
		{"$x = 1 # note", nil},
		{"Write-Output a#b; Remove-Item x", []string{"write-output", "remove-item"}},
	}
	names := func(sc *Script) []string {
		var got []string
		for _, inv := range Project(sc) {
			got = append(got, strings.ToLower(inv.Name))
		}
		return got
	}
	for _, c := range cases {
		sc, err := Parse(c.src, Options{})
		if err != nil {
			t.Fatalf("%q: %v", c.src, err)
		}
		if got := names(sc); strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("Parse %q: commands %q, want %q", c.src, got, c.want)
		}
		if sc, port, _ := ParseEffects(c.src, Options{}); port {
			if got := names(sc); strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Errorf("port %q: commands %q, want %q", c.src, got, c.want)
			}
		}
	}
}

type RegressionWord struct {
	param bool
	text  string
}

func RegressionReaderWords(c *Command) []RegressionWord {
	var out []RegressionWord
	for _, el := range c.Elements {
		switch v := el.(type) {
		case *Parameter:
			out = append(out, RegressionWord{param: true, text: strings.ToLower(v.Name)})
		case *Arg:
			w := RegressionWord{}
			if s, ok := v.Value.(*StringLit); ok && s.Static {
				w.text = s.Value
			}
			out = append(out, w)
		default:
			out = append(out, RegressionWord{text: "?"})
		}
	}
	return out
}
