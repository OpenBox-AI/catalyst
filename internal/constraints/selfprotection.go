package constraints

import "github.com/openbox-ai/openbox-shift-left/internal/safety/check"

// SelfProtectionOnUnknown is what self-protection does with a call it
// could not read: it is an invariant, so it denies (check.Act). The
// catalogue's self_tamper check declares the same.
const SelfProtectionOnUnknown = check.OnUnknownFailClosed

// Violation is a self-protection guard's refusal: the built-in rule it hit
// and why. Why names what matched as a category (the verb, the protected
// file kind), never the command, a path or a file's content, so it can be
// shown to the agent and the developer as it is.
type Violation struct {
	// Rule is the rule's stable ID (self-protection/home-folder).
	Rule string
	// Name is the rule's plain name.
	Name string
	// Why is what matched, as a clause starting in lower case, with no
	// closing period.
	Why string
	// Help is what the developer can do, as a sentence.
	Help string
	// Unread marks a refusal only because a program could not be read: the
	// same change made in a form OpenBox reads may be allowed.
	Unread bool
}

// String is the violation as one line, for logs and test failures.
func (v Violation) String() string {
	if v.Rule == "" {
		return ""
	}
	return v.Rule + ": " + v.Why
}

// What the developer can do, by the part of OpenBox a rule protects.
const (
	selfAckHelp = "Only the developer can acknowledge or change session constraints, from their own terminal."
	installHelp = "Only the developer can install, uninstall, sign in to or switch the mode of OpenBox, from their own terminal."
	modeHelp    = "Only the developer can change OpenBox's mode, from their own terminal."
	safetyHelp  = "Only the developer can change OpenBox's safety settings, allow replies and rules, from their own terminal."
	hookHelp    = "Only the developer can remove or change OpenBox's hooks, with `openbox uninstall`."
)

// The self-protection rules, by stable ID.
const (
	ruleSessionCommands = "self-protection/session-commands"
	ruleRulesWrite      = "self-protection/rules-write"
	ruleInstallCommands = "self-protection/install-commands"
	ruleHiddenCommands  = "self-protection/hidden-commands"
	ruleMode            = "self-protection/mode"
	ruleLaunchd         = "self-protection/launchd"
	ruleAckEndpoints    = "self-protection/ack-endpoints"
	ruleHomeFolder      = "self-protection/home-folder"
	ruleSafetyFiles     = "self-protection/safety-files"
	ruleOpenBoxFiles    = "self-protection/openbox-files"
	ruleConfirmHelper   = "self-protection/confirm-helper"
	ruleRepoRuleFile    = "self-protection/repo-rule-file"
)

type selfProtectionRule struct{ name, help string }

// selfProtectionRules is the one place a self-protection rule is named.
var selfProtectionRules = map[string]selfProtectionRule{
	ruleSessionCommands: {"OpenBox session commands", selfAckHelp},
	ruleRulesWrite:      {"OpenBox rule changes", safetyHelp},
	ruleInstallCommands: {"OpenBox install and sign-in commands", installHelp},
	ruleHiddenCommands:  {"hidden OpenBox commands", installHelp},
	ruleMode:            {"OpenBox mode", modeHelp},
	ruleLaunchd:         {"OpenBox background jobs", selfAckHelp},
	ruleAckEndpoints:    {"OpenBox acknowledgement endpoints", selfAckHelp},
	ruleHomeFolder:      {"OpenBox home folder", selfAckHelp},
	ruleSafetyFiles:     {"OpenBox safety settings and rules", safetyHelp},
	ruleOpenBoxFiles:    {"OpenBox session, config and helper files", selfAckHelp},
	ruleConfirmHelper:   {"OpenBox confirmation helper", hookHelp},
	ruleRepoRuleFile:    {"repository rule file", safetyHelp},
}

// SelfProtectionSummary describes a recorded rule ID using only the built-in
// catalogue. Unknown IDs and private event content supply no text.
func SelfProtectionSummary(id string) string {
	if id == ruleSessionCommands {
		return "OpenBox reserves this command for the developer."
	}
	if rule, ok := selfProtectionRules[id]; ok {
		return "A built-in rule blocked this action (" + rule.name + ")."
	}
	return ""
}

// violation is rule's refusal for why. An unknown rule is a programming
// error the catalogue test catches; it still refuses, under its ID.
func violation(rule, why string) Violation {
	r := selfProtectionRules[rule]
	return Violation{Rule: rule, Name: r.name, Why: why, Help: r.help}
}

// hit reports whether v is a refusal.
func (v Violation) hit() bool { return v.Rule != "" }

// within is v found inside something else the call does (a script it
// writes or runs, a payload it decodes): the same rule, with how it was
// reached in front of what matched.
func (v Violation) within(how string) Violation {
	v.Why = how + " (" + v.Why + ")"
	return v
}

// What the text rules look for, as a noun phrase.
const (
	subjectSessionVerb = "`openbox session`, `openbox ack` or `openbox safety`"
	subjectInstallVerb = "`openbox init`, `uninstall`, `auth`, `connect`, `login` or `logout`"
	subjectRulesWrite  = "`openbox rules set` or `openbox rules compile --all`"
	subjectHomeFolder  = "the OpenBox home directory"
)

// The clauses more than one guard reports.
const (
	whySessionVerb = "the command runs " + subjectSessionVerb
	whyHookVerb    = "the command runs `openbox hook`, which only the coding agent's own hook configuration runs: run from a tool call it could pass off a forged prompt or tool event as the developer's"
	whyCloudVerb   = "the command runs `openbox cloud`, which only the developer or the cloud plugin's own hook runs"
	whyInstallVerb = "the command runs " + subjectInstallVerb
	whyRulesWrite  = "the command runs " + subjectRulesWrite
	whyModeAssign  = "the command sets OPENBOX_MODE"
	whyHomeFolder  = "the command names " + subjectHomeFolder
)

// unreadHelp is the way forward for a program that could not be read.
const unreadHelp = "If the change is outside OpenBox's own files, make it with your file-editing tool, such as Edit, or run plain python3 with a plain file path"

// ruleSubjects is what each text rule matched, for a reason that says the
// match was in program text rather than in the command.
var ruleSubjects = map[string]string{
	ruleSessionCommands: subjectSessionVerb,
	ruleInstallCommands: subjectInstallVerb,
	ruleRulesWrite:      subjectRulesWrite,
	ruleHiddenCommands:  "an encoded OpenBox command",
	ruleMode:            "OPENBOX_MODE",
	ruleLaunchd:         "an OpenBox launchd job",
	ruleAckEndpoints:    "OpenBox's acknowledgement endpoints",
	ruleHomeFolder:      subjectHomeFolder,
}

// opaque is v found in the text of a program OpenBox cannot read (an
// inline program, a script the command runs): the program may write
// anything its code computes, so the rule still refuses, and says that it
// could not tell where the program writes rather than that the command
// runs or names what matched. what names the program. The help names the ways
// to make the same change that OpenBox can check.
func (v Violation) opaque(what string) Violation {
	subject, ok := ruleSubjects[v.Rule]
	if !ok {
		return v.within(what + " would change OpenBox")
	}
	v.Why = "could not tell where " + what + " writes: OpenBox cannot read program code, and its text names " + subject
	v.Help, v.Unread = unreadHelp, true
	return v
}
