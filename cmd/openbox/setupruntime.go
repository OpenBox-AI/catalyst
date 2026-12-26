package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

type setupRuntimeInput struct {
	Action   string `json:"action"`
	Provider string `json:"provider"`
}

func readSetupRuntime(input io.Reader) (setupRuntimeInput, error) {
	const limit = 4096
	var in setupRuntimeInput
	if input == nil {
		return in, errors.New("an agent download request is required")
	}
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil || len(raw) > limit {
		return in, errors.New("the agent download request exceeds its limit or could not be read")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(new(any)) != io.EOF {
		return in, errors.New("the agent download request must contain exactly one object with action and provider")
	}
	switch in.Provider {
	case "claude-code", "codex", "muse":
	default:
		return in, errors.New("unknown agent")
	}
	switch in.Action {
	case "status", "install", "cancel", "inspect":
	default:
		return in, errors.New("unknown agent download action")
	}
	return in, nil
}

func (a *app) setupRuntime() int {
	in, err := readSetupRuntime(a.stdin)
	if err != nil {
		return a.errorf("%v", err)
	}
	if in.Action != "status" {
		if code, stop := a.refuseInAgentSession("openbox setup runtime"); stop {
			return code
		}
	}
	if in.Action == "inspect" {
		return a.inspectWorkspaceRuntime(in.Provider)
	}
	manifest, err := devconfig.ProviderRuntimeManifest()
	if err != nil {
		return a.errorf("%v", err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	name := providerruntime.Binary(in.Provider)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch in.Action {
	case "install":
		progress := func(received, total int64) error {
			return a.printDocumentTo(a.stdout, map[string]any{
				"event": "progress", "provider": in.Provider, "received": received, "total": total,
			})
		}
		err = manifest.Install(ctx, home, name, progress)
	case "cancel":
		err = manifest.Cancel(ctx, home, name)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return a.errorf("Download cancelled")
		}
		return a.errorf("%v", err)
	}
	return a.printDocument(manifest.Status(home, name))
}

// Resolve the same pinned executable as an explicit terminal launch without
// selecting an installation or modifying the developer's provider settings.
func (a *app) inspectWorkspaceRuntime(provider string) int {
	rt, err := devconfig.PreferredProviderRuntime(providerruntime.Binary(provider))
	if err != nil || !rt.Pinned() || rt.Path == "" {
		return a.errorf("verified agent runtime unavailable")
	}
	if state, _, _ := toolHookState(provider); state != hookStateManaged && !(provider == "muse" && state == hookStateUserLevel) {
		return a.errorf("agent protection unavailable")
	}
	mode, generation := lms.WorkspaceAccount(context.Background(), provider, rt)
	return a.printDocument(map[string]any{
		"provider": provider, "surface": "bundled", "executable": rt.Path, "runtime_source": rt.Source,
		"version": rt.Version, "auth_mode": mode, "account_generation": generation,
	})
}
