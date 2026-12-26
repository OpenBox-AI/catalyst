//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/discover"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/manager"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// resourcesMemoryLimit bounds the resident resource lane's heap.
const resourcesMemoryLimit = 256 << 20

// resourcesSchemaVersion is the version of `openbox resources status --json`,
// which the desktop app reads (one object on one line).
const resourcesSchemaVersion = 1

func (a *app) runResources(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, resourcesUsage)
		return exitUsage
	}
	switch args[0] {
	case "serve":
		return resourcesServe(context.Background(), args[1:], a.stderr, a.teamVaultSource(), a.startTeamPresence)
	case "status":
		return resourcesStatus(args[1:], a.stdout, a.stderr)
	default:
		return a.resourcesVerb(args[0], args[1:])
	}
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

// resourcesStatusDoc is the `--json` document: the lane's status with the
// schema version the desktop app checks.
type resourcesStatusDoc struct {
	SchemaVersion int `json:"schema_version"`
	api.Status
}

func resourcesStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resources status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", "", "the lane's directory (default <OpenBox home>/resources)")
	asJSON := fs.Bool("json", false, "print JSON")
	stopped := fs.Bool("stopped", false, "also list what was stopped")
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
	st, err := fetchResourcesStatus(lane.SocketPath(dir), 3*time.Second)
	if err != nil {
		fmt.Fprintln(stderr, "resources:", err)
		return exitUnreachable
	}
	if *asJSON {
		b, err := json.Marshal(resourcesStatusDoc{SchemaVersion: resourcesSchemaVersion, Status: st})
		if err != nil {
			fmt.Fprintln(stderr, "resources:", err)
			return exitError
		}
		fmt.Fprintf(stdout, "%s\n", b)
		return exitOK
	}
	printResourcesStatus(stdout, st)
	printResourcesDetail(stdout, st, *stopped)
	return exitOK
}

// fetchResourcesStatus asks the lane at socket for its status. A variable
// because it dials a real socket.
var fetchResourcesStatus = func(socket string, timeout time.Duration) (api.Status, error) {
	api.SocketPath = socket
	var st api.Status
	err := api.CallTimeout(timeout, "/status", api.Req{Via: "cli"}, &st)
	if errors.Is(err, api.ErrDaemonDown) {
		return st, fmt.Errorf("the resource lane is not running; run `openbox init` to install it")
	}
	return st, err
}

func printResourcesStatus(w io.Writer, st api.Status) {
	m := st.Mem
	fmt.Fprintf(w, "memory: %.1f of %.1f GB available (%d%% free), swap %.1f GB used, pressure %s\n",
		m.AvailableMB/1024, m.TotalMB/1024, m.FreePercent, m.SwapUsedMB/1024, pressureName(m.PressureLevel))
	ids := make([]string, 0, len(st.Resources))
	for id := range st.Resources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		fmt.Fprintln(w, "running: no heavy work found")
	} else {
		fmt.Fprintf(w, "running: %d\n", len(ids))
		for _, id := range ids {
			r := st.Resources[id]
			fmt.Fprintf(w, "  %-28s %-18s %7.0f MB  %s\n", r.ID, r.Kind, r.MemMB, r.Name)
		}
	}
	srcs := make([]string, 0, len(st.Sources))
	for src := range st.Sources {
		srcs = append(srcs, src)
	}
	sort.Strings(srcs)
	for _, src := range srcs {
		if why := st.Sources[src]; why != "" {
			fmt.Fprintf(w, "not read: %s (%s)\n", src, why)
		}
	}
}

func pressureName(level int) string {
	switch level {
	case 1:
		return "normal"
	case 2:
		return "warning"
	case 4:
		return "critical"
	default:
		return "unknown"
	}
}

func storageUnderPressure() bool { return sysinfo.PressureLevel() >= 2 }
