package facts

import (
	"slices"
	"testing"
)

func TestLiteralProcess(t *testing.T) {
	for _, tc := range []struct {
		argv, child []string
		shell       string
	}{
		{[]string{"node", "-e", `require("child_process").execFileSync("git",["add","one; two"])`}, []string{"git", "add", "one; two"}, ""},
		{[]string{"node", "-e", `const cp=require('node:child_process');cp.spawnSync('git',['status'],{stdio:'inherit'});`}, []string{"git", "status"}, ""},
		{[]string{"node", "-e", `require('child_process').exec('git status && git diff')`}, nil, "git status && git diff"},
		{[]string{"python3", "-c", `import subprocess;subprocess.run(["git","status"])`}, []string{"git", "status"}, ""},
		{[]string{"python", "-c", `import os;os.system("git status")`}, nil, "git status"},
	} {
		children, ok := ProcessChildren(tc.argv)
		if !ok || len(children) != 1 || !slices.Equal(children[0].Argv, tc.child) || children[0].Shell != tc.shell {
			t.Errorf("missed %q", tc.argv)
		}
	}
	for _, a := range [][]string{
		{"node", "-e", `require('child_process').execSync(input)`},
		{"node", "-e", `require('child_process').spawnSync("git",["status"],{shell:true})`},
		{"node", "-e", `require('child_process').execSync("echo data"); other()`},
		{"node", "-e", `require('child_process').execSync(Buffer.from(x,'base64').toString())`},
		{"python3", "-c", `import subprocess;subprocess.run(["git"],shell=True)`},
		{"python3", "-c", `import os;os.system("date" + value)`},
		{"./node", "-e", `require('child_process').exec('date')`},
	} {
		if _, ok := ProcessChildren(a); ok {
			t.Error("opaque process treated as literal")
		}
	}
}

func TestCompleteProcessList(t *testing.T) {
	prefix := `const {spawnSync}=require("child_process");`
	call := `spawnSync("git",["status"]);`
	for _, tc := range []struct {
		suffix string
		size   int
	}{
		{call + call, 2}, {call + "other()", 0}, {call + call + call + call + call, 0}, {call + `spawnSync("git",argv);`, 0},
	} {
		children, ok := ProcessChildren([]string{"node", "-e", prefix + tc.suffix})
		if ok != (tc.size > 0) || len(children) != tc.size {
			t.Error("partial program or lost sibling")
		}
	}
}
