package devconfig

import "os"

// EnvRuleScopePaths sets, in a development build, whether a rule's own paths
// also leave out a shell command proven to stay clear of them.
const EnvRuleScopePaths = "OPENBOX_RULE_SCOPE_PATHS"

// ScopePathsSilent records what the paths would have left out and still
// checks the rule.
const (
	ScopePathsOff    = ""
	ScopePathsSilent = "silent"
	ScopePathsOn     = "on"
)

// RuleScopePaths reports whether that use of a rule's paths is off, silent or
// on. Any other value is off, and a release build is always off.
func RuleScopePaths() string {
	if v := os.Getenv(EnvRuleScopePaths); DevBuild() && (v == ScopePathsSilent || v == ScopePathsOn) {
		return v
	}
	return ScopePathsOff
}
