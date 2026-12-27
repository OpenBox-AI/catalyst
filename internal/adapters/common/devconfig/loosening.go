package devconfig

import (
	"fmt"
	"os"
	"strings"
)

// LooseningSources names every input on this machine that turns a check off,
// replaces a trust root, or was refused because it would have. Doctor prints
// each one, so nothing loosens silently. The bound tool's dev.json is the one
// read.
func LooseningSources() []string {
	var out []string
	if path, broken := ManagedConfigBroken(); broken {
		out = append(out, fmt.Sprintf("managed config %s exists but cannot be read or parsed; every lockable setting is locked at its strictest value until it is fixed", path))
	}
	if r := cachedManaged().refused; r != "" {
		out = append(out, r)
	}
	if v := strings.TrimSpace(os.Getenv(EnvManagedConfig)); v != "" {
		switch {
		case ReleaseBuild():
			out = append(out, fmt.Sprintf("%s is set and ignored (release build)", EnvManagedConfig))
		case RunningAdminEngine():
			out = append(out, fmt.Sprintf("%s is set and ignored (the administrator-owned engine)", EnvManagedConfig))
		default:
			out = append(out, fmt.Sprintf("%s=%s relocates the managed config (honoured: development build)", EnvManagedConfig, v))
		}
	}
	for _, name := range []string{EnvOrgSigningPubKey, EnvOrgSigningKeyID} {
		if strings.TrimSpace(os.Getenv(name)) == "" {
			continue
		}
		if DevBuild() {
			out = append(out, name+" replaces the org signing pin (honoured: development build)")
		} else {
			out = append(out, name+" is set and ignored (release build)")
		}
	}
	// These two relocate every file the hooks trust: dev.json with the
	// signing pin, the safety settings and allow replies, the rule file.
	// They are honoured (a lane unit and the hook's --home set them), so
	// doctor names them.
	if v := strings.TrimSpace(os.Getenv(EnvHome)); v != "" {
		out = append(out, fmt.Sprintf("%s=%s relocates the OpenBox home: dev.json, the signing pin, safety settings and rules are read from there", EnvHome, v))
	}
	if v := strings.TrimSpace(os.Getenv(EnvConfigPath)); v != "" {
		out = append(out, fmt.Sprintf("%s=%s replaces this tool's dev.json", EnvConfigPath, v))
	}
	out = append(out, environmentOverrides()...)
	u := cachedUser()
	if u.err != nil {
		out = append(out, fmt.Sprintf("dev.json %s does not parse (%v); hooks treat this install as unidentified and keep local checks on", DefaultConfigPath(), u.err))
	}
	if env := strings.TrimSpace(os.Getenv(EnvMode)); strings.EqualFold(env, ModeStandalone) {
		if u.err != nil {
			out = append(out, EnvMode+"=standalone is set and ignored: this tool's dev.json does not parse")
		} else if registeredCloud(u.cfg.Mode, u.cfg.AgentID) {
			out = append(out, EnvMode+"=standalone is set and ignored: this tool is a registered cloud install")
		} else if ResolveMode() == ModeStandalone {
			out = append(out, EnvMode+"=standalone selects standalone mode")
		}
	}
	if strings.TrimSpace(os.Getenv(EnvRuleScopePaths)) != "" {
		switch {
		case !DevBuild():
			out = append(out, EnvRuleScopePaths+" is set and ignored (release build)")
		case RuleScopePaths() == ScopePathsOn:
			out = append(out, EnvRuleScopePaths+"=on skips a rule for commands proven to stay clear of its paths (honoured: development build)")
		}
	}
	for _, name := range []string{EnvLocalConstraints, EnvOrgConstraints} {
		if v, ok := os.LookupEnv(name); ok && !IsTruthy(v) {
			out = append(out, name+"="+v+" is ignored: the environment can only turn checks on")
		}
	}
	if v, ok := os.LookupEnv(EnvSecretDetection); ok && !IsTruthy(v) {
		out = append(out, EnvSecretDetection+" is ignored: the environment can only turn secret detection on")
	}
	if p, err := ResolveLocalConstraintsPolicy(); err == nil && !p.Enabled {
		out = append(out, "local_constraints.enabled is false: local goal and constraint checks are off")
	}
	if on, src := ResolveOrgConstraintsWithSource(); !on {
		out = append(out, fmt.Sprintf("org_constraints is false (%s): the org's authored rules are not checked", src))
	}
	return out
}
