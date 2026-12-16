package shellcmd

import "testing"

// RunsOnlyItself lists programs that run nothing else; every other program,
// and a listed one invoked so that it may, is not one.
func TestRunsOnlyItself(t *testing.T) {
	for command, want := range map[string]bool{
		"cat README.md":                        true,
		"head -5 a.txt":                        true,
		"grep -rn x internal":                  true,
		"rg -n x":                              true,
		"ls -la":                               true,
		"cd sub":                               true,
		"echo hi":                              true,
		"printf '%s' x":                        true,
		"jq .name package.json":                true,
		"diff a b":                             true,
		"sed -n 1p f":                          true,
		"sed -i 's/a/b/' f":                    true,
		"git status":                           true,
		"git --no-pager log -1":                true,
		"git commit -m \"$msg\"":               true,
		"git add .":                            true,
		"go build ./...":                       true,
		"go vet ./...":                         true,
		"timeout 5 ls":                         true,
		"LC_ALL=C sort f":                      true,
		"rg --pre ./x.sh y":                    false,
		"printf -v PATH '%s' /x":               false,
		"printf $fmt":                          false,
		"sed 1e\\ date f":                      false,
		"sed 's/a/b/w out' f":                  false,
		"sed -f s.sed f":                       false,
		"awk '{print}' f":                      false,
		"find . -exec rm {} ;":                 false,
		"git -c alias.x=push x":                false,
		"git --exec-path=/tmp status":          false,
		"git rebase -x 'make' main":            false,
		"git config alias.x '!sh'":             false,
		"git x":                                false,
		"git $sub":                             false,
		"go test ./...":                        false,
		"go run .":                             false,
		"go build -toolexec ./x .":             false,
		"go build --toolexec=./x .":            false,
		"go vet -vettool=./x .":                false,
		"go build -ldflags=-extld=./x .":       false,
		"npm test":                             false,
		"make":                                 false,
		"gtimeout 5 ls":                        false,
		"tmux new-session -d ls":               false,
		"./ls":                                 false,
		"/bin/ls":                              false,
		"PATH=/tmp ls":                         false,
		"GIT_DIR=/tmp/x git status":            false,
		"python3 -m json.tool f":               false,
		"echo x | xargs cat":                   false,
		"env LC_ALL=C ls":                      false,
		"busybox ls":                           false,
		"osascript -e 'do shell script \"x\"'": false,
	} {
		p := Parse(command, testCwd, testHome)
		if p.Unavailable || len(p.Calls) == 0 {
			t.Fatalf("%q did not parse: %+v", command, p)
		}
		c := p.Calls[len(p.Calls)-1]
		if got := RunsOnlyItself(c); got != want {
			t.Errorf("RunsOnlyItself(%q) = %t, want %t", command, got, want)
		}
	}
}

func TestInertVar(t *testing.T) {
	for name, want := range map[string]bool{
		"LANG": true, "LC_ALL": true, "GOOS": true, "msg": true, "f1": true, "out_dir": true,
		"PATH": false, "path": false, "fpath": false, "precmd_functions": false, "LD_PRELOAD": false,
		"BASH_ENV": false, "GIT_DIR": false, "PAGER": false, "HOME": false, "GOFLAGS": false, "Path": false, "": false,
	} {
		if got := InertVar(name); got != want {
			t.Errorf("InertVar(%q) = %t, want %t", name, got, want)
		}
	}
}
