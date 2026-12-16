//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func launchPlatformSupported() error { return nil }

type launchTerminal struct {
	fd, group       int
	original, child *term.State
}

func (t *launchTerminal) restore() {
	if t == nil {
		return
	}
	ignored := signal.Ignored(syscall.SIGTTOU)
	signal.Ignore(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(t.fd, unix.TIOCSPGRP, t.group)
	_ = term.Restore(t.fd, t.original)
	if !ignored {
		signal.Reset(syscall.SIGTTOU)
	}
}

func (t *launchTerminal) resume(pid int) error {
	if t == nil {
		return nil
	}
	owner, err := unix.IoctlGetInt(t.fd, unix.TIOCGPGRP)
	if err != nil {
		return err
	}
	if owner != syscall.Getpgrp() {
		return nil
	} // bg must leave the shell foreground.
	if t.child != nil {
		if err = term.Restore(t.fd, t.child); err != nil {
			return err
		}
	}
	return unix.IoctlSetPointerInt(t.fd, unix.TIOCSPGRP, pid)
}

// launchFiles retains the caller's actual descriptors, so a terminal stays a
// terminal. The supervisor owns no pipe-copy goroutines or pseudo-terminal.
func launchFiles(cmd *exec.Cmd) ([]*os.File, func(), error) {
	streams := []any{cmd.Stdin, cmd.Stdout, cmd.Stderr}
	files := make([]*os.File, 3)
	var owned []*os.File
	cleanup := func() {
		for _, f := range owned {
			_ = f.Close()
		}
	}
	for i, stream := range streams {
		if stream == nil {
			flag := os.O_WRONLY
			if i == 0 {
				flag = os.O_RDONLY
			}
			f, err := os.OpenFile(os.DevNull, flag, 0)
			if err != nil {
				cleanup()
				return nil, func() {}, err
			}
			files[i] = f
			owned = append(owned, f)
		} else if f, ok := stream.(*os.File); ok {
			files[i] = f
		} else {
			cleanup()
			return nil, func() {}, errors.New("scoped launch requires file-descriptor input and output")
		}
	}
	return files, cleanup, nil
}

type launchWait struct {
	status syscall.WaitStatus
	err    error
}

// superviseLaunch owns the only waiter, including stop/continue events. It
// never combines Wait4 with exec.Cmd.Wait, which would race to reap the child.
func superviseLaunch(cmd *exec.Cmd, renew, suspend func() error) (int, bool, error) {
	files, closeFiles, err := launchFiles(cmd)
	if err != nil {
		return 1, false, err
	}
	defer closeFiles()
	attr := &syscall.SysProcAttr{Setpgid: true}
	var terminal *launchTerminal
	fd := int(files[0].Fd())
	if term.IsTerminal(fd) {
		group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if err != nil || group != syscall.Getpgrp() {
			return 1, false, errors.New("run scoped Codex in the foreground")
		}
		state, err := term.GetState(fd)
		if err != nil {
			return 1, false, errors.New("cannot save terminal settings")
		}
		terminal = &launchTerminal{fd: fd, group: group, original: state}
		attr.Foreground = true
		attr.Ctty = fd
		defer terminal.restore()
	}
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGTSTP)
	defer signal.Stop(signals)
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	child, err := os.StartProcess(cmd.Path, cmd.Args, &os.ProcAttr{Dir: cmd.Dir, Env: env, Files: files, Sys: attr})
	if err != nil {
		return 1, false, errors.New("could not start Codex CLI")
	}
	defer child.Release()
	pid := child.Pid
	events := make(chan launchWait, 4)
	go func() {
		for {
			var status syscall.WaitStatus
			_, err := syscall.Wait4(pid, &status, syscall.WUNTRACED|syscall.WCONTINUED, nil)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			events <- launchWait{status, err}
			if err != nil || status.Exited() || status.Signaled() {
				return
			}
		}
	}()
	ticker := time.NewTicker(launchcontext.RenewEvery)
	defer ticker.Stop()
	var deadline <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	var lifecycleErr error
	stop := func(sig syscall.Signal) {
		_ = syscall.Kill(-pid, sig)
		if sig == syscall.SIGTERM || sig == syscall.SIGHUP {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
			if timer == nil {
				timer = time.NewTimer(3 * time.Second)
				deadline = timer.C
			}
		}
	}
	suspended := false
	for {
		select {
		case event := <-events:
			status := event.status
			if event.err != nil || status.Exited() || status.Signaled() {
				finishLaunchGroup(pid)
				if lifecycleErr != nil {
					return 1, true, lifecycleErr
				}
				if event.err != nil {
					return 1, true, errors.New("could not wait for Codex CLI")
				}
				if status.Signaled() {
					return 128 + int(status.Signal()), true, nil
				}
				return status.ExitStatus(), true, nil
			}
			if status.Stopped() {
				if lifecycleErr != nil {
					stop(syscall.SIGTERM)
					continue
				}
				if err := suspend(); err != nil {
					lifecycleErr = errors.New("could not preserve launch attribution while suspended")
					stop(syscall.SIGTERM)
					continue
				}
				suspended = true
				if terminal != nil {
					terminal.child, _ = term.GetState(terminal.fd)
					terminal.restore()
				}
				// The shell sees the wrapper stop and can resume it with fg or bg.
				_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
				if err := renew(); err != nil {
					lifecycleErr = errors.New("launch attribution expired while suspended; start a new scoped session")
					stop(syscall.SIGTERM)
					continue
				}
				suspended = false
				if err := terminal.resume(pid); err != nil {
					lifecycleErr = errors.New("could not restore Codex terminal ownership")
					stop(syscall.SIGTERM)
					continue
				}
				_ = syscall.Kill(-pid, syscall.SIGCONT)
			} else if status.Continued() && suspended {
				if err := renew(); err != nil {
					lifecycleErr = errors.New("launch attribution expired while suspended")
					stop(syscall.SIGTERM)
				}
				suspended = false
			}
		case sig := <-signals:
			if s, ok := sig.(syscall.Signal); ok {
				stop(s)
			}
		case <-deadline:
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			deadline = nil
		case <-ticker.C:
			if err := renew(); err != nil {
				lifecycleErr = errors.New("launch attribution lease could not be renewed; stopping the scoped session")
				ticker.Stop()
				stop(syscall.SIGTERM)
			}
		}
	}
}

func finishLaunchGroup(pid int) {
	if syscall.Kill(-pid, syscall.SIGTERM) != nil {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGCONT)
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
