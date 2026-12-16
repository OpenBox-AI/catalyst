package laneservice

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// WindowsTaskConfig is the private, journaled input to lane-run. Task Scheduler
// stores only its path, never environment values or daemon arguments.
type WindowsTaskConfig struct {
	SchemaVersion int               `json:"schema_version"`
	Label         string            `json:"label"`
	Home          string            `json:"home"`
	Executable    string            `json:"executable"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
}

var windowsLanes = map[string]string{
	GatewayLabel: "gateway", TelemetryLabel: "telemetry", "ai.openbox.transport": "transport", ScannerLabel: "scanner",
}

func WindowsTaskPath(home, label string) string {
	if _, ok := windowsLanes[label]; !ok {
		return ""
	}
	return filepath.Join(home, ".openbox", "tasks", label+".json")
}

func windowsStableExecutable(home string) string {
	return filepath.Join(home, ".local", "bin", "openbox.exe")
}

func windowsLaneExecutable(home string) string {
	return filepath.Join(home, ".local", "bin", "openbox-lane.exe")
}

func windowsSamePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func windowsTaskName(sid, home, label string) string {
	sum := sha256.Sum256([]byte(sid + "\x00" + strings.ToLower(filepath.Clean(home))))
	return "OpenBox-" + strings.TrimPrefix(label, "ai.openbox.") + "-" + hex.EncodeToString(sum[:16])
}

// ReadWindowsTaskConfig rejects unknown fields, non-coordinate environment,
// unrelated commands and a descriptor or executable outside the fixed layout.
func ReadWindowsTaskConfig(path string) (WindowsTaskConfig, error) {
	var c WindowsTaskConfig
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128*1024 {
		return c, errors.New("Windows lane descriptor must be a regular file below 128 KiB")
	}
	dec := json.NewDecoder(io.LimitReader(f, 128*1024+1))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&c); err != nil {
		return c, errors.New("invalid Windows lane descriptor")
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return c, errors.New("invalid trailing Windows lane descriptor data")
	}
	if err = c.validate(path); err != nil {
		return c, err
	}
	return c, nil
}

func (c WindowsTaskConfig) validate(path string) error {
	command, ok := windowsLanes[c.Label]
	if !ok || c.SchemaVersion != 1 || !filepath.IsAbs(c.Home) || !filepath.IsAbs(path) || !windowsSamePath(path, WindowsTaskPath(c.Home, c.Label)) || !windowsSamePath(c.Executable, windowsStableExecutable(c.Home)) {
		return errors.New("Windows lane descriptor has invalid scope or executable")
	}
	if len(c.Args) == 0 || c.Args[0] != command {
		return errors.New("Windows lane descriptor has invalid command")
	}
	for _, s := range append([]string{path, c.Home, c.Executable}, c.Args...) {
		if strings.ContainsAny(s, "\x00\r\n") {
			return errors.New("Windows lane descriptor contains control characters")
		}
	}
	allowedEnv := map[string]bool{"HOME": true, "USERPROFILE": true, "OPENBOX_HOME": true, "OPENBOX_SPOOL_DIR": true, "OPENBOX_SPOOL_ROOT": true, "OPENBOX_SESSION_DIR": true, "OPENBOX_HALT_DIR": true, "OPENBOX_ENFORCEMENT_FILE": true, "OPENBOX_ADVISORY_FILE": true, "OPENBOX_TRACE_DIR": true}
	for k, v := range c.Env {
		if !allowedEnv[k] || !filepath.IsAbs(v) || strings.ContainsAny(v, "\x00\r\n") {
			return errors.New("Windows lane environment must contain only absolute path coordinates")
		}
	}
	for _, k := range []string{"HOME", "USERPROFILE"} {
		if !windowsSamePath(c.Env[k], c.Home) {
			return errors.New("Windows lane home environment does not match descriptor")
		}
	}
	seen := map[string]bool{}
	for i := 1; i < len(c.Args); i++ {
		flag := c.Args[i]
		if seen[flag] {
			return errors.New("duplicate Windows lane argument")
		}
		seen[flag] = true
		if flag == "--verbose" {
			continue
		}
		if i+1 >= len(c.Args) {
			return errors.New("missing Windows lane argument value")
		}
		i++
		v := c.Args[i]
		switch flag {
		case "--settings", "--codex-settings", "--muse-settings", "--muse-sessions", "--codex-sessions", "--pac-record", "--safety-dir":
			if !filepath.IsAbs(v) {
				return errors.New("Windows lane argument path must be absolute")
			}
		case "--socket":
			if command != "scanner" || (!filepath.IsAbs(v) && !strings.HasPrefix(v, `\\.\pipe\`)) {
				return errors.New("invalid scanner endpoint")
			}
		case "--addr":
			host, _, err := net.SplitHostPort(v)
			ip := net.ParseIP(host)
			if err != nil || ip == nil || !ip.IsLoopback() {
				return errors.New("Windows lane must listen on loopback")
			}
		case "--upstream":
			u, err := url.Parse(v)
			if command != "gateway" || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return errors.New("invalid gateway upstream")
			}
		case "--shutdown-grace":
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 || d > StopTimeout*time.Second {
				return errors.New("invalid lane shutdown grace")
			}
		case "--providers":
			if command != "transport" {
				return errors.New("invalid providers argument")
			}
			for _, p := range strings.Split(v, ",") {
				if p != "" && p != "claude-code" && p != "codex" && p != "muse" {
					return errors.New("invalid lane provider")
				}
			}
		default:
			return errors.New("unsupported Windows lane argument")
		}
	}
	return nil
}

func (s Spec) windowsTaskConfig(home, bin string) WindowsTaskConfig {
	env := map[string]string{}
	for k, v := range s.Env {
		env[k] = v
	}
	env["HOME"] = home
	env["USERPROFILE"] = home
	if env["OPENBOX_HOME"] == "" {
		env["OPENBOX_HOME"] = filepath.Join(home, ".openbox")
	}
	return WindowsTaskConfig{1, s.Label, home, bin, s.Argv(bin)[1:], env}
}

func (s Spec) writeWindowsTask(home, bin string) (string, error) {
	path := WindowsTaskPath(home, s.Label)
	c := s.windowsTaskConfig(home, bin)
	if err := c.validate(path); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	if err = atomicfile.Write(path, append(body, '\n'), 0600); err != nil {
		return "", fmt.Errorf("write Windows lane descriptor: %w", err)
	}
	return path, nil
}

// WindowsTaskArgs are quoted by the Windows CommandLineToArgvW rules, not by
// cmd.exe or PowerShell. The action never evaluates a shell expression.
func WindowsTaskArgs(configPath string) string {
	return "lane-run --config " + windowsQuoteArg(configPath)
}
func windowsQuoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\v\"") {
		return s
	}
	var b bytes.Buffer
	b.WriteByte('"')
	slashes := 0
	for _, r := range s {
		if r == '\\' {
			slashes++
			continue
		}
		if r == '"' {
			b.WriteString(strings.Repeat("\\", slashes*2+1))
		} else {
			b.WriteString(strings.Repeat("\\", slashes))
		}
		slashes = 0
		b.WriteRune(r)
	}
	b.WriteString(strings.Repeat("\\", slashes*2))
	b.WriteByte('"')
	return b.String()
}
