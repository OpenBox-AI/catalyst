package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

type protectionAttemptRequest struct {
	Action   string `json:"action"`
	Provider string `json:"provider"`
	Attempt  string `json:"attempt"`
	Surface  string `json:"surface"`
}

func (a *app) runProtectionAttempt() int {
	if code, stop := a.refuseInAgentSession("openbox setup protection-attempt"); stop {
		return code
	}
	const limit = 4096
	if a.stdin == nil {
		return a.errorf("missing protection attempt input")
	}
	raw, err := io.ReadAll(io.LimitReader(a.stdin, limit+1))
	if err != nil || len(raw) > limit {
		return a.errorf("protection attempt input exceeds its limit or cannot be read")
	}
	var request protectionAttemptRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
		return a.errorf("expected one protection attempt input")
	}

	now := time.Now()
	switch request.Action {
	case "runtime", "start":
		if !slices.Contains(provider.Supported(), request.Provider) {
			return a.errorf("unknown provider")
		}
		if request.Attempt != "" {
			return a.errorf("only status and cancel accept an attempt ID")
		}
		if request.Action == "start" && !hooksInstalled(request.Provider) {
			return a.errorf("enable protection before starting a test session")
		}
		surface := request.Surface
		if surface == "" {
			surface = "bundled"
		}
		if surface != "bundled" && surface != "external" {
			return a.errorf("unknown protection surface")
		}
		output := map[string]any{"surface": surface, "provider": request.Provider}
		if surface == "bundled" {
			rt, err := protectionRuntime(request.Provider, true)
			if err != nil {
				return a.errorf("bundled runtime: %v", err)
			}
			output["executable"], output["runtime_source"] = rt.Path, rt.Source
		}
		if request.Action == "runtime" {
			if surface != "bundled" {
				return a.errorf("runtime launch requires a bundled provider")
			}
			return a.printDocument(output)
		}
		attempt, err := hookflow.StartProtectionAttempt(request.Provider, surface, now)
		if err != nil {
			return a.errorf("start protection test: %v", err)
		}
		output["attempt"], output["workspace"], output["verified"] = attempt.ID, attempt.Workspace, false
		return a.printDocument(output)
	case "status", "restart":
		if request.Provider != "" || request.Surface != "" {
			return a.errorf("status and restart accept only an attempt ID")
		}
		attempt, session, err := hookflow.ProtectionAttemptResult(request.Attempt, now)
		if err != nil {
			return a.errorf("check protection test: %v", err)
		}
		if request.Action == "status" {
			return a.printDocument(map[string]any{"verified": session != "", "session_id": session})
		}
		if attempt.Surface != "bundled" || session != "" || !hooksInstalled(attempt.Provider) {
			return a.errorf("only a pending bundled protection test can be restarted")
		}
		rt, err := protectionRuntime(attempt.Provider, false)
		if err != nil {
			return a.errorf("bundled runtime: %v", err)
		}
		return a.printDocument(map[string]any{"attempt": attempt.ID, "workspace": attempt.Workspace,
			"executable": rt.Path, "runtime_source": rt.Source, "provider": attempt.Provider, "surface": attempt.Surface, "verified": false})
	case "cancel":
		if request.Provider != "" || request.Surface != "" {
			return a.errorf("cancel accepts only an attempt ID")
		}
		if err := hookflow.CancelProtectionAttempt(request.Attempt); err != nil {
			return a.errorf("cancel protection test: %v", err)
		}
		return a.printDocument(map[string]any{"verified": false})
	default:
		return a.errorf("unknown protection attempt action")
	}
}

// protectionRuntime is the pinned runtime a coding session opens: OpenBox's
// verified copy, else the developer's verified install. Opening a session is
// a user action, so it may select that install (record it for workers).
func protectionRuntime(tool string, selectInstall bool) (devconfig.ProviderRuntime, error) {
	name := tool
	if provider.Name(tool) == provider.ClaudeCode {
		name = "claude"
	}
	resolve := devconfig.BundledProviderRuntime
	if selectInstall {
		resolve = devconfig.SelectInstalledProvider
	}
	rt, err := resolve(name)
	if err != nil {
		return devconfig.ProviderRuntime{}, err
	}
	if rt.Path == "" || !rt.Pinned() {
		return devconfig.ProviderRuntime{}, errors.New("bundled runtime is unavailable")
	}
	return rt, nil
}
