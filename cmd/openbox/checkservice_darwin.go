package main

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	checkServiceLabel  = "ai.openbox.check-updates"
	checkServiceJob    = "system/" + checkServiceLabel
	checkServiceSocket = "/var/run/" + checkServiceLabel + ".sock"
)

// checkServiceDefinition starts the engine when something connects. Every
// account may connect (mode 0666): see checkservice.go for what that allows.
func checkServiceDefinition() []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>` + checkServiceLabel + `</string>
<key>AssociatedBundleIdentifiers</key><string>ai.openbox.desktop</string>
<key>ProgramArguments</key><array><string>` + html.EscapeString(devconfig.AdminEnginePath()) + `</string><string>` + checkServiceCommand + `</string></array>
<key>Sockets</key><dict><key>Requests</key><dict>
<key>SockPathName</key><string>` + checkServiceSocket + `</string>
<key>SockPathMode</key><integer>438</integer>
</dict></dict>
<key>inetdCompatibility</key><dict><key>Wait</key><true/></dict>
</dict></plist>
`)
}

// checkPeerUID is the account at the other end of conn, from the kernel.
func checkPeerUID(conn net.Conn) (int, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a local connection")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credErr != nil {
		return 0, credErr
	}
	return int(cred.Uid), nil
}

func checkServiceLoaded() (bool, error) {
	job, err := readLaunchAgentJobWith(relayLaunchctl, checkServiceJob)
	if err != nil {
		return false, err
	}
	if job.program == "" {
		return false, nil
	}
	if job.program != devconfig.AdminEnginePath() || job.path != devconfig.AdminCheckServicePath() {
		return false, errors.New("another launch daemon uses the name " + checkServiceLabel)
	}
	return true, nil
}

// installCheckService puts the service in place during an administrator step.
// A loaded service is left running, because it may be the one applying this
// update. launchd reads a changed definition at the next restart.
func installCheckService() error {
	if !checkServiceAvailable() || os.Geteuid() != 0 {
		return nil
	}
	loaded, err := checkServiceLoaded()
	if err != nil {
		return err
	}
	path := devconfig.AdminCheckServicePath()
	raw, found, err := readManagedFile(path)
	if err != nil {
		return err
	}
	if want := checkServiceDefinition(); !found || !bytes.Equal(raw, want) {
		if err := writeManagedFile(path, want); err != nil {
			return err
		}
	}
	if loaded {
		return nil
	}
	if _, err := relayLaunchctl("launchctl", "bootstrap", "system", path); err != nil {
		if live, checkErr := checkServiceLoaded(); checkErr != nil || !live {
			return errors.Join(fmt.Errorf("starting the update service: %w", err), checkErr, os.Remove(path))
		}
	}
	return nil
}

// removeCheckService stops the service and removes its definition. It runs
// before the engine it starts is removed.
func removeCheckService() error {
	if !checkServiceInstalled() {
		return nil
	}
	path := devconfig.AdminCheckServicePath()
	if _, _, err := readManagedFile(path); err != nil {
		return err
	}
	loaded, err := checkServiceLoaded()
	if err != nil {
		return err
	}
	if loaded {
		if _, err := relayLaunchctl("launchctl", "bootout", checkServiceJob); err != nil {
			return err
		}
		for deadline := time.Now().Add(30 * time.Second); loaded; time.Sleep(launchdJobPollInterval) {
			if time.Now().After(deadline) {
				return errors.New("the update service is still running")
			}
			if loaded, err = checkServiceLoaded(); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	// A copy the service was making when it stopped.
	removeStaleCheckWork(checkWorkRoot)
	if err := os.Remove(checkServiceSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
