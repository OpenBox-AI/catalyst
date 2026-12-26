// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package rules

import (
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	semanticpb "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/semantic/factspb"
)

// TestRegressionCallLinkMatchLowersNoKnownMember pins the R-NAME hold clause of
// (F7): holdKnownOnNameMaybe leaves out a call_link
// match (a link end the call itself placed, aba2998500), so a Known member
// match on the same key and set is not turned Maybe by it; the exclusion
// changes no other match either (the call_link match keeps its own grade
// and reason, so nothing is raised past what the resolver proved). The
// twin: a name-reach Maybe on the same key (an exact spelling the call left
// uncertain) still holds the Known member Maybe, so the exclusion is only
// the call_link reason and the R-NAME hold is as before.
func TestRegressionCallLinkMatchLowersNoKnownMember(t *testing.T) {
	key := filepath.Join(string(filepath.Separator), "home", "alice", "project", "Regression-member")
	facts := func(otherReason string) []*semanticpb.EffectFact {
		return []*semanticpb.EffectFact{
			{Kind: string(effects.KindLink), TargetState: string(effects.TargetStateUnknown), RoleState: string(effects.RoleStateKnown),
				Target: &semanticpb.EffectTarget{Key: key, Protected: []*semanticpb.ProtectedMatch{
					{Set: SetSSHAuthorizedKeys, State: string(gradeUnknown), Reason: otherReason}}}},
			{Kind: string(effects.KindWrite), TargetState: string(effects.TargetStateKnown), RoleState: string(effects.RoleStateKnown),
				Target: &semanticpb.EffectTarget{Key: key, Protected: []*semanticpb.ProtectedMatch{
					{Set: SetSSHAuthorizedKeys, State: string(gradeKnown), Reason: "exact"}}}},
		}
	}
	linked := facts("call_link")
	holdKnownOnNameMaybe(linked)
	if got := linked[1].GetTarget().GetProtected()[0]; got.GetState() != string(gradeKnown) || got.GetReason() != "exact" {
		t.Errorf("a call_link match beside a Known member lowered the member to %s/%s, want known/exact", got.GetState(), got.GetReason())
	}
	if got := linked[0].GetTarget().GetProtected()[0]; got.GetState() != string(gradeUnknown) || got.GetReason() != "call_link" {
		t.Errorf("the call_link match itself became %s/%s, want its own unknown/call_link", got.GetState(), got.GetReason())
	}
	named := facts("exact")
	holdKnownOnNameMaybe(named)
	if got := named[1].GetTarget().GetProtected()[0]; got.GetState() != string(gradeUnknown) || got.GetReason() != "call_maybe" {
		t.Errorf("twin: a name-reach Maybe beside a Known member left it %s/%s, want unknown/call_maybe (the R-NAME hold)", got.GetState(), got.GetReason())
	}
}
