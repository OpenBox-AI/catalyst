//go:build windows

package laneservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformTaskSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("resolve task account: %w", err)
	}
	return user.User.Sid.String(), nil
}

func platformLookupTaskSID(account string) string {
	sid, _, kind, err := windows.LookupSID("", account)
	if err != nil || kind != windows.SidTypeUser {
		return ""
	}
	return sid.String()
}

func platformTaskRequest(ctx context.Context, req taskRequest) (taskResponse, error) {
	var result taskResponse
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return result, err
	}
	input, err := json.Marshal(req)
	if err != nil {
		return result, err
	}
	// The command is readable, constant PowerShell source. Caller data goes
	// exclusively to the script's UTF-8 stdin.
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", taskSchedulerScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Stdin = bytes.NewReader(input)
	stdout, err := cmd.Output()
	if err != nil {
		return result, taskProcessError(ctx, err)
	}
	if len(stdout) > 256*1024 || json.Unmarshal(stdout, &result) != nil {
		return result, errors.New("Task Scheduler returned an invalid response")
	}
	if result.Error == "" && result.Exists {
		// Registration requests D:P. Some Scheduler versions export an
		// unprotected descriptor with the same two explicit full grants.
		// Validate every actual ACE. The raw readback fences later mutations.
		if _, err := platformTaskAccess(result.DACL, req.SID); err != nil {
			return result, err
		}
		if req.Op == "observe" && result.ImageAtExpectedPath && result.ProcessID != 0 {
			result.CurrentImage, err = windowsTaskImageMatches(result.ProcessID, req.Executable)
			if err != nil {
				return result, fmt.Errorf("verify the running Windows lane executable: %w", err)
			}
		}
	}
	return result, nil
}

func taskProcessError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("Task Scheduler adapter was canceled: %w", ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// Cmd.Output captures bounded stderr on failure. Only match a stable
		// PowerShell error ID, since raw diagnostics can include paths or XML.
		if bytes.Contains(exitErr.Stderr, []byte("ScriptContainedMaliciousContent")) {
			return errors.New("Windows security software blocked the Task Scheduler adapter")
		}
		return fmt.Errorf("Task Scheduler adapter exited with code %d", exitErr.ExitCode())
	}
	return fmt.Errorf("Task Scheduler adapter could not start: %w", err)
}

// A worker owns the only handle to this job. Windows closes it when that
// worker exits (including forced termination), killing inherited adapter
// children before they can outlive the transaction writer. Do not call this
// from setup begin: its independent watchdog must survive begin's exit.
var workerJob struct {
	once   sync.Once
	handle windows.Handle
	err    error
}

func FenceWindowsSetupWorker() error {
	workerJob.once.Do(func() {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			workerJob.err = err
			return
		}
		limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
			windows.CloseHandle(job)
			workerJob.err = err
			return
		}
		if err = windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
			windows.CloseHandle(job)
			workerJob.err = err
			return
		}
		workerJob.handle = job // Deliberately retained until this process exits.
	})
	if workerJob.err != nil {
		return fmt.Errorf("cannot fence Windows setup worker: %w", workerJob.err)
	}
	return nil
}
