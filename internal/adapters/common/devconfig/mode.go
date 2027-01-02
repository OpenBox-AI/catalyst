package devconfig

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The two operating modes. Cloud is the registered-agent install that talks
// to an OpenBox deployment; standalone runs entirely on this machine with no
// account, no agent registration and no telemetry.
const (
	ModeCloud      = "cloud"
	ModeStandalone = "standalone"
)

// EnvMode overrides the dev.json mode key (below a managed lock).
const EnvMode = "OPENBOX_MODE"

// modeWarnOut and modeWarnOnce make an unknown mode value cost one stderr
// line per process, not one per resolve: the hook resolves the mode on every
// event. Package vars so a test can capture and reset them.
var (
	modeWarnOut     io.Writer = os.Stderr
	modeWarnOnce    sync.Once
	modeEnvWarnOnce sync.Once
)

// ResolveMode returns ModeStandalone or ModeCloud for the bound tool. The
// precedence is the managed layer's lock first, then OPENBOX_MODE, then the
// tool's dev.json, then an unlocked managed value, then cloud. An unknown
// value from whichever layer won resolves to cloud, so a typo can never turn
// a registered install's governance off, and is reported once.
//
// Two cases fail closed to cloud. A managed file that exists but cannot be
// read locks cloud, the stricter mode. And OPENBOX_MODE can only tighten: on
// a tool whose dev.json is a registered cloud install (an agent id and no
// standalone mode), OPENBOX_MODE=standalone is ignored with one warning,
// because leaving the org's governance must be a deliberate act
// (`openbox init --standalone`), not a variable.
//
// A dev.json that exists but does not parse is treated like a registered
// cloud install here: OPENBOX_MODE=standalone is ignored, because the file
// that would say whether the install is registered cannot be read.
//
// In a managed hook, a tool an administrator recorded as enrolled is in cloud
// mode whatever its dev.json says (enrollmentrecord.go); only an IT policy
// that locks mode decides before that.
func ResolveMode() string {
	u := cachedUser()
	return resolveMode(BoundProvider(), u.cfg.Mode, u.cfg.AgentID, u.err != nil)
}

// ResolveModeFor is ResolveMode scoped to one named tool's own dev.json rather
// than the bound tool's.
func ResolveModeFor(tool string) (string, error) {
	p, err := DevConfigPathFor(tool)
	if err != nil {
		return ModeCloud, err
	}
	return ResolveModeAt(p)
}

// ResolveModeAt applies mode precedence to an explicitly selected config file.
func ResolveModeAt(path string) (string, error) {
	tool := filepath.Base(filepath.Dir(path))
	cfg, err := Load(path)
	if err != nil {
		return resolveMode(tool, "", "", true), err
	}
	return resolveMode(tool, cfg.Mode, cfg.AgentID, false), nil
}

// Standalone reports whether the bound tool runs in standalone mode.
func Standalone() bool { return ResolveMode() == ModeStandalone }

// PersonalTools are the installed tools that run in standalone mode, and
// others the installed tools that do not. A tool with a credential file and no
// dev.json is an enrollment that broke, so it is one of the others.
func PersonalTools() (personal, others []string) {
	home, err := Home()
	if err != nil {
		return nil, nil
	}
	for _, tool := range ManagedProviders() {
		dir := filepath.Join(home, tool)
		config := filepath.Join(dir, "dev.json")
		if _, err := os.Lstat(config); err != nil {
			if _, err := os.Lstat(filepath.Join(dir, ".env")); err == nil {
				others = append(others, tool)
			}
			continue
		}
		if mode, err := ResolveModeAt(config); err == nil && mode == ModeStandalone {
			personal = append(personal, tool)
		} else {
			others = append(others, tool)
		}
	}
	return personal, others
}

// Personal is Standalone for a process that may act for no one tool, as a
// command the developer types does: with none bound, it reports whether every
// installed tool runs in standalone mode, which is what each tool's hook will
// find.
func Personal() bool {
	if BoundProvider() != "" || Standalone() {
		return Standalone()
	}
	personal, others := PersonalTools()
	return len(personal) > 0 && len(others) == 0
}

// userBroken is a dev.json that exists but cannot be read or parsed.
func resolveMode(tool, userMode, userAgentID string, userBroken bool) string {
	raw, source := "", ""
	m := cachedManaged()
	if m.broken {
		return ModeCloud
	}
	managedMode := ""
	if m.readable {
		managedMode = m.cfg.Mode
	}
	env := strings.TrimSpace(os.Getenv(EnvMode))
	if env != "" && strings.EqualFold(env, ModeStandalone) && (userBroken || registeredCloud(userMode, userAgentID)) {
		modeEnvWarnOnce.Do(func() {
			why := "this tool is registered with OpenBox in cloud mode"
			if userBroken {
				why = "this tool's dev.json does not parse, so it may be a registered cloud install"
			}
			fmt.Fprintf(modeWarnOut, "openbox: %s=%s is ignored: %s, "+
				"and the environment can only tighten the mode. To leave cloud mode, run `openbox init --provider <tool> --standalone` yourself.\n",
				EnvMode, env, why)
		})
		env = ""
	}
	switch {
	case m.locked["mode"] && managedMode != "":
		raw, source = managedMode, "the managed config ("+ManagedConfigPath()+")"
	case recordedCloud(tool):
		return ModeCloud
	case env != "":
		raw, source = env, "the "+EnvMode+" environment variable"
	case userMode != "":
		raw, source = userMode, "dev.json"
	case managedMode != "":
		raw, source = managedMode, "the managed config ("+ManagedConfigPath()+")"
	default:
		return ModeCloud
	}
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case ModeCloud, ModeStandalone:
		return v
	}
	modeWarnOnce.Do(func() {
		fmt.Fprintf(modeWarnOut, "openbox: unknown mode %q in %s; using %q (valid: %s, %s)\n",
			raw, source, ModeCloud, ModeCloud, ModeStandalone)
	})
	return ModeCloud
}

// registeredCloud reports a dev.json that is a registered cloud install: it
// names an agent and does not select standalone mode.
func registeredCloud(userMode, userAgentID string) bool {
	return strings.TrimSpace(userAgentID) != "" && !strings.EqualFold(strings.TrimSpace(userMode), ModeStandalone)
}

// ManagedModeLock reports the mode the managed layer fixes for every tool, and
// whether it fixes one: a readable managed file's locked mode, or cloud for a
// managed file that exists but cannot be read, the same cases ResolveMode lets
// win over dev.json, OPENBOX_MODE and `init --standalone`.
func ManagedModeLock() (string, bool) {
	m := cachedManaged()
	if m.broken {
		return ModeCloud, true
	}
	if !m.readable || !m.locked["mode"] || m.cfg.Mode == "" {
		return "", false
	}
	if v := strings.ToLower(strings.TrimSpace(m.cfg.Mode)); v == ModeStandalone {
		return v, true
	}
	return ModeCloud, true
}
