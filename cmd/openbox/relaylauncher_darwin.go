package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/google/renameio/v2"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	relayDaemonLabel = "ai.openbox.relay"
	relayDaemonPath  = "/Library/LaunchDaemons/" + relayDaemonLabel + ".plist"
	relayDaemonJob   = "system/" + relayDaemonLabel
	relaySafePath    = "PATH=/usr/bin:/bin:/usr/sbin:/sbin"
)

func relayDaemonDefinition() []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + relayDaemonLabel + `</string>
<key>ProgramArguments</key><array><string>` + html.EscapeString(devconfig.AdminEnginePath()) + `</string><string>relay-supervisor</string></array>
<key>KeepAlive</key><true/>
<key>ExitTimeOut</key><integer>10</integer>
</dict></plist>
`)
}

func relayLaunchctl(_ string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/launchctl", args...)
	cmd.Env = []string{relaySafePath, "LANG=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if args[0] == "print" && launchdPrintSaysAbsent(errors.New(string(out))) {
			return "", errors.New("could not find service")
		}
		return "", errors.New("relay launchctl " + args[0] + " failed")
	}
	return string(out), nil
}

func relayDaemonOwned(job launchAgentJob, installed bool) error {
	if job.program != "" && (!installed || job.program != devconfig.AdminEnginePath() || job.path != relayDaemonPath) {
		return errors.New("conflicting relay launch daemon")
	}
	return nil
}

func checkRelayDaemon() (installed, loaded bool, err error) {
	if os.Geteuid() != 0 {
		return false, false, errors.New("relay daemon management requires root")
	}
	f, info, err := openEngineFile(relayDaemonPath)
	if err == nil {
		defer f.Close()
		if checkAdminCopy(f, info) != nil || info.Size() != int64(len(relayDaemonDefinition())) {
			return false, false, errors.New("unsafe relay launch daemon file")
		}
		data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
		if err != nil || !bytes.Equal(data, relayDaemonDefinition()) {
			return false, false, errors.New("unexpected relay launch daemon definition")
		}
		installed = true
	} else if !os.IsNotExist(err) {
		return false, false, err
	}
	job, err := readLaunchAgentJobWith(relayLaunchctl, relayDaemonJob)
	if err != nil {
		return false, false, err
	}
	return installed, job.program != "", relayDaemonOwned(job, installed)
}

func startRelaySupervisor() error {
	installed, loaded, err := checkRelayDaemon()
	if err != nil {
		return err
	}
	if err := verifyRelayBinaries(); err != nil {
		return err
	}
	if loaded {
		// launchd tears down the previous process group before replacing it.
		_, err = relayLaunchctl("launchctl", "kickstart", "-k", relayDaemonJob)
		return err
	}
	if !installed {
		if err := renameio.WriteFile(relayDaemonPath, relayDaemonDefinition(), 0o644, renameio.WithTempDir(filepath.Dir(relayDaemonPath))); err != nil {
			return err
		}
	}
	_, err = relayLaunchctl("launchctl", "bootstrap", "system", relayDaemonPath)
	if err != nil && !installed {
		// A timeout can leave a loaded service. Preserve the definition
		// for verified teardown if launchd state is uncertain.
		if exists, live, checkErr := checkRelayDaemon(); checkErr == nil && exists && !live {
			return errors.Join(err, os.Remove(relayDaemonPath))
		}
	}
	return err
}

func stopRelaySupervisor() error {
	installed, loaded, err := checkRelayDaemon()
	if err != nil || !installed {
		return err
	}
	if loaded {
		if _, err := relayLaunchctl("launchctl", "bootout", relayDaemonJob); err != nil {
			return err
		}
		deadline := time.Now().Add(15 * time.Second)
		for {
			_, loaded, err = checkRelayDaemon()
			if err != nil {
				return err
			}
			if !loaded {
				break
			}
			if time.Now().After(deadline) {
				return errors.New("relay launch daemon still loaded")
			}
			time.Sleep(launchdJobPollInterval)
		}
	}
	return os.Remove(relayDaemonPath)
}

func relayWorkerCommand(uid int) (*exec.Cmd, error) {
	if uid <= 0 || uint64(uid) >= 1<<32-1 {
		return nil, errors.New("invalid relay worker uid")
	}
	id := strconv.Itoa(uid)
	account, err := user.LookupId(id)
	if err != nil || account.Uid != id || !filepath.IsAbs(account.HomeDir) || account.Username == "" {
		return nil, errors.New("invalid relay worker account")
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return nil, errors.New("invalid relay worker group")
	}
	// Leave NoSetGroups false: syscall drops inherited supplementary
	// groups before switching to the approved UID and primary GID.
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	cmd := exec.Command(devconfig.AdminEnginePath(), "relay-worker")
	cmd.Dir = "/"
	cmd.Env = []string{relaySafePath, "HOME=" + account.HomeDir, "USER=" + account.Username, "LOGNAME=" + account.Username}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	return cmd, nil
}

func runRelaySupervisor() error {
	if os.Geteuid() != 0 || os.Getppid() != 1 {
		return errors.New("relay supervisor requires system launchd")
	}
	if err := verifyRelayBinaries(); err != nil {
		return err
	}
	grant, err := readRelayGrant()
	if err != nil {
		return err
	}
	defer clear(grant.Wrapped)
	cmd, err := relayWorkerCommand(grant.UID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(grant)
	clear(grant.Wrapped)
	if err != nil || len(payload) > maxRelayGrant {
		return errors.New("cannot encode relay grant")
	}
	defer clear(payload)
	// os/exec copies a non-file Reader through an anonymous stdin pipe.
	// Leave stdout and stderr nil so worker diagnostics go to /dev/null.
	cmd.Stdin = bytes.NewReader(payload)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return errors.New("cannot launch relay worker")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case sig := <-signals:
		_ = cmd.Process.Signal(sig)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		return nil
	}
}
