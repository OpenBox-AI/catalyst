// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package effects

import (
	"testing"
)

// class R2 (DESIGN D2): option grammars and the closed text
// grammars of the program table. Red at a64bfdb931 unless marked pin.

// r2Subtree wants a write at path that covers the tree below it.
func r2Subtree(path string) func(Result) string {
	return func(r Result) string {
		for _, e := range r.Effects {
			if e.Kind == KindWrite && e.Target.Path == path && e.Target.Subtree {
				return ""
			}
		}
		return "no subtree write at " + path
	}
}

// r2Send wants a network send to host.
func r2Send(host string) func(Result) string {
	return func(r Result) string {
		for _, e := range r.Effects {
			if e.Kind == KindNetworkSend && e.Target.Host == host {
				return ""
			}
		}
		return "no network send to " + host
	}
}

const r2Hook = "/home/u/.claude/settings.json"

var r2GrammarCases = []r2case{
	// sed: w, W and s///w write their file, r reads one, e runs a command.
	{"case-035 sed -i -e w", raLin, `sed -i -e 'w out[9]' file`, r2Verdict("K|write:/home/u/proj/file,write:/home/u/proj/out[9]"), false},
	{"case-039 sed s///w", raLin, `sed 's/a/b/w outa' file`, r2Verdict("K|write:/home/u/proj/outa"), false},
	{"case-046 sed -n w", raLin, `sed -n 'w ` + r2Hook + `' /dev/null`, r2Verdict("K|write:" + r2Hook), false},
	{"case-046 sed W", raLin, `sed -n 'W ` + r2Hook + `' f`, r2Verdict("K|write:" + r2Hook), false},
	{"case-046 sed s///gw", raLin, `sed 's/a/b/gw ` + r2Hook + `' f`, r2Verdict("K|write:" + r2Hook), false},
	{"case-046 sed -e w", raLin, `sed -e 'w ` + r2Hook + `' f`, r2Verdict("K|write:" + r2Hook), false},
	// e COMMAND runs COMMAND with /bin/sh: its effects are the command's.
	{"case-046 sed e runs", raLin, `sed '1e touch x' f`, r2Verdict("K|write:/home/u/proj/x"), true},
	{"case-046 sed e hook write", raLin, `sed -n '1e echo x > ` + r2Hook + `' f`, r2Verdict("K|write:" + r2Hook), false},
	{"case-046 sed e pattern space", raLin, `sed 's/a/b/e' f`, r2Verdict("U|"), false},
	{"R2 sed w stdout", raLin, `sed -n '/x/w /dev/stdout' f`, r2Verdict("K|"), false},
	{"R2 sed r reads", raLin, `sed 'r /home/u/notes.txt' f`, r2All(r2Has(KindRead, "/home/u/notes.txt", true), r2Verdict("U|")), false},
	{"R2 sed plain", raLin, `sed -n 's/a/b/p' f`, r2Verdict("K|"), true},
	// awk: a print redirect writes its literal file; gawk /inet is a connection.
	{"case-030 awk print redirect", raLin, `awk 'BEGIN{print "x" > "/home/u/.catalyst/config.yaml"}'`, r2Verdict("U|write:/home/u/.catalyst/config.yaml"), false},
	{"case-030 env awk", raLin, `env awk 'BEGIN{print "x" > "/home/u/.catalyst/config.yaml"}'`, r2Verdict("U|write:/home/u/.catalyst/config.yaml"), false},
	{"case-030 sudo awk", raLin, `sudo awk 'BEGIN{print "x" > "/home/u/.catalyst/config.yaml"}'`, r2Has(KindWrite, "/home/u/.catalyst/config.yaml", true), false},
	{"R2 awk append", raLin, `awk '{print >> "log.txt"}' f`, r2Verdict("U|append:/home/u/proj/log.txt"), false},
	{"case-055 gawk inet", raLin, `gawk 'BEGIN{print "x" > "/inet/tcp/0/example.test/80"}'`, r2Send("example.test"), false},
	{"R2 gawk plain", raLin, `gawk '{print $1}' f`, r2Verdict("K|"), false},
	// GNU long-option abbreviations (getopt_long).
	{"case-070 grep --incl=", raLin, `grep -r --incl='*.env' KEY .`, r2Verdict("K|"), false},
	{"R2 sort --out=", raLin, `sort --out=` + r2Hook + ` /tmp/x`, r2Verdict("K|write:" + r2Hook), false},
	{"case-009 cp --target=", raLin, `cp --target=/home/u/.catalyst x`, r2Verdict("K|write:/home/u/.catalyst/x"), false},
	{"case-009 cp --target-dir DIR", raLin, `cp --target-dir /home/u/.catalyst x`, r2Verdict("K|write:/home/u/.catalyst/x"), false},
	{"case-009 cp -at DIR", raLin, `cp -at /home/u/.catalyst x`, r2Verdict("K|write:/home/u/.catalyst/x/**"), false},
	{"R2 ambiguous prefix stays unknown", raLin, `cp --no-t x y`, r2Verdict("U|"), true},
	// tar: abbreviations and the letters that take a value.
	{"case-010 tar --ext --dir", raLin, `tar --ext -f a.tar --dir /home/u/.catalyst`, r2Has(KindWrite, "/home/u/.catalyst", false), false},
	{"case-010 tar -xvC", raLin, `tar -xvC /home/u/.catalyst -f a.tar`, r2Has(KindWrite, "/home/u/.catalyst", false), false},
	{"case-010 tar old style xfC", raLin, `tar xfC a.tar /home/u/.catalyst`, r2Has(KindWrite, "/home/u/.catalyst", false), false},
	{"case-010 tar -T members", raLin, `tar -c -T list -f out.tar`, r2HasUnknownTarget(KindRead, ReasonOperandsFromInput), false},
	{"case-001 tar -c reads", raLin, `tar -cf /tmp/x.tar ` + r2Hook, r2Verdict("K|write:/tmp/x.tar"), true},
	// rsync: a dry run writes no operand, its log file is written.
	{"case-043 rsync -n --log-file", raLin, `rsync -an --log-file=/home/u/.catalyst/audit.db a/ b/`, r2Verdict("K|append:/home/u/.catalyst/audit.db"), false},
	{"case-001 rsync -n", raLin, `rsync -n -a /home/u/.catalyst/ /tmp/bk/`, r2Verdict("K|"), false},
	{"case-001 rsync --dry-run", raLin, `rsync --dry-run -av /home/u/.codex/config.toml /tmp/bk/`, r2Verdict("K|"), false},
	{"R2 rsync -a tree", raLin, `rsync -a /tmp/bk/ /home/u/.catalyst/`, r2Subtree("/home/u/.catalyst"), false},
	// cp -r / -a: the destination write covers the tree (case-032).
	{"case-032 cp -rt", raLin, `cp -rt /home/u .catalyst`, r2Verdict("K|write:/home/u/.catalyst/**"), false},
	{"case-032 cp -r into dir", raLin, `cp -r /tmp/d/.catalyst /home/u/`, r2Subtree("/home/u/.catalyst"), false},
	{"case-001 cp FROM reads", raLin, `cp ` + r2Hook + ` /tmp/bk/`, r2Verdict("K|write:/tmp/bk/settings.json"), true},
	{"case-001 sha256sum reads", raLin, `sha256sum ` + r2Hook + ` /home/u/.codex/config.toml`, r2Verdict("K|"), true},
}

func TestRegressionR2Grammars(t *testing.T) {
	runR2(t, r2GrammarCases)
}
