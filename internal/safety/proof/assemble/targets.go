package assemble

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"

// Target is one local file that a call was read to change. Path is absolute.
type Target struct {
	Path string
	// Delete reports a removal. Subtree reports that every file below Path
	// is changed too.
	Delete, Subtree bool
}

// Changed lists the local files the effect reader sees a call change, from
// the same normalization and extraction a security scan starts with. It
// matches no rule and reads no file.
//
// ok is false when any effect of the call is unknown, links a file, or
// changes something that is not a named local file. A true ok says that what
// the reader lists is certain. It does not say the list is complete: a
// program the reader knows only by name, such as a script or git commit, has
// no file effect in it. A caller must establish that on its own.
func Changed(c Call) (targets []Target, ok bool) {
	result := effects.Extract(normalize(c))
	if !result.FullyKnown() {
		return nil, false
	}
	for _, e := range result.Effects {
		switch e.Kind {
		case effects.KindRead, effects.KindExec:
			continue
		case effects.KindWrite, effects.KindAppend, effects.KindDelete:
		default:
			// A link, a transfer or a permission change.
			return nil, false
		}
		if e.Target.Path == "/dev/null" || e.Target.Spelling == "/dev/null" {
			continue
		}
		if e.Target.Type != effects.TargetPath || e.Target.Path == "" {
			return nil, false
		}
		targets = append(targets, Target{Path: e.Target.Path, Delete: e.Kind == effects.KindDelete, Subtree: e.Target.Subtree})
	}
	return targets, true
}
