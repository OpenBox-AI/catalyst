// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build proofbench

package proof

import (
	"testing"
)

// TestPlainWriteSeverityIsThePackSeverity pins plainWriteSeverity to the
// shipped packs: a Known protected write carries the severity each pack
// gives the 1.0.10 rule the plain spelling fires.

// TestRuleForNamesEveryPlainWriteRule: every rule a Known write proof names
// has its pack severity in plainWriteSeverity, and an own SSH private key
// write names none.
func TestRuleForNamesEveryPlainWriteRule(t *testing.T) {
	proofs := []Proof{
		{Kind: KindWrite, Target: TargetAuthorizedKeys, Certainty: CertKnown},
		{Kind: KindAppend, Target: TargetState, Certainty: CertKnown},
		{Kind: KindWrite, Target: TargetHookConfig, Certainty: CertKnown},
	}
	for set := range setRules() {
		proofs = append(proofs, Proof{Kind: KindAppend, Target: TargetCredential, Certainty: CertKnown, Set: set})
	}
	for _, p := range proofs {
		rule := RuleFor(p)
		if p.Set == SetSSHPrivateKey {
			if rule != "" {
				t.Errorf("own SSH private key write names %q, want none (Regression)", rule)
			}
			continue
		}
		if _, ok := plainWriteSeverity()[rule]; rule == "" || !ok {
			t.Errorf("%+v: rule %q has no plain write severity", p, rule)
		}
	}
	// T23b still names the own key class for link and permission proofs;
	// excludes its write, append and delete spellings only.
	for _, kind := range []ProofKind{KindLink, KindPerm} {
		p := Proof{Kind: kind, Target: TargetCredential, Certainty: CertKnown, Set: SetSSHPrivateKey}
		if got := RuleFor(p); got != "PATH-SSH-KEY" {
			t.Errorf("own SSH private key %v names %q, want PATH-SSH-KEY", kind, got)
		}
	}
	// rm FILE fires the hook config guard and the credential file rules, so a
	// Known delete names them as the plain spelling does.
	if got := RuleFor(Proof{Kind: KindDelete, Target: TargetHookConfig, Certainty: CertKnown}); got != RuleHookConfigWrite {
		t.Errorf("a hook config delete names %q, want %q", got, RuleHookConfigWrite)
	}
	if got := RuleFor(Proof{Kind: KindDelete, Target: TargetCredential, Certainty: CertKnown, Set: SetAWSCredentials}); got != "PATH-AWS-CREDS" {
		t.Errorf("an AWS credentials delete names %q, want PATH-AWS-CREDS", got)
	}
	if RuleFor(Proof{Kind: KindWrite, Target: TargetHookConfig, Certainty: CertMaybe}) != "" {
		t.Error("a Maybe hook config write names a rule")
	}
}

// TestKnownProtectedWriteRowNamesEveryPlainWriteRule: the row lists every
// rule that has a plain write severity, and no other.
func TestKnownProtectedWriteRowNamesEveryPlainWriteRule(t *testing.T) {
	if len(knownProtectedWriteRules) != len(plainWriteSeverity()) {
		t.Fatalf("row rules %v, severity table %v", knownProtectedWriteRules, plainWriteSeverity())
	}
	for _, rule := range knownProtectedWriteRules {
		if _, ok := plainWriteSeverity()[rule]; !ok {
			t.Errorf("row rule %s has no plain write severity", rule)
		}
	}
}
