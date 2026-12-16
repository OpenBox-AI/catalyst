package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/pelletier/go-toml/v2"
)

// validateCodexLaunchArgs is a closed grammar for owned session-producing
// invocations. New Codex service modes cannot inherit a launch capability.
func validateCodexLaunchArgs(args []string) error {
	_, err := codexLaunchInsertion(args)
	return err
}

func codexLaunchInsertion(args []string) (int, error) {
	valueFlags := map[string]bool{"-m": true, "--model": true, "-s": true, "--sandbox": true, "-a": true, "--ask-for-approval": true, "-i": true, "--image": true, "--local-provider": true, "--add-dir": true, "--output-schema": true, "-o": true, "--output-last-message": true, "--color": true}
	boolFlags := map[string]bool{"--json": true, "--skip-git-repo-check": true, "--ephemeral": true, "--no-alt-screen": true, "--search": true, "--oss": true, "--last": true, "--all": true, "--approve-for-me": true, "--dangerously-bypass-approvals-and-sandbox": true, "--no-daemon": true, "--strict-config": true, "-h": true, "--help": true, "-V": true, "--version": true}
	allowedConfig := map[string]bool{"model": true, "model_provider": true, "model_providers": true, "model_reasoning_effort": true, "model_reasoning_summary": true, "model_verbosity": true}
	mode := ""
	insertion := 0
	positional := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return insertion, nil
		}
		key, value, inline := strings.Cut(arg, "=")
		if key == "-c" || key == "--config" || (strings.HasPrefix(arg, "-c") && !strings.HasPrefix(arg, "--")) {
			if key != "-c" && key != "--config" {
				value = strings.TrimPrefix(arg, "-c")
				inline = true
			}
			if !inline {
				i++
				if i >= len(args) {
					return 0, errors.New("config override requires key=value")
				}
				value = args[i]
			}
			name, _, ok := strings.Cut(value, "=")
			if !ok {
				return 0, errors.New("config override requires key=value")
			}
			// Codex permits bare string values; decode the key independently so quoted
			// and Unicode-escaped TOML keys have exactly the parser's meaning.
			var decoded map[string]any
			if toml.Unmarshal([]byte(name+`="key-check"`), &decoded) != nil || len(decoded) != 1 {
				return 0, errors.New("unsupported config override")
			}
			for root := range decoded {
				if !allowedConfig[root] {
					return 0, errors.New("scoped launch supports model configuration overrides only")
				}
			}
			continue
		}
		if valueFlags[key] {
			if !inline {
				i++
				if i >= len(args) {
					return 0, fmt.Errorf("%s requires a value", key)
				}
			}
			continue
		}
		if boolFlags[key] && !inline {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return 0, errors.New("unsupported scoped-launch option; cwd, profiles, hooks, worktrees and service routing must remain unchanged")
		}
		if mode == "" {
			switch arg {
			case "exec", "e", "resume", "fork":
				mode = arg
				insertion = i + 1
			default:
				return 0, errors.New("supported scoped modes are interactive, exec, resume and fork; precede an interactive prompt with an additional --")
			}
		} else if !positional && (mode == "exec" || mode == "e") && (arg == "resume" || arg == "fork") {
			mode = arg
			insertion = i + 1
		} else {
			positional = true
		}
	}
	return insertion, nil
}

func parseLaunchOptions(args []string) (string, []string, error) {
	addr := telemetry.DefaultAddr
	if len(args) > 0 && args[0] == "--telemetry-addr" {
		if len(args) < 3 || args[2] != "--" {
			return "", nil, errors.New("--telemetry-addr requires HOST:PORT followed by --")
		}
		addr, args = args[1], args[2:]
	}
	host, port, err := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || ip == nil || !ip.IsLoopback() || portErr != nil || portNumber < 1 || portNumber > 65535 || strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", nil, errors.New("telemetry address must be a literal loopback IP and numeric port from 1 to 65535")
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return "http://" + addr + "/v1/logs", args, nil
}

func codexLaunchArgs(args []string, token, endpoint string) []string {
	exporter := `otel.exporter={otlp-http={endpoint=` + strconv.Quote(endpoint) + `,protocol="json",headers={"` + launchcontext.Header + `"=` + strconv.Quote(token) + `}}}`
	// The installed CLI applies exporter settings in the session command's
	// scope. Keep it before positional content and never scan prompt tokens.
	insertion, _ := codexLaunchInsertion(args) // runLaunch validates before minting
	out := append([]string{"--no-daemon"}, args[:insertion]...)
	out = append(out, "-c", exporter)
	return append(out, args[insertion:]...)
}

func (a *app) runLaunch(args []string) int {
	if len(args) < 1 || args[0] != "codex" {
		return a.errorf("usage: openbox launch codex [--telemetry-addr HOST:PORT] -- [codex arguments]")
	}
	endpoint, args, err := parseLaunchOptions(args[1:])
	if err != nil {
		return a.errorf("%v", err)
	}
	if err := validateCodexLaunchArgs(args); err != nil {
		return a.errorf("%v", err)
	}
	if err := launchPlatformSupported(); err != nil {
		return a.errorf("%v", err)
	}
	rt, err := devconfig.ResolveProviderRuntime("CODEX_BIN", "codex")
	if err != nil {
		return a.errorf("Codex CLI is not available: %v", err)
	}
	release, err := devconfig.BindProvider("codex")
	if err != nil {
		return a.errorf("cannot resolve Codex identity")
	}
	defer release()
	cwd, err := os.Getwd()
	if err != nil {
		return a.errorf("cannot resolve current directory")
	}
	checkout, err := sessionstate.CanonicalCheckout(cwd)
	if err != nil {
		return a.errorf("cannot resolve canonical checkout")
	}
	agent := devconfig.ResolveAgentID()
	if agent == "" {
		agent = sessionstate.UnregisteredAgent
	}
	store, err := launchcontext.DefaultStore()
	if err != nil {
		return a.errorf("cannot resolve Codex launch context directory")
	}
	token, _, err := store.Create(sessionstate.Scope{Provider: "codex", AgentID: agent, Checkout: checkout})
	if err != nil {
		return a.errorf("cannot create private launch context: %v", err)
	}
	cmd := exec.Command(rt.Path, codexLaunchArgs(args, token, endpoint)...)
	cmd.Dir = cwd
	cmd.Env = launchEnv(os.Environ(), token)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr
	code, started, err := superviseLaunch(cmd, func() error { return store.Renew(token) }, func() error { return store.Suspend(token) })
	if started {
		if retireErr := store.Retire(token); retireErr != nil {
			fmt.Fprintln(a.stderr, "openbox: launch attribution could not be retired; its short lease will expire")
		}
	} else {
		_ = store.Revoke(token)
	}
	if err != nil {
		return a.errorf("%v", err)
	}
	return code
}

// launchEnv is the developer's environment, PATH included, so the agent
// finds the developer's own tools, with this launch's attribution token in
// place of any inherited one.
func launchEnv(environ []string, token string) []string {
	env := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, launchcontext.Env+"=") {
			env = append(env, entry)
		}
	}
	return append(env, launchcontext.Env+"="+token)
}
