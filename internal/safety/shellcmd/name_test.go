package shellcmd

import "testing"

// A command word reads as the program it runs, whatever case or suffix or path
// style it is written in: a case-insensitive disk runs GIT as git, and a
// Windows path or .exe names the same program.
func TestCallNameIsFolded(t *testing.T) {
	for cmd, want := range map[string]string{
		`GIT reset --hard`:                                    "git",
		`Git reset --hard`:                                    "git",
		`git.exe reset --hard`:                                "git",
		`GIT.EXE reset --hard`:                                "git",
		`git.cmd reset --hard`:                                "git",
		`git.bat reset --hard`:                                "git",
		`git.com reset --hard`:                                "git",
		`/usr/bin/GIT reset --hard`:                           "git",
		`"C:\Program Files\Git\bin\git.exe" reset --hard`:     "git",
		`'C:\Program Files\Git\cmd\GIT.EXE' push --force o m`: "git",
		`C:/Program\ Files/Git/bin/git.exe reset --hard`:      "git",
		`sudo GIT reset --hard`:                               "git",
		`env FOO=1 GIT.exe reset --hard`:                      "git",
		`RM -rf x`:                                            "rm",
		`rm.exe -rf x`:                                        "rm",
		`git`:                                                 "git",
		`./run.sh`:                                            "run.sh",
		`python3.11 -c pass`:                                  "python3.11",
		`dir/`:                                                "dir",
	} {
		p := Parse(cmd, "/Users/dev/repo", "/Users/dev")
		if p.Unavailable || len(p.Calls) == 0 {
			t.Fatalf("%q: unavailable (%s)", cmd, p.Reason)
		}
		if got := p.Calls[len(p.Calls)-1].Name; got != want {
			t.Errorf("%q: Name = %q, want %q", cmd, got, want)
		}
	}
}

// The folded name carries into the flags: GIT reset --hard has the hard flag
// and a git subcommand, the same as git reset --hard.
func TestFoldedGitParsesAsGit(t *testing.T) {
	for _, cmd := range []string{`GIT reset --hard`, `git.exe reset --hard`, `"C:\Program Files\Git\bin\git.exe" reset --hard`} {
		c := Parse(cmd, "/Users/dev/repo", "/Users/dev").Calls[0]
		if len(c.Operands) == 0 || c.Operands[0] != "reset" || !c.Flags["hard"] {
			t.Errorf("%q: operands %v flags %v", cmd, c.Operands, c.Flags)
		}
	}
	c := Parse(`GIT -C ../other reset --hard`, "/Users/dev/repo", "/Users/dev").Calls[0]
	if c.Cwd != "/Users/dev/other" {
		t.Errorf("-C under an upper-case name: Cwd = %q", c.Cwd)
	}
}

// A wrapper in another case is still a wrapper: sudo, env and a nested shell.
func TestFoldedWrappersStillStrip(t *testing.T) {
	for _, cmd := range []string{`SUDO git reset --hard`, `ENV git reset --hard`, `Bash -c 'git reset --hard'`, `bash.exe -c "git reset --hard"`} {
		p := Parse(cmd, "/Users/dev/repo", "/Users/dev")
		if p.Unavailable {
			t.Fatalf("%q: unavailable", cmd)
		}
		last := p.Calls[len(p.Calls)-1]
		if last.Name != "git" || len(last.Operands) == 0 || last.Operands[0] != "reset" {
			t.Errorf("%q: last call %+v", cmd, last)
		}
	}
}

func TestPushdTracksTheDirectoryAndPopdForgetsIt(t *testing.T) {
	for cmd, want := range map[string]string{
		`pushd /Users/dev/other && git reset --hard`:     "/Users/dev/other",
		`pushd ../other && git reset --hard`:             "/Users/dev/other",
		`cd /Users/dev/other && git reset --hard`:        "/Users/dev/other",
		`pushd sub >/dev/null && git reset --hard`:       "/Users/dev/repo/sub",
		`pushd && git reset --hard`:                      "",
		`pushd +1 && git reset --hard`:                   "",
		`pushd -n /Users/dev/other && git reset --hard`:  "",
		`pushd /Users/dev/other; popd; git reset --hard`: "",
		`popd && git reset --hard`:                       "",
		`pushd $X && git reset --hard`:                   "",
	} {
		p := Parse(cmd, "/Users/dev/repo", "/Users/dev")
		if p.Unavailable {
			t.Fatalf("%q: unavailable (%s)", cmd, p.Reason)
		}
		var git *Call
		for i := range p.Calls {
			if p.Calls[i].Name == "git" {
				git = &p.Calls[i]
			}
		}
		if git == nil {
			t.Fatalf("%q: no git call", cmd)
		}
		if git.Cwd != want {
			t.Errorf("%q: git runs in %q, want %q", cmd, git.Cwd, want)
		}
	}
}

func TestPushdAndPopdHaveNoEffectOnFiles(t *testing.T) {
	for _, cmd := range []string{`pushd /tmp`, `popd`} {
		p := Parse(cmd, "/Users/dev/repo", "/Users/dev")
		if got := CallEffect(p.Calls[0]); got.Kind == EffectUnknown {
			t.Errorf("%q: effect unknown", cmd)
		}
	}
}
