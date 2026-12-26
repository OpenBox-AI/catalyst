package main

import (
	"bytes"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestRelaySupervisorDefinition(t *testing.T) {
	definition := relayDaemonDefinition()
	cmd := exec.Command("/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = bytes.NewReader(definition)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid launch daemon: %s", out)
	}
	if !bytes.Contains(definition, []byte("<array><string>"+devconfig.AdminEnginePath()+"</string><string>relay-supervisor</string></array>")) || bytes.Contains(definition, []byte("relay-worker")) {
		t.Fatal("unexpected supervisor invocation")
	}
	owned := launchAgentJob{program: devconfig.AdminEnginePath(), path: relayDaemonPath}
	if relayDaemonOwned(owned, true) != nil || relayDaemonOwned(launchAgentJob{}, false) != nil {
		t.Fatal("expected managed or absent service")
	}
	if relayDaemonOwned(owned, false) == nil {
		t.Fatal("accepted loaded service without matching definition")
	}
	for _, job := range []launchAgentJob{{program: "/different", path: owned.path}, {program: owned.program, path: "/different"}} {
		if relayDaemonOwned(job, true) == nil {
			t.Fatal("accepted foreign job")
		}
	}
}

func TestRelaySupervisorWorkerIdentity(t *testing.T) {
	for _, uid := range []int{-1, 0, 1<<32 - 1, 1 << 32} {
		if _, err := relayWorkerCommand(uid); err == nil {
			t.Fatal("invalid worker uid accepted")
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("non-root account required")
	}
	if runRelaySupervisor() == nil {
		t.Fatal("ordinary process accepted as supervisor")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := relayWorkerCommand(os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	cred := cmd.SysProcAttr.Credential
	if cred == nil || int(cred.Uid) != os.Geteuid() || strconv.Itoa(int(cred.Gid)) != account.Gid || cred.NoSetGroups || len(cred.Groups) != 0 {
		t.Fatal("incorrect worker credentials")
	}
	if !slices.Equal(cmd.Args, []string{devconfig.AdminEnginePath(), "relay-worker"}) || cmd.Dir != "/" || cmd.Stdout != nil || cmd.Stderr != nil || len(cmd.ExtraFiles) != 0 {
		t.Fatal("unexpected child process boundary")
	}
	if !slices.Equal(cmd.Env, []string{relaySafePath, "HOME=" + account.HomeDir, "USER=" + account.Username, "LOGNAME=" + account.Username}) {
		t.Fatal("unexpected inherited environment")
	}
}
