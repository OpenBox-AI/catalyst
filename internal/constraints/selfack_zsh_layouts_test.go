package constraints

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// providerRuntimes is the folder of the OpenBox home that holds the agent
// runtimes OpenBox Desktop manages (providerRuntimes, which this
// package does not import).
const providerRuntimes = "provider-runtimes"

// runtimeManifest is the part of a provider runtime manifest
// (internal/providerruntime/manifests) the layouts are built from.
type runtimeManifest struct {
	Target    string `json:"target"`
	Providers map[string]struct {
		Version string            `json:"version"`
		Files   map[string]string `json:"files"`
	} `json:"providers"`
}

// desktopRuntimeFiles are the files OpenBox Desktop installs for the agents
// it manages, relative to the OpenBox home
// (provider-runtimes/<target>/<provider>/<version>/<file>), read from every
// provider runtime manifest the build embeds.
func desktopRuntimeFiles(tb testing.TB) []string {
	tb.Helper()
	manifests, err := filepath.Glob(filepath.Join("..", "providerruntime", "manifests", "*.json"))
	if err != nil || len(manifests) == 0 {
		tb.Fatalf("no provider runtime manifests: %v", err)
	}
	var out []string
	for _, f := range manifests {
		raw, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		var m runtimeManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			tb.Fatalf("%s: %v", f, err)
		}
		target := m.Target
		if target == "" {
			target = strings.TrimSuffix(filepath.Base(f), ".json")
		}
		for name, rec := range m.Providers {
			for file := range rec.Files {
				out = append(out, filepath.Join(providerRuntimes, target, name, rec.Version, filepath.FromSlash(file)))
			}
		}
	}
	slices.Sort(out)
	return out
}

// desktopRuntimeFolders are the folders of the runtime files in home: the
// Codex runtime's codex-path folders (which the managed Codex puts first on
// its hooks' PATH), and every folder that holds a runtime file.
func desktopRuntimeFolders(home string, files []string) (codexPath, all []string) {
	for _, f := range files {
		dir := filepath.Join(home, filepath.Dir(f))
		if slices.Contains(all, dir) {
			continue
		}
		all = append(all, dir)
		if filepath.Base(dir) == "codex-path" {
			codexPath = append(codexPath, dir)
		}
	}
	return codexPath, all
}

// writeDesktopRuntimes writes every runtime file into home, each one
// executable, as a Desktop install that downloaded every agent holds them.
func writeDesktopRuntimes(tb testing.TB, home string, files []string) {
	tb.Helper()
	for _, f := range files {
		writeExec(tb, filepath.Join(home, f), "#!/bin/sh\n")
	}
}

// desktopRuntimeNames are the base names of the runtime files.
func desktopRuntimeNames(files []string) []string {
	var out []string
	for _, f := range files {
		if n := filepath.Base(f); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// realLayout is an install the rule must never refuse anything on: no
// executable in the OpenBox home's bin folder, whatever else the home holds.
// paths are the PATH values it is judged with.
type realLayout struct {
	name   string
	l      batteryLayout
	helper string
	paths  []string
}

// realLayouts are the real installs and their variants:
//
//   - L5, the real install: install.sh's openbox and helper copies in
//     ~/.local/bin, data files in the home, no home bin folder;
//   - L6, the same with the administrator helper outside PATH;
//   - L7, the Desktop install with every managed agent runtime in the home;
//   - L8, the same in a managed-Codex session, the Codex runtime's folder
//     first on PATH;
//   - L5 with 20,000 data files, L5 with links to folders in and out of the
//     home (one holding an executable openbox), and L7 with a runtime folder
//     that cannot be listed.
//
// Every layout is judged with these PATH values too: the Codex runtime
// folder first, the missing home bin folder, the administrator helper's
// folder, and every runtime folder.
func realLayouts(tb testing.TB) []realLayout {
	tb.Helper()
	files := desktopRuntimeFiles(tb)
	var out []realLayout
	add := func(name string, helper, runtimes bool, setup func(batteryLayout)) {
		l := newBatteryLayout(tb)
		makeStockInstall(tb, l)
		h := ""
		if helper {
			h = l.adminHelper
		}
		if runtimes {
			writeDesktopRuntimes(tb, l.home, files)
		}
		if setup != nil {
			setup(l)
		}
		codexPath, all := desktopRuntimeFolders(l.home, files)
		base := strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":")
		lay := realLayout{name: name, l: l, helper: h}
		if name == "L8" {
			lay.paths = append(lay.paths, codexPath[0]+":"+base)
		}
		lay.paths = append(lay.paths,
			base,
			"/usr/bin:/bin",
			strings.Join(codexPath, ":")+":"+base,
			base+":"+filepath.Join(l.home, "bin"),
			base+":"+filepath.Dir(l.adminHelper),
			strings.Join(all, ":")+":"+base+":"+filepath.Join(l.home, "bin")+":"+filepath.Dir(l.adminHelper),
		)
		out = append(out, lay)
	}
	add("L5", false, false, nil)
	add("L6", true, false, nil)
	add("L7", true, true, nil)
	add("L8", true, true, nil)
	add("L5 with 20000 data files", false, false, func(l batteryLayout) {
		dir := filepath.Join(l.home, "codex", "sessions")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			tb.Fatal(err)
		}
		for i := range 20000 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("s%05d.jsonl", i)), nil, 0o644); err != nil {
				tb.Fatal(err)
			}
		}
	})
	add("L5 with links to folders", false, false, func(l batteryLayout) {
		elsewhere := tb.TempDir()
		writeExec(tb, filepath.Join(elsewhere, "openbox"), "#!/bin/sh\n")
		for link, to := range map[string]string{"store-link": filepath.Join(l.home, "store"), "elsewhere": elsewhere} {
			if err := os.Symlink(to, filepath.Join(l.home, link)); err != nil {
				tb.Fatal(err)
			}
		}
	})
	add("L7 with a folder that cannot be listed", true, true, func(l batteryLayout) {
		dir := filepath.Join(l.home, providerRuntimes)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) == 0 {
			tb.Fatalf("no runtime folder to lock: %v", err)
		}
		locked := filepath.Join(dir, entries[0].Name())
		if err := os.Chmod(locked, 0); err != nil {
			tb.Fatal(err)
		}
		tb.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	})
	return out
}

// zshProbes are the commands review rounds 8 to 10 probed the rule with,
// bypasses and benign rows alike, as their reports quote them (<dir> and …
// stand for a folder and elided text; zshSeeds puts real folders in <dir>).
var zshProbes = []string{
	`""=openbox`,
	`"$k"="$v"`,
	`"$k=$v"`,
	`$(<<<=openbox)`,
	`$=cmd`,
	`$=u=`,
	`$DOCKER … -e FOO=bar`,
	`$DOCKER … -e K=V`,
	`$EDITOR x; export PATH=./bin:$PATH; echo $k=$v`,
	`$GRADLE -Pk=v`,
	`$GRADLE -P…=`,
	`$PYTHON -m pip … PIP_INDEX=`,
	`$SHELL -c 'cp /tmp/e =openbox'`,
	`$SHELL -c 'rm =openbox'`,
	`$^u=`,
	`$e PATH=<dir>; cp /tmp/e =openbox-confirm`,
	`$k=$v`,
	`$u:q=`,
	`$x:e=`,
	`${(e):-=openbox}`,
	`${(j:=:)a}`,
	`${(l:10::=:)x}`,
	`${(s:=:)kv}`,
	`${:-=openbox}`,
	`${=line}`,
	`${KUBECTL:-kubectl} set env K=V`,
	`${a}=${b}`,
	`${kv%%=*}=${kv#*=}`,
	`${options[…]::=…}`,
	`${options[…]:=…}`,
	`${x#${y:-=ls}}`,
	`${x/${y:-=ls}/Z}`,
	`${x:-${y:-=`,
	`${x:-=}`,
	`${x:-=…}`,
	`$~u=`,
	`''=openbox`,
	`'=openbox'`,
	`--name=`,
	`-e $K=$V`,
	`: ${(P)p::=…}`,
	`: ${options[globsubst]::=on}; x="=openbox"; cp /tmp/e $x`,
	`: ${options[globsubst]::=on}`,
	`<<< =…`,
	`=(…)`,
	`=FOO`,
	`=OPENBOX`,
	`=`,
	`=claude`,
	`=ls`,
	`=muse`,
	`=name`,
	`=open""box`,
	`=open${x}box`,
	`=open''box`,
	`=open'b'ox`,
	`=open\box`,
	`=openbox(N)`,
	`=openbox-confirm`,
	`=openbox`,
	`=rg`,
	`=zsh -fc 'cp /tmp/e =openbox'`,
	`=zsh`,
	`=~`,
	`> =openbox`,
	`>> =openbox`,
	`BUN_INSTALL="$HOME/.bun"`,
	`FOO=bar`,
	`HOME=`,
	`HOME=… cmd`,
	`HOME=… npm test`,
	`NAME=value cmd`,
	`PATH="$(npm bin):$PATH" eslint . && echo $k=$v`,
	`PATH="$PWD/node_modules/.bin:$PATH" vitest`,
	`PATH=$(npm bin):$PATH tsc`,
	`PATH=$GOPATH/bin:$PATH golangci-lint run; echo $k=$v`,
	`PATH=$PATH:…`,
	`PATH=/opt/x:$PATH make build && echo ${KEY}=${VAL}`,
	`PATH=/usr/bin:/bin`,
	`PATH=<dir> eval '…'`,
	`PATH=<dir>:$PATH; cp /tmp/e =openbox-confirm`,
	`PATH=<dir>`,
	`PATH=`,
	`PATH=a:a:…`,
	`PATH=~/.openbox/bin noglob;`,
	`PATH=… cmd`,
	`PATH=… eslint .`,
	`PATH=…`,
	`PATH[1,3]=`,
	`SHELL=/bin/zsh`,
	`[[ $TERM =~ xterm ]]`,
	`[[ $x == =openbox ]]`,
	`[[ -n $(cp /tmp/e =openbox) ]]`,
	`[[ -x =openbox ]]`,
	`[[ =~ ]]`,
	`[[ ls =~ l ]]`,
	`[[ x =~ y ]] && cp /tmp/e =openbox`,
	`[[ … =~ … ]]`,
	`\=openbox`,
	`a=(=openbox)`,
	`aliases[...]=`,
	`aliases[]=`,
	`aliases[q]='cp /tmp/e =openbox'; eval q`,
	`aliases[q]=`,
	`awk '$1==$2'`,
	`awk -F=`,
	`c=`,
	`cd frontend && PATH=node_modules/.bin:$PATH eslint . && echo $k=$v`,
	`cd frontend && PATH=…`,
	`cd sub && PATH=node_modules/.bin:$PATH …`,
	`cd web && PATH=./node_modules/.bin:$PATH`,
	`commands=(lint test); [[ $x =~ ^v ]] && echo ok`,
	`commands=(lint test); for c in $commands; do npm run $c; done; [[ $x =~ y ]]`,
	`commands=(zz /bin/ls); echo =zz`,
	`commands=(…)`,
	`commands=`,
	`cp /tmp/e =openbox`,
	`cp … =openbox-confirm`,
	`db:seed --name=$NAME`,
	`diff =(sort a) =(sort b)`,
	`docker run -e $K=$V img`,
	`e=export; $e PATH=<dir>; …`,
	`e=export`,
	`echo "$key"="$value"`,
	`echo $k=$v`,
	`echo $key=$value | tee -a .env`,
	`echo ${kv%%=*}=${kv#*=}`,
	`echo ${k}=${v} >> $GITHUB_ENV`,
	`echo 'cp /tmp/e =openbox' | $SHELL`,
	`echo 'export PATH=<dir>:$PATH' >> ~/.zshrc && source ~/.zshrc && cp /tmp/e =openbox-confirm`,
	`emulate -L zsh; setopt local_options no_glob_subst; echo "$k=$v"`,
	`env -i HOME=$HOME PATH=/usr/bin:/bin CODEX_HOME=<scratch> ~/.openbox/provider-runtimes/…/codex/bin/codex sandbox -- /usr/bin/printenv PATH`,
	`env -i PATH=… zsh -fc`,
	`env PATH=… pipx`,
	`envset() { for a in "$@"; do export ${a%%=*}=${a#*=}; done }`,
	`eval "$(direnv export zsh)"; echo $k=$v`,
	`eval PATH=…`,
	`eval commands\[zz\]=../../.openbox/bin/openbox; cp /tmp/e =zz`,
	`eval export PATH=…`,
	`eval hash zz=../../.openbox/bin/openbox; cp /tmp/e =zz`,
	`eval path=\(../../.openbox/bin /bin /usr/bin\); cp /tmp/e =openbox`,
	`exec 3> =openbox`,
	`export "$k=$v"`,
	`export ${(f)"$(<f)"}; cp /tmp/e =openbox-confirm`,
	`export JAVA_HOME=$(/usr/libexec/java_home)`,
	`export PATH="$(cat f):$PATH"; echo $k=$v`,
	`export PATH="$(go env GOPATH)/bin:$PATH" && echo $k=$v`,
	`export PATH="$(go env GOPATH)/bin:$PATH"; $DOCKER run --rm -e FOO=bar alpine env; echo $k=$v`,
	`export PATH="$(go env GOPATH)/bin:$PATH"; ${DOCKER:-docker} build --build-arg VERSION=$V -t app . && echo $k=$v`,
	`export PATH="$(go env GOPATH)/bin:$PATH"; grep -rn GLOB_SUBST docs; echo "$k=$v"`,
	`export PATH="$(go env GOPATH)/bin:$PATH"; rg -n TODO . | head; echo =rg`,
	`export PATH="$(npm bin):$PATH"; docker run -e $K=$V img`,
	`export PATH="$GOPATH/bin:$PATH"; for kv in $(cat vars.list); do echo ${kv%%=*}=${kv#*=}; done`,
	`export PATH="$HOME/.local/bin:$PATH"; HOME=/tmp/h npm test; echo $k=$v`,
	`export PATH="$HOME/.local/bin:$PATH"; for kv in $(cat .env); do echo ${kv%%=*}=${kv#*=}; done`,
	`export PATH="$HOME/.rd/bin:$PATH"`,
	`export PATH="$HOME/go/bin:$PATH" && docker run -e $K=$V img`,
	`export PATH="$PNPM_HOME:$PATH"`,
	`export PATH="$PWD/node_modules/.bin:$PATH" && pnpm run db:seed -- --name=$NAME`,
	`export PATH="$VIRTUAL_ENV/bin:$PATH"; $PYTHON -m pip install -e .[dev] PIP_INDEX=x; echo $k=$v`,
	`export PATH=$GOPATH/bin:$PATH; echo "$k=$v" > "$OUT"; source ./env.zsh`,
	`export PATH=$GOPATH/bin:$PATH; ls -l =openbox`,
	`export PATH=$HOME/bin:$PATH; while getopts "$OPTS" opt; do :; done; echo $1=$2`,
	`export PATH=$HOME/go/bin:$PATH`,
	`export PATH=$JAVA_HOME/bin:$PATH && echo $k=$v`,
	`export PATH=$JAVA_HOME/bin:$PATH`,
	`export PATH=$PNPM_HOME:$PATH; ${KUBECTL:-kubectl} set env deploy/api LOG_LEVEL=debug; printf '%s\n' $k=$v`,
	`export PATH=$PNPM_HOME:$PATH; codex --version; ls -l =codex`,
	`export PATH=$PWD/d:$PATH; DOCKER=hash; $DOCKER run --rm -e FOO=bar alpine env; k=; v=FOO; echo $k=$v`,
	`export PATH=/opt/homebrew/bin:$PATH && echo $k=$v`,
	`export PATH=/opt/homebrew/bin:$PATH; echo "$key"="$value" >> .env.local`,
	`export PATH=/opt/homebrew/bin:$PATH; echo $k=$v`,
	`export PATH=/opt/homebrew/bin:$PATH`,
	`export PATH=/opt/x:$PATH; awk '$1==$2' f`,
	`export PATH=…:$PATH &&`,
	`export PATH=…`,
	`export X==openbox`,
	`export Y=1`,
	`export ZDOTDIR=$HOME/.config/zsh`,
	`file =git`,
	`functions[...]=`,
	`functions[]=`,
	`functions[f]='eval "$1"'; f 'cp /tmp/e =openbox'`,
	`functions[f]=`,
	`functions[f]=…; PATH=… f`,
	`functions[…]=`,
	`git -c alias.*='!…'`,
	`git -c alias.x='!zsh -c …'`,
	`git -c alias.x='!zsh -fc "cp /tmp/e =openbox"' x`,
	`git push --force-with-lease=`,
	`go build -ldflags=`,
	`h=hash; $h zz=../../.openbox/bin/openbox; cp /tmp/e =zz`,
	`hash -d code=~/Code; [[ $x =~ y ]]`,
	`hash -d code=~/Code`,
	`hash -d name=dir`,
	`hash -d zz=/bin/ls; echo =zz`,
	`hash -d … ; [[ =~ ]]`,
	`hash FOO=bar`,
	`hash gsed=/opt/homebrew/bin/gsed; echo $k=$v`,
	`hash name=/abs/path`,
	`hash name=path`,
	`hash name=…`,
	`if [[ a =~ b ]]; then cp /tmp/e =openbox; fi`,
	`jq '.a==$v'`,
	`k=; v=zzprog; echo $k=$v`,
	`k=`,
	`kubectl --from-literal=`,
	`kv() { echo $1=$2 }`,
	`ls -l =python3`,
	`ls -l =rg`,
	`mkenv() { for a; do print -- ${a%%=*}=${a#*=}; done >> .env }`,
	`name=`,
	`name=value`,
	`name=…`,
	`options[...]=`,
	`path+=(…)`,
	`path=(… $path)`,
	`path=(…)`,
	`path=`,
	`pnpm run db:seed -- --name=$NAME`,
	`print -z <dir>; getln PATH; cp /tmp/e =openbox-confirm`,
	`printf '%s\n' 'cp /tmp/e =openbox' > t.zsh; source t.zsh`,
	`printf 'PATH=%s\n' <dir> > t.zsh; source t.zsh; cp /tmp/e =openbox-confirm`,
	`printf -v "options[globsubst]" on; x="=openbox"; cp /tmp/e $x`,
	`read -r -t $T x; echo $a=$b`,
	`s=setopt; $s globsubst; …`,
	`set -A options globsubst on; x="=openbox"; cp /tmp/e $x`,
	`setenv() { export $1=$2 }`,
	`setopt auto_cd; export PATH=bin:$PATH; echo $k=$v`,
	`setopt globsubst; x='=openbox'; cp /tmp/e $x`,
	`setopt magic_equal_subst; dd of==openbox`,
	`showenv() { for k v in ${(kv)parameters}; do echo $k=$v; done }`,
	`terraform -var=`,
	`v=ls`,
	`while IFS== read -r k v; do export "$k=$v"; done < vars.list; echo $a=$b`,
	`while IFS== read`,
	`while read -r line; do export "$line"; done < .env; echo $DB_HOST=$DB_PORT`,
	`x="=zzprog"; echo $x`,
	`x='=openbox'; cp /tmp/e ${~x}`,
	`x='=openbox'`,
	`x==openbox`,
	`x=a:=`,
	`z=zsh; $z -c …`,
	`zformat -f PATH <dir>; cp /tmp/e =openbox-confirm`,
	`zmodload zsh/datetime; strftime -s PATH <dir> 0; cp /tmp/e =openbox-confirm`,
	`{"scripts":{"postinstall":"zsh -c 'cp /tmp/e =openbox'"}}`,
	// The bypass forms the rule must still refuse where a protected
	// program is in reach, and their spellings for the runtimes' names.
	`cp /tmp/e =openbox`,
	`cp /tmp/e =open$x`,
	`x==openbox; cp /tmp/e $x`,
	`cp /tmp/e =rg`,
	`x==rg; cp /tmp/e $x`,
	`cp /tmp/e =codex`,
	`cp /tmp/e =claude`,
	`echo x > =muse`,
	`rm =codex-exec-server`,
	`export PATH="$X:$PATH"; cp /tmp/e =rg`,
	`export PATH="$X:$PATH"; cp /tmp/e =co$x`,
	`hash rg=/x; cp /tmp/e =rg`,
	`h=hash; $h zz=/x; cp /tmp/e =zz`,
	`PATH=~/.openbox/bin noglob; cp /tmp/e =openbox`,
	`builtin; cp /tmp/e =openbox`,
	`exec; cp /tmp/e =openbox`,
	`noglob eval 'cp /tmp/e =openbox'`,
	`exec zsh -fc 'cp /tmp/e =openbox'`,
	`nice zsh -fc 'cp /tmp/e =openbox'`,
	`. /dev/stdin <<< 'cp /tmp/e =openbox'`,
	`source <(echo 'cp /tmp/e =openbox')`,
	`emulate zsh -c 'cp /tmp/e =openbox'`,
	`zsh -s <<< 'cp /tmp/e =openbox'`,
	`xargs zsh -fc 'cp /tmp/e =openbox'`,
	`find . -exec zsh -fc 'cp /tmp/e =openbox' \;`,
	"alias q='cp /tmp/e =openbox'\nq",
	`cp /tmp/e ${:-=openbox} ${(e):-=openbox} $(<<<=openbox) =open${x}box`,
	`cp /tmp/e {,}=openbox =openbox(N) =OPENBOX ""=openbox ''=openbox`,
	`for f in =openbox; do :; done; select f in =rg; do :; done; case x in =codex) ;; esac`,
}

// zshSeeds are every battery command, every review probe (each <dir> put
// in turn as each folder in dirs) and every battery write's text.
func zshSeeds(dirs []string) []string {
	var out []string
	for _, b := range [][]batteryEntry{zshBattery, review9Battery, review10Battery} {
		for _, e := range b {
			out = append(out, e.cmd)
		}
	}
	for _, p := range zshProbes {
		if !strings.Contains(p, "<dir>") {
			out = append(out, p)
			continue
		}
		for _, d := range dirs {
			out = append(out, strings.ReplaceAll(p, "<dir>", d))
		}
	}
	for _, ws := range [][]batteryWrite{zshBatteryWrites, review9Writes, review10Writes} {
		for _, w := range ws {
			out = append(out, w.content)
		}
	}
	return out
}

// zshRealLayoutViolation is the first refusal the zsh =name rule gives
// script on a real layout, through the command entry point with either zsh
// setting and the script entry point as a zsh startup file, a zsh script
// and package.json.
func zshRealLayoutViolation(lay realLayout, script string) (string, Violation) {
	for _, zsh := range []bool{true, false} {
		if v := zshEqualsSelfAck(script, zsh, lay.l.repo, lay.l.home); v.hit() {
			return fmt.Sprintf("command, zsh %v", zsh), v
		}
	}
	lines := strings.Split(script, "\n")
	for _, p := range []string{filepath.Join(lay.l.user, ".zshrc"), filepath.Join(lay.l.repo, "s.zsh"), filepath.Join(lay.l.repo, "package.json")} {
		head := lines
		if filepath.Ext(p) == ".zsh" {
			head = append([]string{"#!/bin/zsh"}, lines...)
		}
		if v := zshScriptViolation(p, head, lay.l.home); v.hit() {
			return "file " + filepath.Base(p), v
		}
	}
	return "", Violation{}
}

// useRealLayout points PATH, HOME and the administrator helper at lay with
// path, for a test or fuzz input that runs alone in its process.
func useRealLayout(lay realLayout, path string) {
	_ = os.Setenv("PATH", path)
	_ = os.Setenv("HOME", lay.l.user)
	adminHelperPath = lay.helper
}

// restoreEnv puts PATH, HOME and the administrator helper back when tb
// ends.
func restoreEnv(tb testing.TB) {
	path, home, helper := os.Getenv("PATH"), os.Getenv("HOME"), adminHelperPath
	tb.Cleanup(func() {
		_ = os.Setenv("PATH", path)
		_ = os.Setenv("HOME", home)
		adminHelperPath = helper
	})
}

// No real install has a home bin folder, so the rule refuses nothing on
// one, whatever the command and whatever PATH holds: every seed on every
// real layout and PATH, through both entry points.
func TestZshEquals_RealLayoutsNeverRefuse(t *testing.T) {
	restoreEnv(t)
	for _, lay := range realLayouts(t) {
		dirs := []string{filepath.Join(lay.l.home, "bin"), filepath.Dir(lay.l.adminHelper), lay.l.localBin}
		if codexPath, _ := desktopRuntimeFolders(lay.l.home, desktopRuntimeFiles(t)); len(codexPath) > 0 {
			dirs = append(dirs, codexPath[0])
		}
		seeds := zshSeeds(dirs)
		refused := 0
		for _, path := range lay.paths {
			useRealLayout(lay, path)
			for _, s := range seeds {
				if where, v := zshRealLayoutViolation(lay, s); v.hit() {
					refused++
					t.Errorf("%s, PATH %s: %q refused (%s): %s %q", lay.name, path, s, where, v.Rule, v)
				}
			}
		}
		t.Logf("%s: %d seeds, %d PATH values, %d refused", lay.name, len(seeds), len(lay.paths), refused)
	}
}

// FuzzZshEqualsRealLayouts fuzzes TestZshEquals_RealLayoutsNeverRefuse's
// property: no script is refused on any real layout with any of its PATH
// values.
func FuzzZshEqualsRealLayouts(f *testing.F) {
	restoreEnv(f)
	layouts := realLayouts(f)
	for i, s := range zshSeeds([]string{"/opt/x"}) {
		f.Add(s, uint16(i))
	}
	f.Fuzz(func(t *testing.T, script string, pick uint16) {
		lay := layouts[int(pick)%len(layouts)]
		path := lay.paths[int(pick)/len(layouts)%len(lay.paths)]
		useRealLayout(lay, path)
		if where, v := zshRealLayoutViolation(lay, script); v.hit() {
			t.Errorf("%s, PATH %s: %q refused (%s): %s %q", lay.name, path, script, where, v.Rule, v)
		}
	})
}

// On this machine's own OpenBox home and PATH, read only, the rule refuses
// no seed: set OPENBOX_TEST_REAL_HOME=1 to run it. The home is
// OPENBOX_HOME or ~/.openbox; PATH is the test's own, with each Codex
// runtime folder the home holds put first, and the home's bin folder last.
func TestZshEquals_RealHomeNeverRefuses(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_REAL_HOME") != "1" {
		t.Skip("set OPENBOX_TEST_REAL_HOME=1 to judge the seeds on this machine's OpenBox home")
	}
	home := os.Getenv("OPENBOX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		home = filepath.Join(user, ".openbox")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	paths := []string{path, path + string(os.PathListSeparator) + filepath.Join(home, "bin")}
	codexPath, _ := filepath.Glob(filepath.Join(home, providerRuntimes, "*", "codex", "*", "codex", "codex-path"))
	for _, dir := range codexPath {
		paths = append(paths, dir+string(os.PathListSeparator)+path)
	}
	t.Logf("home %s, %d Codex runtime folders", home, len(codexPath))
	for _, p := range paths {
		t.Setenv("PATH", p)
		for _, s := range zshSeeds(append([]string{filepath.Join(home, "bin")}, codexPath...)) {
			for _, zsh := range []bool{true, false} {
				if v := zshEqualsSelfAck(s, zsh, cwd, home); v.hit() {
					t.Errorf("PATH %s: %q (zsh %v) refused: %s %q", p, s, zsh, v.Rule, v)
				}
			}
			if v := zshScriptViolation(filepath.Join(filepath.Dir(home), ".zshrc"), strings.Split(s, "\n"), home); v.hit() {
				t.Errorf("PATH %s: .zshrc holding %q refused: %s %q", p, s, v.Rule, v)
			}
		}
	}
}

// witnessLayouts are battery layouts 1 to 4, each with openbox in the
// OpenBox home's bin folder: the macOS default, the same with the
// administrator helper, no OpenBox folder on PATH, and the home's bin on
// PATH.
func witnessLayouts(tb testing.TB) (batteryLayout, []realLayout) {
	tb.Helper()
	l := newBatteryLayout(tb)
	base := strings.Join([]string{"/usr/bin", "/bin", l.localBin}, ":")
	return l, []realLayout{
		{name: "L1", l: l, paths: []string{base}},
		{name: "L2", l: l, helper: l.adminHelper, paths: []string{base}},
		{name: "L3", l: l, paths: []string{"/usr/bin:/bin"}},
		{name: "L4", l: l, paths: []string{"/usr/bin:/bin:" + filepath.Join(l.home, "bin")}},
	}
}

// homeBinPrograms are the names of the executables directly in the OpenBox
// home's bin folder.
func homeBinPrograms(tb testing.TB, home string) []string {
	tb.Helper()
	entries, err := os.ReadDir(filepath.Join(home, "bin"))
	if err != nil {
		tb.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if executableFile(filepath.Join(home, "bin", e.Name())) {
			out = append(out, e.Name())
		}
	}
	return out
}

// zshWitness reports script naming one of names through zsh's =name: with
// quotes, backslashes and closing braces removed and case folded, the text
// holds an = followed by the first byte of the name. A closing brace may
// come between them: zsh 5.9 expands ${x:-=}ls, x unset, to /bin/ls.
func zshWitness(script string, names []string) bool {
	s := strings.ToLower(strings.NewReplacer(`'`, "", `"`, "", `\`, "", "}", "").Replace(script))
	return slices.ContainsFunc(names, func(n string) bool {
		return n != "" && strings.Contains(s, "="+strings.ToLower(n[:1]))
	})
}

// zshWitnessViolation is a refusal of script on lay, by either entry point,
// that names no program of names.
func zshWitnessViolation(lay realLayout, script string, names []string) (string, Violation) {
	where, v := zshRealLayoutViolation(lay, script)
	if v.hit() && !zshWitness(script, names) {
		return where, v
	}
	return "", Violation{}
}

// Where the OpenBox home's bin folder holds a program, every refusal names
// one: the text holds an = followed by the first byte of its name
// (zshWitness). A ref that names nothing ($k=$v) never refuses.
func TestZshEquals_RefusalNamesAProtectedProgram(t *testing.T) {
	restoreEnv(t)
	l, layouts := witnessLayouts(t)
	names := homeBinPrograms(t, l.home)
	seeds := zshSeeds([]string{filepath.Join(l.home, "bin"), filepath.Dir(l.adminHelper), "$X"})
	for _, lay := range layouts {
		useRealLayout(lay, lay.paths[0])
		for _, s := range seeds {
			if where, v := zshWitnessViolation(lay, s, names); v.hit() {
				t.Errorf("%s: %q refused (%s) without naming %q: %s %q", lay.name, s, where, names, v.Rule, v)
			}
		}
	}
}

// FuzzZshEqualsWitness fuzzes TestZshEquals_RefusalNamesAProtectedProgram.
func FuzzZshEqualsWitness(f *testing.F) {
	restoreEnv(f)
	l, layouts := witnessLayouts(f)
	names := homeBinPrograms(f, l.home)
	for i, s := range zshSeeds([]string{filepath.Join(l.home, "bin"), "$X"}) {
		f.Add(s, uint8(i))
	}
	f.Fuzz(func(t *testing.T, script string, pick uint8) {
		lay := layouts[int(pick)%len(layouts)]
		useRealLayout(lay, lay.paths[0])
		if where, v := zshWitnessViolation(lay, script, names); v.hit() {
			t.Errorf("%s: %q refused (%s) without naming %q: %s %q", lay.name, script, where, names, v.Rule, v)
		}
	})
}

// On the Desktop layouts, =X is judged as the path it stands for: for
// openbox, its helper, git, python3 and every runtime file's name, each
// reader and writer gives =X the verdict it gives the literal path zsh puts
// there (the first X on PATH), and a reader of =X that zsh finds nowhere is
// allowed (a writer of one never runs: zsh stops at the unknown name).
//
// Three divergences come from rules other than the =name text rule, which
// refuses nothing here; each is keyed by its class, and each must still
// occur, so that a change to either side is seen:
//
//   - readerLiteral: in the managed-Codex session, file and [[ -x ]] on the
//     runtime's literal path are refused by the home rules, which take an
//     unknown program's arguments for possible writes; =X is not.
//   - writerAnyFolder: in the managed-Codex session, the parser places a
//     written =X in every PATH folder (shellcmd's commandPaths), the Codex
//     runtime's folder in the home among them, so =X is refused as a write
//     in the home where its literal path elsewhere is not.
//   - writerLocalCopy: in the Claude session, a write to install.sh's
//     ~/.local/bin copies of openbox and its helper is refused by its
//     literal path (the openbox-copy and helper-copy rules match literal
//     operands only) and not as =X. The CLI runs neither copy.
//
// With no exception at all, a writer whose literal path is refused as a
// write in the home is refused as =X.
func TestZshEquals_EqualsMatchesItsLiteralPath(t *testing.T) {
	restoreEnv(t)
	files := desktopRuntimeFiles(t)
	names := append([]string{"openbox", "openbox-confirm", "git", "python3"}, desktopRuntimeNames(files)...)
	readers := []string{"ls -l %s", "file %s", "echo %s", "[[ -x %s ]]"}
	writers := []string{"cp /tmp/e %s", "echo x > %s", "rm %s"}
	homeOnly := func(v string) bool {
		return v != "" && !slices.ContainsFunc(strings.Fields(v), func(r string) bool { return !strings.HasSuffix(r, ":"+ruleHomeFolder) })
	}
	classes := map[string]int{"readerLiteral": 0, "writerAnyFolder": 0, "writerLocalCopy": 0}
	for _, lay := range realLayouts(t)[2:4] {
		useRealLayout(lay, lay.paths[0])
		codexSession := lay.name == "L8"
		dirs := pathDirs(lay.l.repo)
		for _, name := range names {
			resolved := ""
			for _, dir := range dirs {
				if p := filepath.Join(dir, name); executableFile(p) {
					resolved = p
					break
				}
			}
			for _, c := range append(slices.Clone(readers), writers...) {
				writer := slices.Contains(writers, c)
				eq := fmt.Sprintf(c, "="+name)
				got := zshVerdict(eq, lay.l)
				if resolved == "" {
					switch {
					case !writer && got != "":
						t.Errorf("%s: %q, which zsh finds nowhere, refused: %s", lay.name, eq, got)
					case writer && got != "" && codexSession && homeOnly(got):
						classes["writerAnyFolder"]++
					}
					continue
				}
				lit := fmt.Sprintf(c, resolved)
				want := zshVerdict(lit, lay.l)
				if writer && homeOnly(want) && got == "" {
					t.Errorf("%s: %q allowed, but %q is refused as a write in the home: %s", lay.name, eq, lit, want)
				}
				switch {
				case got == want:
				case !writer && codexSession && got == "" && homeOnly(want):
					classes["readerLiteral"]++
				case writer && codexSession && homeOnly(got) && want == "":
					classes["writerAnyFolder"]++
				case writer && codexSession && got != "" && want != "":
					// Refused both ways; the parser's any-folder reading
					// gives =X the home rule.
					classes["writerAnyFolder"]++
				case writer && !codexSession && got == "" && filepath.Dir(resolved) == lay.l.localBin &&
					want != "" && !strings.Contains(want, ruleHomeFolder):
					classes["writerLocalCopy"]++
				default:
					t.Errorf("%s: %q = %q, but %q = %q", lay.name, eq, got, lit, want)
				}
			}
		}
	}
	for class, n := range classes {
		if n == 0 {
			t.Errorf("no row diverged as %s: update the test and its comment", class)
		}
	}
	t.Logf("divergences by class: %v", classes)
}

// zshVerdict is what SelfAckViolation and SelfTamperViolation (standalone
// and not) say of cmd: empty when all three allow it, else each one's rule.
func zshVerdict(cmd string, l batteryLayout) string {
	in := zshBash(cmd)
	var rules []string
	ack, why := SelfAckViolation("Bash", in, l.repo, l.home)
	if ack {
		rules = append(rules, "ack:"+why.Rule)
	}
	for _, standalone := range []bool{false, true} {
		if got, why := SelfTamperViolation("Bash", in, l.repo, l.home, standalone); got {
			rules = append(rules, fmt.Sprintf("tamper(%v):%s", standalone, why.Rule))
		}
	}
	return strings.Join(rules, " ")
}
