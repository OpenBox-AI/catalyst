package secrets

import (
	"context"
	"regexp"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// ruleIDShape is openbox_safety.rule_id's built-in form (dev-event schema).
var ruleIDShape = regexp.MustCompile(`^[a-z][a-z0-9_.]{2,63}(/[a-z][a-z0-9_-]{1,63})?$`)

func TestRuleNameSpellsOutLeadingDigits(t *testing.T) {
	for in, want := range map[string]string{
		"1password-secret-key":            "onepassword-secret-key",
		"1password-service-account-token": "onepassword-service-account-token",
		"aws-access-token":                "aws-access-token",
		"aws_key":                         "aws_key",
	} {
		if got := RuleName(in); got != want {
			t.Errorf("RuleName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A 1Password secret key in a prompt reports under a rule id the finding
// record accepts.
func TestPromptOnePasswordSecretKeyRuleID(t *testing.T) {
	key := "A3-" + "ASWWYB-798JRY-" + "LJVD4-23DC2-86TVM-H43EB"
	res := (&PromptCheck{Fingerprint: fakeFP}).Evaluate(context.Background(), check.Input{Checkpoint: check.CheckpointAIRequest, Prompt: "my key " + key})
	found := false
	for _, r := range res {
		if r.Rule == CheckPrompt+"/onepassword-secret-key" {
			found = true
		}
		if !ruleIDShape.MatchString(r.Rule) {
			t.Errorf("rule id %q is out of shape", r.Rule)
		}
	}
	if !found {
		t.Fatalf("results = %+v, want secret_in_prompt/onepassword-secret-key", res)
	}
}
