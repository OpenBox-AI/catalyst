// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// Licensed under the Apache License, Version 2.0 (the "License");
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import "strings"

func commandBaseName(word string) string {
	word = strings.ToLower(strings.Trim(word, `"'`))
	if cut := strings.LastIndexAny(word, `/\`); cut >= 0 {
		word = word[cut+1:]
	}
	for _, suffix := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		word = strings.TrimSuffix(word, suffix)
	}
	return word
}

// Bound recursive launcher expansion.
const maxControlNesting = 8

// launcherInner returns the argv a launcher runs, or nil when argv is not a
// launcher. It knows the option grammar of each launcher only as far as the
// inner program's position.
func launcherInner(argv []string) []string {
	if len(argv) < 2 {
		return nil
	}
	rest := argv[1:]
	skipOptions := func(valued ...string) []string {
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") && rest[0] != "-" && rest[0] != "--" {
			option := rest[0]
			rest = rest[1:]
			for _, name := range valued {
				if option == name && len(rest) > 0 {
					rest = rest[1:]
					break
				}
			}
		}
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		return rest
	}
	switch commandBaseName(argv[0]) {
	case "env":
		skipOptions("-u", "-C", "-S", "--unset", "--chdir", "--split-string")
		for len(rest) > 0 && strings.Contains(rest[0], "=") && !strings.HasPrefix(rest[0], "-") {
			rest = rest[1:]
		}
	case "busybox", "toybox":
		// busybox APPLET ARGS: the applet is the program (busybox sh -c SCRIPT).
	case "nohup", "exec", "setsid", "time", "command", "builtin", "chrt", "unbuffer":
		skipOptions("-a", "-n", "-p")
	case "flock":
		skipOptions("-w", "-E", "--timeout", "--conflict-exit-code")
		if len(rest) > 0 {
			// flock FILE COMMAND: the lock file comes first.
			rest = rest[1:]
		}
	case "nice":
		skipOptions("-n", "--adjustment")
	case "ionice":
		skipOptions("-c", "-n", "-p", "-P", "-u")
	case "stdbuf":
		skipOptions("-i", "-o", "-e")
	case "timeout":
		skipOptions("-s", "-k", "--signal", "--kill-after")
		if len(rest) > 0 {
			rest = rest[1:]
		}
	case "sudo", "doas":
		skipOptions("-u", "-g", "-C", "-h", "-p", "-r", "-t", "-U", "-D", "-R", "-T")
		for len(rest) > 0 && strings.Contains(rest[0], "=") && !strings.HasPrefix(rest[0], "-") {
			rest = rest[1:]
		}
	case "runuser":
		skipOptions("-u", "-g", "-G", "-s", "-l")
	case "systemd-run":
		skipOptions("-p", "--property", "-u", "--unit", "--uid", "--gid", "-E", "--setenv", "-M", "--machine",
			"--slice", "-H", "--host", "--description", "--working-directory", "-t")
	case "watch":
		skipOptions("-n", "--interval", "-d", "-w")
	case "uv", "pipx", "poetry":
		if len(rest) > 0 && rest[0] == "run" {
			rest = rest[1:]
			skipOptions("--with", "--python", "-p")
		} else {
			return nil
		}
	default:
		return nil
	}
	if len(rest) == 0 {
		return nil
	}
	return rest
}

// shellProgram reports a POSIX-family shell that takes -c SCRIPT.
func shellProgram(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "mksh", "ash", "fish", "rbash":
		return true
	}
	return false
}

// shellScript returns the script a shell runs through -c (any option cluster
// holding c: -c, -lc, -ic, -ec), and whether the invocation has one. The
// script word may be empty when the parse could not resolve it.
func shellScript(argv []string) (string, bool) {
	wantScript := false
	for index := 1; index < len(argv); index++ {
		arg := argv[index]
		switch {
		case arg == "--":
			if wantScript && index+1 < len(argv) {
				return argv[index+1], true
			}
			return "", wantScript
		case arg == "-o" || arg == "+o" || arg == "-O" || arg == "+O" || arg == "--rcfile" || arg == "--init-file":
			index++
		case strings.HasPrefix(arg, "--"):
		case len(arg) > 1 && (arg[0] == '-' || arg[0] == '+'):
			if arg[0] == '-' && strings.Contains(arg[1:], "c") {
				wantScript = true
			}
		default:
			if wantScript {
				return arg, true
			}
			return "", false
		}
	}
	return "", wantScript
}
