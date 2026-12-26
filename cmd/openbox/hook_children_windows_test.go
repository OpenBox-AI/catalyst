//go:build windows

package main

import (
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// hookChildren is a job object. Windows puts every process a member starts in
// the same job, so the job has no active process exactly when the tracked
// commands and all they started have exited.
type hookChildren struct {
	job  windows.Handle
	once sync.Once

	mu   sync.Mutex
	errs []error
}

func newHookChildren() (*hookChildren, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	return &hookChildren{job: job}, nil
}

// track holds the command's input back until the command is in the job. A
// hook reads its whole payload before it starts a worker, so no worker can
// start outside the job.
func (c *hookChildren) track(cmd *exec.Cmd) {
	input := cmd.Stdin
	if input == nil {
		input = strings.NewReader("")
	}
	cmd.Stdin = &jobInput{Reader: input, join: sync.OnceFunc(func() {
		if err := c.join(uint32(cmd.Process.Pid)); err != nil {
			c.mu.Lock()
			c.errs = append(c.errs, err)
			c.mu.Unlock()
		}
	})}
}

// jobInput is first read by the goroutine exec.Cmd starts once the process
// exists.
type jobInput struct {
	io.Reader
	join func()
}

func (r *jobInput) Read(p []byte) (int, error) {
	r.join()
	return r.Reader.Read(p)
}

func (c *hookChildren) join(pid uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	if err = windows.AssignProcessToJobObject(c.job, process); err == nil {
		return nil
	}
	// A command that never reads its input, such as a listing, can be done
	// already. It starts no worker.
	if state, waitErr := windows.WaitForSingleObject(process, 0); waitErr == nil && state == windows.WAIT_OBJECT_0 {
		return nil
	}
	return err
}

// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION
type jobAccounting struct {
	TotalUserTime, TotalKernelTime                     int64
	ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime int64
	TotalPageFaultCount, TotalProcesses                uint32
	ActiveProcesses, TotalTerminatedProcesses          uint32
}

// wait blocks until every tracked process has exited. No command may be
// tracked after it.
func (c *hookChildren) wait(t *testing.T) {
	t.Helper()
	c.once.Do(func() {
		defer windows.CloseHandle(c.job)
		c.mu.Lock()
		err := errors.Join(c.errs...)
		c.mu.Unlock()
		if err != nil {
			t.Errorf("track hook processes: %v", err)
		}
		for deadline := time.Now().Add(hookChildrenWait); ; time.Sleep(10 * time.Millisecond) {
			var info jobAccounting
			if err := windows.QueryInformationJobObject(c.job, windows.JobObjectBasicAccountingInformation,
				uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
				t.Errorf("wait for hook processes: %v", err)
				return
			}
			if info.ActiveProcesses == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("%d processes the hooks started did not exit", info.ActiveProcesses)
				return
			}
		}
	})
}
