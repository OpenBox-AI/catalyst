package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { safetySubcommands["inventory"] = runSafetyInventory }

func runSafetyInventory(args []string) int {
	return safetyInventoryMain(args, os.Stdout, os.Stderr)
}

const safetyInventoryUsage = "usage: openbox safety inventory [--json] [--diff <server|skill>]"

// inventoryRow is one trusted item as `safety inventory` lists it. It never
// carries a description or skill text: --diff prints that, to the terminal.
type inventoryRow struct {
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	Agent       string    `json:"agent,omitempty"`
	Project     string    `json:"project"`
	State       string    `json:"state"`
	TrustSource string    `json:"trust_source"`
	TrustedAt   time.Time `json:"trusted_at"`
}

// safetyInventoryMain is `openbox safety inventory`: the MCP servers, tools
// and skills this device trusts, per project, and which changed since. With
// --diff it prints, for this terminal only, what changed in one of them.
func safetyInventoryMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("safety inventory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		asJSON bool
		diff   string
	)
	fs.BoolVar(&asJSON, "json", false, "print one JSON object")
	fs.StringVar(&diff, "diff", "", "print what changed in one server or skill")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || (isFlagSet(fs, "diff") && (diff == "" || strings.HasPrefix(diff, "-"))) {
		fmt.Fprintln(stderr, safetyInventoryUsage)
		return exitUsage
	}
	home, err := devconfig.Home()
	if err != nil {
		fmt.Fprintln(stderr, "safety inventory:", err)
		return exitError
	}
	dir := store.Dir(home)
	if diff != "" {
		out, err := inventory.Diff(dir, diff)
		if err != nil {
			fmt.Fprintln(stderr, "safety inventory:", err)
			return exitError
		}
		fmt.Fprint(stdout, out)
		return exitOK
	}
	inv, err := inventory.Load(dir)
	if err != nil {
		fmt.Fprintf(stderr, "safety inventory: %s: %v\n", inventory.Path(dir), err)
		return exitError
	}
	rows := inventoryRows(inv)
	if asJSON {
		c := inv.Count()
		b, _ := json.MarshalIndent(map[string]any{"counts": c, "drift": inventory.Coverage(dir, time.Now()), "items": rows}, "", "  ")
		fmt.Fprintln(stdout, string(b))
		return exitOK
	}
	c := inv.Count()
	fmt.Fprintf(stdout, "Trusted on this device: %d servers, %d tools, %d skills; %d changed since trusted.\n", c.Servers, c.Tools, c.Skills, c.Drifted)
	if inventory.Coverage(dir, time.Now()) != "covered" {
		fmt.Fprintln(stdout, "Tool definitions: not covered (the transport lane is not running, so only server configuration and skills are compared).")
	}
	if len(rows) == 0 {
		return exitOK
	}
	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "%-6s  %-32s  %-11s  %-8s  %-12s  %s\n", "KIND", "NAME", "AGENT", "STATE", "TRUST", "PROJECT")
	for _, r := range rows {
		fmt.Fprintf(stdout, "%-6s  %-32s  %-11s  %-8s  %-12s  %s\n", r.Kind, r.Name, r.Agent, r.State, r.TrustSource, r.Project)
	}
	for _, r := range rows {
		if r.State == inventory.StateDrifted {
			fmt.Fprintln(stdout, "\nSee what changed with openbox safety inventory --diff <name>.")
			break
		}
	}
	return exitOK
}

func inventoryRows(inv *inventory.Inventory) []inventoryRow {
	var rows []inventoryRow
	project := func(root string) string {
		if root == "" {
			return "(no project)"
		}
		return root
	}
	for _, s := range inv.Servers {
		if s.Identity != nil {
			rows = append(rows, inventoryRow{Kind: "server", Name: s.Name, Agent: s.Provider, Project: project(s.ProjectRoot),
				State: s.Identity.State, TrustSource: s.Identity.TrustSource, TrustedAt: s.Identity.TrustedAt})
		}
		for name, t := range s.Tools {
			rows = append(rows, inventoryRow{Kind: "tool", Name: s.Name + "/" + name, Agent: s.Provider, Project: project(s.ProjectRoot),
				State: t.State, TrustSource: t.TrustSource, TrustedAt: t.TrustedAt})
		}
	}
	for _, sk := range inv.Skills {
		rows = append(rows, inventoryRow{Kind: "skill", Name: sk.Name, Project: project(sk.ProjectRoot), State: sk.State,
			TrustSource: sk.TrustSource, TrustedAt: sk.TrustedAt})
	}
	slices.SortFunc(rows, func(a, b inventoryRow) int {
		return strings.Compare(a.Project+"\x00"+a.Kind+"\x00"+a.Name+"\x00"+a.Agent, b.Project+"\x00"+b.Kind+"\x00"+b.Name+"\x00"+b.Agent)
	})
	return rows
}

// isFlagSet reports whether name was given on the command line.
func isFlagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
