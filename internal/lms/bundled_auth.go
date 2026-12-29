package lms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	AuthSubscription = "subscription"
	AuthNativeOAuth  = "native_oauth"
	AuthAPIKey       = "api_key"
	AuthUnknown      = "unknown"
)

// nativeProfileEnv passes the provider's normal account location without
// forwarding ambient API keys, alternate endpoints, or workload credentials.
func nativeProfileEnv(provider string) []string {
	env := environment("HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR",
		"PATH", "LANG", "LC_ALL", "USER", "LOGNAME", "SHELL", "__CF_USER_TEXT_ENCODING",
		"HTTPS_PROXY", "NO_PROXY", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR")
	switch provider {
	case Claude:
		// Claude uses a separate credential namespace for an explicit config
		// directory, even when it points to the default profile.
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			env = append(env, "CLAUDE_CONFIG_DIR="+dir)
		}
		env = append(env,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1",
			"DISABLE_AUTOUPDATER=1")
	case Codex:
		// Codex rejects an explicit path that does not exist. With no
		// override, let it use the normal profile from HOME on first sign-in.
		if dir := os.Getenv("CODEX_HOME"); dir != "" {
			env = append(env, "CODEX_HOME="+dir)
		}
	case Muse:
		env = append(env, environment("XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME")...)
		env = append(env, "MUSE_NO_AUTO_UPDATE=1")
	}
	return env
}

func checkBundledCodexIsolation(home string) error {
	// Codex loads global instructions separately from user config and the
	// project document size limit. Keep the native credential profile only
	// where that lookup cannot inject user context.
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("the native Codex account profile has global instructions that cannot be isolated from verifier requests")
		}
	}
	return nil
}

func linkBundledCodexCredentials(native, isolated string) error {
	// Codex follows the auth.json link when atomically replacing refreshed
	// credentials. Share its commit lock so both homes serialize those writes.
	for _, name := range []string{"auth.json", "auth.lock"} {
		if err := os.Symlink(filepath.Join(native, name), filepath.Join(isolated, name)); err != nil {
			return errors.New("could not link the native Codex file credential store into the isolated profile")
		}
	}
	return nil
}

func nativeProfile(provider string) string {
	switch provider {
	case Claude:
		return originalHome("CLAUDE_CONFIG_DIR", ".claude")
	case Codex:
		return originalHome("CODEX_HOME", ".codex")
	case Muse:
		return filepath.Dir(museConfigFile("auth.json"))
	}
	return ""
}

func bundledAccountGeneration(provider string) string {
	rt, _ := devconfig.BundledProviderRuntimeMetadata(binaryNames[provider])
	return accountGeneration(provider, rt)
}

// workspaceGeneration ignores the credential files' times and sizes, which
// change on every routine token refresh. The Workspace checks the signed-in
// account before each step. Codex doesn't report which ChatGPT workspace it
// uses, so its account ID is read from the credential file.
func workspaceGeneration(provider string, rt devconfig.ProviderRuntime) string {
	profile := nativeProfile(provider)
	switch provider {
	case Claude:
		return generationOf(rt, profile, []string{filepath.Join(profile, "settings.json")})
	case Codex:
		var auth struct {
			Tokens struct {
				AccountID string `json:"account_id"`
			} `json:"tokens"`
		}
		file := filepath.Join(profile, "auth.json")
		raw, err := readOptional(file, 1<<20)
		if err != nil || raw != nil && (json.Unmarshal(raw, &auth) != nil || auth.Tokens.AccountID == "") {
			break
		}
		return generationOf(rt, profile+"\x00"+auth.Tokens.AccountID, []string{filepath.Join(profile, "config.toml")})
	}
	return accountGeneration(provider, rt)
}

func accountGeneration(provider string, rt devconfig.ProviderRuntime) string {
	profile := nativeProfile(provider)
	files := []string{}
	switch provider {
	case Claude:
		// Claude can rewrite its general account/preferences JSON during a
		// normal run. Track the credential file and credential selectors.
		files = append(files, filepath.Join(profile, ".credentials.json"), filepath.Join(profile, "settings.json"))
	case Codex:
		files = append(files, filepath.Join(profile, "auth.json"), filepath.Join(profile, "config.toml"))
	case Muse:
		files = append(files, museConfigFile("auth.json"), museConfigFile("settings.json"))
	}
	return generationOf(rt, profile, files)
}

func generationOf(rt devconfig.ProviderRuntime, profile string, files []string) string {
	h := sha256.New()
	for _, value := range []string{devconfig.ProviderRuntimeManifestSHA256, rt.Path, rt.Version, profile} {
		h.Write([]byte(value + "\x00"))
	}
	for _, file := range files {
		h.Write([]byte(file + "\x00"))
		if st, err := os.Stat(file); err == nil {
			h.Write([]byte(strconv.FormatInt(st.ModTime().UnixNano(), 10) + "/" + strconv.FormatInt(st.Size(), 10)))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// bundledCodexConfig retains the native credential backend without loading
// the user's Codex profile, custom endpoints, or tools for inference.
func bundledCodexConfig() (args []string, fileStore bool, err error) {
	cfg, err := loadCodexEndpoint(nativeProfile(Codex))
	if err != nil {
		return nil, false, err
	}
	if cfg.Profile != "" || cfg.Base != "" || cfg.ChatGPTBase != "" || (cfg.Provider != "" && cfg.Provider != "openai") {
		return nil, false, errors.New("the active Codex profile or endpoint cannot be used with bundled subscription inference")
	}
	args = []string{"-c", "forced_login_method=\"chatgpt\""}
	switch cfg.AuthStore {
	case "", "file":
		return append(args, "-c", `cli_auth_credentials_store="file"`), true, nil
	case "keyring", "auto":
		args = append(args, "-c", "cli_auth_credentials_store="+strconv.Quote(cfg.AuthStore))
	default:
		return nil, false, errors.New("the configured Codex credential store cannot be used with bundled subscription inference")
	}
	return args, false, nil
}

func bundledSignInReason(provider string) string {
	return "use Connect in OpenBox Desktop to sign in to " + binaryNames[provider]
}

func bundledAuthStatus(ctx context.Context, provider, exe string) (state, mode, reason string) {
	if !filepath.IsAbs(nativeProfile(provider)) {
		return "", AuthUnknown, "the provider account profile must be an absolute path"
	}
	if provider == Muse {
		_, err := bundledMusePointer()
		switch {
		case err == nil:
			return SignedIn, AuthNativeOAuth, ""
		case errors.Is(err, errMuseSignedOut):
			return SignedOut, AuthUnknown, bundledSignInReason(provider)
		default:
			return "", AuthUnknown, err.Error()
		}
	}
	args := []string{"auth", "status", "--json"}
	if provider == Codex {
		cfg, _, err := bundledCodexConfig()
		if err != nil {
			return "", AuthUnknown, err.Error()
		}
		args = append(cfg, "login", "status")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir, cmd.Env = os.TempDir(), nativeProfileEnv(provider)
	prepareProcess(cmd)
	cmd.WaitDelay = 250 * time.Millisecond
	stdout, stderr := &limitedOutput{limit: 1 << 16}, &limitedOutput{limit: 1 << 16}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	unknown := func() (string, string, string) {
		return "", AuthUnknown, signInUnknownPrefix + binaryNames[provider] + " is signed in with its native account"
	}
	if ctx.Err() != nil || stdout.overflow || stderr.overflow {
		return unknown()
	}
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return unknown()
	}
	if provider == Claude {
		var status struct {
			LoggedIn     *bool  `json:"loggedIn"`
			AuthMethod   string `json:"authMethod"`
			Subscription string `json:"subscriptionType"`
		}
		if json.Unmarshal(stdout.Bytes(), &status) != nil || status.LoggedIn == nil {
			return unknown()
		}
		if !*status.LoggedIn {
			return SignedOut, AuthUnknown, bundledSignInReason(provider)
		}
		if err != nil {
			return unknown()
		}
		switch strings.ToLower(status.AuthMethod) {
		case "claude.ai":
			if status.Subscription != "" && !strings.EqualFold(status.Subscription, "unknown") {
				return SignedIn, AuthSubscription, ""
			}
		case "api_key", "api key", "console":
			return SignedIn, AuthAPIKey, "Claude Code reports an API credential"
		}
		return SignedIn, AuthUnknown, "Claude Code did not identify a subscription account"
	}
	detail := stdout.String() + "\n" + stderr.String()
	switch {
	case err == nil && strings.Contains(detail, "Logged in using ChatGPT"):
		return SignedIn, AuthSubscription, ""
	case err == nil && (strings.Contains(detail, "API key configured - ") || strings.Contains(detail, "Logged in using an API key")):
		return SignedIn, AuthAPIKey, "Codex reports an API credential"
	case err != nil && strings.Contains(detail, "Not logged in"):
		return SignedOut, AuthUnknown, bundledSignInReason(provider)
	}
	return unknown()
}

// WorkspaceAccount binds a verified runtime to a subscription profile.
func WorkspaceAccount(ctx context.Context, provider string, rt devconfig.ProviderRuntime) (string, string) {
	if provider != Claude && provider != Codex && provider != Muse {
		return AuthUnknown, ""
	}
	before := workspaceGeneration(provider, rt)
	var state, mode string
	if provider == Muse {
		state, mode = museWorkspaceAccount()
	} else {
		state, mode, _ = bundledAuthStatus(ctx, provider, rt.Path)
	}
	if state == SignedOut {
		return "signed_out", ""
	}
	if state != SignedIn || mode != AuthSubscription || before != workspaceGeneration(provider, rt) {
		return AuthUnknown, ""
	}
	return mode, before
}
