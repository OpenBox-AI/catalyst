//go:build darwin || linux

package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

// Only the end of a command that a person would call the same: `./x.sh` and `x.sh` as an
// argument of a shell.
var dotSlash = regexp.MustCompile(`(^|\s)\./`)

// Keys names what a command executes, for telling a retry from another command: one hash for
// each program it runs with its arguments, without the steps that only read or print, the
// wrappers around it (timeout, nohup, env) and what is done with its output. One that seems to
// execute nothing (a loop of sleeps, a function that calls itself) is named by its whole text.
func Keys(cmd string) []string {
	var out []string
	for _, l := range strings.Split(Active(cmd), "\n") {
		l = strings.Join(strings.Fields(dotSlash.ReplaceAllString(l, "$1")), " ")
		if l == "" {
			continue
		}
		h := sha256.Sum256([]byte(l))
		if k := hex.EncodeToString(h[:12]); !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	if text := strings.Join(strings.Fields(cmd), " "); len(out) == 0 && text != "" {
		h := sha256.Sum256([]byte("text " + text))
		out = append(out, hex.EncodeToString(h[:12]))
	}
	return out
}

// Files are the words of a command that could name a file: the scripts it runs and what it
// gives them.
func Files(cmd string) []string {
	var out []string
	for _, w := range strings.Fields(ActiveRaw(cmd)) {
		w = strings.Trim(w, `"'`)
		if strings.HasPrefix(w, "-") || !strings.ContainsAny(w, "./") || slices.Contains(out, w) {
			continue
		}
		out = append(out, w)
	}
	return out
}
