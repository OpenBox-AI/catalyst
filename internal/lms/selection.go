package lms

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const Claude = "claude-code"
const Codex = "codex"

const Muse = "muse"
const ModelDefault = "default"

type Selection struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func (s Selection) Identity() string {
	if s.Provider == "" {
		return ""
	}
	return s.Provider + "/" + s.Model + "/" + s.Effort
}

// InferenceConfig is inference.json in the OpenBox home. Agents holds each
// coding tool's checker, the pair OpenBox checks that tool's sessions with;
// an empty provider, or the tool's own, means "same as the coding tool".
// Default is the product-wide default model, which runs work that belongs to
// no session (FinOps classification, rule compilation).
type InferenceConfig struct {
	Default Selection            `json:"default,omitzero"`
	Agents  map[string]Selection `json:"agents,omitempty"`
	// ActionJudge is decoded only by Catalyst's per-action judge selector.
	// Keep experimental settings out of the general checker selection path.
	ActionJudge json.RawMessage `json:"action_judge,omitempty"`
	// Legacy is the provider-only default an earlier build saved. It seeds
	// Default on load and is never written back.
	Legacy string `json:"default_provider,omitempty"`
}

func LoadInference() (InferenceConfig, error) {
	var cfg InferenceConfig
	path, err := homeFile("inference.json")
	if err != nil {
		return cfg, err
	}
	data, err := devconfig.ReadRegular(path, 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err = json.Unmarshal(data, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Default.Provider == "" && IsCheckerProvider(cfg.Legacy) {
		cfg.Default = BuiltinPair(cfg.Legacy)
	}
	cfg.Legacy = ""
	return cfg, nil
}

// SaveInference is called under the config command's machine-wide write lock.
func SaveInference(c InferenceConfig) error {
	path, err := homeFile("inference.json")
	if err != nil {
		return err
	}
	c.Legacy = ""
	c.Default.Reason = ""
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600(path, append(b, '\n'))
}

// CheckerProviders are the providers OpenBox can run its checks through.
func CheckerProviders() []string { return []string{Claude, Codex, Muse} }

// IsCheckerProvider reports whether OpenBox can run its checks through p.
func IsCheckerProvider(p string) bool { return slices.Contains(CheckerProviders(), p) }

// BuiltinPair is the pair a provider checks with when nothing is saved; zero
// for a provider OpenBox cannot check through.
func BuiltinPair(provider string) Selection {
	switch provider {
	case Claude:
		return Selection{Provider: Claude, Model: "claude-sonnet-5-5", Effort: "low"}
	case Codex:
		return Selection{Provider: Codex, Model: "gpt-6-luna", Effort: "low"}
	case Muse:
		return Selection{Provider: Muse, Model: "muse-wonder-1.0", Effort: "low"}
	}
	return Selection{}
}

// Checker is the pair OpenBox checks the tool's sessions with: the tool's
// saved choice, which may name another provider, else the tool's own
// built-in pair. A tool with neither gets a reason, never another vendor.
func (c InferenceConfig) Checker(tool string) Selection {
	if s, ok := c.Agents[tool]; ok {
		if s.Provider == "" {
			s.Provider = tool
		}
		return s
	}
	if s := BuiltinPair(tool); s.Provider != "" {
		return s
	}
	return Selection{Reason: "choose which tool checks " + tool + " sessions in OpenBox Settings or with openbox config set --json"}
}

// ProviderPair is the provider's own pair, for readiness and model lists:
// its tool's saved pair when that tool checks with itself, else the built-in
// pair. It never reports another tool's cross-vendor checker.
func (c InferenceConfig) ProviderPair(provider string) Selection {
	if s := c.Checker(provider); s.Provider == provider {
		return s
	}
	return BuiltinPair(provider)
}

// binaryNames is each checker provider's own CLI.
var binaryNames = map[string]string{Claude: "claude", Codex: "codex", Muse: "muse"}

// loginArgs is each checker provider's own sign-in command, the one Login
// runs and the one a signed-out status names.
var loginArgs = map[string][]string{Claude: {"auth", "login"}, Codex: {"login"}, Muse: {"login"}}

// signInReason is what a signed-out provider's status asks for.
func signInReason(provider string) string {
	return "run " + binaryNames[provider] + " " + strings.Join(loginArgs[provider], " ")
}

func providerRuntime(provider string) (devconfig.ProviderRuntime, error) {
	name := binaryNames[provider]
	if name == "" {
		return devconfig.ProviderRuntime{}, errors.New("unknown inference provider")
	}
	var override string
	switch provider {
	case Claude:
		override = "CLAUDE_BIN"
	case Codex:
		override = "CODEX_BIN"
	}
	return devconfig.ResolveProviderRuntime(override, name)
}

func binary(provider string) (string, error) {
	runtime, err := providerRuntime(provider)
	return runtime.Path, err
}

// ResolveChecker is the saved checker for a coding tool's sessions. It reads
// only that tool's setting: never the default model, never the agent that
// launched the process.
func ResolveChecker(_ context.Context, tool string) Selection {
	if tool == "" {
		return Selection{Reason: "no coding tool to choose a checker for"}
	}
	cfg, err := LoadInference()
	if err != nil {
		return Selection{Reason: "cannot read inference settings"}
	}
	return cfg.Checker(tool)
}

// MissingDefaultReason is reported when work that needs the default model
// runs before one is chosen.
const MissingDefaultReason = "choose a default model in OpenBox Settings or with openbox config set --json"

// ResolveDefault is the product-wide default model. With none saved it asks
// for a choice; it never guesses a provider.
func ResolveDefault(_ context.Context) Selection {
	cfg, err := LoadInference()
	if err != nil {
		return Selection{Reason: "cannot read inference settings"}
	}
	if cfg.Default.Provider == "" {
		return Selection{Reason: MissingDefaultReason}
	}
	return cfg.Default
}

// effortRank orders the reasoning efforts the providers list from the floor
// up: low is the least FinOps work runs at, so Codex's none and minimal, and
// Muse's minimal tier, are never chosen. Claude Code adds xhigh and max.
var effortRank = []string{"low", "medium", "high", "xhigh", "max"}

// LowestEffort is s at the lowest reasoning effort, but never below low, that
// the provider's catalog lists for s's model, the same list a saved pair is
// validated against. A model the catalog does not list, or one listing
// nothing at or above low, keeps its saved effort.
func LowestEffort(ctx context.Context, s Selection) Selection {
	if s.Provider == "" || s.Reason != "" {
		return s
	}
	cfg, err := LoadInference()
	if err != nil {
		return s
	}
	for _, option := range Catalog(ctx, s.Provider, cfg) {
		if option.Model == s.Model {
			s.Effort = lowestEffort(option.Efforts, s.Effort)
			break
		}
	}
	return s
}

func lowestEffort(efforts []string, current string) string {
	best := -1
	for _, e := range efforts {
		if i := slices.Index(effortRank, e); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	if best < 0 {
		return current
	}
	return effortRank[best]
}

type ModelOption struct {
	Model   string   `json:"model"`
	Efforts []string `json:"efforts"`
	// Provider is set where options of several providers are listed together.
	Provider string `json:"provider,omitempty"`
}

func Catalog(ctx context.Context, provider string, cfg InferenceConfig) []ModelOption {
	rt, _ := providerRuntime(provider)
	return catalog(ctx, provider, cfg, rt)
}

// CatalogForStatus lists models through the same runtime whose sign-in the
// status checked, such as setup's preview of an install not yet selected.
func CatalogForStatus(ctx context.Context, provider string, cfg InferenceConfig, st ProviderStatus) []ModelOption {
	return catalog(ctx, provider, cfg, devconfig.ProviderRuntime{Path: st.RuntimePath, Source: st.RuntimeSource, Version: st.RuntimeVersion})
}

func catalog(ctx context.Context, provider string, cfg InferenceConfig, rt devconfig.ProviderRuntime) []ModelOption {
	selected := cfg.ProviderPair(provider)
	initial := BuiltinPair(provider)
	var out []ModelOption
	add := func(id string, efforts []string) {
		if id == "" {
			return
		}
		for i, v := range out {
			if v.Model == id {
				for _, e := range efforts {
					if !slices.Contains(out[i].Efforts, e) {
						out[i].Efforts = append(out[i].Efforts, e)
					}
				}
				return
			}
		}
		out = append(out, ModelOption{Model: id, Efforts: append([]string{ModelDefault}, efforts...)})
	}
	// Muse has no list command; its own catalog cache is read instead, and
	// the muse binary is never run for a model list.
	if provider == Muse {
		museCatalog(add)
	}
	if rt.Path != "" && provider != Muse {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		dir, err := os.MkdirTemp("", "openbox-inference-models-")
		if err == nil {
			defer os.RemoveAll(dir)
			var args []string
			var input string
			if provider == Codex {
				args = []string{"debug", "models", "--bundled"}
			} else {
				args = []string{"-p", "--bare", "--tools", "", "--disable-slash-commands", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
				input = `{"type":"control_request","request_id":"catalog","request":{"subtype":"initialize"}}` + "\n"
			}
			c := exec.CommandContext(ctx, rt.Path, args...)
			c.Dir = dir
			c.Env = providerSessionEnv([]string{"HOME=" + dir, "CODEX_HOME=" + dir, "PATH=" + os.Getenv("PATH"), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}, dir)
			if rt.Pinned() {
				c.Env = providerSessionEnv(nativeProfileEnv(provider), dir)
			}
			prepareProcess(c)
			c.WaitDelay = 250 * time.Millisecond
			c.Stdin = strings.NewReader(input)
			stdout := &limitedOutput{limit: 8 << 20}
			c.Stdout = stdout
			if c.Run() == nil && !stdout.overflow {
				if provider == Codex {
					var doc struct {
						Models []struct {
							Slug       string
							Visibility string
							Levels     []struct{ Effort string } `json:"supported_reasoning_levels"`
						}
					}
					if json.Unmarshal(stdout.Bytes(), &doc) == nil {
						for _, m := range doc.Models {
							if m.Visibility == "hide" {
								continue
							}
							var e []string
							for _, l := range m.Levels {
								e = append(e, l.Effort)
							}
							add(m.Slug, e)
						}
					}
				} else {
					for _, line := range strings.Split(stdout.String(), "\n") {
						var doc struct {
							Response struct {
								Response struct {
									Models []struct {
										ResolvedModel         string
										SupportedEffortLevels []string
									}
								}
							}
						}
						if json.Unmarshal([]byte(line), &doc) == nil {
							for _, m := range doc.Response.Response.Models {
								add(m.ResolvedModel, m.SupportedEffortLevels)
							}
						}
					}
				}
			}
		}
	}
	// Offline settings retain the saved pair and the initial pair.
	if len(out) > 0 {
		return out
	}
	saved := []Selection{initial, selected, cfg.Default}
	for _, s := range cfg.Agents {
		saved = append(saved, s)
	}
	for _, s := range saved {
		if s.Provider != provider {
			continue
		}
		if s.Effort != ModelDefault {
			add(s.Model, []string{s.Effort})
		} else {
			add(s.Model, nil)
		}
	}
	return out
}

// SignedIn and SignedOut are a provider CLI's own sign-in state. A status
// with neither is not installed, or its sign-in could not be read.
const (
	SignedIn  = "signed_in"
	SignedOut = "signed_out"
)

type ProviderStatus struct {
	Selection  Selection `json:"selection"`
	State      string    `json:"state"`
	Configured bool      `json:"configured"`
	Reason     string    `json:"reason,omitempty"`
	Served     string    `json:"served_model,omitempty"`
	// NotInstalled marks inventory entries that only supply an install hint to Settings.
	NotInstalled bool `json:"-"`
	// SignIn is SignedIn, SignedOut or empty; signing in fixes exactly the
	// SignedOut ones, with Login.
	SignIn         string `json:"sign_in,omitempty"`
	RuntimePath    string `json:"-"`
	RuntimeSource  string `json:"runtime_source,omitempty"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
	AuthMode       string `json:"auth_mode,omitempty"`
}

// StatusOf is one checker provider's status, checked now.
func StatusOf(ctx context.Context, cfg InferenceConfig, provider string) ProviderStatus {
	return providerStatus(ctx, cfg.ProviderPair(provider))
}

func ProviderStatuses(ctx context.Context, cfg InferenceConfig) []ProviderStatus {
	return providerStatuses(ctx, cfg, providerRuntime)
}

// SetupProviderStatuses previews each provider through the runtime a user
// action would select, without recording a selection: OpenBox's copy, the
// selected install, else a verified install of the developer's.
func SetupProviderStatuses(ctx context.Context, cfg InferenceConfig) []ProviderStatus {
	return providerStatuses(ctx, cfg, func(provider string) (devconfig.ProviderRuntime, error) {
		return devconfig.PreferredProviderRuntime(binaryNames[provider])
	})
}

func providerStatuses(ctx context.Context, cfg InferenceConfig, resolve func(string) (devconfig.ProviderRuntime, error)) []ProviderStatus {
	providers := CheckerProviders()
	out := make([]ProviderStatus, len(providers))
	done := make(chan int, len(providers))
	for i, p := range providers {
		go func() { out[i] = resolvedProviderStatus(ctx, cfg.ProviderPair(p), resolve); done <- i }()
	}
	for range providers {
		<-done
	}
	return out
}

// ProviderCheckFiles are the external executables and sign-in files that
// determine whether a cached readiness check still applies. Bundles are checked fresh.
func ProviderCheckFiles() []string {
	h, _ := os.UserHomeDir()
	var files []string
	for _, provider := range CheckerProviders() {
		path, err := binary(provider)
		if err != nil {
			continue
		}
		files = append(files, path)
		switch provider {
		case Claude:
			files = append(files, filepath.Join(h, ".claude.json"), filepath.Join(originalHome("CLAUDE_CONFIG_DIR", ".claude"), ".credentials.json"))
			if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
				files = append(files, filepath.Join(dir, ".claude.json"))
			}
		case Codex:
			files = append(files, filepath.Join(originalHome("CODEX_HOME", ".codex"), "auth.json"))
		case Muse:
			files = append(files, museConfigFile("auth.json"))
		}
	}
	return files
}

// claudeCloudProvider reports whether Claude Code is set to a cloud provider
// (Bedrock, Vertex, Foundry) that carries its own credentials. Like Claude
// Code, only a true value turns one on: CLAUDE_CODE_USE_BEDROCK=0 is off.
func claudeCloudProvider() bool {
	for _, key := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func hasProviderConfiguration(provider string) bool {
	switch provider {
	case Claude:
		for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
			if os.Getenv(key) != "" {
				return true
			}
		}
		if claudeCloudProvider() {
			return true
		}
		h, _ := os.UserHomeDir()
		for _, path := range []string{filepath.Join(h, ".claude.json"), filepath.Join(originalHome("CLAUDE_CONFIG_DIR", ".claude"), "settings.json"), originalHome("CLAUDE_CONFIG_DIR", ".claude")} {
			if _, err := os.Stat(path); err == nil {
				return true
			}
		}
	case Codex:
		if os.Getenv("CODEX_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "" {
			return true
		}
		if _, err := os.Stat(originalHome("CODEX_HOME", ".codex")); err == nil {
			return true
		}
	case Muse:
		if os.Getenv("META_API_KEY") != "" {
			return true
		}
		if _, err := os.Stat(museConfigFile("auth.json")); err == nil {
			return true
		}
	}
	return false
}
func providerStatus(ctx context.Context, s Selection) (st ProviderStatus) {
	return resolvedProviderStatus(ctx, s, providerRuntime)
}

func resolvedProviderStatus(ctx context.Context, s Selection, resolve func(string) (devconfig.ProviderRuntime, error)) (st ProviderStatus) {
	st = ProviderStatus{Selection: s, State: CodeModelNotReady}
	rt, err := resolve(s.Provider)
	if err != nil {
		_, st.NotInstalled = errors.AsType[devconfig.ProviderNotInstalledError](err)
		st.Reason = err.Error()
		return st
	}
	defer func() {
		st.Configured = st.State == StateAvailable
		if r := recentAvailability(s.Provider); st.State == StateAvailable && r.Selection == s && r.Code != "" {
			st.State = r.Code
			st.Reason = r.Reason
			if st.Reason == "" {
				st.Reason = r.Code
			}
		}
	}()
	st.RuntimePath, st.RuntimeSource, st.RuntimeVersion = rt.Path, rt.Source, rt.Version
	if rt.Pinned() {
		st.SignIn, st.AuthMode, st.Reason = bundledAuthStatus(ctx, s.Provider, rt.Path)
		if st.SignIn == SignedIn && (st.AuthMode == AuthSubscription || s.Provider == Muse && st.AuthMode == AuthNativeOAuth) {
			st.State = StateAvailable
		}
		return st
	}
	st.Served = lastServed(s)
	if !hasProviderConfiguration(s.Provider) {
		st.Reason = signInReason(s.Provider)
		st.SignIn = SignedOut
		return st
	}
	// Muse readiness is read from its files alone: the binary is never run
	// here. The managed-configuration probe waits for an actual check.
	if s.Provider == Muse {
		_, err := museReady()
		switch {
		case errors.Is(err, errMuseSignedOut):
			st.SignIn = SignedOut
		case !errors.Is(err, errMuseSignInUnreadable):
			st.SignIn = SignedIn
		}
		if err != nil {
			st.Reason = err.Error()
			return st
		}
		st.State = StateAvailable
		return st
	}
	if s.Provider == Codex {
		cfg, err := loadCodexEndpoint(originalHome("CODEX_HOME", ".codex"))
		if err != nil {
			st.Reason = err.Error()
			return st
		}
		if custom, ok := cfg.Providers[cfg.Provider]; ok && cfg.Provider != "openai" {
			key, _ := custom["env_key"].(string)
			base, _ := custom["base_url"].(string)
			usesAccount, _ := custom["requires_openai_auth"].(bool)
			if key != "" && os.Getenv(key) != "" || key == "" && !usesAccount && base != "" {
				st.State, st.SignIn = StateAvailable, SignedIn
				return st
			}
		}
	}
	// A key in the environment, or a cloud provider (Bedrock, Vertex, Foundry)
	// carrying its own credentials, needs no sign-in check.
	if s.Provider == Claude && (os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("ANTHROPIC_AUTH_TOKEN") != "" || os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" || claudeCloudProvider()) ||
		s.Provider == Codex && (os.Getenv("CODEX_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "") {
		st.State, st.SignIn = StateAvailable, SignedIn
		return st
	}
	// A caller's own deadline bounds the check; otherwise two seconds.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	st.SignIn, st.Reason = signInCheck(ctx, s.Provider, rt.Path)
	if st.SignIn == SignedIn {
		st.State, st.Reason = StateAvailable, ""
	}
	return st
}

const signInUnknownPrefix = "could not check whether "

// SignInUnknown reports whether reason says a sign-in check gave no answer,
// rather than what the developer should do.
func SignInUnknown(reason string) bool { return strings.HasPrefix(reason, signInUnknownPrefix) }

// signInCheck asks the provider's own CLI whether it is signed in. Only a
// definite answer is signed in or signed out: a check that times out, fails
// to start or prints something else leaves the state unknown, with a reason
// that says so, because offering a sign-in then can drop a working credential.
func signInCheck(ctx context.Context, provider, exe string) (state, reason string) {
	args := []string{"login", "status"}
	if provider == Claude {
		args = []string{"auth", "status", "--json"}
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = os.TempDir()
	stdout := &limitedOutput{limit: 1 << 16}
	stderr := &limitedOutput{limit: 1 << 16}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	unknown := func(why string) (string, string) {
		return "", signInUnknownPrefix + binaryNames[provider] + " is signed in: " + why
	}
	if ctx.Err() != nil {
		return unknown("the check did not answer in time")
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return unknown(err.Error())
	}
	if provider == Claude {
		// `claude auth status --json` exits 0 signed in and 1 signed out,
		// printing its JSON either way; any other exit is no answer.
		if err != nil && exit.ExitCode() != 1 {
			return unknown(err.Error())
		}
		var status struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		if json.Unmarshal(stdout.Bytes(), &status) != nil || status.LoggedIn == nil {
			return unknown("claude auth status gave no answer")
		}
		switch {
		case !*status.LoggedIn:
			return SignedOut, signInReason(provider)
		case err == nil:
			return SignedIn, ""
		}
		return unknown("claude auth status disagreed with its exit status")
	}
	// Codex answers on stderr: "Logged in using …", or "Not logged in" with
	// exit status 1.
	switch {
	case err == nil:
		return SignedIn, ""
	case exit.ExitCode() == 1 && strings.Contains(stdout.String()+stderr.String(), "Not logged in"):
		return SignedOut, signInReason(provider)
	}
	return unknown(err.Error())
}
