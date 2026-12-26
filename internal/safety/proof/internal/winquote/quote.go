// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package winquote

import "strings"

// WindowsCommandLine is executable run with args in PowerShell. The path is
// always a literal, and so is every argument that is not a plain word or a
// <placeholder>: an account named "John Smith" was two arguments, and
// "O'Brien" or "svc$" broke the quoting or expanded as a variable
// (cowork-1-0-8 ). Commands are rendered here and nowhere else;
// TestManagedWindowsCommandsComeFromTheRenderer checks the sources.
func WindowsCommandLine(executable string, args ...string) string {
	var line strings.Builder
	line.WriteString("& ")
	line.WriteString(PowerShellLiteral(executable))
	for _, arg := range args {
		line.WriteByte(' ')
		line.WriteString(powerShellArgument(arg))
	}
	return line.String()
}

// PowerShellLiteral is value as one inert single-quoted PowerShell string.
// PowerShell reads the typographic single quotes as quotes too, so each of
// them is doubled like an apostrophe. It is the one PowerShell quoting rule:
// the hook-command builders (connector, legacyconnector), the ACP setup and
// every hint use it (g072 review 2 S3); the source check fails a quote
// doubled by hand.
func PowerShellLiteral(value string) string {
	return "'" + PowerShellLiteralBody(value) + "'"
}

// PowerShellLiteralBody is value escaped for the inside of a single-quoted
// PowerShell literal, for a template that holds the quotes itself
// ('{{.HookBinaryPS}}'): each single quote, the apostrophe or a typographic
// one, is doubled.
func PowerShellLiteralBody(value string) string {
	var quoted strings.Builder
	for _, r := range value {
		quoted.WriteRune(r)
		if strings.ContainsRune(powerShellSingleQuotes, r) {
			quoted.WriteRune(r)
		}
	}
	return quoted.String()
}

// PowerShellLiteralValue is the value of body, the inside of a single-quoted
// PowerShell literal (PowerShellLiteralBody): each doubled quote is one. A
// quote that is not doubled is kept, as the hook-command parsers kept a lone
// apostrophe.
func PowerShellLiteralValue(body string) string {
	runes := []rune(body)
	var value strings.Builder
	for i := 0; i < len(runes); i++ {
		value.WriteRune(runes[i])
		if strings.ContainsRune(powerShellSingleQuotes, runes[i]) && i+1 < len(runes) && runes[i+1] == runes[i] {
			i++
		}
	}
	return value.String()
}

// powerShellSingleQuotes are the characters PowerShell takes as a single
// quote: the apostrophe and U+2018 to U+201B.
const powerShellSingleQuotes = "'\u2018\u2019\u201a\u201b"

// powerShellArgument is arg as PowerShell passes it to a native command:
// unchanged when it is a plain word (a subcommand, a flag, a connector name)
// or a <placeholder> the reader replaces, a literal otherwise.
//
// Two Windows PowerShell 5.1 limits of native-command arguments, which no
// caller reaches (g072 review 2 N1): it drops an empty argument, which 7.3
// and later pass (an unknown account is the <account> placeholder), and it
// passes an argument that holds a space and ends in a backslash as "...\",
// which the program reads with a stray quote (no path argument ends in one).
func powerShellArgument(arg string) string {
	if len(arg) > 2 && arg[0] == '<' && arg[len(arg)-1] == '>' && !strings.ContainsAny(arg[1:len(arg)-1], "<>'\"`$\u2018\u2019\u201a\u201b") {
		return arg
	}
	if arg == "" {
		return "''"
	}
	for _, r := range arg {
		if !powerShellPlainRune(r) {
			return PowerShellLiteral(arg)
		}
	}
	return arg
}

// powerShellPlainRune reports a character a bare argument may hold: a
// letter, a digit or one of - _ . : / = +, none of which PowerShell reads as
// syntax.
func powerShellPlainRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.:/=+", r)
}
