package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	LocalActionNotify = "notify"
	LocalActionBlock  = "block"
)

// LocalConstraintsConfig is the local_constraints object in dev.json.
// An omitted enabled uses true; an omitted action uses notify in every mode.
type LocalConstraintsConfig struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	Action            string `json:"action,omitempty"`
	AutonomousJudging *bool  `json:"autonomous_judging,omitempty"`
	UnifiedJudging    *bool  `json:"unified_judging,omitempty"`
}

var ErrLocalConstraintsConfig = errors.New("local_constraints must be an object with enabled and action (block or notify)")

// UnmarshalJSON rejects the retired boolean shape and unknown actions.
func (c *LocalConstraintsConfig) UnmarshalJSON(raw []byte) error {
	type plain LocalConstraintsConfig
	var v plain
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("%w: %v", ErrLocalConstraintsConfig, err)
	}
	if v.Action != "" && v.Action != LocalActionNotify && v.Action != LocalActionBlock {
		return fmt.Errorf("%w: got action %q", ErrLocalConstraintsConfig, v.Action)
	}
	*c = LocalConstraintsConfig(v)
	return nil
}

// LocalConstraintsPolicy is the effective policy after config precedence:
// a locked or broken managed file, then the user's dev.json over an unlocked
// managed value, then OPENBOX_LOCAL_CONSTRAINTS, which can only enable.
type LocalConstraintsPolicy struct {
	Enabled bool
	Action  string
}

func ResolveLocalConstraintsPolicy() (LocalConstraintsPolicy, error) {
	p, _, err := ResolveLocalConstraintsPolicySource()
	return p, err
}

// ResolveLocalConstraintsPolicySource resolves the hook's policy and the
// setting that determined its effective mode, without returning values or
// paths from the environment.
func ResolveLocalConstraintsPolicySource() (LocalConstraintsPolicy, string, error) {
	u := cachedUser()
	return localConstraintsPolicy(DefaultConfigPath(), u.cfg, u.err)
}

func ResolveLocalConstraintsPolicyFor(tool string) (LocalConstraintsPolicy, error) {
	p, err := DevConfigPathFor(tool)
	if err != nil {
		return LocalConstraintsPolicy{}, err
	}
	cfg, err := Load(p)
	policy, _, err := localConstraintsPolicy(p, cfg, err)
	return policy, err
}

// localConstraintsPolicy resolves the policy with user, the dev.json at
// path, over the managed layer. A user value that lowers protection below
// the managed default or the default (checks off, or notify where the
// managed default blocks) counts only sealed (devseals.go).
func localConstraintsPolicy(path string, user DevConfig, userErr error) (LocalConstraintsPolicy, string, error) {
	return policyFromLayers(path, user, userErr, cachedManaged())
}

func policyFromLayers(path string, user DevConfig, userErr error, m managedState) (LocalConstraintsPolicy, string, error) {
	p := LocalConstraintsPolicy{Enabled: true, Action: LocalActionNotify}
	actionSource, enabledSource := "default", "default"
	// The default action is notify in every mode, standalone included. Block
	// applies only when someone chose it: the user's dev.json, a managed file
	// (locked or not), or the broken-managed lock below. Init never writes the
	// action, so a default install keeps following this default.
	apply := func(c *LocalConstraintsConfig, source string) {
		if c == nil {
			return
		}
		if c.Enabled != nil {
			p.Enabled = *c.Enabled
			enabledSource = source
		}
		if c.Action != "" {
			p.Action = c.Action
			actionSource = source
		}
	}
	source := func() string {
		if !p.Enabled || enabledSource == "environment" {
			return enabledSource
		}
		return actionSource
	}
	if m.broken {
		// An unreadable mandate locks the strictest policy.
		return LocalConstraintsPolicy{Enabled: true, Action: LocalActionBlock}, "managed-invalid", nil
	}
	if m.readable {
		apply(m.cfg.LocalConstraints, "managed")
		if m.locked["local_constraints"] && m.cfg.LocalConstraints != nil {
			return p, "managed-lock", nil
		}
	}
	if userErr != nil {
		return p, source(), userErr
	}
	if lc := user.LocalConstraints; lc != nil {
		counted := *lc
		if lc.Enabled != nil && !userValueCounts(path, user, KeyLocalConstraintsEnabled, boolString(*lc.Enabled), boolString(p.Enabled)) {
			counted.Enabled = nil
		}
		if lc.Action != "" && !userValueCounts(path, user, KeyLocalConstraintsAction, lc.Action, p.Action) {
			counted.Action = ""
		}
		apply(&counted, "config")
	}
	// The environment can only turn local checks on, never off.
	if v, ok := os.LookupEnv(EnvLocalConstraints); ok && IsTruthy(v) && !p.Enabled {
		p.Enabled = true
		enabledSource = "environment"
	}
	return p, source(), nil
}

// AutonomousJudgingPath is account-wide. A provider binding or a per-tool
// config override cannot select a different opt-in file.
func AutonomousJudgingPath() (string, error) {
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "dev.json"), nil
}

// ResolveAutonomousJudging resolves the account preference through the same
// managed locks and confirmation seals as other protection settings.
func ResolveAutonomousJudging() (enabled bool, source string, readOnly bool, err error) {
	return autonomousJudging(cachedManaged())
}

// AutonomousPolicyCurrent reads the decision settings again immediately
// before authorizing the action. The hook's pinned view is for evaluation,
// not evidence that a setting still has the same value at dispatch.
func AutonomousPolicyCurrent() (bool, string, LocalConstraintsPolicy, error) {
	m := loadManagedUncached()
	on, source, _, err := autonomousJudging(m)
	if err != nil {
		return false, source, LocalConstraintsPolicy{}, err
	}
	path := DefaultConfigPath()
	u := cachedUserAt(path)
	policy, _, err := policyFromLayers(path, u.cfg, u.err, m)
	return on, source, policy, err
}

func autonomousJudging(m managedState) (enabled bool, source string, readOnly bool, err error) {
	if m.broken {
		return false, "managed", true, nil
	}
	source = "default"
	if m.readable && m.cfg.LocalConstraints != nil {
		if v := m.cfg.LocalConstraints.UnifiedJudging; v != nil {
			enabled, source = *v, "managed"
		} else if v := m.cfg.LocalConstraints.AutonomousJudging; v != nil {
			enabled, source = *v, "managed"
		}
		if m.locked["local_constraints"] {
			return enabled, "managed", true, nil
		}
	}
	path, err := AutonomousJudgingPath()
	if err != nil {
		return false, "invalid", false, err
	}
	u := cachedUserAt(path)
	if u.err != nil {
		return false, "invalid", false, u.err
	}
	if c := u.cfg.LocalConstraints; c != nil {
		if c.UnifiedJudging != nil {
			v := *c.UnifiedJudging
			return v && userValueCounts(path, u.cfg, KeyUnifiedJudging, boolString(v), "false"), "user", false, nil
		}
		if c.AutonomousJudging != nil {
			v := *c.AutonomousJudging
			if !v || userValueCounts(path, u.cfg, KeyAutonomousJudging, boolString(v), boolString(enabled)) {
				return v, "legacy", false, nil
			}
			return false, "legacy", false, nil
		}
	}
	return enabled, source, false, nil
}
