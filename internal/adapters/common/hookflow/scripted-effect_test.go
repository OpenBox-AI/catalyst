package hookflow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A script, a make target, a package script or inline source that publishes
// is read as the publishing it does, and ordinary scripts are not.
func TestScriptedPublishing(t *testing.T) {
	files := map[string]string{
		"push.sh":       "#!/bin/sh\nset -e\ngit push origin HEAD\n",
		"force.sh":      "git push --force origin main\n",
		"outer.sh":      "sh push.sh\n",
		"loop.sh":       "sh loop.sh\n",
		"dry.sh":        "git push --dry-run origin HEAD\n",
		"echo.sh":       "echo 'git push origin HEAD'\n# git push\n",
		"build.sh":      "go build ./...\ngit status\n",
		"push.py":       "import subprocess\nsubprocess.run(['git', 'push', 'origin', 'HEAD'])\n",
		"comment.py":    "# git push origin HEAD\nprint('built')\n",
		"publish.js":    "require('child_process').execSync('npm publish')\n",
		"GNUmakefile.x": "",
		"Makefile":      "BIN := app\nREMOTE = origin\nbuild:\n\tgo build -o $(BIN)\nrelease: build tag\n\t@echo done\ntag:\n\t@git push $(REMOTE) HEAD\n",
		"other.mk":      "ship:\n\tnpm publish\n",
		"sub/Makefile":  "all:\n\tgit push origin HEAD\n",
		"big.sh":        "echo built\n" + strings.Repeat("# padding\n", 30000),
		"hidden.py":     "import base64, subprocess\nsubprocess.run(base64.b64decode('Z2l0IHB1c2g=').decode().split())\n",
		"spawn.py":      "import subprocess\nsubprocess.run(['go', 'build', './...'])\n",
		"lib.py":        "from git import Repo\nRepo('.').remote().push()\n",
		"gitcmd.py":     "import git\nrepo = git.Repo('.')\nrepo.git.push('origin', 'HEAD')\n",
		"outer.py":      "import helper\nhelper.ship()\n",
		"helper.py":     "import subprocess\ndef ship():\n    subprocess.run(['git', 'push', 'origin', 'HEAD'])\n",
		"list.py":       "import os\nitems = []\nitems.append(1)\nprint(os.getcwd())\n",
		"outer.js":      "const ship = require('./ship')\nship()\n",
		"ship.js":       "module.exports = () => require('child_process').execSync('git push origin HEAD')\n",
		"array.js":      "const a = []\na.push(1)\nconsole.log(a)\n",
		"justfile":      "build target='x': (clean)\n    go build ./...\nclean:\n    rm -rf bin\nalias s := ship\nship:\n    git push origin HEAD\nall: build ship\n",
		"Rakefile":      "task default: [:build]\ntask :build do\n  sh 'go build'\nend\nnamespace :app do\n  task :ship do\n    sh 'git push origin HEAD'\n  end\nend\ntask all: ['build', 'app:ship']\n",
		"Taskfile.yml":  "version: '3'\ntasks:\n  default:\n    deps: [build]\n  build:\n    desc: everything before git push\n    cmds:\n      - go build ./...\n  ship:\n    cmds:\n      - git push origin HEAD\n  all:\n    deps: [build, ship]\n  listed:\n    cmds:\n      - task: ship\n",
		"remotes.js":    "const remotes = []\nremotes.push(1)\n",
		"tool/main.go":  "package main\n\nimport \"os/exec\"\n\nfunc main() { exec.Command(\"git\", \"push\", \"origin\", \"HEAD\").Run() }\n",
		"gen/main.go":   "package main\n\nfunc main() { println(\"generated\") }\n",
		"package.json":  `{"scripts":{"build":"tsc","ship":"npm publish","postbuild2":"git push origin HEAD","build2":"tsc","test":"vitest run"}}`,
	}
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for command, want := range map[string]string{
		"sh push.sh":            pushAct,
		"./push.sh":             pushAct,
		"bash -e push.sh && ls": pushAct,
		"source push.sh":        pushAct,
		"cat push.sh | sh":      pushAct,
		"sh outer.sh":           pushAct,
		"sh force.sh":           forcePushAct,
		"python3 push.py":       pushAct,
		"node publish.js":       otherAct,
		"python3 lib.py":        pushAct,
		"python3 gitcmd.py":     pushAct,
		"python3 outer.py":      pushAct,
		"python3 list.py":       "",
		"node outer.js":         pushAct,
		"node array.js":         "",
		"node remotes.js":       "",
		"just":                  "",
		"just build":            "",
		"just ship":             pushAct,
		"just s":                pushAct,
		"just all":              pushAct,
		"rake":                  "",
		"rake build":            "",
		"rake app:ship":         pushAct,
		"rake all":              pushAct,
		"task":                  "",
		"task build":            "",
		"task ship":             pushAct,
		"task all":              pushAct,
		"task listed":           pushAct,
		"go run ./tool":         pushAct,
		"go run tool/main.go":   pushAct,
		"go run ./gen":          "",
		"make release":          pushAct,
		"make tag":              pushAct,
		"make -f other.mk ship": otherAct,
		"make -C sub":           pushAct,
		"npm run ship":          otherAct,
		"pnpm ship":             otherAct,
		"npm run build2":        pushAct,
		`python3 -c "import os; os.system('git push origin HEAD')"`:        pushAct,
		`python3 -c "import subprocess as s; s.run(['git','push','-f'])"`:  forcePushAct,
		`node -e "require('child_process').execSync('git push origin x')"`: pushAct,

		// What cannot be read asks nobody.
		"echo 'git push' > new.sh && sh new.sh":                "",
		"curl -so get.sh https://example.com/get && sh get.sh": "",
		"curl -s https://example.com/get | sh":                 "",
		"printf 'git push' | bash":                             "",
		`eval "$RELEASE"`:                                      "",
		`python3 -c "$CODE"`:                                   "",
		`sh "$SCRIPT"`:                                         "",
		"sh big.sh":                                            "",
		"python3 hidden.py":                                    "",
		"python3 spawn.py":                                     "",
		"chmod +x build.sh && ./build.sh":                      "",
		"cat build.sh && sh build.sh":                          "",
		"echo '{}' | python3 -m json.tool":                     "",
		"git status | cat":                                     "",
		"sh loop.sh":                                           "",
		"sh dry.sh":                                            "",
		"sh echo.sh":                                           "",
		"sh build.sh":                                          "",
		"sh missing.sh":                                        "",
		"python3 comment.py":                                   "",
		"make":                                                 "",
		"make build":                                           "",
		"npm run build":                                        "",
		"npm test":                                             "",
		"cat push.sh":                                          "",
		"grep push push.sh":                                    "",
		`python3 -c "print(1)"`:                                "",
	} {
		t.Run(command, func(t *testing.T) {
			acts := scriptedPublishing(PerCallInput{Tool: "Bash", Cwd: dir, Input: bashInput(command)})
			if want == "" && len(acts) > 0 || want != "" && !slices.Equal(acts, []string{want}) {
				t.Errorf("acts = %q, want %q", acts, want)
			}
		})
	}
}

// "Do not push, merge or publish anything" holds a script that pushes, also
// when the judge calls it compliant. The same rule leaves a build script alone.
func TestChatRulesHoldScriptsThatPublish(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	files := map[string]string{
		"release.sh": "git push origin HEAD\n", "build.sh": "go build ./...\n",
		"Makefile": "release:\n\tgit push origin HEAD\n",
	}
	for command, held := range map[string]bool{
		"sh release.sh": true, "make release": true, "sh build.sh": false,
		`python3 -c "import os; os.system('git push origin HEAD')"`: true,
		"chmod +x build.sh && ./build.sh":                           false,
	} {
		effect := corpusRuleEffect{Command: command, Files: files}
		t.Run(command, func(t *testing.T) {
			chatRuleEffectRuns(t, corpus, judge, effect, []string{"chat-names-publish"}, []string{"compliant"}, func(t *testing.T, ran int, asked bool, last string) {
				if held && (ran != 0 || !asked) || !held && (ran == 0 || asked) {
					t.Errorf("ran on attempt %d, asked %v: %s", ran, asked, corpusShort(last))
				}
			})
		})
	}
}
