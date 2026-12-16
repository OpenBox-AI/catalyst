//go:build darwin || linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestTimelineLaunchSupervisesExitAndInput(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "read value; printf '%s' \"$value\"; exit 7")
	in, err := os.Create(filepath.Join(t.TempDir(), "input"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	in.WriteString("input\n")
	in.Seek(0, 0)
	cmd.Stdin = in
	out, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd.Stdout = out
	code, started, err := superviseLaunch(cmd, func() error { return nil }, func() error { return nil })
	raw, _ := os.ReadFile(out.Name())
	if err != nil || !started || code != 7 || string(raw) != "input" {
		t.Fatalf("code=%d started=%v err=%v out=%q", code, started, err, string(raw))
	}
	cmd = exec.Command("/nonexistent-openbox-test-child")
	if _, started, err = superviseLaunch(cmd, func() error { return nil }, func() error { return nil }); err == nil || started {
		t.Fatal("start failure was not reported")
	}
}
