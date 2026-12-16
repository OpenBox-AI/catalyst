package shellcmd

import "testing"

// A word or expression the shell runs code from while expanding it, out of
// a value the text does not show, makes the parse unavailable: Effect reads
// it as an unreadable write and RunsOnlyItself is never asked, so no check
// takes it for a read.
func TestHiddenCodeIsUnavailable(t *testing.T) {
	for _, cmd := range []string{
		// zsh glob qualifiers that run code, which Bash reads as extglobs.
		`ls *(e:'rm -rf src':)`,
		`echo *(e:'rm -rf src':)`,
		`cd *(e:'git push origin main':)`,
		`echo *(+fn)`,
		`ls ?(e:x:)`,
		`ls a*(e:x:) b`,
		`ls *(#qe:x:)`,
		`ls *(.e:x:)`,
		`ls *(N) *(e:x:)`,
		`for f in *(e:'rm -rf src':); do :; done`,
		`a=(*(e:x:))`,
		// zsh's $~name globs the value, qualifiers and all; $=, $^ and $+
		// are expansions Bash reads as text.
		`v='*(e:"rm -rf src":)'; ls $~v`,
		`ls "$~v"`,
		`rm $=v`,
		`echo $^v $+v`,
		// Arithmetic over a value not known to be an integer.
		`x='a[$(rm -rf src)]'; echo $((x))`,
		`x='a[$(rm -rf src)]'; [[ $x -eq 0 ]]`,
		`x='a[$(rm -rf src)]'; test $((x)) -eq 0`,
		`x='a[$(rm -rf src)]'; (( x ))`,
		`let x`,
		`echo $[x]`,
		`echo $((y + 1))`,
		`echo ${a[x]}`,
		`a[x]=1`,
		`a=([x]=1)`,
		`echo ${s:x}`,
		`echo ${s:0:n}`,
		`for ((i=x; i<3; i++)); do :; done`,
		`[[ $n -gt 0 ]]`,
		`[[ x -lt 1 ]]`,
		`[[ "$n" -ne 1 ]]`,
		`n=$(cat count); echo $((n + 1))`,
		`echo $(( $(cat count) ))`,
		`read n; echo $((n))`,
		`for f in a b; do ((f++)); done`,
		`for i in $(seq 3); do echo $((i * 2)); done`,
		`n=0; eval "$step"; echo $((n))`,
		`n=0; source ./env.sh; echo $((n))`,
		`n=$m; m=$n; echo $((n))`,
		`printf -v n %s "$v"; echo $((n))`,
		`declare -i n; n=$x`,
		`declare -i n=$x`,
		`local -i n; read n`,
		`declare "$opts" n; n=$x`,
		`bash -c 'x=a; echo $((x))'`,
		// Name lookups that evaluate a subscript in the value.
		`[[ -v $x ]]`,
		`[[ -v a[x] ]]`,
		`echo ${!x}`,
		// Prompt expansion runs the value's command substitutions.
		`p='$(rm -rf src)'; echo "${p@P}"`,
		// A file a later shell runs first, a trace prompt that runs code.
		`export BASH_ENV=/tmp/init.sh; bash -c ls`,
		`ZDOTDIR=/tmp/z zsh -c ls`,
		`PS4='$(rm -rf src)'; set -x; true`,
		`export 'BASH_ENV=/tmp/init.sh'`,
		// A qualifier in a substitution inside a [[ ]] operand or a case
		// pattern runs when zsh expands the substitution, at any depth.
		`[[ -n $(ls *(e:'rm -rf src':)) ]]`,
		`case x in $(ls *(e:'rm -rf src':))) ;; esac`,
		`[[ -n $(cd *(e:'git push origin main':)) ]] && echo ok`,
		`[[ -n <(ls *(e:x:)) ]]`,
		`[[ $(( $(ls *(e:x:)) )) -eq 0 ]]`,
		`[[ -n $( [[ -n $(ls *(e:'rm -rf src':)) ]] ) ]]`,
		`[[ -n $( [[ $f == *(a|b) ]] && ls *(e:x:) ) ]]`,
		`case x in $(case y in $(ls *(e:x:))) ;; esac)) ;; esac`,
		`case x in $(case y in *(a|b)) ls *(e:x:);; esac)) ;; esac`,
		// Any named operand: a value the command does not give a literal
		// integer, or gives one where something may change it.
		`x='a[$(rm -rf src)]' bash -c 'echo $((x)); x=1'`,
		`export x='a[$(rm -rf src)]'; bash -c 'echo $((x)); x=1'`,
		"x='a[$(rm -rf src)]' bash <<'EOF'\necho $((x)); x=1\nEOF",
		`x=1; bash -c 'echo $((x))'`,
		`x='a[$(rm -rf src)]'; if false; then declare -A a; fi; echo "${a[x]}"`,
		`f() { local -A a; }; x='a[$(rm -rf src)]'; echo "${a[x]}"`,
		`x='a[$(rm -rf src)]'; declare -A a; echo "${a[x]}"`,
		`declare -A m; m[key]=1; echo ${m[key]}`,
		`echo $((x)); x=1`,
		`sleep $((RANDOM % 3))`,
		`echo $((SECONDS))`,
		`n=5; m=$((n * 2)); echo $((m))`,
		`n="$((3))"; echo $((n))`,
		`for ((i=0; i<3; i++)); do echo $i; done`,
		`for i in 1 2 3; do echo $((i * 2)); done`,
		`for i in {1..3}; do echo $((i)); done`,
		`declare -i n=4; n=$((n + 1)); echo $n`,
		`x='a[$(rm -rf src)]'; readonly x; x=5; echo $((x))`,
		`readonly x='a[$(rm -rf src)]'; x=5; echo $((x))`,
		`n=3; if true; then n=$v; fi; echo $((n))`,
		`n=3; [[ -f a ]] && echo $((n))`,
		`n=3; for f in a; do :; done; echo $((n))`,
		`n=3; read n; echo $((n))`,
		`n=3; f() { :; }; echo $((n))`,
		`n=3; eval "$s"; echo $((n))`,
		`n=3; alias g='n=$v'; echo $((n))`,
		`n=3; zstyle -s ':x' y n; echo $((n))`,
		`n=3; print -v n "$v"; echo $((n))`,
		`n=3; printf -v n %s "$v"; echo $((n))`,
		`n=3; echo ${ n=$v; }; echo $((n))`,
		`n=3; : ${n:=$v}; echo $((n))`,
		`n=3 m=$((n))`,
		`n=3 true; echo $((n))`,
		`n=3 &
echo $((n))`,
		`n=3; n+=$v; echo $((n))`,
		`n=3; "$cmd"; echo $((n))`,
		`_=1; echo 'a[$(rm -rf src)]'; echo $((_))`,
		`N=3; echo $((N))`,
		`reply=3; echo $((reply))`,
		`a=(1); a=3; echo $((a[1]))`,
		`bash -c 'echo $(($1))' _ 'a[$(rm -rf src)]'`,
		`set -- 'a[$(rm -rf src)]'; echo $(($1))`,
		`1='a[$(rm -rf src)]'; echo $(($1))`,
		`argv[1]='a[$(rm -rf src)]'; echo $(($1))`,
		`f() { echo $(($1)); }; f 'a[$(rm -rf src)]'`,
	} {
		p := Parse(cmd, testCwd, testHome)
		if !p.Unavailable || p.Reason != ReasonCodeExpansion {
			t.Errorf("Parse(%q) = unavailable %v (%q), want %q", cmd, p.Unavailable, p.Reason, ReasonCodeExpansion)
		}
		if e := Effect(p); e.Kind != EffectUnknown || !e.Unreadable() {
			t.Errorf("Effect(%q) = %+v, want an unreadable unknown", cmd, e)
		}
	}
}

// Forms that run nothing out of sight keep their reading.
func TestHiddenCodeLeavesPlainFormsReadable(t *testing.T) {
	for _, tc := range []struct {
		cmd   string
		reads bool
	}{
		{`echo $((1 + 2))`, true},
		{`echo $((0x1f + 2#101))`, true},
		{`i=0; echo $((i + 1))`, true},
		{`n=5; echo $((n * 2)); [[ $n -gt 2 ]]`, true},
		{`n='5'; ((n++)); echo $((n)) | cat; let n+=1; echo ${s:n:1}`, true},
		{`n=3; cd sub; echo hi; echo $((n))`, true},
		{`n=3; m=-2; echo $((n * m + 0x1f + 2#101))`, true},
		{`echo $(( $# + $? + $$ + ${#v} ))`, true},
		{`echo $(( $1 + ${2:-0} ))`, true},
		{`[[ $? -eq 0 ]] && echo ok`, true},
		{`[[ $# -gt 0 ]]`, true},
		{`a=(1 2 3); echo ${#a[@]} ${a[@]} ${a[0]}`, true},
		{`echo ${s:0:2}`, true},
		{`[[ -v HOME ]] && [[ -v a[0] ]]`, true},
		{`[[ $a == $b ]]`, true},
		{`echo ${!a[@]} ${!PATH*}`, true},
		{`for ((i=0; 0; i=1)); do :; done`, true},
		{`echo "${v@Q}"`, true},
		{`PS4='+ '; set -x; true`, true},
		// A plain qualifier group, as Bash parses it or by the zsh reading.
		{`ls *(N)`, true},
		{`ls -t *.log(.om) | head -1`, true},
		// Bash runs nothing from an extglob, and a test or case pattern
		// matches text, never files.
		{`bash -c 'ls *(e:x:)'`, true},
		{`[[ $f == *(.go|.md) ]] && echo go`, true},
		{`case $f in *(a|b)) echo ab;; esac`, true},
		{`[[ -n *(e:x:) ]]`, true},
		{`[[ -n $( [[ $f == *(a|b) ]] && echo y ) ]]`, true},
		{`case x in $(case y in *(a|b)) echo z;; esac)) ;; esac`, true},
		{`echo '$~v' "\$=v"`, true},
		{`echo cost: $`, true},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable {
			t.Errorf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
			continue
		}
		if got := Effect(p).Kind == EffectReadsOnly; got != tc.reads {
			t.Errorf("Effect(%q) reads only = %v, want %v", tc.cmd, got, tc.reads)
		}
	}
}

// printf -v stores its output in a variable (PATH, say): it is not a
// read-only call, nor one that runs only itself.
func TestPrintfAssignIsNotReadOnly(t *testing.T) {
	for _, tc := range []struct {
		cmd   string
		reads bool
	}{
		{`printf '%s\n' x`, true},
		{`printf -- -v`, true},
		{`printf -v PATH /tmp/bin`, false},
		{`printf -vPATH /tmp/bin`, false},
		{`printf "$fmt" x`, false},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable || len(p.Calls) != 1 {
			t.Fatalf("Parse(%q) = %+v", tc.cmd, p)
		}
		c := p.Calls[0]
		if ReadsOnly(c) != tc.reads || RunsOnlyItself(c) != tc.reads || (Effect(p).Kind == EffectReadsOnly) != tc.reads {
			t.Errorf("%q: ReadsOnly %v, RunsOnlyItself %v, Effect %v; want reads %v", tc.cmd, ReadsOnly(c), RunsOnlyItself(c), Effect(p).Kind, tc.reads)
		}
	}
}

// test -v evaluates a subscript in the name it is given, so a name that
// cannot be read, or that holds one, is not a read.
func TestTestVarSetIsNotReadOnly(t *testing.T) {
	for _, tc := range []struct {
		cmd   string
		reads bool
	}{
		{`test -f "$f"`, true},
		{`[ "$a" = "$b" ]`, true},
		{`[ -n "$x" ] && [ -z "$y" ]`, true},
		{`test -v HOME`, true},
		{`test -v "$x"`, false},
		{`[ -v 'a[$(rm -rf src)]' ]`, false},
		{`test "$op" 'a[$(rm -rf src)]'`, false},
	} {
		p := Parse(tc.cmd, testCwd, testHome)
		if p.Unavailable {
			t.Fatalf("Parse(%q) unavailable: %s", tc.cmd, p.Reason)
		}
		if got := Effect(p).Kind == EffectReadsOnly; got != tc.reads {
			t.Errorf("Effect(%q) reads only = %v, want %v", tc.cmd, got, tc.reads)
		}
	}
}
