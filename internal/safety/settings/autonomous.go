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

// CheckerDecidesAsk reports whether the checker model may settle a possible
// security match where nobody can be asked: a wrapped MCP call or a tool
// result. It is on unless the developer or the organization turned agent
// decisions off. The default asks the developer about held actions, and these
// have no chat to ask in, so the default must not deny them all.
func CheckerDecidesAsk(dir string) (bool, error) {
	enabled, source, _, err := devconfig.AutonomousPolicyCurrent()
	if err != nil {
		return false, err
	}
	enabled, source, err = resolveAutonomousJudging(dir, enabled, source)
	return err == nil && (enabled || source == "default"), err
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
		// Nothing chosen: the developer answers. Letting the agent review its
		// own held actions is a choice, never a default.
		return false, source, nil
	}
	var seals weakening.View
	return enabled && file.AgentDecidesAsk != nil && *file.AgentDecidesAsk &&
		file.sealed(&seals, dir, KeyAgentDecidesAsk, "true"), "user", nil
}
