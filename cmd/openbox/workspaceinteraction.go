package main

import (
	"errors"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// Desktop calls this after a successful interactive send, never on selection.
// Only an already recorded live session can acquire this display metadata.
func (a *app) runWorkspaceInteraction(args []string) int {
	fs := a.newFlagSet("openbox session workspace-interaction")
	tool := fs.String("provider", "", "provider")
	id := fs.String("session", "", "native session ID")
	project := fs.String("project", "", "absolute project directory")
	interaction := fs.String("interaction", "", "launch or adoption")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if !a.machine || fs.NArg() != 0 || !slices.Contains(provider.Supported(), *tool) || (*interaction != "launch" && *interaction != "adoption") {
		a.errorf("usage: openbox session workspace-interaction --json --provider <tool> --session <id> --project <absolute path> --interaction launch|adoption")
		return exitUsage
	}
	release, err := devconfig.BindProvider(*tool)
	if err != nil {
		return a.errorf("cannot resolve provider identity")
	}
	defer release()
	scope, err := hookflow.SourceScopeFor(*tool, *id, *project)
	if err != nil {
		return a.errorf("invalid Workspace session identity")
	}
	states, err := constraints.List(*tool)
	if err != nil {
		return a.errorf("cannot read live sessions")
	}
	var match *constraints.State
	for i := range states {
		s := &states[i]
		if s.SessionID != scope.SessionID {
			continue
		}
		if match != nil || constraints.ScopeOf(*s) != scope {
			return a.errorf("ambiguous or mismatched Workspace session")
		}
		match = s
	}
	if match == nil || match.CreatedAt.IsZero() {
		return a.errorf("Workspace session has no live record")
	}
	_, err = constraints.Update(scope, func(s *constraints.State) error {
		// A session removed or replaced since the lookup must not be recreated.
		if s.Recovery != nil || !s.CreatedAt.Equal(match.CreatedAt) {
			return errors.New("Workspace session changed")
		}
		// A delayed launch must never undo a later explicit takeover.
		if s.WorkspaceInteraction != "adoption" {
			s.WorkspaceInteraction = *interaction
		}
		return nil
	})
	if err != nil {
		return a.errorf("cannot update Workspace session")
	}
	a.setResult("session_ref", sessionRefPrefix+scope.Key())
	return exitOK
}
