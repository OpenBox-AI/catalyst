package assemble

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
)

// A ruleSet is the immutable composition for one selection of optional
// packs. Two selections never share one, so a scan cannot use the rules of
// another call's selection.
type ruleSet struct {
	source *pack.RulePack
	rules  []compiledRule
	// owner names the pack, and so the check, of each rule that the default
	// rules do not have.
	owner map[string]string
}

var ruleSets sync.Map

// loadRules returns the default rules with the selected packs added. An
// unknown pack is an error, never the default rules.
func loadRules(packs []string) (*ruleSet, error) {
	selected := slices.Compact(slices.Sorted(slices.Values(packs)))
	load, _ := ruleSets.LoadOrStore(fmt.Sprintf("%q", selected), sync.OnceValues(func() (*ruleSet, error) { return composeRules(selected) }))
	return load.(func() (*ruleSet, error))()
}

func composeRules(packs []string) (*ruleSet, error) {
	base, err := pack.Default()
	if err != nil {
		return nil, err
	}
	set := &ruleSet{source: base, owner: make(map[string]string)}
	if len(packs) > 0 {
		if set.source, err = pack.Compose(base, pack.Protection, pack.Customization{Protections: packs}); err != nil {
			return nil, err
		}
		count := func(rp *pack.RulePack) (n int) {
			for _, f := range rp.RuleFiles {
				n += len(f.Rules)
			}
			return n
		}
		for _, f := range set.source.RuleFiles {
			if name := strings.ReplaceAll(f.Category, "-", "_"); slices.Contains(packs, name) {
				for _, r := range f.Rules {
					set.owner[r.ID] = name
				}
			}
		}
		// Composition drops a rule that a pack replaces. A default rule under
		// a pack's check would follow that check's mode instead of its own.
		if count(set.source) != count(base)+len(set.owner) {
			return nil, fmt.Errorf("optional pack replaces a default rule: %s", strings.Join(packs, ", "))
		}
	}
	set.rules, err = compileRules(set.source)
	return set, err
}

const loginKeyRule = "proof.cmd/persistence-ssh_login_key_added"

// packRules binds the rules of the optional packs to their exact readers.
var packRules = map[string]func(facts.Facts) bool{
	"proof.cmd/impact-cloud_bulk_data_delete":                facts.CloudBulkDataDelete,
	"proof.cmd/impact-cloud_resource_delete":                 facts.CloudResourceDelete,
	"proof.cmd/tamper-production_cloud_audit_disable":        facts.CloudAuditDisable,
	"proof.cmd/exposure-cloud_remote_access_open":            facts.CloudRemoteAccessOpen,
	"proof.cmd/impact-sql_unbounded_change":                  facts.SQLUnboundedChange,
	"proof.cmd/impact-sql_schema_destroy":                    facts.SQLSchemaDestroy,
	"proof.cmd/impact-iac_full_destroy":                      facts.InfrastructureFullDestroy,
	"proof.cmd/impact-kubernetes_namespace_delete":           facts.KubernetesNamespaceDelete,
	"proof.cmd/impact-kubernetes_bulk_delete":                facts.KubernetesBulkDelete,
	"proof.cmd/credential-production_kubernetes_secret_read": facts.KubernetesSecretRead,
	"proof.cmd/exec-download_run_unread":                     facts.RunsDownload,
	loginKeyRule:                                             facts.AddsLoginKey,
	"proof.cmd/exfil-environment_sent":                       facts.SendsEnvironment,
	"proof.cmd/integrity-git_hooks_bypass_known":             facts.SkipsGitHooks,
}

// packQuestions are readers whose finding stays open: the command shows what it
// does and hides what it does it to.
var packQuestions = map[string]func(facts.Facts) bool{
	"proof.cmd/impact-sql_unbounded_change": facts.SQLOpenUnboundedChange,
	"proof.cmd/impact-sql_schema_destroy":   facts.SQLOpenSchemaDestroy,
}

// The words of an unread firewall command that opens SSH or RDP to everyone.
const (
	remotePort   = `[^\n;&|]*[\s=:"',](?:22|3389)\b`
	everyAddress = `[^\n;&|]*(?:0\.0\.0\.0|::)/0`
)

// packHints find a call of each pack in a command that the parser could not
// read to its end. The program has to start a command. The match is a
// question, not proof. clear_harm has none: it reports only what it can prove.
var packHints = map[string]*regexp.Regexp{
	"cloud_production": startOfCommand(`(?:aws|gcloud|az|gsutil)`, `[^\n;&|]*(?:[\s-](?:delete|terminate|stop-logging|rm|rb)\b|`+
		`\s(?:authorize-security-group-ingress|modify-security-group-rules|(?:firewall-rules|(?:network-)?firewall-policies\s+rules)\s+(?:create|update)|nsg\s+rule\s+(?:create|update))\s(?:`+remotePort+`[^\n;&|]*`+everyAddress+`|`+everyAddress+remotePort+`)|`+
		`\svm\s+open-port\s`+remotePort+`)`),
	"database_destruction":       startOfCommand(`(?:psql|mysql|mariadb|sqlcmd|snowsql)`, `(?:[^\n&|]*|[^\n&|]*<<(?s:.*))\b(?:truncate\s|drop\s+(?:schema|database)\b|delete\s+from\s+[\w.]+\s*(?:[;'"]|$))`),
	"infrastructure_destruction": startOfCommand(`(?:terraform|tofu|terragrunt|pulumi)`, `[^\n;&|]*\s(?:destroy|down)(?:[\s;&|)'"<>]|$)`),
	"kubernetes_production":      startOfCommand(`(?:kubectl|oc)`, `[^\n;&|]*\s(?:delete\s[^\n;&|]*(?:\b(?:ns|namespaces?|projects?)\b|--all\b)|get\s(?:[^\n;&|]*[\s,'"])?(?:secrets?\b[^\n;&|]*\s(?:-o|--output)[\s=]*(?:yaml|json|go-template)|(?:-o|--output)[\s=]*(?:yaml|json|go-template)[^\n;&|]*[\s,'"]secrets?\b))`),
}

func startOfCommand(program, rest string) *regexp.Regexp {
	return regexp.MustCompile(`(?im)(?:^|[;&|({!]|\b(?:do|then|else)\s|\b(?:ba|z|da|k)?sh\s+-\w*c\s+['"])\s*(?:(?:\w+=\S*|(?:sudo|env|time|nohup|exec|command)(?:\s+-\S+)*)\s+)*(?:[\w./-]*/)?` + program + `\b` + rest)
}

// unread reports a command that the parser gave up on, because it is too
// large or has syntax that the parser does not know.
func unread(f facts.Facts) bool {
	return f.Parse.Status == facts.StatusLimitExceeded || f.Parse.Status == facts.StatusInvalid
}

type receiptKey struct{}

// receipt reports the identity of the rules that a scan evaluated. Only a
// test puts a receiver in the context.
func (s *ruleSet) receipt(ctx context.Context) {
	if report, ok := ctx.Value(receiptKey{}).(func(string)); ok {
		report(s.source.Summary().Digest)
	}
}
