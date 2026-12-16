package main

import (
	"errors"
	"fmt"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

// requireDeveloper gates a command that removes OpenBox or takes a tool out
// of its organization's governance: it runs only from an interactive
// terminal, or in machine mode from the app, outside any governed agent
// session (machinePrompt), so a governed agent or a script cannot run it.
// With ask, the developer also confirms question, unless yes (--yes) was
// given; --yes does not lift the terminal requirement, and in machine mode it
// is refused: the app always asks and sends the answer as "confirm". proceed
// is false when the command must stop, with code its exit status.
func (a *app) requireDeveloper(command, question string, yes, ask bool) (proceed bool, code int) {
	if a.machine && yes {
		a.machineFail = &machineInputError{code: "usage", exit: exitUsage,
			message: "--yes has no effect with --json; answer \"confirm\": true on stdin"}
		fmt.Fprintf(a.stderr, "error: %s\n", a.machineFail.message)
		return false, exitUsage
	}
	// Before the prompt, so a caller's own prompter (a test's, the app's)
	// cannot skip it.
	if err := agentSessionRefusal(a.getenv); err != nil {
		return false, a.errorf("`%s`: %v", command, err)
	}
	if a.newPrompt == nil {
		return false, a.errorf("`%s` must be run by you, from an interactive terminal; an agent or a script cannot run it", command)
	}
	p, err := a.newPrompt()
	if err != nil {
		if a.machine {
			return false, a.errorf("`%s` must be run by you, from the OpenBox app or a terminal: %v", command, err)
		}
		var gs *governedSessionError
		if errors.As(err, &gs) {
			return false, a.errorf("`%s`: %v", command, err)
		}
		if errors.Is(err, prompt.ErrNotATerminal) {
			// The terminal check's own error explains the cloud login's
			// non-interactive options, none of which applies here.
			return false, a.errorf("`%s` must be run by you, in an interactive terminal window; "+
				"an agent, a script or input from a pipe cannot run it", command)
		}
		return false, a.errorf("`%s` must be run by you, from an interactive terminal (%v); "+
			"an agent or a script cannot run it", command, err)
	}
	if yes || !ask {
		return true, exitOK
	}
	ok, err := p.Confirm(prompt.KeyConfirm, question, false)
	if err != nil {
		return false, a.errorf("%v", err)
	}
	if !ok {
		fmt.Fprintln(a.stdout, "Nothing was changed.")
		a.setResult("changed", false)
		return false, exitOK
	}
	return true, exitOK
}

// registeredCloudTool reports whether tool's own dev.json is a registered
// cloud install: an agent id, and a mode that is not standalone.
func registeredCloudTool(tool string) bool {
	p, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		return false
	}
	cfg, err := devconfig.Load(p)
	return err == nil && cfg.AgentID != "" && cfg.Mode != devconfig.ModeStandalone
}

// toolInstalled reports whether tool has a dev.json on this machine.
func toolInstalled(tool string) bool {
	p, err := devconfig.DevConfigPathFor(tool)
	return err == nil && fileExists(p)
}
