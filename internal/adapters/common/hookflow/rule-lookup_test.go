package hookflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func ruleIOError(op string) error {
	return &localcore.RuleFileError{Path: "private-location", Err: &os.PathError{Op: op, Path: "private-location", Err: transientReadErr}}
}

func TestRuleLookupRecovery(t *testing.T) {
	transient := ruleIOError("read")
	for _, tc := range []struct {
		name          string
		first, second error
		cause         lookupFailure
		reads         int
	}{
		{"recovered", transient, nil, "", 2},
		{"persistent", transient, transient, transientRead, 2},
		{"permission after retry", transient, os.ErrPermission, permissionDenied, 2},
		{"permission", os.ErrPermission, nil, permissionDenied, 1},
		{"not a rule read", transientReadErr, nil, unavailableRules, 1},
		{"storage migration write", ruleIOError("write"), nil, unavailableRules, 1},
		{"not clearly transient", errors.New("private-location"), nil, unavailableRules, 1},
		{"invalid", &localcore.InvalidRuleError{Err: errors.New("private-location")}, nil, invalidRules, 1},
		{"unknown cleanup location", errUnknownCleanupLocation, nil, unknownCleanupLocation, 1},
		{"unverified cleanup", errUnverifiedCleanup, nil, unverifiedCleanup, 1},
		{"unknown location", errUnknownLocation, nil, unknownLocation, 1},
		{"conflicting roots", errConflictingRoots, nil, conflictingRoots, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			_, _, err := new(ruleReadBudget).load(t.Context(), func() (string, []orgconstraints.Rule, error) {
				reads++
				if reads == 1 {
					return "", nil, tc.first
				}
				return "", nil, tc.second
			})
			if got := lookupCause(err); reads != tc.reads || got != tc.cause || strings.Contains(got.reason(), "private-location") {
				t.Fatalf("reads %d, cause %q", reads, got)
			}
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reads := 0
	_, _, err := new(ruleReadBudget).load(ctx, func() (string, []orgconstraints.Rule, error) { reads++; return "", nil, transient })
	if reads != 1 || err != transient {
		t.Fatal("retry consumed dispatch reserve")
	}
}

func TestRuleLookupUsesRecoveredPolicyAndIndependentSecurity(t *testing.T) {
	f := newChatHold(t)
	for _, security := range []RuntimeATRDecision{{Final: catalystAllow}, selfProtectionHold()} {
		in := f.edit(t, "sample")
		reads := 0
		in.AutonomousRules = func() (string, []orgconstraints.Rule, error) {
			reads++
			if reads == 1 {
				return "", nil, ruleIOError("open")
			}
			if security.Final == catalystDeny {
				return f.root, nil, nil
			}
			return f.root, []orgconstraints.Rule{backendRule}, nil
		}
		ev := EvaluateCatalystAction(t.Context(), discard(), in, security)
		if ev.Verdict != catalystDeny || ev.lookup != "" || reads != 2 || security.Final == catalystAllow && !strings.Contains(ev.Reason, "dont-change-example-backend") {
			t.Fatalf("recovery skipped a check: %d reads, %+v", reads, ev)
		}
	}
}

func TestRuleLookupCorrectionIsBounded(t *testing.T) {
	for _, auto := range []bool{false, true} {
		f := newChatHold(t)
		f.setAutonomous(t, auto)
		in := f.edit(t, "sample")
		in.Activity.ContentPrivate = true
		in.AutonomousRules = func() (string, []orgconstraints.Rule, error) { return "", nil, errUnknownLocation }
		for attempt := 1; attempt <= 2; attempt++ {
			var out bytes.Buffer
			if r := ReviewCatalystAttempt(t.Context(), &out, discard(), in, &RuntimeATRDecision{Final: catalystAllow}); r != nil {
				t.Fatal("lookup was released")
			}
			text := out.String()
			if !strings.Contains(text, "working directory") || strings.Contains(text, "absolute path") != (attempt == 1) || attempt == 1 && strings.Contains(text, "Allow once") || strings.Contains(text, f.root) {
				t.Fatalf("auto %v attempt %d: %q", auto, attempt, text)
			}
		}
	}
}

func TestRuleLookupFailureIdentity(t *testing.T) {
	f := newChatHold(t)
	in := f.edit(t, "sample")
	cause := errUnknownLocation
	in.AutonomousRules = func() (string, []orgconstraints.Rule, error) { return "", nil, cause }
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: catalystAllow})
	if !ev.Current() {
		t.Fatal("unchanged hold invalidated")
	}
	cause = errConflictingRoots
	if ev.Current() {
		t.Fatal("different reason inherited authorization")
	}
	cause = nil
	if ev.Current() {
		t.Fatal("recovered rules need reevaluation")
	}
}

func TestRuleLookupDiagnosesScopeAndInvalidFiles(t *testing.T) {
	if _, err := ruleTargetCheckout([]constraints.FileChange{{}}, "", nil); lookupCause(err) != unknownLocation {
		t.Fatal(err)
	}
	var changes []constraints.FileChange
	for range 2 {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		changes = append(changes, constraints.FileChange{Path: filepath.Join(root, "file")})
	}
	if _, err := ruleTargetCheckout(changes, "", nil); lookupCause(err) != conflictingRoots {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, localcore.UserRuleFile), []byte("private-text: ["), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := (localcore.FileSource{Home: home}).AutonomousRules("")
	if lookupCause(err) != invalidRules {
		t.Fatalf("expected malformed rules, got %v", err)
	}
}

func TestRuleLookupOneRetryAcrossDispatch(t *testing.T) {
	for _, initialFailure := range []bool{false, true} {
		f := newChatHold(t)
		in := f.edit(t, "sample")
		reads := 0
		in.AutonomousRules = func() (string, []orgconstraints.Rule, error) {
			reads++
			if reads == 1 && initialFailure || reads == 2 && !initialFailure || reads > 2 && initialFailure || reads > 3 {
				return f.root, nil, ruleIOError("read")
			}
			return f.root, nil, nil
		}
		ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: catalystAllow})
		if ev.Verdict != catalystAllow || ev.Current() == initialFailure || reads != 3 {
			t.Fatalf("initialFailure=%v, reads=%d, verdict=%s", initialFailure, reads, ev.Verdict)
		}
		if ev.Current() || reads != 4 {
			t.Fatalf("reused retry, reads=%d", reads)
		}
	}
}

func TestRuleLookupSecurityChangeDuringFinalRetry(t *testing.T) {
	f := newChatHold(t)
	in := f.edit(t, "sample")
	current := true
	security := RuntimeATRDecision{Final: catalystAllow, policyCurrent: func() bool { return current }}
	reads := 0
	in.AutonomousRules = func() (string, []orgconstraints.Rule, error) {
		reads++
		switch reads {
		case 2:
			return f.root, nil, ruleIOError("read")
		case 3:
			current = false
		}
		return f.root, nil, nil
	}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, security)
	if ev.Verdict != catalystAllow || ev.Current() || reads != 3 {
		t.Fatalf("security policy changed during revalidation: verdict=%s reads=%d", ev.Verdict, reads)
	}
}
