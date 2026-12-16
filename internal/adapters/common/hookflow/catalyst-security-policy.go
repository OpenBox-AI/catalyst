package hookflow

import (
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
)

// Bind the pre-action verdict to the policy actually checked, including the
// signed organization list. Its ordered IDs affect which rules fit the cap.
func (r *safetyRun) catalystPolicyValidator(team *TeamBlockList) func() bool {
	configCurrent := devconfig.HookConfigValidator()
	selector := lms.ResolveActionJudge(r.in.Provider)
	mode := r.settings.Mode(builtin.CheckOrgBlockList)
	standalone := devconfig.Standalone()
	var version int64
	var rules []string
	if team != nil {
		version, rules = team.Version, slices.Clone(team.Rules)
	}
	return func() bool {
		if !configCurrent() || selector != lms.ResolveActionJudge(r.in.Provider) || standalone != devconfig.Standalone() {
			return false
		}
		if r.in.Personal {
			return true
		}
		freshSettings, err := settings.Resolve(r.dir)
		if err != nil || freshSettings.Mode(builtin.CheckOrgBlockList) != mode {
			return false
		}
		fresh := teamBlockList(r.logger)
		if fresh == nil || team == nil {
			return fresh == nil && team == nil
		}
		return fresh.Version == version && slices.Equal(fresh.Rules, rules)
	}
}
