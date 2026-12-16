package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// reportOrgConstraints is doctor's org mode section: whether it is on, the
// repo this checkout resolves to, and per registered agent the cached pack
// it would check against. It reads only local files; it fetches nothing.
func (a *app) reportOrgConstraints() {
	fmt.Fprintf(a.stdout, "\nOrg constraints (authored rules)\n")
	row := func(label, format string, args ...any) {
		fmt.Fprintf(a.stdout, "  %-18s %s\n", label, fmt.Sprintf(format, args...))
	}
	if !devconfig.ResolveOrgConstraints() {
		row("org mode", "off (org_constraints; nothing extra is sent)")
		return
	}
	row("org mode", "on: governed tool calls send rule IDs, repo paths, fingerprints and reason codes")
	cwd, _ := os.Getwd()
	checkout, err := sessionstate.CanonicalCheckout(cwd)
	repo := ""
	if err == nil {
		repo = orgconstraints.CanonicalRepo(obgit.Git{Dir: checkout}.CanonicalRemote())
	}
	if repo == "" {
		row("repo", "none: this directory has no canonical origin remote, so no pack applies")
		return
	}
	row("repo", "%s", repo)
	home, err := devconfig.Home()
	if err != nil {
		row("cache", "unavailable: %v", err)
		return
	}
	now := time.Now()
	for _, tool := range provider.Supported() {
		c, err := devconfig.ResolveCredentialsFor(tool)
		if err != nil || c.AgentID == "" {
			continue
		}
		cache := orgconstraints.Cache{Dir: filepath.Join(home, "constraint-packs", tool), Provider: tool, AgentID: c.AgentID}
		p := cache.Load(repo, branchTicket(checkout))
		switch {
		case p == nil:
			row(tool, "no cached pack yet (fetched on the next governed call)")
		case p.Pack.Readiness == "ready-empty":
			row(tool, "no authored rules for this repo")
		default:
			state := "valid"
			if !now.Before(p.Pack.ValidUntil) {
				state = "expired (refreshed on the next governed call)"
			}
			row(tool, "generation %d, %d rules, %d suppressions, %s, linked=%v",
				p.Pack.Generation, len(p.Pack.Rules), len(p.Pack.Suppressions), state, p.Pack.Linked)
		}
	}
}

var doctorTicketRe = regexp.MustCompile(`[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}`)

// branchTicket is the lineage ticket the checkout's branch names, if any.
func branchTicket(checkout string) string {
	return doctorTicketRe.FindString(obgit.Git{Dir: checkout}.Branch())
}
