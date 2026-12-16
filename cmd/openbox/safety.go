package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// This file is the only owner of the `safety` verb. A subcommand ships by
// adding its handler to safetySubcommands from its own file's init(); no
// other file calls RegisterVerb("safety"), which panics on a second
// registration.
func init() { RegisterVerb("safety", runSafety) }

// safetySubcommands maps `openbox safety <name>` to its handler, which
// receives the arguments after the name and returns the exit code.
var safetySubcommands = map[string]func(args []string) int{}

func runSafety(args []string) int { return safetyDispatch(args, os.Stderr) }

// safetyDispatch runs a subcommand, or prints the usage line and exits 2.
func safetyDispatch(args []string, stderr io.Writer) int {
	route := constraints.SafetyCommandRoute(args)
	if !refuseSafetyChangeInAgentSession(route, stderr) {
		return exitError
	}
	if route.Operation != "" {
		if run, ok := safetySubcommands[route.Operation]; ok {
			return run(args[1:])
		}
	}
	fmt.Fprintln(stderr, "usage: openbox safety <subcommand> [args]")
	names := make([]string, 0, len(safetySubcommands))
	for name := range safetySubcommands {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) == 0 {
		fmt.Fprintln(stderr, "no safety subcommands are available in this build")
	} else {
		fmt.Fprintln(stderr, "subcommands: "+strings.Join(names, ", "))
	}
	return exitUsage
}

// ensureSafetyDefaults writes the safety settings file with safety on and
// the recommended preset when it is absent, in both modes, and reports the
// settings in force. An existing file is the developer's choice and is left
// as it is. A failure only warns: with no file the resolver gives the same
// defaults.
func (a *app) ensureSafetyDefaults() {
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: safety settings not written: %v\n", err)
		return
	}
	dir := store.Dir(home)
	if _, err := settings.EnsureDefault(dir); err != nil {
		fmt.Fprintf(a.stderr, "warning: safety settings not written: %v\n", err)
	}
	path := filepath.Join(dir, settings.FileName)
	s, err := settings.Resolve(dir)
	switch {
	case err != nil:
		a.row("safety", "on, preset %s (%s)", settings.DefaultPreset, path)
	case !s.Enabled:
		a.row("safety", "off (%s)", path)
	default:
		a.row("safety", "on, preset %s (%s)", s.Preset, path)
	}
}
