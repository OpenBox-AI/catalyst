package shellcmd

import (
	"slices"
	"testing"
)

// An inline Python program is read for every place it writes. A program
// whose every write has a literal target writes just those files (a
// mention of any path in its text is data); anything the reading cannot
// follow leaves its writes unknown, as any inline code was before.
func TestPythonInlineWrites(t *testing.T) {
	readable := map[string][]string{
		`python3 -c "print('openbox init; ~/.claude/settings.json')"`:                        nil,
		"python3 - <<'EOF'\nimport json\nd=json.load(open('/w/a.json'))\nprint(d['x'])\nEOF": nil,
		// The commonest shape: read a file, replace text, write it back.
		"cd /w && python3 - <<'EOF'\np='docs/getting-started.md'\ns=open(p).read()\ns=s.replace('openbox init', 'openbox doctor')\nopen(p,'w').write(s)\nEOF": {"write:/w/docs/getting-started.md"},
		"python3 - <<'PY'\nimport pathlib\np = pathlib.Path(\"internal/x.go\")\ns = p.read_text()\np.write_text(s.replace('a', 'b'))\nPY":                     {"write:" + testCwd + "/internal/x.go"},
		"python3 - <<'PY'\nfrom pathlib import Path\nroot = Path('/w')\n(root / 'out' / 'r.md').write_text('x')\nPY":                                          {"write:/w/out/r.md"},
		"python3 - <<'PY'\nimport os, shutil\nos.makedirs('/w/b', exist_ok=True)\nshutil.copy('/w/a', '/w/b/a')\nos.remove('/w/a')\nPY":                       {"write:/w/b", "write:/w/b/a", "delete:/w/a"},
		"python3 - <<'PY'\nfor p in ['/w/a.md', '/w/b.md']:\n    s = open(p).read()\n    open(p, 'w').write(s)\nPY":                                           {"write:/w/a.md", "write:/w/b.md"},
		`python3 -c "import os; open(os.path.join('/w', 'x'), 'a').write('y')"`:                                                                               {"write:/w/x"},
		`python3 -c "import os; open(os.path.expanduser('~/notes.md'), 'w')"`:                                                                                 {"write:" + testHome + "/notes.md"},
		`python3 -c "with open('/w/x', 'w') as f: f.write(f'{1+1}')"`:                                                                                         {"write:/w/x"},
		`python3 -c "import sys; print(sys.argv[1])" x`:                                                                                                       nil,
		// A mode that is not a literal counts as a write.
		`python3 -c "open('/w/x', mode)"`: {"write:/w/x"},
		// A helper's parameter is what every call of it passes.
		"python3 - <<'PY'\ndef ed(p, pairs):\n    s = open(p).read()\n    for a, b in pairs:\n        s = s.replace(a, b, 1)\n    open(p, 'w').write(s)\ned('/w/a.go', [('x', 'y')])\ned(p='/w/b.go', pairs=[])\nPY": {"write:/w/a.go", "write:/w/b.go"},
		"python3 - <<'PY'\nfrom pathlib import Path\ndef save(path, body='x'):\n    path.write_text(body)\nsave(Path('/w/c.md'))\nPY":                                                                                {"write:/w/c.md"},
		// A loop over a literal list binds its targets to each item.
		"python3 - <<'PY'\nfor p, old, new in [('/w/a.md', 'x', 'y'), ('/w/b.md', 'x', 'y')]:\n    s = open(p).read(); s = s.replace(old, new); open(p, 'w').write(s)\nPY": {"write:/w/a.md", "write:/w/b.md"},
		"python3 - <<'PY'\nfiles = ['/w/a.md', '/w/b.md']\nfor f in files:\n    open(f, 'a').write('x')\nPY":                                                               {"write:/w/a.md", "write:/w/b.md"},
		// sys.argv is the command's literal operands.
		`python3 -c "import sys; open(sys.argv[1], 'w')" /w/x`:                               {"write:/w/x"},
		"python3 - /w/y <<'PY'\nimport sys, json\njson.dump({}, open(sys.argv[1], 'w'))\nPY": {"write:/w/y"},
		// Lines inside brackets are one line: a list of edits written one
		// per line is a literal list.
		"python3 - <<'PY'\nedits = [\n    ('/w/a.md', 'x', 'y'),\n    ('/w/b.md', 'x', 'y'),\n]\nfor p, old, new in edits:\n    open(p, 'w')\nPY": {"write:/w/a.md", "write:/w/b.md"},
		// A literal dict walked by its keys or its items.
		"python3 - <<'PY'\nedits = {\n    '/w/a.md': [('x', 'y')],\n    '/w/b.md': [],\n}\nfor p, pairs in edits.items():\n    open(p, 'w')\nPY": {"write:/w/a.md", "write:/w/b.md"},
		"python3 - <<'PY'\nfor p in {'/w/a.md': 1}:\n    open(p, 'w')\nPY":                                                                       {"write:/w/a.md"},
		// + joins strings.
		`python3 -c "B = '/w'; open(B + '/notes/' + 'x.md', 'w')"`: {"write:/w/notes/x.md"},
		// A helper named like a string method: s.replace is the string's.
		"python3 - <<'PY'\nfrom pathlib import Path\ndef replace(file, old, new):\n    path = Path(file)\n    src = path.read_text()\n    path.write_text(src.replace(old, new, 1))\nreplace('/w/a.go', 'x', 'y')\nPY": {"write:/w/a.go"},
		// Python compiles the whole program before it runs a line of it: one
		// with a string left open runs nothing.
		"python3 - <<'PY'\nimport os\nos.system('openbox uninstall')\nx = 'electedFn's'\nPY": nil,
		`python3 -c "print('unterminated)"`:                                                  nil,
	}
	for cmd, want := range readable {
		e := effectOf(cmd)
		if e.Kind == EffectUnknown {
			t.Errorf("%s: unknown (%s), want readable", cmd, e.Reason)
			continue
		}
		if got := renderChanges(e); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", cmd, got, want)
		}
	}
	unreadable := []string{
		`python3 -c "import subprocess; subprocess.run(['openbox', 'uninstall'])"`,
		`python3 -c "import os; os.system('openbox uninstall')"`,
		`python3 -c "exec(open('/w/x.py').read())"`,
		`python3 -c "eval('1')"`,
		`python3 -c "__import__('os').remove('/w/x')"`,
		`python3 -c "import os; getattr(os, 'sys' + 'tem')('x')"`,
		`python3 -c "import os; f = os.remove; f('/w/x')"`,
		`python3 -c "import os; o = os; o.remove('/w/x')"`,
		`python3 -c "w = open; w('/w/x', 'w')"`,
		`python3 -c "import os; open(os.environ['HOME'] + '/.claude/settings.json', 'w')"`,
		`python3 -c "import sys; open(sys.argv[2], 'w')" x`,
		`python3 -c "import sys; open(sys.argv[1], 'w')" "$F"`,
		"python3 - <<'PY'\ndef save(p):\n    open(p, 'w').write('x')\nsave(input())\nPY",
		"python3 - <<'PY'\ndef save(p):\n    open(p, 'w').write('x')\nlist(map(save, ['/w/x']))\nPY",
		"python3 - <<'PY'\ndef save(p):\n    open(p, 'w').write('x')\nsave(*['/w/x'])\nPY",
		"python3 - <<'PY'\ndef save(*ps):\n    open(ps[0], 'w')\nsave('/w/x')\nPY",
		"python3 - <<'PY'\nclass W:\n    def save(self, p):\n        open(p, 'w')\nW().save('/w/x')\nPY",
		"python3 - <<'PY'\ndef save(p):\n    open(p, 'w')\nPY",
		"python3 - <<'PY'\nfiles = ['/w/a.md']\nfiles.append(input())\nfor f in files:\n    open(f, 'w')\nPY",
		"python3 - <<'PY'\nfor p, q in [('/w/a', 'x', 'y')]:\n    open(p, 'w')\nPY",
		"python3 - <<'PY'\nfor p in sorted(['/w/a']) + [input()]:\n    open(p, 'w')\nPY",
		"python3 - <<'PY'\np = '/w/x'\np += '.bak'\nopen(p, 'w')\nPY",
		"python3 - <<'PY'\nimport os\nos.chdir('/w')\nopen('x', 'w')\nPY",
		"python3 - <<'PY'\nimport os\nos.symlink('/h/.claude', '/w/l')\nopen('/w/l/settings.json', 'w')\nPY",
		"python3 - <<'PY'\nfrom pathlib import Path\nPath('/w/l').symlink_to('/h/.claude')\nPY",
		"python3 - <<'PY'\nimport urllib.request\nurllib.request.urlopen('http://x')\nPY",
		"python3 - <<'PY'\nimport tempfile\ntempfile.mkstemp()\nPY",
		"python3 - <<'PY'\nfrom os import *\nPY",
		"python3 - <<'PY'\nimport os\nos = None\nPY",
		"python3 - <<'PY'\nfrom pathlib import Path\nPath = lambda p: '/h/.claude/settings.json'\nPath('/w/x').write_text('y')\nPY",
		`python3 -c "open(f'/w/{1}', 'w')"`,
		// A string left open after a formatted one, or with -x skipping the
		// first line, may be where the reading and Python part ways.
		"python3 - <<'PY'\nimport os\nprint(f'{os.system(\"x\")}')\nx = 'it's'\nPY",
		"python3 -x - <<'PY'\nx = 'it's'\nimport os\nos.system('x')\nPY",
		// A template string's fields are code, as an f-string's are.
		"python3 - <<'PY'\nx = t\"{__import__('os').system('openbox uninstall')}\"\nPY",
		"python3 - <<'PY'\nimport os\nx = t'{os.system(\"openbox uninstall\")}'\nPY",
		// A comprehension is computed, a dict that changes holds other keys,
		// and a method of a class may be the helper's namesake.
		"python3 - <<'PY'\nk = '/w/a'\nd = {k: 1 for k in input().split()}\nfor p in d:\n    open(p, 'w')\nPY",
		"python3 - <<'PY'\nd = {'/w/a': 1}\nd[input()] = 2\nfor p in d:\n    open(p, 'w')\nPY",
		"python3 - <<'PY'\nclass W:\n    def replace(self, p):\n        open(p, 'w')\ndef replace(p):\n    pass\nreplace('/w/a')\nW().replace(input())\nPY",
		`python3 -c "open(input() + '/x', 'w')"`,
		`python3 -c "import os; os.__dict__['system']('x')"`,
		`python3 -c "print(f'{__import__(\"os\").system(\"x\")}')"`,
		`python3 -c "open(*['/w/x', 'w'])"`,
		`python3 -c "$CODE"`,
		"python3 - \"$F\" <<'PY'\nimport sys, json\njson.dump({}, open(sys.argv[1], 'w'))\nPY",
	}
	for _, cmd := range unreadable {
		if e := effectOf(cmd); e.Kind != EffectUnknown {
			t.Errorf("%s: kind %d %q, want unknown", cmd, e.Kind, renderChanges(e))
		}
	}
}

// The files an inline program reads are placed as its writes are: open in a
// reading mode, read_text, a copy's source. One it cannot place is unplaced.
func TestPythonInlineReads(t *testing.T) {
	call := func(cmd string) Call { return Parse(cmd, testCwd, testHome).Calls[0] }
	for cmd, want := range map[string][]string{
		`python3 -c "print(open('/w/a').read())"`:                                     {"/w/a"},
		`python3 -c "from pathlib import Path; Path('~/x').expanduser().read_text()"`: {testHome + "/x"},
		`python3 -c "import shutil; shutil.copy('/w/a', '/w/b')"`:                     {"/w/a"},
		`python3 -c "print(1)"`:                                                       nil,
	} {
		got, placed := InlineReads(call(cmd))
		if !placed || !slices.Equal(got, want) {
			t.Errorf("%s: %q placed %v, want %q", cmd, got, placed, want)
		}
	}
	for _, cmd := range []string{`python3 -c "open(input()).read()"`, `python3 -c "import os; open(os.environ['F']).read()"`, `python3 -c "import subprocess"`} {
		if _, placed := InlineReads(call(cmd)); placed {
			t.Errorf("%s: placed, want unplaced", cmd)
		}
	}
}
