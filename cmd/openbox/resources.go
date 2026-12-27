package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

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
		return a.serveResources(args[1:])
	case "status":
		return resourcesStatus(args[1:], a.stdout, a.stderr)
	default:
		return a.resourcesVerb(args[0], args[1:])
	}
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
