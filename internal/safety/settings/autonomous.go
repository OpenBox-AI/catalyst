package settings

import (
	"errors"
	"io/fs"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// ResolveAutonomousJudging resolves the single account-wide preference. When
// migrating an existing choice, both former permissions must have been on.
func ResolveAutonomousJudging(dir string) (enabled bool, source string, locked bool, err error) {
	enabled, source, locked, err = devconfig.ResolveAutonomousJudging()
	if err != nil {
		return false, source, locked, err
	}
	enabled, source, err = resolveAutonomousJudging(dir, enabled, source)
	return enabled, source, locked, err
}

// AutonomousPolicyCurrent rechecks the unified preference before dispatch.
func AutonomousPolicyCurrent(dir string) (bool, devconfig.LocalConstraintsPolicy, error) {
	enabled, source, policy, err := devconfig.AutonomousPolicyCurrent()
	if err != nil {
		return false, policy, err
	}
	enabled, _, err = resolveAutonomousJudging(dir, enabled, source)
	return enabled, policy, err
}

func resolveAutonomousJudging(dir string, enabled bool, source string) (bool, string, error) {
	if source != "legacy" && source != "default" {
		return enabled, source, nil
	}
	file, err := Load(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, "invalid", err
	}
	if source == "default" && file.AgentDecidesAsk == nil {
		return true, source, nil
	}
	var seals weakening.View
	return enabled && file.AgentDecidesAsk != nil && *file.AgentDecidesAsk &&
		file.sealed(&seals, dir, KeyAgentDecidesAsk, "true"), "user", nil
}
