package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { registerAppVerb("scanner", (*app).runScanner) }

// The resident scanner's memory settings. The compiled rule
// corpus is about 95 MB of live heap and a busy session adds about 50 MB of
// queued content and matcher state. With Go's defaults (GOGC=100) the heap
// goal is twice the live heap, so one busy session left the lane near 350 MB
// for good. A lower GOGC keeps the goal closer to the live set, the soft limit
// makes the GC work harder before the heap passes it, and the idle release
// hands the grown heap back once the session goes quiet. GOGC and GOMEMLIMIT
// in the environment win over these.
const (
	scannerMemoryLimit = 256 << 20
	scannerGCPercent   = 50
	scannerIdleRelease = 30 * time.Second
)

// scannerGC applies the scanner's GC settings unless the environment already
// sets them. It reports what it applied for the start-up log; -1 means the
// environment's value stands.
func scannerGC(getenv func(string) string, setLimit func(int64) int64, setPercent func(int) int) (limit int64, percent int) {
	limit, percent = -1, -1
	if getenv("GOMEMLIMIT") == "" {
		setLimit(scannerMemoryLimit)
		limit = scannerMemoryLimit
	}
	if getenv("GOGC") == "" {
		setPercent(scannerGCPercent)
		percent = scannerGCPercent
	}
	return limit, percent
}

func (a *app) runScanner(args []string) int {
	return scannerLaneMain(context.Background(), args, a.stdout, a.stderr, a.storageTaskHome)
}

// scannerLaneDir is the safety directory for the scanner and its CLI clients:
// OPENBOX_SAFETY_DIR (baked into the lane unit) or <home>/safety. Hooks never
// call this; they use store.Dir.
func scannerLaneDir(home string) string { return store.LaneDir(os.Getenv, home) }

func scannerMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return scannerLaneMain(ctx, args, stdout, stderr, "")
}

func scannerLaneMain(ctx context.Context, args []string, stdout, stderr io.Writer, taskHome string) int {
	if len(args) > 0 && args[0] == "status" {
		return scannerStatus(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("scanner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: openbox scanner [flags]   (or: openbox scanner status)")
		fs.PrintDefaults()
	}
	socket := fs.String("socket", "", "unix socket to listen on (default <safety dir>/scanner.sock)")
	dirFlag := fs.String("safety-dir", "", "safety directory, written into the unit at install time (default $OPENBOX_SAFETY_DIR, else <OpenBox home>/safety)")
	grace := fs.Duration("shutdown-grace", 30*time.Second, "how long queued work may run after a stop signal")
	verbose := fs.Bool("verbose", false, "log every request")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	dir := *dirFlag
	if dir == "" {
		home, err := devconfig.Home()
		if err != nil {
			fmt.Fprintln(stderr, "scanner:", err)
			return exitError
		}
		dir = scannerLaneDir(home)
	}
	if *socket == "" {
		*socket = store.SocketPath(dir)
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	memLimit, gcPercent := scannerGC(os.Getenv, debug.SetMemoryLimit, debug.SetGCPercent)
	if _, err := store.EnsureDevice(dir); err != nil {
		fmt.Fprintln(stderr, "scanner:", err)
		return exitError
	}
	atr.InitBacktracking()
	start := time.Now()
	corpus, err := atr.LoadRuntime()
	if err != nil {
		fmt.Fprintln(stderr, "scanner:", err)
		return exitError
	}
	workers := runtime.GOMAXPROCS(0)
	if workers > 4 {
		workers = 4
	}
	eng := atr.New(corpus, atr.Options{Workers: workers})
	compileMS := time.Since(start).Milliseconds()
	logger.Info("scanner: compiled", "compile_ms", compileMS, "rules", len(eng.Rules()), "corpus_version", eng.CorpusVersion(),
		"mem_limit", memLimit, "gc_percent", gcPercent)

	ln, err := scanner.Listen(dir, *socket)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	srv := &scanner.Server{Dir: dir, Engine: eng, Logger: logger, BinaryVersion: version, CompileMS: compileMS,
		RecordCoverage: recordScannerCoverage, IdleRelease: scannerIdleRelease}
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	logger.Info("scanner: listening", "socket", *socket)
	go watchHookSettings(sigCtx, dir, logger)
	if home, err := devconfig.Home(); err == nil && dir == store.Dir(home) {
		go watchCredentials(sigCtx, home, logger)
	}
	if taskHome != "" && dir == store.Dir(taskHome) {
		stopStorage := startStorageHousekeeping(sigCtx, taskHome, logger)
		defer stopStorage()
		stopRunaway := startRunawayLane(sigCtx, taskHome, logger)
		defer stopRunaway()
	}
	if err := srv.Serve(sigCtx, ln); err != nil {
		fmt.Fprintln(stderr, err)
		return exitError
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), *grace)
	defer cancel()
	if err := srv.Wait(waitCtx); err != nil {
		logger.Warn("scanner: grace ended with work queued", "err", err)
	}
	_ = os.Remove(*socket)
	logger.Info("scanner: stopped")
	return exitOK
}

func recordScannerCoverage(provider, sessionRef string, outcome scanner.ScanOutcome) {
	constraints.EmitCheckOccurrence(constraints.CheckOccurrence{
		Provider: provider, SessionID: sessionRef, ID: outcome.Ref,
		Check: constraints.LabelCheckSafety, Rule: constraints.RuleScannerCoverage,
		Stage: constraints.CheckpointScannerSettlement, RuleVersion: outcome.CorpusVersion,
		CoverageRef: outcome.Ref, CoverageState: string(outcome.State),
	})
}

func scannerStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scanner status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "the scanner's socket (default <safety dir>/scanner.sock)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *socket == "" {
		home, err := devconfig.Home()
		if err != nil {
			fmt.Fprintln(stderr, "scanner:", err)
			return exitError
		}
		*socket = store.SocketPath(scannerLaneDir(home))
	}
	c := &scanner.Client{Socket: *socket, Deadline: time.Second, AckWait: 2 * time.Second}
	st, err := c.Status(context.Background())
	if err != nil {
		fmt.Fprintln(stderr, "scanner: unreachable")
		return exitUnreachable
	}
	fmt.Fprintf(stdout, "corpus_version=%s binary_version=%s\n", st.CorpusVersion, st.BinaryVersion)
	fmt.Fprintf(stdout, "rules=%d queue_depth=%d dropped_total=%d budget_exceeded_total=%d findings_written=%d compile_ms=%d uptime_s=%d\n",
		st.Rules, st.QueueDepth, st.DroppedTotal, st.BudgetExceededTotal, st.FindingsWritten, st.CompileMS, st.UptimeS)
	return exitOK
}
