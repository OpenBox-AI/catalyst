package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Muse has no system-prompt flag, no stdin prompt and no way to name its
// settings file, so isolation comes from a temp profile reached through the
// XDG variables plus the flags that drop tools, rules, reminders and the
// approval judge. HOME stays the login home: Muse's Keychain lookup needs it.
// OpenBox never reads the Keychain item; it copies the auth.json pointer file
// only, and never parses more of it than the storage kind and endpoint.

const museProvider = "meta"

// museConfigFile is the developer's Muse file, resolved the way Muse resolves
// it: under XDG_CONFIG_HOME when that holds one, else under ~/.config.
func museConfigFile(name string) string {
	h, _ := os.UserHomeDir()
	home := filepath.Join(h, ".config", "muse", name)
	if dir := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(dir) {
		if xdg := filepath.Join(dir, "muse", name); museFileExists(xdg) {
			return xdg
		}
	}
	return home
}

func museFileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// museAccount is the narrow, non-secret part of auth.json. The file also
// carries the developer's name and email; neither is ever decoded.
type museAccount struct {
	Providers struct {
		Meta struct {
			Storage string `json:"storage"`
			BaseURL string `json:"api_base_url"`
		} `json:"meta"`
	} `json:"providers"`
}

var (
	// errMuseSignedOut is the one museReady refusal `muse login` fixes.
	errMuseSignedOut        = errors.New(signInReason(Muse))
	errMuseSignInUnreadable = errors.New("could not read the Muse sign-in file")
)

// museSignIn reads the developer's auth.json. raw is nil when there is none.
func museSignIn() (raw []byte, account museAccount, err error) {
	raw, err = readOptional(museConfigFile("auth.json"), 1<<20)
	if err != nil {
		return nil, account, errMuseSignInUnreadable
	}
	if raw != nil && json.Unmarshal(raw, &account) != nil {
		return nil, account, errMuseSignInUnreadable
	}
	return raw, account, nil
}

// museReady is every refusal that needs no Muse process: sign-in and the
// developer's chosen provider. It returns the auth.json bytes to copy into
// the profile, or nil when META_API_KEY is the credential instead.
func museReady() ([]byte, error) {
	raw, account, err := museSignIn()
	if err != nil {
		return nil, err
	}
	key := os.Getenv("META_API_KEY") != ""
	switch {
	case raw == nil && !key:
		return nil, errMuseSignedOut
	case raw != nil && account.Providers.Meta.Storage != "keychain":
		if !key {
			// A file credential would put the token itself in the profile.
			return nil, errors.New("run muse login so Muse keeps its credential in the system keychain, or set META_API_KEY")
		}
		raw = nil
	}
	settings, err := readOptional(museConfigFile("settings.json"), 2<<20)
	if err != nil {
		return nil, errors.New("could not read the Muse settings")
	}
	var chosen struct {
		Provider string `json:"provider"`
	}
	if settings != nil && json.Unmarshal(settings, &chosen) != nil {
		return nil, errors.New("could not read the Muse settings")
	}
	if chosen.Provider != "" && chosen.Provider != museProvider {
		// The check would send this session's evidence to Meta, a vendor the
		// developer did not choose for Muse.
		return nil, errors.New("Muse is set to the " + chosen.Provider + " provider; choose which tool checks Muse sessions in OpenBox Settings or with openbox config set --json")
	}
	return raw, nil
}

// museManagedFree asks Muse whether an administrator's defaults or policy
// plane is present. Muse composes those paths itself, so its own answer is
// the authority: anything but every source absent refuses the check, since a
// managed plane outranks the temp profile and could add hooks or tools.
func museManagedFree(ctx context.Context, exe string, env []string, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "config", "status", "--json")
	cmd.Dir = dir
	cmd.Env = env
	out := &limitedOutput{limit: 1 << 20}
	cmd.Stdout = out
	prepareProcess(cmd)
	refused := errors.New("a managed Muse configuration is present or unreadable; OpenBox cannot verify an isolated Muse check")
	if cmd.Run() != nil || out.overflow {
		return refused
	}
	var status struct {
		SchemaVersion int `json:"schema_version"`
		Sources       []struct {
			State string `json:"state"`
		} `json:"sources"`
	}
	if json.Unmarshal(out.Bytes(), &status) != nil || status.SchemaVersion != 1 || len(status.Sources) == 0 {
		return refused
	}
	for _, s := range status.Sources {
		if s.State != "absent" {
			return refused
		}
	}
	return nil
}

// bundledMusePointer accepts the observed native OAuth pointer shape only.
// A storage label alone does not prove the rest of auth.json is secret-free.
func bundledMusePointer() ([]byte, error) {
	if _, err := museOAuthSubscription(); err != nil {
		return nil, err
	}
	// Emit only the validated constants. Never forward native account metadata.
	return []byte(`{"providers":{"meta":{"api_base_url":"https://api.meta.ai/v1","mechanism":"oauth","storage":"keychain"}}}`), nil
}

// A supported OAuth pointer suffices for Connect. Workspace additionally
// requires an explicit active subscription from the native device flow.
func museOAuthSubscription() (bool, error) {
	raw, account, err := museSignIn()
	if err != nil {
		return false, err
	}
	if raw == nil {
		return false, errMuseSignedOut
	}
	var pointer struct {
		SchemaVersion json.RawMessage `json:"schema_version"`
		Providers     struct {
			Meta struct {
				BaseURL     string `json:"api_base_url"`
				Mechanism   string `json:"mechanism"`
				Storage     string `json:"storage"`
				ObtainedVia string `json:"obtained_via"`
				SubsActive  bool   `json:"subs_active"`
				Email       string `json:"user_email"`
				FullName    string `json:"user_full_name"`
			} `json:"meta"`
		} `json:"providers"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&pointer) != nil || (pointer.SchemaVersion != nil && string(pointer.SchemaVersion) != "2") ||
		pointer.Providers.Meta.Mechanism != "oauth" ||
		account.Providers.Meta.Storage != "keychain" || account.Providers.Meta.BaseURL != "https://api.meta.ai/v1" {
		return false, errors.New("Muse did not report a supported native OAuth credential pointer")
	}
	meta := pointer.Providers.Meta
	return string(pointer.SchemaVersion) == "2" && meta.ObtainedVia == "device_code" && meta.SubsActive, nil
}

func museWorkspaceAccount() (string, string) {
	if !filepath.IsAbs(nativeProfile(Muse)) {
		return "", AuthUnknown
	}
	for _, name := range []string{"META_API_KEY", "META_API_BASE_URL", "META_BASE_URL", "MUSE_PROVIDER", "MUSE_API_BASE_URL", "MUSE_AUTH_PATH"} {
		if os.Getenv(name) != "" {
			return "", AuthUnknown
		}
	}
	active, err := museOAuthSubscription()
	if errors.Is(err, errMuseSignedOut) {
		return SignedOut, AuthUnknown
	}
	if err != nil || !active {
		return "", AuthUnknown
	}
	settings, err := readOptional(museConfigFile("settings.json"), 2<<20)
	if err != nil {
		return "", AuthUnknown
	}
	if settings != nil {
		var cfg map[string]json.RawMessage
		if json.Unmarshal(settings, &cfg) != nil || cfg == nil {
			return "", AuthUnknown
		}
		for key, value := range cfg {
			switch strings.ToLower(key) {
			case "provider":
				var provider string
				if json.Unmarshal(value, &provider) != nil || provider != museProvider {
					return "", AuthUnknown
				}
			case "api_base_url", "base_url", "api_key", "providers", "env":
				return "", AuthUnknown
			}
		}
	}
	return SignedIn, AuthSubscription
}

func museCommand(ctx context.Context, exe string, s Selection, b *Operation, dir string, bundled bool) (*exec.Cmd, error) {
	var auth []byte
	var err error
	if bundled {
		if _, err = museReady(); err == nil {
			auth, err = bundledMusePointer()
		}
	} else {
		auth, err = museReady()
	}
	if err != nil {
		return nil, err
	}
	loginHome, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	sub := func(name string) string { return filepath.Join(dir, name) }
	for _, d := range []string{"home", "work", "data", "cache", "state", "projects", "skills"} {
		if err = os.Mkdir(sub(d), 0700); err != nil {
			return nil, err
		}
	}
	// The hook guard's proof that this OpenBox process started the run.
	if err = os.WriteFile(sub(checkerLauncherFile), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return nil, err
	}
	env := environment("PATH", "LANG", "LC_ALL", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTPS_PROXY", "NO_PROXY", "https_proxy", "no_proxy", "USER", "LOGNAME")
	if bundled && runtime.GOOS == "windows" {
		env = append(env, environment("USERPROFILE", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR")...)
	}
	env = append(env, "HOME="+loginHome, "XDG_CONFIG_HOME="+sub("home"), "XDG_DATA_HOME="+sub("data"), "XDG_CACHE_HOME="+sub("cache"), "XDG_STATE_HOME="+sub("state"),
		"MUSE_PROJECTS_HOME="+sub("projects"), "TBH_USER_SKILLS_HOME="+sub("skills"), "MUSE_NO_AUTO_UPDATE=1", "MUSE_LOGIN=0")
	if key := os.Getenv("META_API_KEY"); !bundled && key != "" {
		env = append(env, "META_API_KEY="+key)
	}
	env = providerSessionEnv(env, dir)
	if err = museManagedFree(ctx, exe, env, sub("work")); err != nil {
		return nil, err
	}
	if auth != nil {
		// A byte copy, never a link: Muse rewrites auth.json in place and its
		// lock would sit in the temp profile, racing the developer's own Muse.
		profile := filepath.Join(sub("home"), "muse")
		if err = os.Mkdir(profile, 0700); err != nil {
			return nil, err
		}
		if err = os.WriteFile(filepath.Join(profile, "auth.json"), auth, 0600); err != nil {
			return nil, err
		}
	}
	prompt := sub("prompt.txt")
	if err = os.WriteFile(prompt, []byte(b.Instructions+"\n\n"+b.Input), 0600); err != nil {
		return nil, err
	}
	args := []string{"exec", "--json", "--no-session-log", "--preset", "empty", "--provider", museProvider, "--model", s.Model}
	if s.Effort != ModelDefault && s.Effort != "" {
		args = append(args, "--reasoning-effort", s.Effort)
	}
	args = append(args, "--no-foreign-personal-context", "--disable-reminders", "--disable-web-tools", "--disable-shell", "--disable-write",
		"--disable-request-user-input", "--approval-mode", "never", "--approval-judge", "off", "--max-model-steps", "1")
	if len(b.Schema) > 0 {
		schema := []byte(b.Schema)
		if finopsOp(b.Name) {
			// The provider copy drops checks the local validator still applies.
			if schema, err = finopsCodexSchema(b.Schema); err != nil {
				return nil, err
			}
		}
		path := sub("answer.json")
		if err = os.WriteFile(path, schema, 0600); err != nil {
			return nil, err
		}
		args = append(args, "--output-schema", path)
	}
	args = append(args, "--prompt-file", prompt)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = sub("work")
	cmd.Env = env
	prepareProcess(cmd)
	return cmd, nil
}

var museRequestID = regexp.MustCompile(`\[request_id=[^\]]*\]`)

// museFailure maps a failed run from Muse's own words only. Its stderr notices
// ("muse: ...") name the temp profile, whose random digits could read as a
// status code; request ids are random too.
func museFailure(stderr, dir string) error {
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(line, "muse: ") {
			lines = append(lines, line)
		}
	}
	detail := strings.ReplaceAll(strings.Join(lines, " "), dir, "")
	return providerError(Muse, museRequestID.ReplaceAllString(detail, ""))
}

// museCatalog lists the models in Muse's own cache of the meta catalog. The
// cache is keyed by hex(provider) and hex(profile); with more than one meta
// profile cached, which one Muse uses is unknown, so none is trusted.
func museCatalog(add func(string, []string)) {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		h, _ := os.UserHomeDir()
		data = filepath.Join(h, ".local", "share")
	}
	matches, err := filepath.Glob(filepath.Join(data, "muse", "model-catalog", "6d657461__p*.json"))
	if err != nil || len(matches) != 1 {
		return
	}
	raw, err := readOptional(matches[0], 4<<20)
	if err != nil || raw == nil {
		return
	}
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Rows          []struct {
			Model      string `json:"model_id"`
			Visibility string `json:"visibility"`
			Variants   []struct {
				Tier string `json:"tier"`
			} `json:"reasoning_effort_variants"`
		} `json:"rows"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.SchemaVersion != 3 {
		return
	}
	for _, row := range doc.Rows {
		if row.Visibility != "visible" {
			continue
		}
		var efforts []string
		for _, v := range row.Variants {
			if v.Tier != "" {
				efforts = append(efforts, v.Tier)
			}
		}
		add(row.Model, efforts)
	}
}

// museEndpoint is the configured meta endpoint, or "" for Muse's default.
func museEndpoint() string {
	_, account, err := museSignIn()
	if err != nil {
		return ""
	}
	return account.Providers.Meta.BaseURL
}
