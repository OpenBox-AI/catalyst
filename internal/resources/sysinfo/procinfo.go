package sysinfo

import (
	"sort"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// ProcInfo is what a process carries from where it was started.
type ProcInfo struct {
	Argv []string
	// Env holds the variables a restart may keep, by name (model.MayKeepEnv). Restart checks
	// their values: this is read for every process, and that check is slow.
	Env map[string]string
	// Without names every other variable. Their values are never kept.
	Without []string
	// Who started it, from the variables an agent puts in the environment of every command it
	// runs. A process inherits them even after it detaches and hangs off launchd, so they say
	// who started it when the process tree no longer can.
	Agent    string // "claude", or "" when nothing says
	Session  string // the agent's session ID
	AgentPID int    // the agent process
	// Run is the marker of the one agent command that started it (RunEnv), or "".
	Run string
	// vaultVars are the variables `openbox vault run` set (OPENBOX_VAULT_VARS): they carry
	// access whatever their names, so they are never kept.
	vaultVars []string
}

// RunEnv marks what one agent command started. Everything it starts inherits it, detached or
// not. macOS hides it on Apple's own programs.
const RunEnv = "OPENBOX_RUN"

// VaultVarsEnv names the variables `openbox vault run` gave a command.
const VaultVarsEnv = "OPENBOX_VAULT_VARS"

// finish drops what the vault gave the process. The list may come after the variables it
// names, so this runs once the whole environment is read.
func (p *ProcInfo) finish() {
	for _, k := range p.vaultVars {
		if _, ok := p.Env[k]; ok {
			delete(p.Env, k)
			p.Without = append(p.Without, k)
		}
	}
}

// Owned reports whether an agent's environment marks the process: with its session or PID,
// or at least with the agent's kind.
func (p ProcInfo) Owned() bool { return p.AgentPID > 0 || p.Session != "" || p.Agent != "" }

// Restart is what is kept to start the process again: its command, or nil when that holds a
// credential, its environment as KEY=VALUE pairs, sorted, and the names of what is left out.
func (p ProcInfo) Restart() (argv, env, without []string) {
	if argv = model.SplitArgv(p.Argv); argv == nil {
		return nil, nil, nil
	}
	all := make([]string, 0, len(p.Env))
	for k, v := range p.Env {
		all = append(all, k+"="+v)
	}
	env, without = model.SplitEnv(all)
	without = append(without, model.WorthNaming(p.Without)...)
	sort.Strings(env)
	model.SortWithout(without)
	return argv, env, without
}

// addEnv files one environment variable: the agent markers that say who started the process,
// and what a restart keeps of the rest.
func (p *ProcInfo) addEnv(k, v string) {
	switch k {
	case "CLAUDE_CODE_SESSION_ID":
		p.Session = v
		p.Agent = "claude"
		return
	case "CLAUDE_PID":
		p.AgentPID, _ = strconv.Atoi(v)
		p.Agent = "claude"
		return
	case RunEnv:
		p.Run = v
		return
	case VaultVarsEnv:
		p.vaultVars = strings.Split(v, ",")
		return
	case "CLAUDECODE":
		if p.Agent == "" {
			p.Agent = "claude"
		}
		return
	}
	// Cloned: a part of the environment would keep all of it in memory.
	if !model.MayKeepEnv(k, v) {
		p.Without = append(p.Without, strings.Clone(k))
		return
	}
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	p.Env[strings.Clone(k)] = strings.Clone(v)
}
