package constraints

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const handoffGrantKind = "constraints.handoff_exception"

func init() {
	approvalsig.DeclareLasting(handoffGrantKind)
	approvalsig.RegisterKind(handoffGrantKind, nil, describeHandoff)
}

type HandoffException struct {
	Binding   string    `json:"binding"`
	Expires   time.Time `json:"expires"`
	Signature string    `json:"signature"`
}

type handoffItem struct {
	Ref, Rule, Revision, Source, Mode, Work, Outcome string
}

func boundHandoffItems(s State) []handoffItem {
	gaps := OutstandingObligations(s)
	outcomes := make(map[string]string, len(gaps))
	for _, o := range gaps {
		outcomes[o.Ref] = o.Outcome
	}
	items := make([]handoffItem, 0, len(s.FollowThrough.Items))
	for _, o := range s.FollowThrough.Items {
		outcome := o.Outcome
		if v, ok := outcomes[o.Ref]; ok {
			outcome = v
		}
		items = append(items, handoffItem{o.Ref, o.RuleUID, o.Revision, o.Source, o.Mode, o.Work, outcome})
	}
	slices.SortFunc(items, func(a, b handoffItem) int { return strings.Compare(a.Ref, b.Ref) })
	return items
}

// HandoffBinding identifies one attempted release of this task, with all
// active rule versions and affected work. Acknowledging a notice has no
// effect on the binding. An empty binding can never authorize anything.
func HandoffBinding(s State) string {
	f := s.FollowThrough
	if len(f.Items) == 0 || f.Task != obligationTask(s) || f.Generation == "" || s.Recovery != nil || f.Overflow {
		return ""
	}
	return ledgerHash([]any{f.Task, f.Generation, f.Snapshot, s.EffectiveGoal().Revision, boundHandoffItems(s)})
}

type handoffGrantFields struct {
	Session grantSession  `json:"session"`
	Binding string        `json:"binding"`
	Expires time.Time     `json:"expires"`
	Gaps    []handoffItem `json:"gaps"`
}

func handoffFields(s State, binding string, expires time.Time) (handoffGrantFields, error) {
	if !validDigest(s.FollowThrough.Snapshot) || binding == "" || binding != s.FollowThrough.Pending || binding != HandoffBinding(s) || s.AdoptedBy != "" {
		return handoffGrantFields{}, errors.New("handoff changed or is no longer pending")
	}
	f := handoffGrantFields{Session: sessionOf(s), Binding: binding, Expires: expires}
	for _, o := range OutstandingObligations(s) {
		switch o.Source {
		case SourceRepo, SourcePersonal, SourceSession:
		default:
			return handoffGrantFields{}, errors.New("handoff includes organization policy or a tracking gap that cannot be overridden")
		}
		f.Gaps = append(f.Gaps, handoffItem{o.Ref, o.RuleUID, o.Revision, o.Source, o.Mode, o.Work, o.Outcome})
	}
	if len(f.Gaps) == 0 {
		return handoffGrantFields{}, errors.New("this handoff has no outstanding rule")
	}
	return f, nil
}

func describeHandoff(body []byte) (string, error) {
	var f handoffGrantFields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return f.description(), nil
}

func (f handoffGrantFields) description() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Authorize one handoff for %s with %d unresolved rules, until %s", f.Session.shown(), len(f.Gaps), f.Expires.UTC().Format(time.RFC3339))
	for _, o := range f.Gaps {
		fmt.Fprintf(&b, "\n  %s %s (%s, revision %s, %s)", approvalsig.Quote(o.Source, 0), approvalsig.Quote(o.Rule, 0), approvalsig.Quote(o.Mode, 0), approvalsig.Quote(o.Revision, 0), approvalsig.Quote(o.Outcome, 0))
	}
	return b.String()
}

// AuthorizeHandoff is called inside Update after the CLI has rechecked
// the rules and work. A process without an out-of-band confirmer cannot
// create the exception. A successful answer never satisfies any rule.
func AuthorizeHandoff(s *State, binding string) error {
	f, err := handoffFields(*s, binding, nowFn().UTC().Round(0).Add(5*time.Minute))
	if err != nil {
		return err
	}
	if validHandoff(*s, binding) {
		return errors.New("this handoff is already authorized")
	}
	sig, err := approvalsig.SealConfirmed(handoffGrantKind, f, f.description())
	if err != nil {
		return confirmationError(err)
	}
	s.FollowThrough.Grant = &HandoffException{Binding: binding, Expires: f.Expires, Signature: sig}
	return nil
}

func validHandoff(s State, binding string) bool {
	g := s.FollowThrough.Grant
	if g == nil || g.Binding != binding || !nowFn().Before(g.Expires) {
		return false
	}
	f, err := handoffFields(s, binding, g.Expires)
	return err == nil && approvalsig.Valid(handoffGrantKind, f, g.Signature)
}

// ConsumeHandoff validates against the current locked state at release.
// A rejected or repeated attempt grants nothing. An accepted one rotates
// the generation so the old answer cannot match another handoff.
func ConsumeHandoff(s *State, binding string) bool {
	if !validHandoff(*s, binding) {
		return false
	}
	f := &s.FollowThrough
	f.Generation = NewUID()
	f.Grant = nil
	f.Pending = ""
	f.PendingRepair = ""
	return true
}
