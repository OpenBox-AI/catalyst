package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func prepareSemgrepProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		exe := filepath.Join(os.Getenv("SYSTEMROOT"), "System32", "taskkill.exe")
		if filepath.IsAbs(exe) {
			if err := exec.CommandContext(ctx, exe, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run(); err == nil {
				return nil
			}
		}
		return cmd.Process.Kill()
	}
}
