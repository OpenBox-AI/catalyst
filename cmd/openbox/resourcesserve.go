//go:build darwin || linux

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/discover"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/manager"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// resourcesMemoryLimit bounds the resident resource lane's heap.
const resourcesMemoryLimit = 256 << 20

func (a *app) serveResources(args []string) int {
	return resourcesServe(context.Background(), args, a.stderr, a.teamVaultSource(), a.startTeamPresence)
}

// resourcesServe is the resident lane: the resource manager, serving its
// socket until it is told to stop. It takes the lane lock before the manager
// reads its state, so a second lane never sweeps, pauses or writes either.
//
// alongside runs beside the lane until it stops: team presence.
func resourcesServe(ctx context.Context, args []string, stderr io.Writer, team vaultlane.TeamSource, alongside ...func(context.Context, *slog.Logger)) int {
	fs := flag.NewFlagSet("resources serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "the lane's directory, written into the unit at install time (default <OpenBox home>/resources)")
	grace := fs.Duration("shutdown-grace", 30*time.Second, "how long requests in flight may run after a stop signal")
	verbose := fs.Bool("verbose", false, "log at debug level")
	notify := fs.Bool("notify", true, "show a macOS notification when something is stopped or needs the developer")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	dir := *dirFlag
	if dir == "" {
		home, err := devconfig.Home()
		if err != nil {
			fmt.Fprintln(stderr, "resources:", err)
			return exitError
		}
		dir = resourcesDir(home)
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	debug.SetMemoryLimit(resourcesMemoryLimit)
	discover.RestoredDir = filepath.Join(dir, "restored")

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	unlock, err := lane.Lock(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	defer unlock()
	opts := manager.Options{Dir: dir, Version: version, Log: stderr}
	if *notify && runtime.GOOS == "darwin" {
		opts.Notify = manager.OSANotify
	}
	m := manager.New(opts)
	defer m.Close()
	go m.Run(sigCtx)
	// The vault keeps its record (no secrets) beside the socket; its grants end with the lane.
	if vaultlane.E2E {
		logger.Warn("resources: vaulte2e test build: this binary's own CLI counts as the OpenBox app for the vault; never use it outside a test")
	}
	// The lane signs the key it offers for each vault answer with the approval key: load it
	// now, so a locked or missing key shows here and not as a failure behind a Touch ID
	// prompt. Without it the vault takes no secret; leases go on as before.
	if err := approvalsig.ProcessPeerSigner(approvalsig.RoleLaneSession).Load(); err != nil {
		logger.Warn("resources: the approval key is unavailable, so the vault takes no secret until it is; run openbox init again", "err", err)
	}
	vk := vaultlane.New(vaultlane.Options{Dir: dir, Logger: logger, Team: team})
	vaultDone := make(chan struct{})
	go func() { vk.Run(sigCtx); close(vaultDone) }()
	defer func() { stop(); <-vaultDone }() // ends every grant and revokes what can be
	mux := &lane.Mux{Default: m, Prefixes: map[string]lane.Handler{vaultlane.Prefix: vk}}
	stopStorage := startStorageHousekeeping(sigCtx, filepath.Dir(dir), logger)
	defer stopStorage()
	var alongsideDone sync.WaitGroup
	for _, f := range alongside {
		alongsideDone.Add(1)
		go func() { defer alongsideDone.Done(); f(sigCtx, logger) }()
	}
	// Team presence ends what it shared when the lane stops.
	defer func() { stop(); alongsideDone.Wait() }()
	logger.Info("resources: listening", "socket", lane.SocketPath(dir))
	done := make(chan error, 1)
	go func() { done <- lane.ServeLocked(sigCtx, dir, mux) }()
	select {
	case err = <-done:
	case <-sigCtx.Done():
		select {
		case err = <-done:
		case <-time.After(*grace):
			logger.Warn("resources: grace ended with requests in flight")
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	logger.Info("resources: stopped")
	return exitOK
}

func storageUnderPressure() bool { return sysinfo.PressureLevel() >= 2 }
