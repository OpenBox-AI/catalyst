package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

//go:embed windows-lane-tasks.ps1
var taskScript string

func init() {
	listUninstallTasks = windowsUninstallTasks
	listEarlierSetupTasks = func(home string) ([]uninstallTask, error) {
		return inventoryWindowsTasks(home, true)
	}
}

type windowsTask struct {
	Path, Lane, Revision, Executable, Arguments string
	CurrentAccount, KnownName                   bool
	SetupTask, SetupDefinition                  bool
}

type taskRequest struct {
	Path, Revision string
	SetupOnly      bool
}

// Start the system copy without a profile or a window. Only the fixed script
// is code. Unicode task names and definition hashes travel as JSON on stdin.
func callTaskScheduler(request taskRequest) ([]windowsTask, error) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"),
		"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", taskScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	input, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, errors.New("Windows Task Scheduler did not respond within 30 seconds")
	}
	if err != nil {
		return nil, fmt.Errorf("could not run Windows Task Scheduler check: %w", err)
	}
	var report struct {
		Tasks *[]windowsTask
		Error string
	}
	if err := json.Unmarshal(output, &report); err != nil {
		return nil, fmt.Errorf("could not read the Windows Task Scheduler response: %w", err)
	}
	if report.Error != "" {
		return nil, errors.New(report.Error)
	}
	if report.Tasks == nil {
		return nil, errors.New("Windows Task Scheduler did not verify the operation")
	}
	return *report.Tasks, nil
}

func windowsProfile() (string, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return "", fmt.Errorf("identify the current Windows account: %w", err)
	}
	defer token.Close()
	profile, err := token.GetUserProfileDirectory()
	if err != nil {
		return "", fmt.Errorf("identify the Windows profile that owns the installed CLI: %w", err)
	}
	return profile, nil
}

func windowsUninstallTasks(home string) ([]uninstallTask, error) {
	return inventoryWindowsTasks(home, false)
}

func inventoryWindowsTasks(home string, setupOnly bool) ([]uninstallTask, error) {
	registered, err := callTaskScheduler(taskRequest{SetupOnly: setupOnly})
	if err != nil || len(registered) == 0 {
		return nil, err
	}
	profile, err := windowsProfile()
	if err != nil {
		return nil, err
	}
	var tasks []uninstallTask
	for _, task := range registered {
		// A dummy argv[0] gives the first service argument the same Windows
		// quoting semantics as every subsequent argument.
		args, parseErr := windows.DecomposeCommandLine("openbox.exe " + task.Arguments)
		if !task.KnownName && (!task.CurrentAccount || !installedTaskCLI(profile, task.Executable) ||
			parseErr != nil || len(args) < 2 || args[1] != task.Lane) {
			// Merely mentioning OpenBox and telemetry in an unrelated job's
			// name is not evidence that this installation owns it.
			continue
		}
		tasks = append(tasks, uninstallTask{lane: task.Lane, path: task.Path, remove: func() error {
			if !task.KnownName || task.Revision == "" {
				return errors.New("could not verify the registered OpenBox task name or definition")
			}
			if !strings.EqualFold(filepath.Clean(home), filepath.Clean(profile)) {
				return errors.New("the uninstall home differs from the current Windows account profile")
			}
			if task.Executable == "" {
				return errors.New("expected one executable action in the scheduled task")
			}
			if parseErr != nil || len(args) < 2 {
				return errors.New("could not read the scheduled action's arguments")
			}
			if err := verifyLaneTask(profile, task.Lane, task.CurrentAccount, task.Executable, args[1:], task.SetupTask, task.SetupDefinition); err != nil {
				return err
			}
			_, err := callTaskScheduler(taskRequest{Path: task.Path, Revision: task.Revision})
			return err
		}})
	}
	return tasks, nil
}
