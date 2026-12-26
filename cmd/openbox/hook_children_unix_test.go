//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// hookChildren is a pipe nothing writes to. Each tracked command inherits its
// write end as an extra descriptor and passes it on to the processes it
// starts, so the read end reaches EOF exactly when all of them have exited.
type hookChildren struct {
	alive, writer *os.File
	once          sync.Once
}

func newHookChildren() (*hookChildren, error) {
	alive, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &hookChildren{alive: alive, writer: writer}, nil
}

func (c *hookChildren) track(cmd *exec.Cmd) {
	cmd.ExtraFiles = append(cmd.ExtraFiles, c.writer)
}

// wait blocks until every tracked process has exited. No command may be
// tracked after it.
func (c *hookChildren) wait(t *testing.T) {
	t.Helper()
	c.once.Do(func() {
		c.writer.Close()
		defer c.alive.Close()
		if err := c.alive.SetReadDeadline(time.Now().Add(hookChildrenWait)); err != nil {
			t.Errorf("wait for hook processes: %v", err)
			return
		}
		if _, err := io.Copy(io.Discard, c.alive); err != nil {
			t.Errorf("a process the hooks started did not exit: %v", err)
		}
	})
}
