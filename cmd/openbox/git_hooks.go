package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

type commitAttributionStatus struct {
	Provider string `json:"provider"`
	Mode     string `json:"mode"`
	State    string `json:"state"`
	Detail   string `json:"detail"`
}

type gitHooksDocument struct {
	obgit.HookSetup
	Attribution *commitAttributionStatus `json:"attribution,omitempty"`
}

// The caller binds the selected provider. This reads identity without creating
// or repairing it, and says nothing about cloud delivery or attestation.
func inspectCommitAttribution(tool string) *commitAttributionStatus {
	status := &commitAttributionStatus{Provider: tool, Mode: devconfig.ResolveMode(), State: "unavailable"}
	if _, err := hookflow.ResolveIdentity(); err != nil {
		status.Detail = "This agent's cloud identity could not be read. Review your connection in Settings → Account, then check again. Reinstalling Git hooks alone will not repair identity."
		if status.Mode == devconfig.ModeStandalone {
			status.Detail = "This agent's local identity could not be read. Start a new session in this agent so OpenBox can restore its local identity, then check again. Reinstalling Git hooks alone will not repair identity."
		}
		return status
	}
	if status.Mode == devconfig.ModeStandalone {
		status.State = "local_ready"
		status.Detail = "Local identity is available. OpenBox can record future agent commits on this computer. Nothing is sent to a server and the cloud does not verify attribution."
	} else {
		status.State = "cloud_ready"
		status.Detail = "Cloud identity is available to label commit events. This check does not verify credentials, delivery or cloud attestation."
	}
	return status
}

func (a *app) runGitHooks(args []string) int {
	if len(args) == 0 || (args[0] != "status" && args[0] != "install") {
		return a.errorf("usage: openbox git-hooks <status|install> --repo <absolute-folder> [--provider <tool>] [--json]")
	}
	fs := a.newFlagSet("git-hooks " + args[0])
	repo := fs.String("repo", "", "repository to inspect or set up")
	tool := fs.String("provider", "", "agent whose attribution identity to check")
	asJSON := fs.Bool("json", false, "print verified hook status as JSON")
	if code, ok := parseFlags(fs, args[1:]); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*repo) {
		return a.errorf("choose a repository using an absolute folder path")
	}
	if *tool != "" {
		if !slices.Contains(provider.Supported(), *tool) {
			return a.errorf("choose a supported agent")
		}
		release, err := devconfig.BindProvider(*tool)
		if err != nil {
			return a.errorf("select agent: %v", err)
		}
		defer release()
	}
	self, err := os.Executable()
	if err != nil {
		return a.errorf("locate OpenBox CLI: %v", err)
	}
	g := obgit.Git{Dir: *repo}
	cfg := obgit.HookConfig{Command: obgit.HookCommand(self)}
	var status obgit.HookSetup
	if args[0] == "install" {
		status, err = g.SetupHooks(cfg)
	} else {
		status, err = g.InspectHooks(cfg)
	}
	if err != nil {
		return a.errorf("%v", err)
	}
	doc := gitHooksDocument{HookSetup: status}
	if *tool != "" {
		doc.Attribution = inspectCommitAttribution(*tool)
	}
	if *asJSON {
		if err := machine.Document(a.stdout, doc); err != nil {
			return a.errorf("print hook status: %v", err)
		}
	} else {
		fmt.Fprintf(a.stdout, "Repository: %s\nHooks: %s\n", status.Repository, status.HooksDir)
		for _, hook := range status.Hooks {
			fmt.Fprintf(a.stdout, "%s: %s — %s\n", hook.Name, hook.State, hook.Detail)
		}
		if doc.Attribution != nil {
			fmt.Fprintf(a.stdout, "Attribution (%s): %s — %s\n", *tool, doc.Attribution.State, doc.Attribution.Detail)
		}
	}
	return exitOK
}
