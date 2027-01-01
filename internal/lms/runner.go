package lms

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/pelletier/go-toml/v2"
)

type limitedOutput struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	room := b.limit - b.Len()
	if n > room {
		b.overflow = true
		p = p[:room]
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}
func (b *limitedOutput) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, r)
}

// Codex can spend several seconds shutting down after its final JSONL event.
// Stop the process at that event and retain its bounded output for decodeCodex.
type codexTurnOutput struct {
	output    *limitedOutput
	lineStart int
	stop      context.CancelFunc
}

func (w *codexTurnOutput) Write(p []byte) (int, error) {
	start := w.output.Len()
	n, err := w.output.Write(p)
	if w.stop == nil || w.output.overflow {
		return n, err
	}
	for i, b := range p {
		if b != '\n' {
			continue
		}
		end := start + i
		line := w.output.Bytes()[w.lineStart:end]
		w.lineStart = end + 1
		var event struct{ Type string }
		if json.Unmarshal(line, &event) == nil && event.Type == "turn.completed" {
			w.stop()
			w.stop = nil
			break
		}
	}
	return n, err
}

type modelReply struct {
	Executable string
	Cost       *float64
	Answer     []byte
	Served     string
	Usage      json.RawMessage
}
type privateKey struct{}

// WithPrivate marks content the safety gate has designated machine-only.
func WithPrivate(ctx context.Context, private bool) context.Context {
	if private {
		return context.WithValue(ctx, privateKey{}, true)
	}
	return ctx
}

func readOptional(path string, limit int64) ([]byte, error) {
	b, err := devconfig.ReadRegular(path, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
func originalHome(env, name string) string {
	if dir := os.Getenv(env); dir != "" {
		return dir
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, name)
}
func writeCredential(dir, name, src string) error {
	raw, err := readOptional(src, 1<<20)
	if err != nil || raw == nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), raw, 0600)
}
func environment(keys ...string) []string {
	var env []string
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func cliCommand(ctx context.Context, s Selection, b *Operation, dir string) (*exec.Cmd, error) {
	rt, err := providerRuntime(s.Provider)
	if err != nil {
		return nil, &Error{Code: CodeModelNotReady, Message: s.Provider + ": " + err.Error()}
	}
	return cliCommandForRuntime(ctx, s, b, dir, rt)
}

func cliCommandForRuntime(ctx context.Context, s Selection, b *Operation, dir string, rt devconfig.ProviderRuntime) (*exec.Cmd, error) {
	var err error
	if s.Provider == Codex {
		if err := checkCodexHookPolicy(); err != nil {
			return nil, err
		}
	}
	bundled := rt.Pinned()
	if bundled {
		state, mode, reason := bundledAuthStatus(ctx, s.Provider, rt.Path)
		if state != SignedIn || (s.Provider != Muse && mode != AuthSubscription) {
			if reason == "" {
				reason = "the provider did not confirm a native subscription login"
			}
			return nil, &Error{Code: CodeModelNotReady, Message: reason}
		}
	}
	// Muse builds its environment from nothing, with the login home as its
	// only HOME, so it shares none of the profile set up below.
	if s.Provider == Muse {
		return museCommand(ctx, rt.Path, s, b, dir, bundled)
	}
	home := filepath.Join(dir, "home")
	work := filepath.Join(dir, "work")
	for _, d := range []string{home, work} {
		if err = os.Mkdir(d, 0700); err != nil {
			return nil, err
		}
	}
	env := environment("PATH", "LANG", "LC_ALL", "SYSTEMROOT", "WINDIR", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTPS_PROXY", "NO_PROXY", "https_proxy", "no_proxy")
	env = append(env, "HOME="+home, "USERPROFILE="+home, "XDG_CONFIG_HOME="+home)
	var args []string
	switch s.Provider {
	case Claude:
		orig := originalHome("CLAUDE_CONFIG_DIR", ".claude")
		// Safe mode and the empty settings sources create the isolated session.
		// Let Claude access its own credential store under the login home. No
		// OpenBox code reads or exports the developer's Keychain item.
		loginHome, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		env = append(env, "HOME="+loginHome)
		env = append(env, environment("USER", "LOGNAME", "SHELL", "__CF_USER_TEXT_ENCODING", "CLAUDE_CONFIG_DIR")...)
		if bundled {
			env = append(nativeProfileEnv(Claude), "XDG_CONFIG_HOME="+home)
		}
		// Only credential and endpoint variables may be read from the host's settings.
		keys := []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "ANTHROPIC_VERTEX_PROJECT_ID", "CLOUD_ML_REGION", "GOOGLE_APPLICATION_CREDENTIALS", "ANTHROPIC_FOUNDRY_RESOURCE", "ANTHROPIC_FOUNDRY_API_KEY"}
		data, err := readOptional(filepath.Join(orig, "settings.json"), 2<<20)
		if err != nil {
			return nil, err
		}
		var settings struct {
			Env          map[string]string
			APIKeyHelper string `json:"apiKeyHelper"`
		}
		if data != nil && json.Unmarshal(data, &settings) != nil {
			return nil, errors.New("unreadable Claude Code settings")
		}
		mode := "--safe-mode"
		if bundled {
			for _, key := range keys {
				if settings.Env[key] != "" {
					return nil, errors.New("Claude Code settings specify a credential or alternate endpoint for bundled subscription inference")
				}
			}
			if settings.APIKeyHelper != "" {
				return nil, errors.New("Claude Code settings specify a credential helper for bundled subscription inference")
			}
		} else {
			for _, key := range keys {
				v := os.Getenv(key)
				if v == "" {
					v = settings.Env[key]
				}
				if v != "" {
					env = append(env, key+"="+v)
				}
			}
			if settings.APIKeyHelper != "" && os.Getenv("ANTHROPIC_API_KEY") == "" && settings.Env["ANTHROPIC_API_KEY"] == "" {
				return nil, errors.New("configured Claude credential helper requires an executable in the isolated profile")
			}
			if os.Getenv("ANTHROPIC_API_KEY") != "" || settings.Env["ANTHROPIC_API_KEY"] != "" {
				mode = "--bare"
			}
		}
		// Managed settings have higher precedence than command-line settings.
		if err := checkClaudePolicy(ctx, claudePolicyRoot(), orig); err != nil {
			return nil, err
		}
		env = append(env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1")
		args = []string{"-p", mode, "--output-format", "json", "--model", s.Model, "--no-session-persistence", "--tools", "", "--permission-prompts", "none", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--setting-sources", "", "--settings", `{"disableAllHooks":true}`, "--disable-slash-commands", "--system-prompt", b.Instructions}
		if len(b.Schema) > 0 {
			args = append(args, "--json-schema", string(b.Schema))
		}
		if s.Effort != ModelDefault && s.Effort != "" {
			args = append(args, "--effort", s.Effort)
		}
	case Codex:
		orig := originalHome("CODEX_HOME", ".codex")
		var nativeArgs []string
		if bundled {
			var fileStore bool
			nativeArgs, fileStore, err = bundledCodexConfig()
			if err != nil {
				return nil, err
			}
			if fileStore {
				err = linkBundledCodexCredentials(orig, home)
				if err == nil {
					env = append(env, "CODEX_HOME="+home)
				} else if runtime.GOOS != "windows" {
					return nil, err
				}
			}
			// Keyring identity depends on the canonical Codex home. Windows
			// can also deny link creation to an unprivileged file-store user.
			if !fileStore || err != nil {
				if isolationErr := checkBundledCodexIsolation(orig); isolationErr != nil {
					return nil, isolationErr
				}
				env = append(nativeProfileEnv(Codex), "XDG_CONFIG_HOME="+home)
			}
		} else {
			env = append(env, "CODEX_HOME="+home)
			if err = writeCredential(home, "auth.json", filepath.Join(orig, "auth.json")); err != nil {
				return nil, err
			}
			env = append(env, environment("CODEX_API_KEY", "OPENAI_API_KEY", "OPENAI_BASE_URL")...)
			if os.Getenv("CODEX_API_KEY") == "" && os.Getenv("OPENAI_API_KEY") != "" {
				env = append(env, "CODEX_API_KEY="+os.Getenv("OPENAI_API_KEY"))
			}
		}
		instructions := filepath.Join(dir, "instructions.txt")
		if err = os.WriteFile(instructions, []byte(b.Instructions), 0600); err != nil {
			return nil, err
		}
		args = []string{"-a", "never", "exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--strict-config", "--skip-git-repo-check", "--sandbox", "read-only", "--json", "-m", s.Model, "-c", "model_instructions_file=" + strconv.Quote(instructions), "-c", "project_doc_max_bytes=0", "-c", `web_search="disabled"`, "-c", `developer_instructions=""`}
		for _, feature := range strings.Fields("shell_tool unified_exec multi_agent apps plugins hooks memories image_generation computer_use view_image skill_search sleep_tool tool_suggest") {
			args = append(args, "--disable", feature)
		}
		if s.Effort != ModelDefault && s.Effort != "" {
			args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(s.Effort))
		}
		if len(b.Schema) > 0 {
			schema := b.Schema
			if finopsOp(b.Name) {
				schema, err = finopsCodexSchema(schema)
				if err != nil {
					return nil, err
				}
			}
			path := filepath.Join(dir, "answer.json")
			if err = os.WriteFile(path, schema, 0600); err != nil {
				return nil, err
			}
			args = append(args, "--output-schema", path)
		}
		if bundled {
			args = append(nativeArgs, args...)
		} else {
			args, env, err = codexEndpoint(orig, args, env)
			if err != nil {
				return nil, err
			}
		}
		args = append(args, "-")
	default:
		return nil, errors.New("no inference provider selected")
	}
	cmd := exec.CommandContext(ctx, rt.Path, args...)
	cmd.Dir = work
	cmd.Env = providerSessionEnv(env, dir)
	cmd.Stdin = strings.NewReader(b.Input)
	prepareProcess(cmd)
	return cmd, nil
}
func claudePolicyRoot() string {
	switch runtime.GOOS {
	case "darwin", "linux":
		return filepath.Dir(devconfig.ManagedHooksFileHere(Claude).Path)
	case "windows":
		root := os.Getenv("ProgramFiles")
		if root == "" {
			root = `C:\Program Files`
		}
		return filepath.Join(root, "ClaudeCode")
	default:
		return "/etc/claude-code"
	}
}

func checkClaudePolicy(ctx context.Context, root, profile string) error {
	paths := []string{filepath.Join(root, "managed-settings.json"), filepath.Join(root, "managed-mcp.json"), filepath.Join(profile, "remote-settings.json")}
	dir := filepath.Join(root, "managed-settings.d")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("could not verify managed Claude settings")
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	for _, p := range paths {
		b, err := readOptional(p, 1<<20)
		if err != nil {
			return err
		}
		if b == nil {
			continue
		}
		if err := validateClaudePolicy(b); err != nil {
			return err
		}
	}
	switch runtime.GOOS {
	case "darwin":
		// ClaudeCode lives in Library/Application Support; managed preferences
		// live in the same Library, including in an isolated machine layout.
		base := filepath.Join(filepath.Dir(filepath.Dir(root)), "Managed Preferences")
		const domain = "com.anthropic.claudecode.plist"
		prefs := []string{filepath.Join(base, domain)}
		if u, err := user.Current(); err == nil {
			prefs = append(prefs, filepath.Join(base, filepath.Base(u.Username), domain))
		}
		for _, path := range prefs {
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			cmd := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", path)
			out := &limitedOutput{limit: 2 << 20}
			cmd.Stdout = out
			if cmd.Run() != nil || out.overflow {
				return errors.New("could not verify managed Claude preferences")
			}
			if err := validateClaudePolicy(out.Bytes()); err != nil {
				return err
			}
		}
	case "windows":
		// The Windows policy is a separate settings source. This runner can
		// isolate file-based profiles, but cannot verify a registry policy.
		reg := filepath.Join(os.Getenv("SYSTEMROOT"), "System32", "reg.exe")
		for _, hive := range []string{"HKLM", "HKCU"} {
			if exec.CommandContext(ctx, reg, "query", hive+`\SOFTWARE\Policies\ClaudeCode`, "/v", "Settings").Run() == nil {
				return errors.New("managed Claude registry " + managedPolicyRefusal)
			}
		}
	}
	return nil
}

func validateClaudePolicy(data []byte) error {
	return validateClaudePolicyWith(data, devconfig.AdminEnginePath(), selfIsAdminEngine)
}

// Managed Codex requirements can pin hooks on despite --disable hooks. Only
// our own managed hooks can recognize this launch and stop before governance.
func checkCodexHookPolicy() error {
	path := devconfig.ManagedHooksFileHere(Codex).Path
	if path == "" {
		return nil
	}
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || devconfig.CheckAdminOwned(path) != nil {
		return errors.New("could not verify managed Codex requirements for isolated inference")
	}
	raw, err := devconfig.ReadRegularNoFollow(path, 1<<20)
	if err != nil {
		return errors.New("could not verify managed Codex requirements for isolated inference")
	}
	engine := devconfig.AdminEnginePath()
	return validateCodexHookPolicy(raw, engine, func() bool {
		return devconfig.CheckAdminOwned(engine) == nil && selfIsAdminEngine()
	})
}

func validateCodexHookPolicy(data []byte, engine string, engineCurrent func() bool) error {
	var doc map[string]any
	if toml.Unmarshal(data, &doc) != nil {
		return errors.New("could not verify managed Codex requirements for isolated inference")
	}
	value, exists := doc["hooks"]
	if !exists {
		return nil
	}
	hooks, ok := value.(map[string]any)
	if !ok || len(hooks) != 0 && !openBoxManagedHooks(hooks, engine, Codex) {
		return errors.New("managed Codex hooks prevent verifying isolated inference")
	}
	if len(hooks) != 0 && !engineCurrent() {
		return errors.New("managed Codex hooks require the matching administrator-owned OpenBox engine for isolated inference")
	}
	return nil
}

// validateClaudePolicyWith admits one kind of managed hook: OpenBox's own,
// each run by engine, the administrator-owned OpenBox. Inside this checker's
// session those hooks find the inference marker (InferenceChild) and stand
// down before they read or answer anything, so they cannot reach the model
// call. That proof needs the hook to run this process's own bytes, which
// engineCurrent reports; it is asked only when such hooks are present.
func validateClaudePolicyWith(data []byte, engine string, engineCurrent func() bool) error {
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return errors.New("could not validate managed Claude policy")
	}
	own := false
	if activeClaudePolicy(doc, engine, &own) {
		return errors.New("managed Claude " + managedPolicyRefusal)
	}
	if own && !engineCurrent() {
		return errors.New("managed Claude hooks run an OpenBox engine other than this build, so the " + managedPolicyRefusal)
	}
	return nil
}

// selfIsAdminEngine reports whether the administrator-owned engine holds this
// process's bytes, the identity InferenceChild proves from the hook's side.
func selfIsAdminEngine() bool {
	engine := devconfig.AdminEnginePath()
	self, err := os.Executable()
	if engine == "" || err != nil {
		return false
	}
	same, err := devconfig.SameFileContents(self, engine)
	return err == nil && same
}

// managedPolicyRefusal ends each refusal checkClaudePolicy gives for an active
// managed Claude policy, which the isolated run cannot switch off.
const managedPolicyRefusal = "policy prevents verifying isolated inference"

// IsManagedClaudePolicy reports a refusal for an active managed Claude policy,
// still recognisable after the availability check rewords it into a plain
// message ("claude-code: managed Claude policy …").
func IsManagedClaudePolicy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "managed Claude ") && strings.Contains(msg, managedPolicyRefusal)
}

// activeClaudePolicy reports a policy the isolated run cannot switch off. A
// hooks block made only of OpenBox's own managed hooks at engine is admitted
// and sets *own, so the caller can check the engine is this build.
func activeClaudePolicy(object map[string]any, engine string, own *bool) bool {
	for key, value := range object {
		nested, isObject := value.(map[string]any)
		switch key {
		case "hooks":
			if value != nil && (!isObject || len(nested) != 0) {
				if !isObject || !openBoxManagedHooks(nested, engine, Claude) {
					return true
				}
				*own = true
			}
		case "mcpServers", "managedMcpServers", "enabledPlugins", "policyHelper", "apiKeyHelper", "env":
			if value != nil && (!isObject || len(nested) != 0) {
				return true
			}
		default:
			// Cached remote policy can wrap the settings in an outer document.
			if isObject && activeClaudePolicy(nested, engine, own) {
				return true
			}
		}
	}
	return false
}

// openBoxManagedHooks reports a hooks block in which every handler is a
// command OpenBox's installer writes for that event in the managed file.
// Claude also installs its rewake watcher on PreToolUse. The checker has no
// tools that can fire it.
func openBoxManagedHooks(hooks map[string]any, engine, provider string) bool {
	if engine == "" {
		return false
	}
	// Codex's deployment template permits the unquoted Unix spelling for
	// paths without spaces or shell syntax. The installer always uses quotes.
	unquoted := provider == Codex && strings.Trim(engine, "/.-_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == ""
	for event, v := range hooks {
		groups, ok := v.([]any)
		// An event name also becomes an unquoted argument in the expected command.
		if !ok || event == "" || strings.Trim(event, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz") != "" {
			return false
		}
		args := ` hook ` + provider + ` --managed ` + event
		want := `"` + engine + `"` + args
		var windowsCommand string
		if provider == Codex {
			windowsCommand, _ = devconfig.WindowsCodexHookCommand(engine, event)
		}
		rewake := ""
		if provider == Claude && event == "PreToolUse" {
			rewake = `"` + engine + `" rewake claude-code`
		}
		matches := func(value any) bool {
			cmd, ok := value.(string)
			if provider == Codex {
				cmd = strings.TrimSuffix(cmd, devconfig.CodexGateFallback)
			}
			return ok && cmd != "" && (cmd == want || cmd == windowsCommand || cmd == rewake || unquoted && cmd == engine+args ||
				windowsCommand != "" && devconfig.PreviousWindowsCodexHookMatches(cmd, engine, event))
		}
		for _, g := range groups {
			group, ok := g.(map[string]any)
			if !ok {
				return false
			}
			handlers, ok := group["hooks"].([]any)
			if !ok {
				return false
			}
			for _, h := range handlers {
				handler, ok := h.(map[string]any)
				if !ok || handler["type"] != "command" || !matches(handler["command"]) {
					return false
				}
				if override, exists := handler["command_windows"]; windowsCommand != "" && exists && !matches(override) {
					return false
				}
			}
		}
	}
	return true
}

type endpointConfig struct {
	Provider    string                    `toml:"model_provider"`
	Base        string                    `toml:"openai_base_url"`
	ChatGPTBase string                    `toml:"chatgpt_base_url"`
	Providers   map[string]map[string]any `toml:"model_providers"`
	Profile     string                    `toml:"profile"`
	AuthStore   string                    `toml:"cli_auth_credentials_store"`
}

func loadCodexEndpoint(orig string) (endpointConfig, error) {
	var cfg endpointConfig
	data, err := readOptional(filepath.Join(orig, "config.toml"), 4<<20)
	if err == nil && data != nil && toml.Unmarshal(data, &cfg) != nil {
		err = errors.New("Codex’s config.toml has an error, so Codex may not start. Correct the file, then check again")
	}
	return cfg, err
}

// Preserve the selected endpoint without loading MCP, hooks, profiles of tools
// or project instructions. Reject unsupported credential commands explicitly.
func codexEndpoint(orig string, args, env []string) ([]string, []string, error) {
	cfg, err := loadCodexEndpoint(orig)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Profile != "" {
		return nil, nil, errors.New("the active Codex profile cannot be isolated")
	}
	if cfg.Base != "" {
		args = append(args, "-c", "openai_base_url="+strconv.Quote(cfg.Base))
	}
	if cfg.Provider == "" || cfg.Provider == "openai" {
		return args, env, nil
	}
	def, ok := cfg.Providers[cfg.Provider]
	if !ok || !providerName.MatchString(cfg.Provider) {
		return nil, nil, errors.New("unsupported configured Codex endpoint")
	}
	args = append(args, "-c", "model_provider="+strconv.Quote(cfg.Provider))
	prefix := "model_providers." + cfg.Provider + "."
	for key, v := range def {
		switch key {
		case "name", "base_url", "wire_api", "env_key", "env_key_instructions":
			value, ok := v.(string)
			if !ok {
				return nil, nil, errors.New("invalid Codex endpoint setting")
			}
			if key == "env_key" {
				env = append(env, environment(value)...)
			}
			args = append(args, "-c", prefix+key+"="+strconv.Quote(value))
		case "requires_openai_auth", "supports_websockets":
			value, ok := v.(bool)
			if !ok {
				return nil, nil, errors.New("invalid Codex endpoint setting")
			}
			args = append(args, "-c", prefix+key+"="+strconv.FormatBool(value))
		default:
			return nil, nil, errors.New("unsupported configured Codex endpoint option: " + key)
		}
	}
	return args, env, nil
}
func executeCLI(ctx context.Context, s Selection, b *Operation, started func(int) error) (modelReply, error) {
	var none modelReply
	if ctx.Value(privateKey{}) == true {
		return none, &Error{Code: CodeModelNotReady, Message: s.Provider + ": evidence is private"}
	}
	dir, ok := ctx.Value(workDirKey{}).(string)
	var err error
	if ok {
		err = os.Mkdir(dir, 0700)
	} else {
		dir, err = os.MkdirTemp("", "openbox-inference-")
	}
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(dir)
	cmdCtx, stopCLI := context.WithCancel(ctx)
	defer stopCLI()
	cmd, err := cliCommand(cmdCtx, s, b, dir)
	if err != nil {
		return none, &Error{Code: CodeModelNotReady, Message: s.Provider + ": " + err.Error()}
	}
	none.Executable = cmd.Path
	stdout, stderr := &limitedOutput{limit: MaxLineBytes}, &limitedOutput{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if s.Provider == Codex {
		cmd.Stdout = &codexTurnOutput{output: stdout, stop: stopCLI}
	}
	cmd.WaitDelay = 200 * time.Millisecond
	if before, ok := ctx.Value(beforeExecuteKey{}).(func() error); ok {
		if err := before(); err != nil {
			return none, err
		}
	}
	if err = cmd.Start(); err != nil {
		return none, &Error{Code: CodeModelNotReady, Message: s.Provider + ": cannot start the configured executable"}
	}
	if err = started(cmd.Process.Pid); err != nil {
		killTree(cmd.Process.Pid)
		_ = cmd.Wait()
		return none, err
	}
	err = cmd.Wait()
	if stdout.overflow || stderr.overflow {
		return none, &Error{Code: CodeTooLarge}
	}
	// Decode available metadata before reporting execution/output errors. A paid
	// invocation remains accountable even when no usable answer is returned.
	var reply modelReply
	var decodeErr error
	switch s.Provider {
	case Claude:
		reply, decodeErr = decodeClaude(stdout.Bytes(), b.Schema != nil)
	case Codex:
		reply, decodeErr = decodeCodex(stdout.Bytes())
	case Muse:
		reply, decodeErr = decodeMuse(stdout.Bytes())
	default:
		decodeErr = invalidOutput("no decoder for the selected provider")
	}
	reply.Executable = cmd.Path
	if ctx.Err() != nil {
		return reply, &Error{Code: CodeTimeout}
	}
	// Stopping Codex after turn.completed can make Wait report a killed process.
	// The caller's deadline and both output limits still take precedence above.
	if err != nil && cmdCtx.Err() == nil {
		if s.Provider == Muse {
			// Muse's stream echoes the prompt, so only its failure reason or
			// its own stderr may classify the failure.
			var failure *Error
			if errors.As(decodeErr, &failure) && failure.Code != CodeUnparseable {
				return reply, decodeErr
			}
			return reply, museFailure(stderr.String(), dir)
		}
		return reply, providerError(s.Provider, stdout.String()+" "+stderr.String())
	}
	return reply, decodeErr
}
func providerError(provider, detail string) error {
	l := strings.ToLower(detail)
	code, msg := CodeModelNotReady, "provider could not complete the request"
	switch {
	case containsAny(l, "rate limit", "rate_limit", "429", "quota", "usage limit", "out of credits"):
		code, msg = CodeRateLimited, "quota or rate limit reached"
	case containsAny(l, "unauthorized", "401", "login", "log in", "authentication", "not logged", "invalid api key"):
		msg = "sign in to the selected CLI"
	case containsAny(l, "connection refused", "failed to connect", "could not connect", "network is unreachable", "dns error", "error sending request", "connection timed out"):
		code, msg = CodeUnavailable, "could not reach the configured endpoint"
	case containsAny(l, "service unavailable", "temporarily unavailable", "server overloaded", "overloaded_error", "502 bad gateway", "503 service", "504 gateway"):
		code, msg = CodeUnavailable, "provider temporarily unavailable"
	case strings.Contains(l, "effort") && containsAny(l, "not supported", "does not support", "unsupported", "invalid", "not available", "unknown option", "unexpected argument"):
		msg = "the selected reasoning effort is not supported for this model"
	case containsAny(l, "model_not_found", "unknown model", "invalid model", "model not found", "model is not supported", "model is not available", "do not have access to model", "may not have access to it") ||
		strings.Contains(l, "model") && containsAny(l, "does not exist", "model is unavailable", "not supported when using codex"):
		msg = "the selected model is unavailable for this account"
	case containsAny(l, "context_length", "context window", "too many input tokens"):
		code, msg = CodeContextOverflow, "context window exceeded"
	case containsAny(l, "refusal", "refused"):
		code, msg = CodeRefusal, "provider refused the request"
	case containsAny(l, "unknown option", "unexpected argument", "unknown feature", "unrecognized", "unsupported"):
		msg = "installed CLI does not support the required isolation or model settings"
	}
	return &Error{Code: code, Message: provider + ": " + msg}
}
func containsAny(s string, terms ...string) bool {
	for _, t := range terms {
		if strings.Contains(s, t) {
			return true
		}
	}
	return false
}
func decodeClaude(data []byte, structured bool) (modelReply, error) {
	var d struct {
		Cost                              *float64 `json:"total_cost_usd"`
		Model                             string
		Type, Subtype, Result, StopReason string
		IsError                           bool                       `json:"is_error"`
		Structured                        json.RawMessage            `json:"structured_output"`
		Models                            map[string]json.RawMessage `json:"modelUsage"`
		Usage                             json.RawMessage
		Stop                              string `json:"stop_reason"`
	}
	if json.Unmarshal(data, &d) != nil || d.Type != "result" {
		return modelReply{}, invalidOutput("invalid Claude result envelope")
	}
	r := modelReply{Cost: d.Cost, Usage: d.Usage, Answer: []byte(d.Result)}
	r.Served = d.Model
	if len(d.Models) == 1 {
		for k := range d.Models {
			r.Served = k
		}
	}
	// The model's own refusal may end the turn as an error result too: it
	// is filed as a refusal, never as the provider not being ready.
	if d.Stop == "refusal" {
		return r, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	if d.IsError || d.Subtype != "success" {
		return r, providerError(Claude, d.Subtype+" "+d.Result)
	}
	if refusal(d.Result) {
		return r, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	if structured {
		if len(d.Structured) == 0 || string(d.Structured) == "null" {
			return r, invalidOutput("Claude returned no structured answer")
		}
		r.Answer = d.Structured
	}
	return r, nil
}
func decodeCodex(data []byte) (modelReply, error) {
	var r modelReply
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 4096), MaxLineBytes)
	active, complete := false, false
	for scan.Scan() {
		var e struct {
			Type, Model, Message string
			Usage                json.RawMessage
			Error                struct{ Message string }
			Item                 struct{ Type, Text string }
		}
		if json.Unmarshal(scan.Bytes(), &e) != nil || complete {
			return r, invalidOutput("invalid or trailing Codex event")
		}
		if e.Model != "" {
			r.Served = e.Model
		}
		switch e.Type {
		case "thread.started":
		case "turn.started":
			if active {
				return r, invalidOutput("multiple Codex turns")
			}
			active = true
		case "turn.failed", "error":
			r.Usage = e.Usage
			return r, providerError(Codex, e.Error.Message+" "+e.Message)
		case "item.started", "item.updated", "item.completed":
			if !active {
				return r, invalidOutput("item outside Codex turn")
			}
			switch e.Item.Type {
			case "reasoning":
			case "agent_message":
				if e.Type == "item.completed" {
					r.Answer = []byte(e.Item.Text)
				}
			default:
				return r, invalidOutput("unexpected tool activity in isolated Codex turn")
			}
		case "turn.completed":
			r.Usage = e.Usage
			if !active || len(r.Answer) == 0 {
				return r, invalidOutput("Codex turn contains no answer")
			}
			complete = true
		default:
			return r, invalidOutput("unrecognized Codex event")
		}
	}
	if scan.Err() != nil || !complete {
		return r, invalidOutput("incomplete Codex turn")
	}
	if refusal(string(r.Answer)) {
		return r, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	return r, nil
}

// Destination exposes only an origin, never credentials, paths or query strings.
func Destination(provider string) string {
	var addr, fallback string
	switch provider {
	case Claude:
		fallback = "Claude Code (Anthropic)"
		var config struct{ Env map[string]string }
		data, _ := readOptional(filepath.Join(originalHome("CLAUDE_CONFIG_DIR", ".claude"), "settings.json"), 2<<20)
		_ = json.Unmarshal(data, &config)
		value := func(key string) string {
			if v := os.Getenv(key); v != "" {
				return v
			}
			return config.Env[key]
		}
		addr = value("ANTHROPIC_BASE_URL")
		if addr == "" {
			for _, entry := range []struct{ flag, name string }{{"CLAUDE_CODE_USE_BEDROCK", "Amazon Bedrock"}, {"CLAUDE_CODE_USE_VERTEX", "Google Vertex AI"}, {"CLAUDE_CODE_USE_FOUNDRY", "Microsoft Foundry"}} {
				if value(entry.flag) == "1" {
					return entry.name
				}
			}
		}
	case Codex:
		fallback = "Codex (OpenAI)"
		addr = os.Getenv("OPENAI_BASE_URL")
		if c, err := loadCodexEndpoint(originalHome("CODEX_HOME", ".codex")); err == nil {
			if c.Profile != "" {
				return "configured Codex profile (isolation unsupported)"
			}
			if c.Base != "" {
				addr = c.Base
			}
			if c.Provider != "" && c.Provider != "openai" {
				fallback = "configured Codex provider"
				addr, _ = c.Providers[c.Provider]["base_url"].(string)
			}
		}
	case Muse:
		fallback = "Muse Code (Meta)"
		addr = museEndpoint()
	default:
		return ""
	}
	if addr == "" {
		return fallback
	}
	if u, err := url.Parse(addr); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return "configured provider endpoint"
}
