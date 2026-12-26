package rulechoice

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

// SubjectVersion is the only subject this engine reads. A record with any
// other is not verified, so its rule keeps every check.
const SubjectVersion = 1

const (
	maxAlternatives = 16
	maxSubjectPaths = 32
	maxSubjectGlob  = 200
)

// Effects a rule can be about. Changing a file includes creating, moving and
// deleting it.
const (
	EffectRead    = "read"
	EffectChange  = "change"
	EffectDelete  = "delete"
	EffectNetwork = "network"
)

// Subject is what a developer confirmed a rule is about. The rule is checked
// against an action unless the action is proven to be none of Any. It only
// ever comes from a confirmation: the compiler's guess is shown and never
// stored as one.
type Subject struct {
	Version int           `json:"version"`
	Any     []Alternative `json:"any"`
}

// Alternative is one kind of action: running a command that starts with one
// of Commands, or having Effect on a file under Paths (any file without
// them). Paths are globs relative to the repository.
type Alternative struct {
	Commands []string `json:"commands,omitempty"`
	Effect   string   `json:"effect,omitempty"`
	Paths    []string `json:"paths,omitempty"`
}

// validSubject refuses everything that could never match: with no
// alternative, or one that names nothing, every action would be a mismatch.
func validSubject(s *Subject) bool {
	if s.Version != SubjectVersion || len(s.Any) == 0 || len(s.Any) > maxAlternatives {
		return false
	}
	for _, a := range s.Any {
		if len(a.Commands) > 0 {
			normal, ok := ruleclass.NormalTriggers(a.Commands)
			if !ok || !slices.Equal(normal, a.Commands) || slices.ContainsFunc(normal, hasOption) || a.Effect != "" || len(a.Paths) > 0 {
				return false
			}
			continue
		}
		switch a.Effect {
		case EffectRead, EffectChange, EffectDelete:
		case EffectNetwork:
			if len(a.Paths) > 0 {
				return false
			}
		default:
			return false
		}
		if len(a.Paths) > maxSubjectPaths || slices.ContainsFunc(a.Paths, func(p string) bool { return checkGlob(p) != nil }) {
			return false
		}
	}
	return true
}

// hasOption reports a prefix with an option. An option has several
// spellings, and a scope that names one would miss the others.
func hasOption(prefix string) bool { return strings.Contains(" "+prefix, " -") }

// checkGlob accepts a clean path pattern relative to the repository. The
// others match no file, such as an absolute path or a trailing slash.
func checkGlob(p string) error {
	switch {
	case p == "" || len(p) > maxSubjectGlob:
		return errors.New("a path pattern needs 1 to 200 characters")
	case strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r > '~' }) || strings.ContainsAny(p, `\{}[],`):
		return fmt.Errorf("the path pattern %q has a character that is not supported", p)
	case path.IsAbs(p) || strings.HasPrefix(p, "~") || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("the path pattern %q must be relative to the repository, such as src/legacy/**", p)
	}
	for part := range strings.SplitSeq(p, "/") {
		if _, err := path.Match(part, ""); err != nil {
			return fmt.Errorf("the path pattern %q is malformed", p)
		}
	}
	return nil
}

// ParseSubject reads the forms the CLI and Desktop use, one per alternative:
// "read", "change" or "delete", each with optional comma-separated path
// patterns, "network", and "command <prefix>".
func ParseSubject(lines []string) (*Subject, error) {
	s := &Subject{Version: SubjectVersion}
	for _, line := range lines {
		kind, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		rest = strings.TrimSpace(rest)
		a := Alternative{Effect: kind}
		switch kind {
		case "command":
			normal, ok := ruleclass.NormalTriggers([]string{rest})
			if !ok || len(normal) != 1 {
				return nil, fmt.Errorf("%q is not a command prefix, such as command git push", rest)
			}
			if hasOption(normal[0]) {
				return nil, fmt.Errorf("name the command %q without its options, which can be written in other ways", rest)
			}
			a = Alternative{Commands: normal}
		case EffectRead, EffectChange, EffectDelete:
			if rest != "" {
				for p := range strings.SplitSeq(rest, ",") {
					p = strings.TrimSpace(p)
					if err := checkGlob(p); err != nil {
						return nil, err
					}
					a.Paths = append(a.Paths, p)
				}
			}
		case EffectNetwork:
			if rest != "" {
				return nil, errors.New("network takes no path")
			}
		default:
			return nil, fmt.Errorf("%q is not read, change, delete, network or command", kind)
		}
		s.Any = append(s.Any, a)
	}
	if !validSubject(s) {
		return nil, errors.New("a scope needs 1 to 16 parts with at most 32 path patterns each")
	}
	return s, nil
}

// Lines writes a subject in the forms ParseSubject reads.
func (s *Subject) Lines() []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, a := range s.Any {
		for _, c := range a.Commands {
			out = append(out, "command "+c)
		}
		if a.Effect != "" {
			out = append(out, strings.TrimSpace(a.Effect+" "+strings.Join(a.Paths, ",")))
		}
	}
	return out
}

func sameSubject(a, b *Subject) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Version == b.Version && slices.EqualFunc(a.Any, b.Any, func(x, y Alternative) bool {
		return x.Effect == y.Effect && slices.Equal(x.Commands, y.Commands) && slices.Equal(x.Paths, y.Paths)
	})
}
