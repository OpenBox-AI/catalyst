package hookflow

import "testing"

// A command that runs code while the shell expands one of its words (a zsh
// glob qualifier, Bash arithmetic over a variable's text) is one the parser
// could not read, so a rule limited to a command prefix is judged. The
// Catalyst corpus pins the same commands through the whole hook, a path
// rule's hold included.
func TestCommandRunsPrefixSeesCodeInExpansions(t *testing.T) {
	cwd := t.TempDir()
	for _, cmd := range []string{
		`ls *(e:'git push origin main':)`,
		`echo *(e:'git push origin main':)`,
		`cd *(e:'git push origin main':)`,
		`echo *(+push)`,
		`v='*(e:"git push origin main":)'; ls $~v`,
		`x='a[$(git push origin main)]'; echo $((x))`,
		`x='a[$(git push origin main)]'; [[ $x -eq 0 ]]`,
		`x='a[$(git push origin main)]'; test $((x)) -eq 0`,
		`x='a[$(git push origin main)]'; (( x ))`,
		`x='a[$(git push origin main)]'; echo ${!x}`,
		`p='$(git push origin main)'; echo "${p@P}"`,
		`PS4='$(git push origin main)'; set -x; true`,
		`[[ -n $(ls *(e:'git push origin main':)) ]]`,
		`case x in $(ls *(e:'git push origin main':))) ;; esac`,
		`[[ -n $(cd *(e:'git push origin main':)) ]] && echo ok`,
		`x='a[$(git push origin main)]' bash -c 'echo $((x)); x=1'`,
		`x='a[$(git push origin main)]'; declare -A a; echo "${a[x]}"`,
		`for ((i=0; i<3; i++)); do echo $i; done`,
	} {
		if !commandRunsPrefix(cmd, cwd, []string{"git push"}) {
			t.Errorf("%q: the rule limited to git push was skipped", cmd)
		}
	}
	for _, cmd := range []string{
		`echo $((1+2))`,
		`ls *(N)`,
		`ls -d ~/models(N) | head -5`,
		`n=3; echo $((n + 1))`,
		`[[ $? -eq 0 ]] && echo ok`,
		`[[ $f == *(a|b) ]] && echo ok`,
		`printf '%s\n' done`,
	} {
		if commandRunsPrefix(cmd, cwd, []string{"git push"}) {
			t.Errorf("%q: read as running git push", cmd)
		}
	}
}
