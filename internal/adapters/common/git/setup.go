package git

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxHookSize = 64 * 1024

type HookStatus struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

type HookSetup struct {
	Repository string       `json:"repository"`
	HooksDir   string       `json:"hooks_dir"`
	Ready      bool         `json:"ready"`
	CanInstall bool         `json:"can_install"`
	Hooks      []HookStatus `json:"hooks"`
}

// InspectHooks checks the effective location Git uses, including worktrees and
// core.hooksPath. A managed marker alone is not evidence of a working hook.
func (g Git) InspectHooks(cfg HookConfig) (HookSetup, error) {
	root, err := g.Worktree()
	if err != nil {
		return HookSetup{}, fmt.Errorf("choose a Git repository folder, not its parent workspace")
	}
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	g.Dir = root
	dir, err := g.run("rev-parse", "--git-path", "hooks")
	if err != nil {
		return HookSetup{}, err
	}
	v := HookSetup{Repository: root, HooksDir: strings.TrimSpace(string(dir)), Hooks: []HookStatus{}}
	if !filepath.IsAbs(v.HooksDir) {
		v.HooksDir = filepath.Join(root, v.HooksDir)
	}
	// Do not write through a linked directory: the selected repository must not
	// silently redirect setup through a filesystem link.
	linked := hasLinkedPathComponent(v.HooksDir)
	for _, name := range []string{"prepare-commit-msg", "post-commit"} {
		c := cfg
		c.Args = []string{"hook", "git", name}
		h := inspectHook(filepath.Join(v.HooksDir, name), c)
		h.Name = name
		if linked {
			h.State, h.Detail = "conflict", "The hooks directory uses a symbolic link. Manage this location with your existing Git hook setup."
		}
		v.Hooks = append(v.Hooks, h)
	}
	v.Ready = hooksReady(v.Hooks)
	v.CanInstall = !v.Ready && hooksInstallable(v.Hooks)
	return v, nil
}

func hasLinkedPathComponent(path string) bool {
	for path = filepath.Clean(path); ; path = filepath.Dir(path) {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return true
		}
		if path == filepath.Dir(path) {
			return false
		}
	}
}

func hooksReady(hooks []HookStatus) bool {
	for _, hook := range hooks {
		if hook.State != "ready" {
			return false
		}
	}
	return true
}

func hooksInstallable(hooks []HookStatus) bool {
	for _, hook := range hooks {
		if hook.State != "ready" && hook.State != "missing" && hook.State != "repair" {
			return false
		}
	}
	return true
}

func inspectHook(path string, cfg HookConfig) HookStatus {
	h := HookStatus{State: "conflict", Detail: "An existing or customized hook has been preserved. Use your hook manager to integrate OpenBox."}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return HookStatus{State: "missing", Detail: "Not installed."}
	}
	if err != nil {
		return HookStatus{State: "unavailable", Detail: "Could not inspect this hook. Check folder permissions and try again."}
	}
	if !info.Mode().IsRegular() {
		return h
	}
	f, err := os.Open(path)
	if err != nil {
		return HookStatus{State: "unavailable", Detail: "Could not read this hook. Check folder permissions and try again."}
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxHookSize+1))
	if err != nil {
		return HookStatus{State: "unavailable", Detail: "Could not read this hook. Try again."}
	}
	if len(body) > maxHookSize || !recognizedHookScript(string(body), cfg) {
		return h
	}
	if string(body) != hookScript(cfg) || !hookExecutable(path) {
		return HookStatus{State: "repair", Detail: "OpenBox hook needs repair or an updated CLI path."}
	}
	return HookStatus{State: "ready", Detail: "Installed and executable."}
}

// A different CLI location is repairable; extra shell commands or other
// customizations are not. The marker alone cannot establish ownership.
func recognizedHookScript(body string, cfg HookConfig) bool {
	const placeholder = "OPENBOX_CLI_LOCATION"
	cfg.Command = placeholder
	prefix, suffix, _ := strings.Cut(hookScript(cfg), shellQuote(placeholder))
	if !strings.HasPrefix(body, prefix) || !strings.HasSuffix(body, suffix) {
		return false
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(body, prefix), suffix)
	if len(encoded) < 2 || encoded[0] != '\'' || encoded[len(encoded)-1] != '\'' {
		return false
	}
	// shellQuote represents an embedded apostrophe as '\''.
	inside := strings.ReplaceAll(encoded[1:len(encoded)-1], `'\''`, "")
	return !strings.ContainsAny(inside, "'\r\n")
}

// SetupHooks preflights both hooks before changing either, then verifies the
// installed files. It never invokes or replaces a foreign hook.
func (g Git) SetupHooks(cfg HookConfig) (HookSetup, error) {
	v, err := g.InspectHooks(cfg)
	if err != nil || v.Ready {
		return v, err
	}
	if !v.CanInstall {
		return v, fmt.Errorf("setup needs attention; existing hooks were preserved")
	}
	if err := InstallHook(v.HooksDir, cfg); err != nil {
		return v, err
	}
	if err := InstallPostCommitHook(v.HooksDir, cfg); err != nil {
		return v, err
	}
	v, err = g.InspectHooks(cfg)
	if err == nil && !v.Ready {
		err = fmt.Errorf("hooks could not be verified after setup; check again")
	}
	return v, err
}
