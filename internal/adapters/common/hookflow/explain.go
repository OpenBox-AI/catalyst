package hookflow

import (
	"fmt"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// When OpenBox blocks or changes a call under a rule of its own, the agent
// is told what happened, the rule (its stable ID, its plain name and whose
// rule it is), what matched, and what the developer can do; the developer
// gets the same in a notice that carries the rule ID as its reference. What
// matched is a category (a verb, a kind of file, a secret category), never a
// value, a path or the call's content (INV-2).

// originBuiltIn is the origin of a rule OpenBox ships, as against the
// developer's own rules or the org's policy.
const originBuiltIn = "built in"

// ruleText is the agent-facing text of a call OpenBox blocked or changed
// under a rule: "OpenBox <happened>. Rule: <id> (<name>, <origin>). Why:
// <why>. <help>".
func ruleText(happened, rule, name, origin, why, help string) string {
	return "OpenBox " + happened + ". Rule: " + rule + " (" + name + ", " + origin + "). Why: " + why + ". " + help
}

// selfProtectionCause is the developer notice's cause for every
// self-protection refusal; the rule ID rides as its reference.
const selfProtectionCause = "protects OpenBox's own settings"

// selfProtectionText is what the agent is told about a call a
// self-protection rule refused.
// The call is named by its tool; what it matched is not shown.
func selfProtectionText(tool string, v constraints.Violation) string {
	return ruleText("blocked this "+check.CallName(tool)+" call", v.Rule, v.Name, originBuiltIn, v.Why, v.Help)
}

// selfProtectionNotice is what the developer is told about it.
func selfProtectionNotice(v constraints.Violation) Notice {
	return Notice{Kind: NoticeBlock, Cause: selfProtectionCause, Ref: v.Rule, Detail: upperFirst(v.Why) + ". " + v.Help}
}

// The local secret redaction, as a rule.
const (
	ruleSecretRedaction  = "secret-redaction"
	secretRedactionName  = "local secret detection"
	rewriteAgentHelp     = "If the real value is needed, the developer must put it in place themselves, outside the governed session."
	rewriteDeveloperHelp = "If the real value is needed, put it in place yourself, outside the governed session."
	// maxRewriteCategoriesShown caps the categories a rewrite lists.
	maxRewriteCategoriesShown = 6
)

// replacement is how many values of one category a rewrite replaced.
type replacement struct {
	category string
	n        int
}

// redactionReplacements counts, for each category that fired, the values
// it replaced: its placeholders in the redacted body less those the
// original already held (a file the redactor rewrote before). A category
// that fired counts at least once.
func redactionReplacements(categories []string, before, after string) []replacement {
	out := make([]replacement, 0, len(categories))
	for _, c := range categories {
		ph := decision.Placeholder(c)
		out = append(out, replacement{category: sanitizeCategory(c), n: max(1, strings.Count(after, ph)-strings.Count(before, ph))})
	}
	return out
}

// redactionRewrite is what the agent and the developer are told about a
// call whose input the local secret redaction rewrote. before is the
// original body; the counts and categories are all it reads of either body.
func redactionRewrite(dec decision.Decision, before string) (string, Notice) {
	after := ""
	if dec.RedactedContent != nil {
		after = dec.RedactedContent.FileText
	}
	reps := redactionReplacements(dec.RedactionCategories, before, after)
	more := 0
	if len(reps) > maxRewriteCategoriesShown {
		reps, more = reps[:maxRewriteCategoriesShown], len(reps)-maxRewriteCategoriesShown
	}
	why, detail := "a value matched local secret detection and was replaced with a placeholder", "A value matched local secret detection."
	if len(reps) > 0 {
		whys, details := make([]string, 0, len(reps)+1), make([]string, 0, len(reps)+1)
		for _, r := range reps {
			values, verb := "values", "were"
			if r.n == 1 {
				values, verb = "value", "was"
			}
			whys = append(whys, fmt.Sprintf("%d %s matched %s and %s replaced with %s", r.n, values, r.category, verb, decision.Placeholder(r.category)))
			details = append(details, fmt.Sprintf("%d %s matched %s", r.n, values, r.category))
		}
		if more > 0 {
			whys = append(whys, fmt.Sprintf("and %d more categories", more))
			details = append(details, fmt.Sprintf("and %d more categories", more))
		}
		why, detail = strings.Join(whys, "; "), strings.Join(details, "; ")+"."
	}
	text := ruleText("changed this call before it ran", ruleSecretRedaction, secretRedactionName, originBuiltIn, why, rewriteAgentHelp)
	return text, Notice{Kind: NoticeWarn, Cause: "replaced a secret with a placeholder", Ref: ruleSecretRedaction, Detail: detail + " " + rewriteDeveloperHelp}
}

// upperFirst capitalises an ASCII first letter, to start a sentence with a
// clause written to follow a subject.
func upperFirst(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
