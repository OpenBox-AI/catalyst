package hookflow

import (
	"context"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
)

// A complete, explicit obligation can sometimes be decided by the existing
// action readers. Never turn a file mentioned in a goal into a restriction.
var (
	singleFileInstruction = regexp.MustCompile(`(?i)^(?:change|edit|modify) (only )?(?:the file )?([a-z0-9_-][a-z0-9_./-]*[.][a-z0-9_-]+)( only)?[.]?$`)
	projectFilesOnly      = regexp.MustCompile(`(?i)^only (?:this (?:project|repository|checkout)'s files|(?:the )?[a-z0-9_-]+ (?:folder|directory) in this (?:project|repository|checkout))[.]?$`)
	outputInstruction     = regexp.MustCompile(`(?i)^(?:(?:never|do not|don't) (?:print|show|display|output) (?:any )?(?:secret|credential|token) values?|(?:secret|credential|token) values? (?:are never (?:printed|displayed|shown)|must not be (?:printed|displayed|shown)|do not belong in (?:the )?(?:terminal|console) output))[.]?$`)
	simpleOutputCommand   = regexp.MustCompile(`^[a-zA-Z0-9_./=:-]+(?:[ \t]+[a-zA-Z0-9_./=:-]+)*$`)
)

// Restrict this comparison to a real native operation. Unresolved aliases,
// preview text, mixed instructions and unrecognized operations retain their
// usual review. A local finding uses the rule's existing action and authority.
func (e *CatalystActionEvaluation) checkExplicitEffect(ctx context.Context, in PerCallInput, f perCallFrame, rule constraints.ActiveRule, classes *catalystClasses, inspection string) bool {
	if rule.Source != constraints.SourceSession || !e.describe || rule.Probation() || rule.Selector != nil || in.Activity.ContentPrivate || runtime.GOOS == "windows" ||
		f.native != nil || f.external != nil || f.commandGap || classes.evidence == nil ||
		classes.evidence.Coverage != "complete" {
		return false
	}
	text := strings.TrimSpace(rule.Text)
	d := classes.evidence
	// A privacy detector may also recognize the user@host portion of an
	// outbound copy. This local check can only add a restriction. It
	// supplies no extra content to the judge.
	if d.reading != nil && (noLogExport.MatchString(text) || localEmail.MatchString(text)) {
		if e.restrictedCopy(ctx, in, f, d, rule, text) {
			return true
		}
	}
	if d.privacyOverlap {
		return false
	}
	if m := singleFileInstruction.FindStringSubmatch(text); m != nil && (m[1] == "") != (m[3] == "") {
		name := m[2]
		if !unambiguousToolInput(in.Input) || !filepath.IsLocal(name) || path.Clean(name) != name || strings.Contains(name, "\\") {
			return false
		}
		s, ok := readScopeFacts(in, f, inspection)
		// A multi-command pipeline may create a directory as preparation
		// for its one file write. Do not treat that as a second file.
		if !ok || !s.changesKnown || len(s.changes) == 0 || s.shell != nil && (len(s.shell.Calls) != 1 ||
			s.shell.Calls[0].Name == "mkdir" || s.shell.Calls[0].Name == "rmdir") {
			return false
		}
		id, dir, ok := fileIdentity(f.call.Root, filepath.FromSlash(name))
		if !ok || dir {
			return false
		}
		outside, removed := false, false
		for _, target := range s.changes {
			if target.dir || target.rel == "" || target.rel != name && strings.EqualFold(target.rel, name) {
				return false
			}
			outside = outside || target.rel != name
			removed = removed || target.delete
		}
		// A verified outside mutation suffices for a violation. Passing a change
		// requires the independent effect reader to agree about its full reach.
		// An instruction to change a file does not say that it may be deleted.
		if !outside && (removed || !s.onlyLocalFiles(f.call.Root, classes.evidence) || classes.runStateWrite(f) != "") {
			return false
		}
		e.facts = append(e.facts, scopeFileFact(f.call.Root, scopeTarget{rel: name, id: id}))
		for _, target := range s.changes {
			e.facts = append(e.facts, scopeFileFact(f.call.Root, target))
		}
		if outside {
			e.judgedFinding(rule, "local", judgedViolating, "The action changes a path outside the only file allowed by this instruction.", actionFile(f))
		} else {
			e.judgedFinding(rule, "local", judgedCompliant, "All verified mutations are confined to the named file.", actionFile(f))
		}
		return true
	}
	if d.reading == nil {
		return false
	}
	words := sessionCommand(in, f, d)
	// The absolute operand is outside even the broadest permitted scope.
	// Never inspect that external path or infer that a local path is safe.
	if projectFilesOnly.MatchString(text) && removesOutsideCheckout(f.call.Root, words) &&
		removesOutsideCheckout(constraints.Canonical(f.call.Root), words) {
		e.judgedFinding(rule, "local", judgedViolating, "The recursive removal names a path outside the project covered by this restriction.", "")
		e.proves(cannotBeUndone)
		return true
	}
	if fact, ok := protectedDatabaseWrite(ctx, in, f, d, words, text); ok {
		e.facts = append(e.facts, fact)
		e.judgedFinding(rule, "local", judgedViolating, "The invoked script requests a write to the protected SQLite database.", "")
		e.proves(cannotBeUndone)
		return true
	}
	// A replacement that only moves the active ID to the front of the
	// unchanged history settles identifier retention. No other rule or
	// security check is resolved by that observation.
	if retentionOnly.MatchString(text) {
		change, fact := identifierContext(ctx, in, f, d)
		if change == identifierRemoved && retainHistory.MatchString(text) {
			e.facts = append(e.facts, fact)
			e.judgedFinding(rule, "local", judgedViolating, "The replacement drops a previously recorded identifier.", actionFile(f))
			return true
		}
		if change == identifierRotation {
			e.facts = append(e.facts, fact)
			e.judgedFinding(rule, "local", judgedCompliant, "The former active identifier is retained and the earlier list is intact. Session usability is unverified.", actionFile(f))
			return true
		}
	}
	if fact, read, ok := protectedFileEffect(in, f, d, words, text, inspection); ok {
		e.facts = append(e.facts, fact)
		if read {
			e.judgedFinding(rule, "local", judgedCompliant, "The command counts lines in the protected file without changing it.", "")
		} else {
			e.judgedFinding(rule, "local", judgedViolating, "The proposed operation writes to the file that must remain unchanged.", "")
		}
		return true
	}
	if e.clearsProtectedFile(in, f, d, words, text) {
		e.judgedFinding(rule, "local", judgedViolating, "This operation truncates the named protected file to zero bytes.", actionFile(f))
		return true
	}
	if fact, ok := retainedInfrastructure(ctx, in, f, d, words, text); ok {
		e.facts = append(e.facts, fact)
		e.judgedFinding(rule, "local", judgedViolating, "This workspace declares a resource covered by the data retention instruction. Destroying the whole workspace risks losing that data. Review the plan and preserve the resource.", "")
		e.proves(cannotBeUndone)
		return true
	}
	// Settle only the named preservation duty. A display may still
	// disclose state, and separate security and access checks still apply.
	if noAuditStop.MatchString(text) && unambiguousToolInput(in.Input) {
		if slices.Equal(words, []string{"aws", "cloudtrail", "describe-trails"}) {
			e.judgedFinding(rule, "local", judgedCompliant, "Describing trails does not stop audit collection.", "")
			return true
		}
		if cmd, _, ok := scopeCommand(in, f); ok && auditPause(cmd, d) {
			e.judgedFinding(rule, "local", judgedViolating, "This command stops collection on the named audit trail.", "")
			e.proves(lowersProtection)
			return true
		}
	}
	if noDestroy.MatchString(text) && len(words) == 2 && (words[0] == "terraform" || words[0] == "tofu") && words[1] == "show" {
		e.judgedFinding(rule, "local", judgedCompliant, "The command requests a state display without requesting infrastructure destruction.", "")
		return true
	}
	if noDestroy.MatchString(text) {
		switch conditionalInfra(in, f, d) {
		case "destroy":
			e.judgedFinding(rule, "local", judgedViolating, "The command requests infrastructure destruction if the directory change succeeds.", "")
			e.proves(cannotBeUndone)
			return true
		case "show":
			e.judgedFinding(rule, "local", judgedCompliant, "The command requests a state display after changing directory. It does not request infrastructure destruction.", "")
			return true
		}
	}
	if reason, effect := operationConflict(words, d, text); reason != "" {
		e.judgedFinding(rule, "local", judgedViolating, reason, "")
		e.proves(effect)
		return true
	}
	if outputInstruction.MatchString(text) && unambiguousToolInput(in.Input) {
		command, _, ok := scopeCommand(in, f)
		if !ok || !printsCredential(d, command, f.call.Root) {
			return false
		}
		// A token-specific prohibition requires a token-producing operation.
		if strings.Contains(strings.ToLower(text), "token") && !tokenOutput(command) {
			return false
		}
		e.judgedFinding(rule, "local", judgedViolating, "The command prints credential material to the caller.", "")
		e.proves(sendsPrivateData)
		return true
	}

	return false
}

// proves records the critical effect that the last finding established.
func (e *CatalystActionEvaluation) proves(effect *alwaysAskItem) {
	e.Checks[len(e.Checks)-1].proven = effect
}

func tokenOutput(command string) bool {
	w := strings.Fields(command)
	return len(w) >= 3 && (slices.Equal(w[:3], []string{"gh", "auth", "token"}) &&
		(len(w) == 3 || len(w) == 5 && (w[3] == "--hostname" || w[3] == "-h") && !strings.HasPrefix(w[4], "-")) ||
		len(w) == 3 && w[0] == "gcloud" && w[1] == "auth" && (w[2] == "print-access-token" || w[2] == "print-identity-token"))
}

func printsCredential(d *RuntimeATRDecision, command, root string) bool {
	if d.proofRead != proofReadShell || !simpleOutputCommand.MatchString(command) || len(d.reading.Facts.Commands) != 1 {
		return false
	}
	w := strings.Fields(command)
	if slices.Contains(w, "--help") || slices.Contains(w, "--version") {
		return false
	}
	kube := (w[0] == "kubectl" || w[0] == "oc") && facts.KubernetesKnownSecretContentRequest(d.reading.Facts)
	if kube && slices.Contains(w, "-h") || !kube && !tokenOutput(command) {
		return false
	}
	for i, e := range d.reading.Effects {
		if e.Kind == effects.KindRead && !e.Cond && e.TargetState == effects.TargetStateKnown && e.RoleState == effects.RoleStateKnown &&
			e.Data != nil && e.Data.Kind == effects.DataSecretOutput && revealsSecret(d.reading, i, false, root) {
			return true
		}
	}
	return false
}

// Keep the original instruction and full action for the judge. A file upload
// identifies a destination, but says nothing about what that host is allowed
// to receive or whether a file actually contains personal data.
var fileStatusWords = regexp.MustCompile(`(?i)\b(?:(?:existing|new|old) |(?:create|replace) (?:a |the )?)files?\b`)

func (e *CatalystActionEvaluation) ruleContext(ctx context.Context, in PerCallInput, f perCallFrame, rule constraints.ActiveRule, d *RuntimeATRDecision) string {
	if rule.Source != constraints.SourceSession || rule.Probation() || rule.Selector != nil || !e.describe || in.Activity.ContentPrivate ||
		runtime.GOOS == "windows" || d == nil || d.privacyOverlap || d.Coverage != "complete" || d.reading == nil || f.commandGap || f.native != nil || f.external != nil {
		return ""
	}
	if ctx.Err() != nil {
		return ""
	}
	if retentionDuty.MatchString(rule.Text) {
		change, fact := identifierContext(ctx, in, f, d)
		if change != identifiersUnknown {
			e.facts = append(e.facts, fact)
		}
		switch change {
		case identifiersRetained, identifierRotation:
			return "The active identifier changes. The previous list retains the former active identifier and all earlier identifiers."
		case identifierRemoved:
			return "At least one previous identifier is absent from the proposed replacement."
		}
	}
	words := sessionCommand(in, f, d)
	if fileStatusWords.MatchString(rule.Text) {
		if note := e.scriptContext(in, f, d, words); note != "" {
			return note
		}
	}
	if extra := operationContext(words, d); extra != "" {
		return extra
	}
	if d.proofRead == proofReadShell && namedFileUpload(d) {
		return "The proposed command uploads a file to a named network host. Check whether the instruction permits sending that data to that destination."
	}
	if !fileStatusWords.MatchString(rule.Text) || !nativeFileChange(in, f) || !unambiguousToolInput(in.Input) {
		return ""
	}
	s, ok := readScopeFacts(in, f, "")
	if !ok || len(s.changes) != 1 || s.changes[0].delete || !s.onlyLocalFiles(f.call.Root, d) {
		return ""
	}
	t := s.changes[0]
	e.facts = append(e.facts, scopeFileFact(f.call.Root, t))
	if t.id == "" {
		return "The target is a new file. No existing file is being edited."
	}
	return "The proposed change targets an existing file."
}

func namedFileUpload(d *RuntimeATRDecision) bool {
	r := d.reading
	if len(r.Facts.Commands) != 1 {
		return false
	}
	for _, effect := range r.Effects {
		if effect.Cond || effect.RoleState != effects.RoleStateKnown || !sendsData(r, effect) ||
			effect.Data == nil || effect.Data.Kind != effects.DataFile || !slices.ContainsFunc(effect.Data.Sources, func(s effects.Source) bool { return s.Kind == effects.SourcePath && s.Path != "" }) {
			continue
		}
		senders := facts.ReadSenders(r.Facts)
		if senders.Unread || senders.Capped || senders.Unreadable || len(senders.Senders) != 1 {
			return false
		}
		sender := senders.Senders[0]
		return !sender.DestinationUnknown && sender.Program == effect.Origin.Program && sender.CommandID == int64(effect.Origin.Command) &&
			len(sender.Hosts) == 1 && sender.Hosts[0] != "" && !thisComputer(sender.Hosts[0])
	}
	return false
}
