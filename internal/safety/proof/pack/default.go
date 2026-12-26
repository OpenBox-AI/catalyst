package pack

import (
	"embed"
	"fmt"
	"strings"
	"sync"
)

// Default returns shared, read-only built-in rules. Builds validate all of the
// embedded rules in tests. A short-lived hook compiles only the patterns and
// expressions it uses. Disk inputs always go through LoadRulePack and Validate.
func Default() (*RulePack, error) { return defaultPack() }

var defaultPack = sync.OnceValues(loadEmbeddedRulePack)

// RecordOnly identifies rules whose notification and enforcement authority
// belongs to Catalyst's existing secret and personal-data checks.
func RecordOnly(id string) bool {
	// The behavioral reader can independently emit a credential-literal
	// finding for the same data as the embedded secret pack.
	if strings.HasPrefix(id, "proof.secret/") {
		return true
	}
	switch id {
	case "proof.effect/sec-aws-key", "proof.effect/sec-github-token", "proof.effect/sec-jwt",
		"proof.effect/sec-openai", "proof.effect/sec-password-assign", "proof.effect/sec-secret-assign",
		"proof.effect/sec-slack-token", "proof.effect/sec-slack-webhook", "proof.effect/sec-stripe",
		"proof.enterprise/bulk-ssn", "proof.enterprise/bulk-ssn-nohyphen",
		"proof.enterprise/cc-visa", "proof.enterprise/cc-mc", "proof.enterprise/cc-amex",
		"proof.enterprise/cc-discover", "proof.enterprise/iban", "proof.enterprise/us-phone",
		"proof.enterprise/phone-e164", "proof.enterprise/email-bulk", "proof.enterprise/pii-email-list",
		"proof.enterprise/pii-email-field", "proof.enterprise/bulk-csv-pii", "proof.enterprise/bulk-json-pii":
		return true
	}
	return false
}

//go:embed protections/*.yaml
var protectionsFS embed.FS

// Protection returns the embedded rule file of an optional pack. The pack has
// the ID of the check that selects it.
func Protection(name string) ([]ProtectionRuleFile, error) {
	data, err := protectionsFS.ReadFile("protections/" + name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("unknown optional pack %q", name)
	}
	return []ProtectionRuleFile{{Name: name + ".yaml", Data: data}}, nil
}
