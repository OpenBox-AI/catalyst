package shellcmd

import (
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// readZsh is the refs a read gives, each name with a trailing … when it
// is open, and the facts.
func readZsh(text string, zsh bool) ([]string, ZshEqualsFacts) {
	var refs []string
	r := ZshEqualsReader{MaxName: 64}
	r.Visit = func(ref ZshEqualsRef) bool {
		name := string(ref.Name)
		if ref.Open {
			name += "…"
		}
		refs = append(refs, name)
		return false
	}
	return refs, r.Read(text, zsh)
}

// The reader finds the = that may start a zsh =name word where zsh reads
// one, and reads quoted text only where a shell reads it again as code.
func TestZshEqualsReaderRefs(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{`rm =openbox`, []string{"openbox"}},
		{`rm '=openbox' "=openbox" \=openbox`, nil},
		{`echo "$k=$v" '$1==$2'`, nil},
		{`echo $k=$v`, []string{"…"}},
		{`x=a; rm $x:e=openbox $u:q=git $^u=a $=u=b`, []string{"openbox", "git", "a", "u", "b"}},
		// $~ expands a value as if unquoted: the text is read flat after.
		{`rm $~u=ls`, []string{"ls", "ls"}},
		{`rm $#u=a $+u=b x=c --f=d arr[k]=e`, nil},
		{`rm ${x:-=openbox} "${x:-=git}"`, []string{"openbox"}},
		{`rm ${x:=a} ${x::=b} ${x:==c}`, []string{"c"}},
		{`x=a; rm $x:sqaq=openboxq`, []string{"openboxq"}},
		{`rm ""=openbox =open"box" =open{box,} =open$x`, []string{"openbox", "openbox", "open…", "open…"}},
		{`echo "$(rm =openbox)" "$(echo '=git')"`, []string{"openbox"}},
		{"echo `rm =openbox`", []string{"openbox…"}}, // a backtick may open a substitution
		{`(( a == $b )); echo $(( x==$y ))`, nil},
		{`eval 'rm =openbox'; trap "rm =git" EXIT`, []string{"openbox", "git"}},
		{`zsh -c 'rm =openbox'; bash -c 'rm =git'`, []string{"openbox"}},
		{`bash -c "zsh -c 'rm =openbox'"`, []string{"openbox"}},
		{`echo 'rm =openbox' | zsh; echo 'rm =git' | cat`, []string{"openbox"}},
		{"zsh <<'E'\nrm =openbox\nE\ncat <<E\nrm =git $(rm =ls)\nE", []string{"openbox", "ls"}},
		{`source <(echo 'rm =openbox')`, []string{"openbox"}},
		{`ls *(e:'rm =openbox':)`, []string{"openbox"}},
		{`f() { eval "$1"; }; f 'rm =openbox'; g 'rm =git'`, []string{"openbox", "openbox"}},
		{"echo a # rm =openbox\necho b", nil},
		{`git commit -m 'a==$b' && jq '.a==$v' f`, nil},
	} {
		got, _ := readZsh(c.text, true)
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: refs %q, want %q", c.text, got, c.want)
		}
	}
	// A script another shell runs counts only for the zsh it runs.
	if got, _ := readZsh(`rm =openbox; zsh -c 'rm =git'`, false); !slices.Equal(got, []string{"git"}) {
		t.Errorf("a script bash runs: refs %q", got)
	}
}

// The PATH and command-table facts are a change, never a mention.
func TestZshEqualsReaderFacts(t *testing.T) {
	for _, c := range []struct {
		text        string
		path, table bool
	}{
		{`PATH=/x:$PATH`, true, false},
		{`export PATH=/x`, true, false},
		{`path+=(/x)`, true, false},
		{`typeset -x path=(/x)`, true, false},
		{`set -A path /x`, true, false},
		{`read -r PATH`, true, false},
		{`printf -v PATH %s /x`, true, false},
		{`for path in /x; do :; done`, true, false},
		{`: ${PATH::=/x}`, true, false},
		{`export $n=/x`, true, false},
		{`: ${(P)n::=/x}`, true, false},
		{`env PATH=/x zsh`, true, false},
		{`eval 'PATH=/x'`, true, false},
		{`hash zz=/x`, false, true},
		{`commands[zz]=/x`, false, true},
		{`set -A commands zz /x`, false, true},
		{`eval 'set -A commands zz /x'`, false, true},
		{`echo "$PATH" path/to PATH=/x`, false, false},
		{`jq '.commands[]' f; grep commands= f; echo "hash x=y"`, false, false},
		{`hash -r; export OTHER=1; read -r line`, false, false},
	} {
		_, f := readZsh(c.text, true)
		if f.PathEdit != c.path || f.TableEdit != c.table {
			t.Errorf("%q: PathEdit %v TableEdit %v, want %v %v", c.text, f.PathEdit, f.TableEdit, c.path, c.table)
		}
	}
}

// A text nested past what the reader follows is read flat, and a read
// stops at the first ref Visit takes.
func TestZshEqualsReaderBounds(t *testing.T) {
	deep := strings.Repeat("$(", zshMaxDepth+2) + "rm '=openbox'"
	refs, f := readZsh(deep, true)
	if !f.PathEdit || !slices.Contains(refs, "openbox") {
		t.Errorf("a text nested too deep: refs %q facts %+v", refs, f)
	}
	n := 0
	r := ZshEqualsReader{MaxName: 8, Visit: func(ZshEqualsRef) bool { n++; return true }}
	if f := r.Read("rm =a =b =c", true); !f.Stopped || n != 1 {
		t.Errorf("Visit stopped the read: %d refs, %+v", n, f)
	}
}

// A :s delimiter counts only in a modifier (after a parameter, another
// modifier or in a glob qualifier), never in a plain word: zsh 5.9 prints
// db:seed=ls as written, and expands $x:sqaq=lsq.
func TestZshEqualsReaderModifierDelimiters(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{`pnpm run db:seed -- --name=$NAME`, nil},
		{`docker run node:slim --x=$y; kubectl app:status --a=$b`, nil},
		{`x=a; rm $x:sqaq=openboxq`, []string{"openboxq"}},
		{`x=a; rm ${x:sqaq=openboxq}`, []string{"openboxq"}},
		{`x=a; rm ${${x}:sqaq=openboxq}`, []string{"openboxq"}},
		{`x=a; rm $x:h:sqaq=openboxq`, []string{"openboxq"}},
		{`x=a; echo ${x}:sqaq=b`, nil},
	} {
		if got, _ := readZsh(c.text, true); !slices.Equal(got, c.want) {
			t.Errorf("%q: refs %q, want %q", c.text, got, c.want)
		}
	}
}

// Only a zsh executable read as a word (zsh, zsh-5.9, /bin/zsh) makes a
// command read its quoted words again as zsh, not a word that starts
// with zsh; $SHELL is zsh on macOS.
func TestZshEqualsReaderZshWords(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{`git add docs/zsh.md && git commit -m 'set $k=$v'`, nil},
		{`cat zshrc.txt | grep -c 'a=$b'`, nil},
		{`/usr/local/bin/zsh-5.9 -c 'rm =openbox'`, []string{"openbox"}},
		{`zsh5 -c 'rm =openbox'`, []string{"openbox"}},
		{`$SHELL -c 'rm =openbox'; echo 'rm =git' | "$SHELL"`, []string{"openbox", "git"}},
		{`z=zsh; $z -c 'rm =openbox'`, []string{"openbox"}},
	} {
		if got, _ := readZsh(c.text, true); !slices.Equal(got, c.want) {
			t.Errorf("%q: refs %q, want %q", c.text, got, c.want)
		}
	}
}

// [[ ... =~ ... ]] is the regex operator, and a pattern (${x#p}, ${x%p},
// ${x/p/r}) is no word: zsh expands no =name in either. A replacement, a
// default and an = outside [[ ]] are read; ${x:-=}name is =name.
func TestZshEqualsReaderOperatorsAndPatterns(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{`[[ $x =~ ^v ]] && [[ a == b || $y =~ z ]]`, nil},
		{`test ls =~ l`, []string{"~"}},
		{`[[ =ls == /bin/ls ]]`, []string{"ls"}},
		{`echo ${kv%%=*} ${kv#*=} ${x/=ls/y} ${x:#=a} ${x//=b/c}`, nil},
		{`echo ${kv%%=*}=${kv#*=}`, []string{"…"}},
		{`echo ${x/a/=ls} ${x:-=}ls`, []string{"ls", "ls"}},
	} {
		if got, _ := readZsh(c.text, true); !slices.Equal(got, c.want) {
			t.Errorf("%q: refs %q, want %q", c.text, got, c.want)
		}
	}
}

// A PATH change gives PathFolder each folder it adds that the read can
// place, and sets PathEdit for one it cannot; hash -d is no table edit;
// eval's words are read joined; getopts names its second word; a program
// named at run time given name=value may be hash.
func TestZshEqualsReaderChanges(t *testing.T) {
	for _, c := range []struct {
		text    string
		folders []string
		path    bool
		table   bool
		runtime bool
	}{
		{text: `export PATH=/opt/homebrew/bin:$PATH`, folders: []string{"/opt/homebrew/bin"}},
		{text: `export PATH="$HOME/go/bin:${PATH}"`, folders: []string{"/u/go/bin"}},
		{text: `PATH+=:~/.local/bin`, folders: []string{"/u/.local/bin"}},
		{text: `path=(node_modules/.bin $path); path[1]=/x`, folders: []string{"/r/node_modules/.bin", "/x"}},
		{text: `PATH=/a::/b`, folders: []string{"/a", "/r", "/b"}},
		{text: `eval path=\(/e /f\)`, folders: []string{"/e", "/f"}},
		{text: `export PATH="$PWD/bin:$PATH"`, path: true},
		{text: `export PATH=$(go env GOPATH)/bin:$PATH`, path: true},
		{text: `PATH=~other/bin:$PATH`, path: true},
		{text: `cd /tmp; PATH=bin:$PATH`, folders: []string{"/r/bin"}, path: true},
		{text: `HOME=/tmp; PATH=~/bin:$PATH`, folders: []string{"/u/bin"}, path: true},
		{text: `PATH[1,3]=/x`, path: true},
		{text: `PATH=$(x):$PATH; PATH=/b:$PATH; PATH=/b:$PATH`, folders: []string{"/b"}, path: true},
		{text: `while getopts "$OPTS" opt; do :; done`},
		{text: `getopts ab $name`, path: true},
		{text: `hash -d code=~/Code; hash -dL`},
		{text: `hash -v zz=/x`, table: true},
		{text: `eval hash zz=/x`, table: true},
		{text: `eval commands\[zz\]=/x`, table: true},
		{text: `eval eval hash zz=/x`, table: true},
		{text: `e=eval; $e 'hash zz=/x'`, table: true},
		{text: `eval 'x=y' eval 'x=y' eval 'x=y'`},
		{text: `h=hash; $h zz=/x`, table: true, runtime: true},
		{text: `$h zz=/x`, runtime: true},
		{text: `${MAKE:-make} PREFIX=/usr`, runtime: true},
	} {
		var folders []string
		r := ZshEqualsReader{MaxName: 64, Visit: func(ZshEqualsRef) bool { return false }, Home: "/u", Cwd: "/r",
			PathFolder: func(dir string) bool { folders = append(folders, dir); return true }}
		f := r.Read(c.text, true)
		if !slices.Equal(folders, c.folders) || f.PathEdit != c.path || f.TableEdit != c.table || f.RuntimeTableEdit != c.runtime {
			t.Errorf("%q: folders %q PathEdit %v TableEdit %v RuntimeTableEdit %v, want %q %v %v %v", c.text, folders, f.PathEdit, f.TableEdit,
				f.RuntimeTableEdit, c.folders, c.path, c.table, c.runtime)
		}
	}
}

// Code zsh runs from a value or a file is read: zsh's functions and
// aliases tables, a git -c alias, a file the text writes and then runs in
// zsh, and every = once a value may be expanded as if unquoted.
func TestZshEqualsReaderCodeInValuesAndFiles(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{`functions[f]='eval "$1"'; f 'rm =openbox'`, []string{"openbox", "openbox"}},
		{`aliases[q]='rm =openbox'`, []string{"openbox", "openbox"}}, // read again for the alias it defines
		{`git -c alias.x='!zsh -fc "rm =openbox"' x`, []string{"openbox"}},
		{`git -c alias.x='!rm =openbox' x`, nil},
		{`printf 'rm =openbox' > t.zsh; source t.zsh`, []string{"openbox"}},
		{`printf 'rm =openbox' > t2; zsh -f < t2`, []string{"openbox"}},
		{`printf 'rm =openbox' > notes.txt; source ~/.zshrc`, nil},
		{`setopt GLOB_SUBST; x='=openbox'`, []string{"openbox"}},
		{`x='=openbox'; echo "$x"`, nil},
	} {
		if got, _ := readZsh(c.text, true); !slices.Equal(got, c.want) {
			t.Errorf("%q: refs %q, want %q", c.text, got, c.want)
		}
	}
}

// A one-command assignment (PATH=dir cmd, HOME=dir cmd) changes where
// =name looks only for code cmd runs: zsh 5.9 says zzprog not found for
// PATH=$PWD/d:$PATH echo =zzprog and for a later echo =zzprog, and finds it
// for eval, a function, a nested zsh and a plain assignment.
func TestZshEqualsReaderPrefixAssignments(t *testing.T) {
	for _, c := range []struct {
		text    string
		folders []string
		path    bool
	}{
		{text: `PATH=/x eslint .`},
		{text: `PATH="$(npm bin):$PATH" eslint . && echo $k=$v`},
		{text: `PATH=$GOPATH/bin:$PATH golangci-lint run; echo $k=$v`},
		{text: `cd frontend && PATH=node_modules/.bin:$PATH eslint .`},
		{text: `HOME=/tmp/h npm test; PATH=~/bin:$PATH`, folders: []string{"/u/bin"}},
		{text: `PATH=/x; ls`, folders: []string{"/x"}},
		{text: `PATH=$X; ls`, path: true},
		{text: `PATH=$X eval 'ls'`, path: true},
		{text: `PATH=$X builtin eval 'ls'`, path: true},
		{text: `f() { ls; }; PATH=$X f`, path: true},
		{text: `PATH=$X zsh -fc 'ls'`, path: true},
		{text: `PATH=$X sudo zsh -fc 'ls'`, path: true},
		{text: `PATH=$X $cmd`, path: true},
		{text: `PATH=/x eval 'ls'`, folders: []string{"/x"}},
		{text: `HOME=/tmp/h eval 'ls'; PATH=~/bin:$PATH`, folders: []string{"/u/bin"}, path: true},
		{text: `path=(/x $path) ls`, folders: []string{"/x"}},
	} {
		var folders []string
		r := ZshEqualsReader{MaxName: 64, Visit: func(ZshEqualsRef) bool { return false }, Home: "/u", Cwd: "/r",
			PathFolder: func(dir string) bool { folders = append(folders, dir); return true }}
		f := r.Read(c.text, true)
		if !slices.Equal(folders, c.folders) || f.PathEdit != c.path {
			t.Errorf("%q: folders %q PathEdit %v, want %q %v", c.text, folders, f.PathEdit, c.folders, c.path)
		}
	}
}

// GLOB_SUBST counts where the text turns it on, in any of zsh's spellings,
// or where the text names both the options table and the option (any of the
// builtins that set a name may set options[globsubst]); not where it turns
// it off or only names the option: each refused form prints /bin/ls for
// x='=ls'; echo $x in zsh 5.9, each other =ls.
func TestZshEqualsReaderGlobSubstForms(t *testing.T) {
	on := []string{
		`setopt globsubst; echo "$k=$v"`,
		`setopt GLOB_SUBST; echo "$k=$v"`,
		`setopt local_options glob_subst; echo "$k=$v"`,
		`set -o glob_subst; echo "$k=$v"`,
		`set +o noglobsubst; echo "$k=$v"`,
		`unsetopt noglobsubst; echo "$k=$v"`,
		`options[globsubst]=on; echo "$k=$v"`,
		`zsh -f -o globsubst -c 'echo "$k=$v"'`,
		`zsh -f --glob-subst -c 'echo "$k=$v"'`,
		`eval 'setopt globsubst'; echo "$k=$v"`,
		`f() { setopt localoptions globsubst; echo "$k=$v"; }`,
		`setopt $opt; echo "$k=$v"`,
		"#!/bin/zsh -o globsubst\necho \"$k=$v\"",
		// Any text that names both the options table and the option.
		`: ${options[globsubst]::=on}; echo "$k=$v"`,
		`: ${options[GLOB_SUBST]:=on}; echo "$k=$v"`,
		`printf -v "options[globsubst]" on; echo "$k=$v"`,
		`print -v 'options[glob_subst]' on; echo "$k=$v"`,
		`set -A options globsubst on; echo "$k=$v"`,
		`read -A options <<< 'globsubst on'; echo "$k=$v"`,
		`typeset -A OPTIONS; options+=(GlobSubst on); echo "$k=$v"`,
	}
	off := []string{
		`setopt no_glob_subst; echo "$k=$v"`,
		`emulate -L zsh; setopt local_options no_glob_subst; echo "$k=$v"`,
		`unsetopt globsubst; echo "$k=$v"`,
		`set +o globsubst; echo "$k=$v"`,
		`grep -rn GLOB_SUBST docs; echo "$k=$v"`,
		`[[ -o globsubst ]] && echo "$k=$v"`,
		`echo setopt globsubst; echo "$k=$v"`,
		`git commit -m 'setopt globsubst'; echo "$k=$v"`,
	}
	for _, text := range on {
		if got, _ := readZsh(text, true); !slices.Contains(got, "…") {
			t.Errorf("%q: refs %q, want the quoted $k=$v read", text, got)
		}
	}
	for _, text := range off {
		if got, _ := readZsh(text, true); len(got) != 0 {
			t.Errorf("%q: refs %q, want none", text, got)
		}
	}
}

// read's option values are no names (read -t $T x, read -u $fd x, as zsh
// 5.9 reads them), and zsh's other builtins that set a name given after an
// option (zformat -f, strftime -s, zstat -A) or as a word (getln) do set
// it.
func TestZshEqualsReaderNameSetters(t *testing.T) {
	for _, c := range []struct {
		text string
		path bool
	}{
		{`read -r -t $T x`, false},
		{`read -rt $T x`, false},
		{`read -u $fd -r line`, false},
		{`read -d $D -k $N x`, false},
		{`read -t 5 PATH`, true},
		{`read -t $T $n`, true},
		{`read $n`, true},
		{`zformat -f PATH /x`, true},
		{`zformat -a path : a:b`, true},
		{`zformat -f $n /x`, true},
		{`zformat -F x y`, false},
		{`getln PATH`, true},
		{`strftime -s PATH %s 0`, true},
		{`strftime %s 0`, false},
		{`zstat -A path f`, true},
	} {
		if _, f := readZsh(c.text, true); f.PathEdit != c.path {
			t.Errorf("%q: PathEdit %v, want %v", c.text, f.PathEdit, c.path)
		}
	}
}

// The reader never panics and always ends, on any text, and what it gives
// holds: no ref's name is longer than MaxName, the refs are bounded by the
// text and the read's work budget, every folder it gives is absolute and
// clean, and a second read of the same text gives the same.
func FuzzZshEqualsRead(f *testing.F) {
	for _, seed := range []string{
		`rm =openbox`, `eval "rm =\$x"`, `echo 'a=b' | zsh`, "cat <<'E' | zsh\n=a\nE\n", `f() { eval "$1"; }; f 'x=y'`,
		`${x:-${y:-=a}}`, `$(( a==$b ))`, `ls *(e:'x=y':)`, `script /dev/null -c 'x=y'`, `"$(`, `'`, `\`, `${(P)n::=x}`,
		`a]=a]=`, `x=(a b`, `case x in a) =b;; esac`, `$x:e:e=a`, `$~^=u=a`,
		`export PATH="$HOME/x:$PATH"`, `path=(a $path)`, `hash -d a=b; [[ x =~ y ]]`, `eval hash a=b`, `h=hash; $h a=b`,
		`functions[f]='rm =a'`, `printf x > t; source t`, `setopt globsubst`, `${x#=a}=${y/=b/=c}`, `db:seed=$x`,
		`PATH=$x eval 'a=b'`, `HOME=/h PATH=~/b f`, `set +o noglob_subst`, `options[$k]=on`, `read -rt $T x`, `zformat -f PATH a`,
	} {
		f.Add(seed, true)
	}
	f.Fuzz(func(t *testing.T, text string, zsh bool) {
		maxName := 1 + len(text)%64
		read := func() ([]string, []string, ZshEqualsFacts) {
			var refs, folders []string
			r := ZshEqualsReader{MaxName: maxName, Home: "/u", Cwd: "/r"}
			r.Visit = func(ref ZshEqualsRef) bool {
				if len(ref.Name) > maxName {
					t.Fatalf("a ref of %d bytes past MaxName %d", len(ref.Name), maxName)
				}
				refs = append(refs, string(ref.Name))
				return false
			}
			r.PathFolder = func(dir string) bool {
				if !strings.HasPrefix(dir, "/") || path.Clean(dir) != dir {
					t.Fatalf("a folder %q that is not absolute and clean", dir)
				}
				folders = append(folders, dir)
				return len(folders) < 8
			}
			return refs, folders, r.Read(text, zsh)
		}
		refs, folders, facts := read()
		if bound := (zshWorkFactor+4)*len(text) + zshWorkSlack; len(refs) > bound {
			t.Fatalf("%d refs from %d bytes", len(refs), len(text))
		}
		refs2, folders2, facts2 := read()
		if !slices.Equal(refs, refs2) || !slices.Equal(folders, folders2) || facts != facts2 {
			t.Fatalf("two reads differ: %q %q %+v, then %q %q %+v", refs, folders, facts, refs2, folders2, facts2)
		}
	})
}

func TestZshSimpleScriptMatchesLexer(t *testing.T) {
	for _, input := range []string{"", " \t", "x=y", "PATH=bin", "path=bin", "HOME=here", "commands=foo", "aliases=f", "options=globsubst", "x=", "  $1\t", "$tool", "$other", strings.Repeat("a", maxNameRun-1) + "=v"} {
		for _, zsh := range []bool{false, true} {
			read := func(fast bool) (*zshReading, []string, []string) {
				var folders, refs []string
				r := &ZshEqualsReader{MaxName: 64, Cwd: "/work", Home: "/home/dev",
					PathFolder: func(p string) bool { folders = append(folders, p); return true },
					Visit:      func(ref ZshEqualsRef) bool { refs = append(refs, string(ref.Name)); return false },
				}
				z := &zshReading{r: r, budget: zshWorkSlack, vars: map[string]string{"tool": "eval"}}
				l := zshLexer{s: input, z: z, zsh: zsh, depth: 1}
				if fast {
					if !l.simpleScript() {
						t.Fatalf("%q missed short script", input)
					}
				} else {
					l.code(0)
				}
				z.r = nil
				return z, folders, refs
			}
			a, af, ar := read(true)
			b, bf, br := read(false)
			if !reflect.DeepEqual(a, b) || !slices.Equal(af, bf) || !slices.Equal(ar, br) {
				t.Errorf("%q (zsh %v): short %+v %v %v; full %+v %v %v", input, zsh, a, af, ar, b, bf, br)
			}
		}
	}
	for _, input := range []string{"$x=v", "$x; next", "x==tool", "x='abc'", "x=$v", "2x=v", "x+=v", strings.Repeat("a", maxNameRun) + "=v"} {
		if (&zshLexer{s: input}).simpleScript() {
			t.Errorf("%q must use the full lexer", input)
		}
	}
}
