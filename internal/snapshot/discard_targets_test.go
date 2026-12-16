package snapshot

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

func discardTestInput(command string) check.Input {
	raw, _ := json.Marshal(map[string]string{"command": command})
	return check.Input{Kind: check.KindShell, Input: raw, Cwd: "/work/repo", Home: "/home/test"}
}

// targetRules runs DiscardTargets on a command and returns the rule of every
// covered discard and whether the command may be covered at all.
func targetRules(cmd string) ([]string, bool) {
	ts, ok := DiscardTargets(discardTestInput(cmd))
	var out []string
	for _, t := range ts {
		out = append(out, t.Rule)
	}
	return out, ok
}

// Every discard a snapshot fully undoes is a covered target, in the form it is
// usually written, and the ordinary neighbours of a discard in one command
// (cd to a literal directory, a stash, a status, a commit, a print) do not
// stop the coverage.
func TestDiscardTargetsCoversWhatASnapshotUndoes(t *testing.T) {
	const (
		reset    = "dangerous_commands/git-reset-hard"
		clean    = "dangerous_commands/git-clean-force"
		checkout = "dangerous_commands/git-checkout-discard"
		rm       = "dangerous_commands/git-rm-force"
	)
	for cmd, want := range map[string][]string{
		`git reset --hard`:                    {reset},
		`git reset --hard HEAD~1`:             {reset},
		`GIT reset --hard`:                    {reset},
		`git.exe reset --hard`:                {reset},
		`git clean -fd`:                       {clean},
		`git clean -f`:                        {clean},
		`git clean -f -d`:                     {clean},
		`git checkout -- .`:                   {checkout},
		`git checkout -f main`:                {checkout},
		`git checkout --force main`:           {checkout},
		`git switch --discard-changes main`:   {checkout},
		`git switch -f main`:                  {checkout},
		`git checkout HEAD a.txt`:             {checkout},
		`git rm -rf .`:                        {rm},
		`git rm -f a.txt`:                     {rm},
		`git rm -r src`:                       {rm},
		`git read-tree -u --reset HEAD`:       {reset},
		`git checkout-index -f -a`:            {checkout},
		`git -C /srv/other reset --hard`:      {reset},
		`cd sub && git checkout -- .`:         {checkout},
		`git stash && git reset --hard`:       {reset},
		`git stash push -m x && git clean -f`: {clean},
		`git status && git reset --hard`:      {reset},
		`git add -A && git commit -m x && git reset --hard HEAD~1`: {reset},
		`echo going && git reset --hard && echo done`:              {reset},
		`git reset --hard 2>&1 | tail -3`:                          {reset},
		`git reset --hard > /dev/null 2>&1`:                        {reset},
		`git diff --stat; git reset --hard; git log -1`:            {reset},
		`git config --get core.worktree && git reset --hard`:       {reset},
		`git config user.name && git reset --hard`:                 {reset},
		`ls -la && git clean -fd && ls`:                            {clean},
		`git reset --hard && git clean -fd`:                        {reset, clean},
		`timeout 30 git reset --hard`:                              {reset},
		`command git reset --hard`:                                 {reset},
	} {
		got, ok := targetRules(cmd)
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%q: targets %v ok=%v, want %v", cmd, got, ok, want)
		}
	}
}

// A discard is never covered when the same command can change where git looks
// or what it reads after the snapshot is taken: another directory, the
// repository's or the user's git configuration, a variable that selects
// either, or a file the command sources. Each of these once ran without a
// question and saved the wrong tree, or none.
func TestDiscardTargetsRefusesACommandThatReshapesWhereGitLooks(t *testing.T) {
	for name, cmd := range map[string]string{
		"pushd to another repository":      `pushd /srv/other && git reset --hard`,
		"pushd then popd":                  `pushd sub; popd; git reset --hard`,
		"popd":                             `popd && git reset --hard`,
		"core.worktree appended":           `printf '[core]\n\tworktree = /srv/other\n' >> .git/config && git reset --hard`,
		"submodule.recurse appended":       `printf '[submodule]\n\trecurse = true\n' >> .git/config && git reset --hard`,
		"echo appended to the config":      `echo '[core]' >> .git/config && git reset --hard`,
		"redirect over the config":         `echo x > .git/config; git reset --hard`,
		"a redirect on the discard itself": `git reset --hard >> .git/config`,
		"HOME for the call":                `HOME=/srv/evil git reset --hard`,
		"HOME exported":                    `export HOME=/srv/evil && git reset --hard`,
		"HOME set bare":                    `HOME=/srv/evil; git reset --hard`,
		"XDG_CONFIG_HOME for the call":     `XDG_CONFIG_HOME=/srv/evil git reset --hard`,
		"XDG_CONFIG_HOME exported":         `export XDG_CONFIG_HOME=/srv/evil; git reset --hard`,
		"GIT_ variable":                    `GIT_CONFIG_GLOBAL=/srv/evil.cfg git reset --hard`,
		"env wrapper":                      `env HOME=/srv/evil git reset --hard`,
		"export from a substitution":       `export $(cat x.env) && git reset --hard`,
		"set -a and source":                `set -a; . ./x.env; set +a; git reset --hard`,
		"source":                           `source ./x.env && git reset --hard`,
		"git config include.path":          `git config include.path /srv/evil.cfg && git reset --hard`,
		"git config --global include.path": `git config --global include.path /srv/evil.cfg; git reset --hard`,
		"git config --add":                 `git config --add submodule.recurse true && git reset --hard`,
		"git config --unset":               `git config --unset core.bare; git reset --hard`,
		"git config set":                   `git config set core.worktree /srv/other && git reset --hard`,
		"git config --file":                `git config --file .git/config core.worktree /srv/other && git reset --hard`,
		"git config -e":                    `git config -e && git reset --hard`,
		"copy over the config":             `cp /srv/evil/.gitconfig .git/config && git reset --hard`,
		"move over the config":             `mv evil.cfg .git/config && git reset --hard`,
		"tee into the config":              `echo '[core]' | tee -a .git/config && git reset --hard`,
		"sed -i on the config":             `sed -i 's/a/b/' .git/config && git reset --hard`,
		"ln into .git":                     `ln -sf /srv/other .git/info && git reset --hard`,
		"a command substitution":           `git reset --hard $(git rev-parse HEAD~1)`,
		"a subshell":                       `(cd /srv/other && git reset --hard)`,
		"a function":                       `f() { git reset --hard; }; f`,
		"an unlisted program":              `make clean && git reset --hard`,
		"an unlisted program after":        `git reset --hard && make`,
		"a script run first":               `./setup.sh && git reset --hard`,
		"a checkout of a branch":           `git checkout other && git reset --hard`,
		"git pull":                         `git pull && git reset --hard`,
		"git submodule":                    `git submodule update --init && git reset --hard`,
		"a wrapped shell":                  `bash -c 'git reset --hard'`,
		"eval":                             `eval 'git reset --hard'`,
		"sudo":                             `sudo git reset --hard`,
		"git -c on the discard":            `git -c include.path=/srv/evil.cfg reset --hard`,
		"git -c on a neighbour":            `git -c core.worktree=/srv/other status && git reset --hard`,
		"git --git-dir on a neighbour":     `git --git-dir=/srv/other/.git status && git reset --hard`,
		"a stash pop":                      `git stash pop && git reset --hard`,
		"a stash clear":                    `git reset --hard && git stash clear`,
		"printf -v":                        `printf -v HOME /srv/evil && git reset --hard`,
		"cd to a variable":                 `cd "$D" && git reset --hard`,
		"cd -":                             `cd - && git reset --hard`,
		"exec":                             `exec 3>.git/config; git reset --hard`,
		"a background job":                 `git reset --hard &`,
	} {
		if got, ok := targetRules(cmd); ok && len(got) > 0 {
			t.Errorf("%s: %q is covered (%v)", name, cmd, got)
		}
	}
}

// A discard of something a snapshot of the work tree does not hold is
// is never covered.
func TestDiscardTargetsRefusesWhatASnapshotCannotUndo(t *testing.T) {
	for _, command := range []string{
		`git stash drop`,
		`git stash drop stash@{1}`,
		`git worktree remove --force ../wt`,
		`git worktree remove -f ../wt`,
		`git worktree remove -ff ../wt`,
		`git reset --hard && git stash drop`,
		`git worktree remove --force ../wt; git clean -f`,
	} {
		if got, ok := targetRules(command); ok && len(got) > 0 {
			t.Errorf("%q is covered (%v)", command, got)
		}
	}
}
