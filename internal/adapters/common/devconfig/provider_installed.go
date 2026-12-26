package devconfig

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

// RuntimeExternalVerified is a desktop build running the developer's own
// install of an agent: signed by the publisher the manifest pins and at least
// the pinned version.
const RuntimeExternalVerified = "external-verified"

// Pinned reports whether a desktop build authorized this runtime: its own
// verified download or a verified install of the developer's.
func (r ProviderRuntime) Pinned() bool {
	return r.Source == RuntimeBundled || r.Source == RuntimeExternalVerified
}

// PinnedSource is Pinned for a runtime_source string.
func PinnedSource(source string) bool { return ProviderRuntime{Source: source}.Pinned() }

// InstalledCheck is the verdict on one install of an agent the developer
// made. Path is where it was found; Executable is the real file after
// symlinks, the one that runs when Verified. Version is read only from a
// verified executable.
type InstalledCheck struct {
	Path       string
	Executable string
	Version    string
	Verified   bool
	Reason     string
}

// Seams for tests: the app location, signature check and version read.
var (
	chatGPTCodexPath         = providerruntime.ChatGPTCodexPath
	verifyInstalledSignature = providerruntime.VerifyExecutable
	readInstalledVersion     = readVerifiedVersion
)

// installedCheckTimeout bounds one signature check plus the version read.
const installedCheckTimeout = 30 * time.Second

// CheckInstalledProvider looks for the developer's own install of a pinned
// agent and checks each one found, without running any that fails the
// signature check. It returns the first verified install, else the most
// telling refusal. It never records a selection.
func CheckInstalledProvider(name string) InstalledCheck {
	manifest, err := ProviderRuntimeManifest()
	if err != nil {
		return InstalledCheck{Reason: err.Error()}
	}
	rec, ok := manifest.Providers[name]
	if !ok {
		return InstalledCheck{Reason: "unknown agent"}
	}
	return findInstalled(manifest.Target, name, rec, installedDirs())
}

func findInstalled(target, name string, rec providerruntime.Record, dirs []string) InstalledCheck {
	best := InstalledCheck{Reason: "it is not installed where OpenBox looks"}
	found := false
	for _, path := range installedCandidates(name, target, dirs) {
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		c := checkInstalled(target, name, rec, path)
		if c.Verified {
			return c
		}
		// A native executable's refusal says more than its launcher's.
		if !found || best.Executable == "" && c.Executable != "" && c.Reason != reasonNotNative {
			best, found = c, true
		}
	}
	return best
}

const reasonNotNative = "it is a launcher script or is not built for this computer"

// checkInstalled verifies one install against the record's pinned publisher
// and version. The verdict is kept on disk, keyed on the real file, its size
// and modification time, the pin and the manifest, so a hook or worker does
// not pay for the signature check again.
func checkInstalled(target, name string, rec providerruntime.Record, path string) InstalledCheck {
	c := InstalledCheck{Path: path}
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	if err != nil || !ProviderExecutable(real) {
		c.Reason = "its program file could not be found"
		return c
	}
	// Only the exact ChatGPT CLI may live in an app bundle. Neither a link
	// into it nor a link out of it inherits the exception.
	chatGPT := supportsChatGPTCodex(name, target) && path == chatGPTCodexPath && real == path
	if !allowedInstallPath(path, chatGPT) || !allowedInstallPath(real, chatGPT) {
		c.Reason = "it belongs to another app"
		return c
	}
	pin := rec.SignerPin(target)
	if pin == "" {
		c.Reason = "OpenBox pins no publisher for it on this platform"
		return c
	}
	info, err := os.Stat(real)
	if err != nil {
		c.Reason = "its program file could not be read"
		return c
	}
	c.Executable = real
	key := verdictKey{Agent: name, Executable: real, Size: info.Size(), Modified: info.ModTime().UnixNano(),
		Pin: pin, Manifest: ProviderRuntimeManifestSHA256}
	if v, ok := loadVerdict(key); ok {
		c.Verified, c.Version, c.Reason = v.Verified, v.Version, v.Reason
		return c
	}
	ctx, cancel := context.WithTimeout(context.Background(), installedCheckTimeout)
	defer cancel()
	switch err := verifyInstalledSignature(ctx, real, target, rec); {
	case errors.Is(err, providerruntime.ErrNotNativeExecutable):
		c.Reason = reasonNotNative
	case err != nil:
		c.Reason = "it is not signed by " + pin + ", the publisher OpenBox pins"
	default:
		// Only a verified executable is run, and only for its version.
		c.Version = readInstalledVersion(ctx, real)
		switch {
		case c.Version == "":
			c.Reason = "its version could not be read"
		case !VersionAtLeast(c.Version, rec.Version):
			c.Reason = "it is older than the verified " + rec.Version
		default:
			c.Verified = true
		}
	}
	if ctx.Err() == nil {
		storeVerdict(verdict{verdictKey: key, Verified: c.Verified, Version: c.Version, Reason: c.Reason})
	}
	return c
}

// installedDirs are the folders searched for an install: the process PATH,
// then where agents usually install, which an app opened from Finder or the
// Start menu does not have on its PATH.
func installedDirs() []string {
	dirs := filepath.SplitList(os.Getenv("PATH"))
	home, _ := os.UserHomeDir()
	if filepath.IsAbs(home) {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "bin"),
			filepath.Join(home, ".npm-global", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".bun", "bin"))
		dirs = append(dirs, nvmBinDirs(home)...)
	}
	if prefix := os.Getenv("NPM_CONFIG_PREFIX"); filepath.IsAbs(prefix) {
		dirs = append(dirs, filepath.Join(prefix, "bin"), prefix)
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); filepath.IsAbs(appData) {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
	} else {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	out := []string{}
	for _, d := range dirs {
		if filepath.IsAbs(d) && !slices.Contains(out, filepath.Clean(d)) {
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}

// nvmBinDirs are nvm's per-version global bin directories, newest Node first.
func nvmBinDirs(home string) []string {
	root := os.Getenv("NVM_DIR")
	if !filepath.IsAbs(root) {
		root = filepath.Join(home, ".nvm")
	}
	entries, err := os.ReadDir(filepath.Join(root, "versions", "node"))
	if err != nil {
		return nil
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "v") {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return CompareVersions(b, a) })
	dirs := make([]string, 0, len(names))
	for _, n := range names {
		dirs = append(dirs, filepath.Join(root, "versions", "node", n, "bin"))
	}
	return dirs
}

// installedCandidates are the files that may be the agent in each folder:
// its own name; Muse's active native payload, which its launcher script
// names in .muse-version; and the native executables npm installs for
// Claude Code and Codex, whose command is a script.
func installedCandidates(name, target string, dirs []string) []string {
	windows := strings.Contains(target, "-windows-")
	exe := ""
	if windows {
		exe = ".exe"
	}
	out := []string{}
	for _, dir := range dirs {
		out = append(out, filepath.Join(dir, name+exe))
		if name == "muse" {
			if payload := museEntry(dir, exe); payload != "" {
				out = append(out, filepath.Join(dir, payload))
			}
		}
		modules := filepath.Join(filepath.Dir(dir), "lib", "node_modules")
		if windows {
			modules = filepath.Join(dir, "node_modules")
		}
		for _, rel := range npmPayloads(name, target) {
			out = append(out, filepath.Join(modules, rel))
		}
	}
	// Finder launches do not inherit the shell PATH. Prefer standalone
	// installations before trying ChatGPT's signed CLI.
	if supportsChatGPTCodex(name, target) && !slices.Contains(out, chatGPTCodexPath) {
		out = append(out, chatGPTCodexPath)
	}
	return out
}

func supportsChatGPTCodex(name, target string) bool {
	return name == "codex" && (target == "aarch64-apple-darwin" || target == "x86_64-apple-darwin")
}

func npmPayloads(name, target string) []string {
	exe := ""
	if strings.Contains(target, "-windows-") {
		exe = ".exe"
	}
	switch name {
	case "claude":
		return []string{filepath.Join("@anthropic-ai", "claude-code", "bin", "claude"+exe)}
	case "codex":
		platform := map[string]string{
			"aarch64-apple-darwin": "darwin-arm64", "x86_64-apple-darwin": "darwin-x64",
			"aarch64-pc-windows-msvc": "win32-arm64", "x86_64-pc-windows-msvc": "win32-x64",
		}[target]
		if platform == "" {
			return nil
		}
		pkg := filepath.Join("@openai", "codex")
		optional := filepath.Join("@openai", "codex-"+platform)
		out := []string{}
		for _, root := range []string{filepath.Join(pkg, "node_modules", optional), optional, pkg} {
			for _, sub := range []string{"bin", "codex"} {
				out = append(out, filepath.Join(root, "vendor", target, sub, "codex"+exe))
			}
		}
		return out
	}
	return nil
}

var museRelease = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-R[0-9]+(\.[0-9]+)?$`)

// museEntry is the native payload Muse's launcher runs from dir, named by the
// release recorded beside it. Only a well-formed release can name a file.
func museEntry(dir, exe string) string {
	raw, err := ReadRegularNoFollow(filepath.Join(dir, ".muse-version"), 128)
	version := strings.TrimSpace(string(raw))
	if err != nil || !museRelease.MatchString(version) {
		return ""
	}
	return "muse-bin-" + version + exe
}

// allowedInstallPath excludes executables that belong to something else: an
// app bundle's private copy, OpenBox's own folder, Windows Store and Electron
// app folders, network shares, and folders anyone can write to.
func allowedInstallPath(path string, chatGPT bool) bool {
	if runtime.GOOS == "windows" && strings.HasPrefix(path, `\\`) {
		return false
	}
	if home, err := Home(); err == nil && (withinDir(home, path) || withinDir(realOr(home), path)) {
		return false
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		base := strings.ToLower(filepath.Base(dir))
		if (!chatGPT && strings.HasSuffix(base, ".app")) || base == "windowsapps" {
			return false
		}
		if runtime.GOOS == "windows" {
			if _, err := os.Stat(filepath.Join(dir, "resources", "app.asar")); err == nil {
				return false
			}
		} else if st, err := os.Stat(dir); err == nil && st.Mode().Perm()&0o002 != 0 && st.Mode()&os.ModeSticky == 0 {
			return false
		}
		if dir == filepath.Dir(dir) {
			return true
		}
	}
}

func realOr(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

func withinDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+(?:[-+][0-9A-Za-z][0-9A-Za-z.\-]*)?`)

// readVerifiedVersion runs `<exe> --version` on an executable that already
// passed the signature check, with a short timeout and only the environment a
// program needs to start: no credentials, endpoints or PATH from this process.
func readVerifiedVersion(ctx context.Context, exe string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Dir = os.TempDir()
	cmd.Env = append(environmentOf("HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR",
		"TEMP", "TMP", "TMPDIR", "LANG"),
		"DISABLE_AUTOUPDATER=1", "MUSE_NO_AUTO_UPDATE=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	var out limitedBuffer
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return ""
	}
	return versionPattern.FindString(string(out))
}

func environmentOf(keys ...string) []string {
	env := []string{}
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

type limitedBuffer []byte

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := 4096 - len(*b); room > 0 {
		*b = append(*b, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

// CompareVersions orders dotted version numbers, ignoring a leading "v":
// numeric components compare as numbers, and a release sorts after its own
// pre-release ("1.2.3" > "1.2.3-beta"). It returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	a, b = strings.TrimPrefix(a, "v"), strings.TrimPrefix(b, "v")
	coreA, preA, _ := strings.Cut(a, "-")
	coreB, preB, _ := strings.Cut(b, "-")
	pa, pb := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		x, y := "0", "0"
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		switch {
		case ex == nil && ey == nil && nx != ny:
			if nx < ny {
				return -1
			}
			return 1
		case (ex != nil || ey != nil) && x != y:
			return strings.Compare(x, y)
		}
	}
	switch {
	case preA == preB:
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	}
	return strings.Compare(preA, preB)
}

var plainVersion = regexp.MustCompile(`^v?\d+(\.\d+)*$`)

// VersionAtLeast reports whether have >= want. Plain dotted versions compare
// numerically. When either carries a suffix (Muse's "1.4.25-R9361.1"), a
// strictly newer numeric release qualifies and an equal one only when the
// two strings match; anything else is not comparable and does not qualify.
func VersionAtLeast(have, want string) bool {
	if plainVersion.MatchString(have) && plainVersion.MatchString(want) {
		return CompareVersions(have, want) >= 0
	}
	if have == want {
		return true
	}
	coreHave, _, _ := strings.Cut(have, "-")
	coreWant, _, _ := strings.Cut(want, "-")
	if !plainVersion.MatchString(coreHave) || !plainVersion.MatchString(coreWant) {
		return false
	}
	return CompareVersions(coreHave, coreWant) > 0
}
