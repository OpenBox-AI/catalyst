package shellcmd

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const unknownWrite = "unavailable"

// checkWrites compares the changes of each command with want, where a nil
// want is a command that writes nothing the reader has to report.
func checkWrites(t *testing.T, cases map[string][]string) {
	t.Helper()
	for cmd, want := range cases {
		e := effectOf(cmd)
		if got := renderChanges(e); !slices.Equal(got, want) {
			t.Errorf("%q:\n got %q (%s)\nwant %q", cmd, got, e.Reason, want)
		}
		if want == nil && e.Kind == EffectUnknown {
			t.Errorf("%q: unknown (%s), want a known effect", cmd, e.Reason)
		}
	}
}

// BSD sed (macOS) stops reading options at its first operand, takes the word
// after -i as the backup suffix, and does not end a pattern at a delimiter
// inside brackets. GNU sed reads options anywhere and -i's suffix only when it
// is attached. The same words are read as each of them would.
func TestSedWritesAsEitherSedReadsItsWords(t *testing.T) {
	const cwd = "write:" + testCwd + "/"
	checkWrites(t, map[string][]string{
		// The first operand is the script, whatever follows it.
		`sed 'w notes.txt' -e p a.txt`:           {cwd + "notes.txt"},
		`sed 'w notes.txt' -f p.sed a.txt`:       {cwd + "notes.txt"},
		`sed -n 'w notes.txt' --expression=p a`:  {cwd + "notes.txt"},
		`sed p -e 'w notes.txt' a.txt`:           {cwd + "notes.txt"},
		`sed 's/a/b/' a.txt -n`:                  nil,
		`sed -n -e p -e '$=' a.txt`:              nil,
		`sed -e 's/a/b/' -- a.txt`:               nil,
		`sed -l 'w notes.txt' a.txt`:             {cwd + "notes.txt"},
		`sed --expression='s/a/b/' writes.txt`:   nil,
		`sed -z 's/a/b/' writes.txt`:             nil,
		`sed 's/a/b/' writes.txt 'w notes.txt'`:  nil,
		`sed "$SCRIPT" -e p a.txt`:               {unknownWrite},
		`xargs -n1 sed -n 'w notes.txt' -e p`:    {cwd + "notes.txt"},
		`bash -c "sed 'w notes.txt' -e p a.txt"`: {cwd + "notes.txt"},

		// A delimiter inside brackets is part of the pattern.
		`sed 's/[/]/#/w notes.txt' a.txt`:            {cwd + "notes.txt"},
		`sed 's/[]/]/#/w notes.txt' a.txt`:           {cwd + "notes.txt"},
		`sed 's/[^]/]/#/w notes.txt' a.txt`:          {cwd + "notes.txt"},
		`sed 's/[[:alpha:]/]/#/w notes.txt' a.txt`:   {cwd + "notes.txt"},
		`sed 's/[\]/#/w notes.txt' a.txt`:            {cwd + "notes.txt"},
		`sed '/[/]/w notes.txt' a.txt`:               {cwd + "notes.txt"},
		`sed '\,[,],w notes.txt' a.txt`:              {cwd + "notes.txt"},
		`sed 's/\[/#/w notes.txt' a.txt`:             {cwd + "notes.txt"},
		`sed 's/a/[/w notes.txt' a.txt`:              {cwd + "notes.txt"},
		`sed 'y/[/]/;w notes.txt' a.txt`:             {cwd + "notes.txt"},
		`sed 's/[/]/#/' a.txt`:                       nil,
		`sed -n 's/[^/]*$//p' a.txt`:                 nil,
		`sed 's/[/]/w notes.txt/' a.txt`:             nil,
		`sed 's/[/]/#/;s/\[x\]/w notes.txt/g' a.txt`: nil,

		// -i takes the next word as its suffix, or none.
		`sed -i .bak 's/a/b/' notes.txt`:  {cwd + "notes.txt", cwd + "notes.txt.bak"},
		`sed -i.bak 's/a/b/' notes.txt`:   {cwd + "notes.txt", cwd + "notes.txt.bak"},
		`sed -I .bak 's/a/b/' notes.txt`:  {cwd + "notes.txt", cwd + "notes.txt.bak"},
		`sed -Ei .bak 's/a/b/' notes.txt`: {cwd + "notes.txt", cwd + "notes.txt.bak"},
		`sed -i '' 's/a/b/' notes.txt`:    {cwd + "notes.txt"},
		`sed -i '' -e 's/a/b/' notes.txt`: {cwd + "notes.txt"},
		// GNU's edits a file named .bak here.
		`sed -i .bak -e 's/a/b/' notes.txt`:       {cwd + ".bak", cwd + "notes.txt", cwd + "notes.txt.bak"},
		`sed -i .bak 's/a/b/w out.txt' notes.txt`: {cwd + "notes.txt", cwd + "notes.txt.bak", cwd + "out.txt"},
		`sed -lI '' 's/a/b/' notes.txt`:           {cwd + "notes.txt"},
		`sed -i 's/a/b/' notes.txt`:               {cwd + "notes.txt"},
		`sed -i 's/a/b/' main.go server/run.go`:   {cwd + "main.go", cwd + "server/run.go"},
		`sed -i 's/a/b/' /srv/app/main.go`:        {"write:/srv/app/main.go"},
		`sed -i -e 's/a/b/' notes.txt`:            {cwd + "notes.txt", cwd + "notes.txt-e"},
		`sed --in-place=.bak 's/a/b/' notes.txt`:  {cwd + "notes.txt", cwd + "notes.txt.bak"},
		// GNU's puts the file's name for a * and takes a folder in the suffix.
		`sed -i'old/*.orig' 's/a/b/' src/notes.txt`: {cwd + "src/notes.txt", cwd + "old/notes.txt.orig", cwd + "src/notes.txtold/*.orig"},
		`sed -i.bak 's/a/b/' *.txt`:                 {"write:" + testCwd},
		"sed -i p $'b x\nw target' notes.txt":       {cwd + "b x\nw target", cwd + "notes.txt", cwd + "target"},
		// macOS takes the first word as the suffix and the file's name as the
		// script, which writes a file.
		`sed -i 's/a/b/' writes.go`: {cwd + "writes.go", cwd + "rites.go"},

		// A doubled backslash at the end of a text line is a backslash: the
		// next line is a command.
		"sed 'a\\\nfoo\\\\\nw notes.txt' a.txt": {cwd + "notes.txt"},
		"sed 'a\\\nfoo\\\nw notes.txt' a.txt":   nil,
	})
}

// A sed's script words are text only when every sed takes the same words for
// the script and none of them opens a file.
func TestSedScriptWordsAgreeAcrossSeds(t *testing.T) {
	call := func(cmd string) Call { return Parse(cmd, testCwd, testHome).Calls[0] }
	for cmd, want := range map[string][]int{
		`sed -n 's/a/b/p' a.txt`:       {2},
		`sed -i '' 's/a/b/' a.txt`:     {3},
		`sed -i .bak 's/a/b/' a.txt`:   {3},
		`sed -i 's/a/b/' main.go`:      {2},
		`sed -i 's/a/b/' config.yaml`:  {2},
		`sed -i 's/a/b/' build.go`:     {2},
		`sed -i 's/a/b/' test.go x.go`: {2},
		`sed -e 's/a/b/' -e p a.txt`:   {2, 4},
		`sed p -e 's/a/b/' a.txt`:      nil,
		`sed 'w notes.txt' -e p a.txt`: nil,
		`sed 's/[/]/#/w n' a.txt`:      nil,
	} {
		got, ok := SedScriptWords(call(cmd))
		if ok != (want != nil) || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v, want %v", cmd, got, ok, want)
		}
	}
	for _, cmd := range []string{`sed 'w notes.txt' -e p a.txt`, `sed 's/[/]/#/w n' a.txt`, `sed -lI '' p a.txt`} {
		if c := call(cmd); ReadsOnly(c) {
			t.Errorf("%s: reads only", cmd)
		}
	}
}

// zsh reads >! as >|: the ! belongs to the operator and the next word is the
// file. Bash writes a file named !. The command line may run in either, so both
// files are reported.
func TestZshClobberRedirectsNameTheNextWord(t *testing.T) {
	const cwd = "write:" + testCwd + "/"
	checkWrites(t, map[string][]string{
		`echo y >! notes.txt`:              {cwd + "!", cwd + "notes.txt"},
		`echo y >&! notes.txt`:             {cwd + "!", cwd + "notes.txt"},
		`echo y >>! notes.txt`:             {cwd + "!", cwd + "notes.txt"},
		`echo y &>>! notes.txt`:            {cwd + "!", cwd + "notes.txt"},
		`echo y >>&! notes.txt`:            {unknownWrite},
		`{ echo y; } >! notes.txt`:         {unknownWrite},
		`export A=1 >! notes`:              {unknownWrite},
		`export A=1 >! notes.txt`:          {unknownWrite},
		`echo y &>! notes.txt`:             {cwd + "!", cwd + "notes.txt"},
		`echo y 2>! notes.txt`:             {cwd + "!", cwd + "notes.txt"},
		`echo y >&! 2`:                     {cwd + "!", cwd + "2"},
		`echo y >!notes.txt`:               {cwd + "!notes.txt", cwd + "notes.txt"},
		`echo y >!~/notes.txt`:             {cwd + "!~/notes.txt", "write:" + testHome + "/notes.txt"},
		`echo >! ~/notes.txt y`:            {cwd + "!", "write:" + testHome + "/notes.txt"},
		`echo y >! "$F"`:                   {cwd + "!", unknownWrite},
		`echo y >! a.txt >! b.txt`:         {cwd + "!", cwd + "a.txt", cwd + "!", cwd + "b.txt"},
		`zsh -c 'echo y >! notes.txt'`:     {cwd + "!", cwd + "notes.txt"},
		`(echo y >! notes.txt)`:            {cwd + "!", cwd + "notes.txt"},
		`echo y >! /dev/null`:              {cwd + "!"},
		`bash -c 'echo y >! notes.txt'`:    {cwd + "!"},
		`echo y > ! notes.txt`:             {cwd + "!"},
		`echo y > '!' notes.txt`:           {cwd + "!"},
		`echo y >\! notes.txt`:             {cwd + "!"},
		`echo y > notes.txt`:               {cwd + "notes.txt"},
		`echo y >| notes.txt`:              {cwd + "notes.txt"},
		`echo 'y >! notes.txt'`:            nil,
		`echo y ! notes.txt`:               nil,
		`grep -n '>!' notes.txt`:           nil,
		`echo y 2>&1`:                      nil,
		`[ a != b ] && ! grep x notes.txt`: nil,
	})
}

// awk joins a line that ends in a backslash with the next one, also between
// system and its parenthesis.
func TestAwkSystemAcrossALineContinuation(t *testing.T) {
	for cmd, want := range map[string]EffectKind{
		"awk 'BEGIN{system\\\n(\"touch notes.txt\")}'":                   EffectUnknown,
		"awk 'BEGIN{system \\\n \\\n (\"touch notes.txt\")}'":            EffectUnknown,
		"awk 'BEGIN{system\\\r\n(\"touch notes.txt\")}'":                 EffectUnknown,
		"awk \"BEGIN{system\\\n(\\\"touch notes.txt\\\")}\"":             EffectUnknown,
		"gawk -e 'BEGIN{system\\\n(\"touch notes.txt\")}'":               EffectUnknown,
		"awk '{print \"system\" \\\n ($1)}' a.txt":                       EffectWrites,
		"awk '{x = $1 + \\\n ($2); print x}' a.txt":                      EffectWrites,
		"awk '/system/ {n++} \\\n END {print n}' a.txt":                  EffectWrites,
		"awk '{ecosystems[$1]++} END {for (s in ecosystems) print s}' a": EffectWrites,
	} {
		if e := effectOf(cmd); e.Kind != want {
			t.Errorf("%q: kind %d (%s), want %d", cmd, e.Kind, e.Reason, want)
		}
	}
}

// Inline Python is read only when every name, attribute and character in it is
// one the reader knows. Each program here writes notes.txt, or runs code, by a
// name the reader used to pass over.
func TestPythonIsReadOnlyWhenFullyUnderstood(t *testing.T) {
	doc := func(code string) string { return "python3 - <<'EOF'\n" + code + "\nEOF" }
	for _, code := range []string{
		// Python folds full-width letters into the plain ones.
		"\uff45\uff58\uff45\uff43('1')",
		"from pathlib import Path\nPath('notes.txt').write\uff3ftext('x')",
		"\uff4f\uff50\uff45\uff4e('notes.txt', 'w')",
		"x\u00b7y = 1\nexec('1')",
		"\ufeffexec('1')",
		// A source encoding can turn text into code.
		"# -*- coding: utf-7 -*-\nprint(1)",
		"#!/usr/bin/python3\n# vim: set fileencoding=utf-7 :\nx = 'open",
		"\n# coding=raw_unicode_escape\nprint(1)",
		// An open file leads back to the class that opens files.
		"open('a.txt').buffer.raw.__init__('notes.txt', 'w')",
		"import sys\nsys.stdin.buffer.raw.__init__('notes.txt', 'w')",
		"type(open('a.txt', 'rb', 0))('notes.txt', 'w')",
		"t = type(open('a.txt', 'rb', 0))\nt('notes.txt', 'w')",
		"f = open('a.txt').detach()\nprint(f)",
		"f = open('a.txt', 'rb', buffering=0)\nprint(f.name)",
		"if 0: type = 1\ntype(open('a.txt'))('notes.txt', 'w')",
		"if 0: __loader__ = 1\n__loader__.load_module('os').remove('notes.txt')",
		// A module that a listed module imported.
		"import glob\nglob.os.remove('notes.txt')",
		"from glob import os\nos.remove('notes.txt')",
		"import os\nos.path.os.remove('notes.txt')",
		"import json\njson.codecs.open('notes.txt', 'w')",
		// A function that looks an attribute up by its name.
		"import operator, pathlib\noperator.methodcaller('write_text', 'x')(pathlib.Path('notes.txt'))",
		"import operator, sys\noperator.attrgetter('buffer.raw.name')(sys.stdin)",
		// A write method under another name, or with its target as a keyword.
		"from pathlib import Path\no = Path('notes.txt').open\no('w')",
		"from pathlib import Path\nr = Path('a.txt').rename\nr('notes.txt')",
		"from pathlib import Path\nPath('a.txt').rename(target='notes.txt')",
		"from pathlib import Path\nPath('a.txt').copy('notes.txt')",
		// A frame hands out the interpreter's own names.
		"g = (x for x in [1])\nprint(g.gi_frame)",
		// Python 2's own.
		"execfile('a.py')",
		"file('notes.txt', 'w')",
		"f = file\nf('notes.txt', 'w')",
		// Names bound by a pattern or by a tuple after as.
		"match open('a.txt').buffer:\n    case f:\n        f.raw.name",
		// Names the interpreter binds, or a statement the reader does not know.
		"__builtins__.open('notes.txt', 'w')",
		"__loader__.load_module('os').remove('notes.txt')",
		"lazy import os\nos.remove('notes.txt')",
		"lazy from os import remove as r\nr('notes.txt')",
		"if lambda: 1: import os\nos.remove('notes.txt')",
		"class C[T]:\n    T.__class__",
		"undefined.__class__",
		// An import that gives another function a builtin's or a module's name.
		"open('notes.txt', 'w').write('x')\nfrom json import dump as open",
		"import shutil\nshutil.copy('a.txt', 'notes.txt')\nimport copy as shutil",
		"from pathlib import Path as p\np('a.txt').read_text()\nfrom json import dump as p",
		"open(str('~/a'), 'w')\nfrom os.path import expanduser as str",
		"with open('a.txt') as (f, g):\n    f.buffer.raw.name",
		"async",
	} {
		if e := effectOf(doc(code)); e.Kind != EffectUnknown {
			t.Errorf("%q: kind %d %q, want unknown", code, e.Kind, renderChanges(e))
		}
	}
	// An escape the reader does not decode is no known path or mode.
	for code, want := range map[string]EffectKind{
		"open('notes.txt', '\\167')":        EffectWrites,
		"open('\\x6eotes.txt', 'w')":        EffectUnknown,
		"print('\\x1b[1mdone\\x1b[0m')":     EffectWrites,
		"import re\nre.sub('\\d', '', 'a')": EffectWrites,
	} {
		if e := effectOf(doc(code)); e.Kind != want {
			t.Errorf("%q: kind %d %q (%s), want %d", code, e.Kind, renderChanges(e), e.Reason, want)
		}
	}
	if got := renderChanges(effectOf(doc("open('notes.txt', '\\167')"))); !slices.Equal(got, []string{"write:" + testCwd + "/notes.txt"}) {
		t.Errorf("an escaped mode: %q", got)
	}
	// A name bound again inside an expression is not the outer one.
	for _, code := range []string{
		"p = 'a.txt'\n[open(p, 'w') for p in input().split()]",
		"p = 'a.txt'\nsave = lambda p: open(p, 'w')\nsave(input())",
	} {
		if e := effectOf(doc(code)); e.Kind != EffectUnknown {
			t.Errorf("%q: kind %d %q, want unknown", code, e.Kind, renderChanges(e))
		}
	}
}

// Ordinary inline programs stay readable and list no write.
func TestPythonOrdinaryProgramsStayQuiet(t *testing.T) {
	doc := func(code string) string { return "python3 - <<'EOF'\n" + code + "\nEOF" }
	cases := map[string][]string{}
	for _, code := range []string{
		"print('\uff45\uff58\uff45\uff43 and caf\u00e9')  # \uff45\uff58\uff45\uff43",
		"caf\u00e9 = 1\nprint(caf\u00e9)",
		"# -*- coding: utf-8 -*-\nprint(1)",
		"# encoding is not declared here\nprint(1)",
		"x = 1\ny = 2\n# coding: utf-7 on a later line is a comment\nprint(x + y)",
		"with open('a.txt', encoding='utf-8') as f:\n    for line in f:\n        print(line.rstrip().split(':')[0])",
		"import sys\ndata = sys.stdin.buffer.read()\nprint(len(data))",
		"x = 1\nprint(type(x))\nprint(type(x).__name__, isinstance(x, int))",
		"import json, collections\nd = json.load(open('a.json'))\nc = collections.Counter(k for k in d)\nfor k, v in sorted(c.items(), key=lambda kv: -kv[1]):\n    print(f'{k!r:>10} {v:.2f} {v / len(d):5.1%}')",
		"import re, glob, os\nfor p in glob.glob('*.go'):\n    m = re.search(r'x(\\d+)', open(p).read())\n    if m: print(os.path.basename(p), m.group(1), m.start())",
		"import datetime\nnow = datetime.datetime.now()\nprint(f'{now:%Y-%m-%d}', now.replace(hour=0).isoformat())",
		"class A:\n    def __init__(self, n):\n        super().__init__()\n        self.total = n\n    def show(self):\n        return self.total\nprint(A(1).show())",
		"class C:\n    n: int\n    def __init__(self):\n        self.__n = 1\n    def get(self):\n        return self.__n, self.n\nprint(C().get())",
		"class V:\n    __slots__ = ('n',)\n    def __eq__(self, other):\n        return True\nprint(V() == V())",
		"for type, n in {'a': 1}.items():\n    print(type, n)",
		"with open('a.txt', 'rb', 4096) as f:\n    print(f.read(3))",
		"from io import open\nfrom math import pow\nimport os\nimport os.path\nprint(pow(2, 3), open('a.txt').read(), os.path.sep)",
		"import operator\nprint(sorted([(1, 2)], key=operator.itemgetter(1)))",
		"try:\n    n = int('x')\nexcept (ValueError, KeyError) as e:\n    print(e)\nelse:\n    print(n)",
		// A name nothing binds stops the program: it reaches nothing.
		"r = list(csv.DictReader(open('a.csv')))\nprint(len(r))",
		"edit('notes.txt', [('a', 'b')])",
		"expect(within(row).getByText('openbox')).toBeTruthy()",
		// Python compiles no program with a sign like this outside a string.
		"edit it \u00b7 then os.system('x')",
		"match = re.match('a', 'b')\nprint(match)",
		"a, *rest = [1, 2]\nif (n := len(rest)) > 0:\n    print(a, n)",
		"def f(*args, sep=', ', **kw):\n    return sep.join(args)\nprint(f('a', sep='-'))",
	} {
		cases[doc(code)] = nil
	}
	checkWrites(t, cases)
}

// Python stops reading its own options at the program: what follows is the
// program's, also a word that looks like an option.
func TestPythonArgvStartsAfterTheProgram(t *testing.T) {
	const cwd = "write:" + testCwd + "/"
	checkWrites(t, map[string][]string{
		`python3 -c "import sys; open(sys.argv[1], 'w')" -x notes.txt`:            {cwd + "-x"},
		`python3 -c "import sys; open(sys.argv[2], 'w')" -x notes.txt`:            {cwd + "notes.txt"},
		"python3 - -x notes.txt <<'EOF'\nimport sys\nopen(sys.argv[2], 'w')\nEOF": {cwd + "notes.txt"},
	})
}

// Perl and Ruby rewrite every file they are given under -i. With the program
// in the command (-e) each operand is such a file, and without it the first
// operand is the program. What the program itself does stays unknown.
func TestInPlaceEditsByPerlAndRuby(t *testing.T) {
	const a, b = "write:" + testCwd + "/a.txt", "write:" + testCwd + "/b.txt"
	for cmd, want := range map[string][]string{
		`perl -pi -e 's/a/b/' a.txt b.txt`:          {a, b},
		`perl -i -pe 's/a/b/' a.txt`:                {a},
		`perl -i.bak -pe 's/a/b/' a.txt`:            {a, a + ".bak"},
		`perl -I"$LIB" -i fix.pl a.txt`:             {a},
		`perl -I"$LIB" -pi -e 1 a.txt`:              {a},
		`perl -i"$B" -pe 1 a.txt`:                   {a, unknownWrite},
		`perl -0xFFpi -e 1 a.txt`:                   {a},
		`perl -i'old/*' -pe 1 a.txt`:                {a, "write:" + testCwd + "/old/a.txt"},
		`perl -i'*.orig' -pe 1 a.txt`:               {a, a + ".orig"},
		`perl -i.bak -pe 1 sub/*.txt`:               {"write:" + testCwd + "/sub"},
		`perl -i'old/*' -pe 1 sub/*.txt`:            {"write:" + testCwd + "/sub", unknownWrite},
		`perl -0pi -e 's/a/b/' a.txt`:               {a},
		`perl -0777 -i -ne print a.txt`:             {a},
		`perl -pi -E 'say 1' -- a.txt`:              {a},
		`perl -Mstrict -pi -e 1 -e 2 a.txt`:         {a},
		`/usr/bin/perl -pi -e 1 a.txt`:              {a},
		`sudo perl -pi -e 1 a.txt`:                  {a},
		`ruby --parser prism -pi -e 'x' a.txt`:      {a},
		`ruby --backtrace-limit 3 -pi -e 'x' a.txt`: {a},
		`ruby -W0pi -e 'x' a.txt`:                   {a},
		`ruby -Wpi -e 'x' a.txt`:                    {a},
		`ruby -W:no-deprecated -e 'x' a.txt`:        nil,
		`perl "-I$LIB" -pi -e 1 a.txt`:              {a},
		`ruby "-I$LIB" -pi -e 1 a.txt`:              {a},
		`perl "$SCRIPT" -i in.txt a.txt`:            nil,
		`perl $(echo -w) -i fix.pl a.txt`:           {a},
		`perl "$FLAG" -pi -e 's/a/b/' a.txt`:        {a},
		`ls | xargs -I{} perl -pi -e 1 {}`:          {unknownWrite, unknownWrite},
		`ls | xargs -I% ruby -pi -e 1 %`:            {unknownWrite, unknownWrite},
		`ruby -wKupi -e 'x' a.txt`:                  {a},
		`perl $OPTS -i fix.pl a.txt`:                {a},
		`perl $A $B -pi -e s/a/b/ a.txt`:            {a},
		`ruby "$DIR/gen.rb" -i in.txt a.txt`:        nil,
		`ruby3.2 -pi -e 'x' a.txt`:                  {a},
		`ruby -pi -e 'x' a.txt`:                     {a},
		`ruby -i.bak -pe 'x' a.txt`:                 {a, a + ".bak"},
		`ruby -C sub -pi -e x ../a.txt`:             {a},
		`ruby -i fix.rb a.txt`:                      {a},
		`perl -i fix.pl a.txt`:                      {a},
		`perl -pi -e 1 a.txt "$F"`:                  {a, unknownWrite},
		`cat list | xargs perl -pi -e 1`:            {unknownWrite},
		`perl -pi -e 1 'sub dir/../a.txt' b.txt`:    {a, b},
		`perl -pi -e 1`:                             nil,
		`perl -pe 1 a.txt`:                          nil,
		`perl -ne 1 a.txt`:                          nil,
		`perl fix.pl -i a.txt`:                      nil,
		`ruby -pe x a.txt`:                          nil,
	} {
		e := effectOf(cmd)
		if got := renderChanges(e); !slices.Equal(got, want) {
			t.Errorf("%q:\n got %q (%s)\nwant %q", cmd, got, e.Reason, want)
		}
		if e.Kind != EffectUnknown {
			t.Errorf("%q: the program's own writes read as known", cmd)
		}
	}
}

// Many variables before the options are read in a few passes.
func TestInPlaceEditAfterManyVariables(t *testing.T) {
	start := time.Now()
	for _, words := range []string{"$A ", "-w $A ", "$A -w "} {
		c := Parse("perl "+strings.Repeat(words, 20000)+"-pi -e 1 a.txt", "/repo", "/home/u").Calls[0]
		Writes(Parsed{Calls: []Call{c}})
		EditsInPlace(c)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("took %v", took)
	}
	if !EditsInPlace(Parse("perl "+strings.Repeat("$A ", 20000)+"-pi -e 1 a.txt", "/repo", "/home/u").Calls[0]) {
		t.Error("the edit was not read")
	}
}
