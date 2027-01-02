package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func init() { RegisterVerb("scan", runScan) }

func runScan(args []string) int {
	return scanMain(args, os.Stdout, os.Stderr, defaultScanSources)
}

// errScanUnsupportedPlatform is a scan on an operating system it has no artifact list for.
var errScanUnsupportedPlatform = errors.New("unsupported platform")

// scanPlatformSupported reports whether the scan knows where agents keep their files on goos.
func scanPlatformSupported(goos string) bool {
	return goos == "darwin" || goos == "linux" || goos == "windows"
}

func defaultScanSources() (systemscan.Sources, error) {
	if !scanPlatformSupported(runtime.GOOS) {
		return systemscan.Sources{}, errScanUnsupportedPlatform
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return systemscan.Sources{}, err
	}
	openboxHome, err := devconfig.Home()
	if err != nil {
		return systemscan.Sources{}, err
	}
	src := buildScanSources(home, store.Dir(openboxHome), os.Getenv, runtime.GOOS)
	src.RecentRoots = recentScanRoots(home, time.Now())
	return src, nil
}

// recentScanRoots is the projects the agents worked in during the last week, from the
// session states the hooks keep. The home folder is where agents start outside any project.
func recentScanRoots(home string, now time.Time) []string {
	var roots []string
	for _, name := range provider.Supported() {
		states, err := sessionstate.StoreFor(name)
		if err != nil {
			continue
		}
		checkouts, err := states.RecentCheckouts(now)
		if err != nil {
			continue
		}
		roots = append(roots, checkouts...)
	}
	resolved, err := filepath.EvalSymlinks(home)
	return slices.DeleteFunc(roots, func(root string) bool {
		return root == filepath.Clean(home) || (err == nil && root == resolved) || filepath.Dir(root) == root
	})
}

func buildScanSources(home, safetyDir string, getenv func(string) string, goos string) systemscan.Sources {
	return systemscan.Sources{
		InventoryDir: safetyDir,
		Executable: func(name provider.Name) bool {
			return toolExecutable(string(name), home, getenv)
		},
		Descriptors: func(name provider.Name, roots []string) ([]systemscan.ArtifactDescriptor, []string, error) {
			return providers.ScanArtifacts(name, home, getenv, roots, goos)
		},
	}
}

func scanMain(args []string, stdout, stderr io.Writer, sources func() (systemscan.Sources, error)) int {
	var events *machine.Writer
	var withChecker, withSemgrep bool
	for _, arg := range args {
		switch {
		case arg == "--json" && events == nil:
			events = machine.NewWriter(stdout)
		case arg == "--with-checker" && !withChecker:
			withChecker = true
		case arg == "--with-semgrep" && !withSemgrep:
			withSemgrep = true
		default:
			fmt.Fprintln(stderr, "Usage: openbox scan [--json] [--with-checker] [--with-semgrep]")
			return exitUsage
		}
	}

	fail := func() int {
		const message = "The system scan could not produce a report."
		if events == nil || events.Error("scan_failed", message, nil) != nil {
			fmt.Fprintln(stderr, message)
		}
		return exitError
	}
	src, err := sources()
	if errors.Is(err, errScanUnsupportedPlatform) {
		const message = "Security Check isn't available on this operating system."
		if events == nil || events.Error("unsupported_platform", message, nil) != nil {
			fmt.Fprintln(stderr, message)
		}
		return exitError
	}
	if err != nil {
		return fail()
	}
	// The run is numbered by the instant it started, in microseconds (exact in a JavaScript number): a scan started later has a larger
	// number even when both finish within the same scanned_at second. The scan writes nothing, so the
	// number is the clock's, not a stored counter's.
	run := uint64(time.Now().UnixMicro())

	limits := systemscan.DefaultLimits()
	if withSemgrep {
		configureSemgrepScan(&src)
		limits = systemscan.DeepScanLimits()
	}
	ctx, cancel := scanContext(withSemgrep)
	defer cancel()
	var progressErr error
	result, err := systemscan.Run(ctx, src, limits, func(stage string) {
		if events == nil || progressErr != nil {
			return
		}
		progressErr = events.Event("step", map[string]any{"name": stage, "status": "running"})
		if progressErr != nil {
			cancel()
		}
	})
	if err != nil || progressErr != nil {
		return fail()
	}
	result.Run = run
	line, err := systemscan.Finalize(&result)
	if err != nil {
		return fail()
	}
	if withChecker {
		result.CheckerAdvice = scanCheckerAdvice(ctx, result, reviewScanFindings)
		if len(result.CheckerAdvice) > 0 {
			line, err = systemscan.Finalize(&result)
			if err != nil {
				return fail()
			}
		}
	}

	if events == nil {
		if _, err := io.WriteString(stdout, scanHumanSummary(result)); err != nil {
			return fail()
		}
		return exitOK
	}
	if err := events.Event("step", map[string]any{
		"name": "complete", "status": "ok",
		"scanned": result.Summary.Scanned, "skipped": result.Summary.Skipped, "findings": result.Summary.Findings,
	}); err != nil {
		return fail()
	}
	if n, err := stdout.Write(line); err != nil || n != len(line) {
		// The stream may already contain part of the document.
		fmt.Fprintln(stderr, "The system scan could not write its report.")
		return exitError
	}
	return exitOK
}

func scanHumanSummary(result systemscan.Result) string {
	var out strings.Builder
	var eligible int
	var evidenceUnknown bool
	for _, p := range result.Providers {
		evidenceUnknown = evidenceUnknown || p.EvidenceUnknown
		if p.Installed || p.Governed {
			eligible++
		}
	}
	switch {
	case result.Summary.Scanned > 0:
		fmt.Fprintf(&out, "Artifacts scanned: %d. Findings: %d.\n", result.Summary.Scanned, result.Summary.Findings)
	case eligible == 0 && evidenceUnknown:
		fmt.Fprintln(&out, "No supported providers could be confirmed.")
	case eligible == 0:
		fmt.Fprintln(&out, "No supported providers detected.")
	default:
		fmt.Fprintln(&out, "No supported artifacts were scanned.")
	}
	if eligible > 0 && result.Scope.KnownRoots == 0 {
		fmt.Fprintln(&out, "No project folder was checked: none had a session in the last week.")
	}
	if result.Outcome == "partial" {
		fmt.Fprintf(&out, "Coverage is partial (skipped: %d, truncated: %d, unavailable: %d).\n",
			result.Summary.Skipped, result.Summary.Truncated, result.Summary.Unavailable)
	}
	if len(result.NotCovered) > 0 {
		surfaces := make([]string, len(result.NotCovered))
		for i, gap := range result.NotCovered {
			surfaces[i] = fmt.Sprintf("%s (%s)", strings.ReplaceAll(gap.Surface, "_", " "), gap.Provider)
		}
		fmt.Fprintf(&out, "Not covered by this scan: %s.\n", strings.Join(surfaces, ", "))
	}
	printed := make(map[string]bool)
	for _, skip := range result.Skips {
		if (skip.Reason == systemscan.SkillDeepScanUnavailable || skip.Reason == systemscan.ProjectDeepScanUnavailable) &&
			skip.Detail != "" && !printed[skip.Detail] {
			fmt.Fprintln(&out, skip.Detail)
			printed[skip.Detail] = true
		}
	}
	for _, advice := range result.CheckerAdvice {
		fmt.Fprintf(&out, "Checker review (%s): %s.\n", advice.Provider, strings.ReplaceAll(advice.Status, "_", " "))
	}
	return out.String()
}
