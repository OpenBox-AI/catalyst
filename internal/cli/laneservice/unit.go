// Package laneservice renders and installs the OS supervisor unit for a per-
// developer OpenBox daemon. Lifecycle belongs to the OS supervisor, never to
// an openbox process: the unit runs the binary in the foreground, and a
// double-fork here would take the restart guarantee away from the thing that
// owns it.
package laneservice

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// StopTimeout is the supervisor's stop timeout, and it must match the daemon's
// own --shutdown-grace. Http.Server.Shutdown never force-closes an active
// connection, so whatever is still streaming when the grace window expires is
// cut when the process exits.
const StopTimeout = 30

// Arg is one argv element plus whether a systemd ExecStart line must quote it.
type Arg struct {
	Value string
	Quote bool
}

// Literal is a subcommand, a flag name, or a value this package chose itself.
func Literal(v string) Arg { return Arg{Value: v} }

// Value is a caller-supplied value: a path, an address, a URL.
func Value(v string) Arg { return Arg{Value: v, Quote: true} }

// Spec is everything that differs between one supervised lane and another.
type Spec struct {
	// Label is the launchd label, reverse-DNS, e.g.
	Label string
	// SystemdName is the systemd unit name without the ".service" suffix. The two
	// platforms do not share a naming convention and one shared value would
	// silently rename one of them.
	SystemdName string
	// DisplayName and ServiceDescription are what the supervisor shows.
	DisplayName        string
	ServiceDescription string
	// UnitDescription is the systemd [Unit] Description line.
	UnitDescription string
	// LogFile is the basename under ~/.openbox where stdio is kept.
	LogFile string
	// Args is the argv after the binary path.
	Args []Arg
	// Env is what the unit gives the daemon for an environment. A supervisor
	// starts one with neither $HOME nor $OPENBOX_HOME, so a coordinate the
	// installing process resolved and validated has to travel in the unit or
	// the daemon silently resolves a different one. Populated through WithEnv,
	// and never read from this process's environment here: only the install
	// path knows the answer, which is the same reason --settings is an
	// argument rather than a re-derivation.
	Env map[string]string
}

// WithEnv returns a copy of s whose unit carries env. A key with an empty
// value is dropped rather than rendered blank: devconfig.Home treats "" as
// unset and falls back to $HOME, which is itself empty inside a daemon, so a
// blank key sends it somewhere different again — absent is the honest state.
func (s Spec) WithEnv(env map[string]string) Spec {
	kept := make(map[string]string, len(env))
	for k, v := range env {
		if k == "" || v == "" {
			continue
		}
		kept[k] = v
	}
	if len(kept) == 0 {
		s.Env = nil
		return s
	}
	// A copy, not the caller's map: one installer builds a single map for all
	// three lanes, and a shared reference would let a later mutation rewrite a
	// unit that was already rendered.
	s.Env = kept
	return s
}

// envKeys is the render order. Go randomizes map iteration, and an unsorted
// render would rewrite every unit file on a re-install that changed nothing.
func (s Spec) envKeys() []string {
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SystemdUnitName is the filename systemd looks for.
func (s Spec) SystemdUnitName() string { return s.SystemdName + ".service" }

// LogPath is where this lane's supervised stdio is kept.
func (s Spec) LogPath(homeDir string) string {
	return filepath.Join(homeDir, ".openbox", s.LogFile)
}

// LaunchdPath is where the plist goes for a user-scope install: always under
// homeDir, the home the install resolved, never a home looked up elsewhere.
func (s Spec) LaunchdPath(homeDir string) string {
	return filepath.Join(homeDir, "Library", "LaunchAgents", s.LaunchdLabel(homeDir)+".plist")
}

// IsAccountHome reports whether homeDir is the login account's own home, as
// the system's user database records it. A variable so a test can say which
// home is the account's.
var IsAccountHome = func(homeDir string) bool {
	u, err := user.Current()
	return err == nil && sameDir(homeDir, u.HomeDir)
}

// LaunchdLabel is the launchd label this lane uses for homeDir.
//
// launchd labels are per login account, not per home directory, so a second
// home on the same account (a scratch HOME for a test, a sandboxed shell)
// sharing the plain label would replace, or boot out, the account's own
// running job. A home other than the account's gets the label qualified with
// a short hash of its path, so each home only ever touches its own jobs.
func (s Spec) LaunchdLabel(homeDir string) string { return QualifiedLabel(s.Label, homeDir) }

// QualifiedLabel is base for the account's own home, and base plus a short
// hash of homeDir for any other home.
func QualifiedLabel(base, homeDir string) string {
	if homeDir == "" || IsAccountHome(homeDir) {
		return base
	}
	sum := sha256.Sum256([]byte(filepath.Clean(homeDir)))
	return base + "." + hex.EncodeToString(sum[:4])
}

// sameDir compares two directories after resolving symlinks, so /var and
// /private/var name one home. An empty b (no account home known) matches
// nothing.
func sameDir(a, b string) bool {
	if b == "" {
		return false
	}
	resolve := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	return resolve(a) == resolve(b)
}

// SystemdPath is where the user unit goes.
func (s Spec) SystemdPath(homeDir string) string {
	return filepath.Join(homeDir, ".config", "systemd", "user", s.SystemdUnitName())
}

// UnitPath is where this OS's unit lives, or "" where none is packaged.
func (s Spec) UnitPath(goos, homeDir string) string {
	switch goos {
	case "darwin":
		return s.LaunchdPath(homeDir)
	case "linux":
		return s.SystemdPath(homeDir)
	case "windows":
		return WindowsTaskPath(homeDir, s.Label)
	default:
		return ""
	}
}

// Argv is the full argv including the binary path.
func (s Spec) Argv(binPath string) []string {
	argv := make([]string, 0, len(s.Args)+1)
	argv = append(argv, binPath)
	for _, a := range s.Args {
		argv = append(argv, a.Value)
	}
	return argv
}

// LaunchdPlist renders the macOS unit.
func (s Spec) LaunchdPlist(homeDir, binPath string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("  <key>Label</key>\n  <string>" + xmlEscape(s.LaunchdLabel(homeDir)) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, arg := range s.Argv(binPath) {
		b.WriteString("    <string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>ExitTimeOut</key>\n  <integer>" + strconv.Itoa(StopTimeout) + "</integer>\n")
	b.WriteString("  <key>StandardOutPath</key>\n  <string>" + xmlEscape(s.LogPath(homeDir)) + "</string>\n")
	b.WriteString("  <key>StandardErrorPath</key>\n  <string>" + xmlEscape(s.LogPath(homeDir)) + "</string>\n")
	if keys := s.envKeys(); len(keys) > 0 {
		b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
		for _, k := range keys {
			b.WriteString("    <key>" + xmlEscape(k) + "</key>\n")
			b.WriteString("    <string>" + xmlEscape(s.Env[k]) + "</string>\n")
		}
		b.WriteString("  </dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.String()
}

// SystemdUnit renders the Linux user unit.
func (s Spec) SystemdUnit(binPath string) string {
	lines := []string{
		"[Unit]",
		"Description=" + s.UnitDescription,
		"After=network-online.target",
		"",
		"[Service]",
		"Type=simple",
	}
	for _, k := range s.envKeys() {
		lines = append(lines, "Environment="+systemdArg(k+"="+s.Env[k]))
	}
	lines = append(lines,
		"ExecStart="+s.systemdExec(binPath),
		"Restart=always",
		"RestartSec=2",
		fmt.Sprintf("TimeoutStopSec=%d", StopTimeout),
		"",
		"[Install]",
		"WantedBy=default.target",
		"",
	)
	return strings.Join(lines, "\n")
}

func (s Spec) systemdExec(binPath string) string {
	parts := make([]string, 0, len(s.Args)+1)
	parts = append(parts, systemdArg(binPath))
	for _, a := range s.Args {
		if a.Quote {
			parts = append(parts, systemdArg(a.Value))
			continue
		}
		parts = append(parts, a.Value)
	}
	return strings.Join(parts, " ")
}

// WriteUnit writes the unit for the given OS and returns its path.
func (s Spec) WriteUnit(goos, homeDir, binPath string) (string, error) {
	if goos == "windows" {
		return s.writeWindowsTask(homeDir, binPath)
	}
	var path, body string
	switch goos {
	case "darwin":
		path, body = s.LaunchdPath(homeDir), s.LaunchdPlist(homeDir, binPath)
	case "linux":
		path, body = s.SystemdPath(homeDir), s.SystemdUnit(binPath)
	default:
		return "", s.UnsupportedPlatform(goos)
	}
	if goos == "darwin" {
		if err := s.EnsurePrivateLog(homeDir); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("laneservice: creating %s: %w", filepath.Dir(path), err)
	}
	if err := atomicfile.Write(path, []byte(body), 0o644); err != nil {
		return "", fmt.Errorf("laneservice: writing %s: %w", path, err)
	}
	return path, nil
}

// EnsurePrivateLog creates the lane's stdio log owner-only before launchd
// first opens it. launchd creates a missing StandardOutPath with its own
// umask (0644) but keeps the mode of a file that already exists, so the file
// is made here, and one left by an older install is narrowed.
func (s Spec) EnsurePrivateLog(homeDir string) error {
	path := s.LogPath(homeDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("laneservice: creating %s: %w", filepath.Dir(path), err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("laneservice: creating %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("laneservice: creating %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("laneservice: narrowing %s to 0600: %w", path, err)
	}
	return nil
}

// RemoveUnit is the uninstall half.
func (s Spec) RemoveUnit(goos, homeDir string) (string, error) {
	if goos == "windows" {
		if err := WindowsRemoveTask(homeDir, s.Label); err != nil {
			return "", err
		}
	}
	path := s.UnitPath(goos, homeDir)
	if path == "" {
		return "", nil
	}
	if err := setuptransaction.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("laneservice: removing %s: %w", path, err)
	}
	return path, nil
}

// UnsupportedPlatform is the one wording for a platform with no daemon
// packaging, so every lane's refusal names the foreground command to run
// instead rather than leaving the developer with nothing.
func (s Spec) UnsupportedPlatform(goos string) error {
	return fmt.Errorf("laneservice: no daemon packaging for %s yet; run `%s` in the foreground, "+
		"or supervise it with the platform's own service manager", goos, s.foregroundCommand())
}

func (s Spec) foregroundCommand() string {
	if len(s.Args) == 0 {
		return "openbox"
	}
	return "openbox " + s.Args[0].Value
}

// xmlEscape a path can legitimately contain '&' or '<', and an unescaped one
// produces a plist launchd silently refuses to load; which presents as "the
// daemon never starts" with no error anywhere.
var xmlEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
)

func xmlEscape(s string) string { return xmlEscaper.Replace(s) }

func systemdArg(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "%", "%%")
	return `"` + s + `"`
}
