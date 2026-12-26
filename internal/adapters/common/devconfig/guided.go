package devconfig

import "os"

// EnvGuidedRouting turns guided routing on in a development build.
const EnvGuidedRouting = "OPENBOX_GUIDED_ROUTING"

// EnvGuidedSequences lets the check over several steps speak in a development
// build.
const EnvGuidedSequences = "OPENBOX_GUIDED_SEQUENCES"

// The values of the check over several steps. SequencesSilent records what
// the check would have said, and the agent and the developer notice nothing.
const (
	SequencesSilent = "silent"
	SequencesOn     = "on"
)

// GuidedRouting reports whether one table decides who may settle a held
// action. It is an internal rollout switch, not a setting: people do not see
// it, and a release build ignores the environment.
func GuidedRouting() bool {
	return DevBuild() && os.Getenv(EnvGuidedRouting) == "on"
}

// GuidedSequences reports whether the check over several steps is silent or
// on. It speaks only with guided routing, because the routing table decides
// who may settle its holds. Any other value is silent.
func GuidedSequences() string {
	if GuidedRouting() && os.Getenv(EnvGuidedSequences) == SequencesOn {
		return SequencesOn
	}
	return SequencesSilent
}
