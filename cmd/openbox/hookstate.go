package main

import (
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

// Where a tool's OpenBox hooks are, as status, doctor and the desktop app
// report it. One answer for all three, so they cannot disagree.
const (
	// hookStateManaged: in the tool's administrator-owned file, every entry
	// running the administrator-owned engine, which root owns and nobody
	// else can write.
	hookStateManaged = "managed"
	// hookStateNeedsMigration: still only in the developer's own settings,
	// left by an older install, or in the administrator-owned file but
	// running an engine the developer can replace (an older install's copy,
	// or an administrator-owned engine that no longer is). The next install
	// moves them with one administrator prompt (decision 9). They run
	// meanwhile.
	hookStateNeedsMigration = "needs_migration"
	// hookStateUserLevel: in the developer's own settings because the tool
	// has no administrator-owned hooks location here (Muse on macOS, the
	// documented exception).
	hookStateUserLevel = "user_level"
	// hookStateMissing: nowhere.
	hookStateMissing = "missing"
)

// toolHookState reports where tool's hooks are, the file that holds them (or
// would), and a sentence for doctor.
func toolHookState(tool string) (state, path, detail string) {
	mf := devconfig.ManagedHooksFileHere(tool)
	userPath, _ := providers.UserHooksPath(tool)
	if mf.HasLane() {
		if raw, err := os.ReadFile(mf.Path); err == nil && providers.ManagedHooksInstalled(tool, raw, providers.ManagedHome(tool)) {
			if why := managedEngineProblem(tool, raw); why != "" {
				return hookStateNeedsMigration, mf.Path, "in the administrator-owned " + mf.Path + ", but " + why +
					", so the agent could change what they run. Run `openbox init --provider " + tool + "` (or open the " +
					"OpenBox app) to run them from the administrator-owned engine with one administrator prompt"
			}
			detail := "in the administrator-owned " + mf.Path + "; the agent cannot switch them off"
			if providers.ManagedHooksOutdated(tool, raw) {
				detail += ". They let an action run if Catalyst is missing or killed. Run `openbox init --provider " + tool +
					"` to stop it instead, with one administrator prompt"
			}
			if _, enrolled := devconfig.EnrollmentToRecord(tool); enrolled && !devconfig.EnrollmentRecordCurrent(tool) {
				detail += ". No administrator has recorded that your organization governs " + tool + " here, so a program that moves " +
					"~/.openbox could end your organization's checks. Run `openbox init --provider " + tool +
					"` to record it, with one administrator prompt"
			}
			return hookStateManaged, mf.Path, detail
		}
		if userHooksLeft(tool) {
			return hookStateNeedsMigration, userPath, "still in your own " + userPath + ", from an older install. " +
				"Run `openbox init --provider " + tool + "` (or open the OpenBox app) to move them to the " +
				"administrator-owned " + mf.Path + " with one administrator prompt"
		}
		return hookStateMissing, mf.Path, "not installed; `openbox init --provider " + tool + "` installs them in " + mf.Path
	}
	if userHooksLeft(tool) {
		where := "in your own " + userPath + ": " + tool + " has no administrator-owned hooks location on this system (" + mf.NoLaneReason + ")"
		switch {
		case !providers.AdminEngineOnly(tool):
			return hookStateUserLevel, userPath, where
		case hooksCurrent(tool):
			return hookStateUserLevel, userPath, where + ". They run the administrator-owned engine, and the scanner puts them back if they are removed"
		}
		return hookStateNeedsMigration, userPath, where + ". They do not all run the administrator-owned engine with your current enrollment, " +
			"so the agent could change what they run. Run `openbox init --provider " + tool + "` (or open the OpenBox app) to fix it with one administrator prompt"
	}
	return hookStateMissing, userPath, "not installed; `openbox init --provider " + tool + "` installs them"
}

// managedHooksOutdated reports hooks that govern tool but that setup should
// rewrite, because an older version wrote their commands.
func managedHooksOutdated(tool string) bool {
	raw, err := os.ReadFile(devconfig.ManagedHooksFileHere(tool).Path)
	return err == nil && providers.ManagedHooksOutdated(tool, raw)
}

// managedEngineProblem says why the OpenBox entries in tool's managed
// document do not run the administrator-owned engine, or "" when every one
// does and that engine is root's (an administrator's) alone.
func managedEngineProblem(tool string, raw []byte) string {
	admin := devconfig.AdminEnginePath()
	for _, engine := range providers.ManagedHookEngines(tool, raw) {
		if engine != admin {
			return "they run " + engine + ", not the administrator-owned engine " + admin
		}
	}
	if err := checkAdminEngine(); err != nil {
		return "the engine they run is not the administrator-owned one (" + err.Error() + ")"
	}
	return ""
}

// hooksInstalled reports whether tool's OpenBox hooks are installed anywhere
// they run: the administrator-owned file, or the developer's own settings
// where that is the only place (or until a migration moves them).
func hooksInstalled(tool string) bool {
	state, _, _ := toolHookState(tool)
	return state != hookStateMissing
}

// hookFile is the file holding tool's hooks now, or where they would go.
func hookFile(tool string) string {
	_, path, _ := toolHookState(tool)
	return path
}
