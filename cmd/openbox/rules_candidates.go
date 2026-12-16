package main

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

type enrollmentOffer struct {
	rulefile.InstructionCandidate
	Existing  string `json:"replaces,omitempty"`
	PriorText string `json:"previous_text,omitempty"`
	Example   string `json:"scope_example"`
	owner     string
}

func enrollmentOffers(root, dir, home, provider string) ([]enrollmentOffer, error) {
	cs, err := rulefile.InstructionCandidates(root, dir, provider)
	if err != nil {
		return nil, err
	}
	var managed, repoRules []rulefile.FileRule
	for _, personal := range []bool{false, true} {
		file, opts, err := ruleEditFile(root, home, personal, false)
		if err != nil {
			return nil, err
		}
		rules, err := localcore.ReadRuleFile(file, opts)
		if err != nil {
			return nil, err
		}
		if !personal {
			repoRules = rules
		}
		managed = append(managed, rules...)
	}
	offers := []enrollmentOffer{}
	for _, c := range cs {
		if slices.ContainsFunc(managed, func(r rulefile.FileRule) bool {
			return r.Instruction == c.Text && slices.ContainsFunc(r.Trigger.Paths, func(g string) bool {
				return g == "**" || g == c.Scope || strings.HasSuffix(g, "/**") && strings.HasPrefix(c.Scope, strings.TrimSuffix(g, "**"))
			})
		}) {
			continue
		}
		o := enrollmentOffer{InstructionCandidate: c, Example: strings.TrimSuffix(c.Scope, "**") + "example.txt"}
		for _, r := range repoRules {
			if r.Reference != c.Reference() || !slices.Equal(r.Trigger.Paths, []string{c.Scope}) {
				continue
			}
			// An inserted statement must not replace one that moved down.
			if slices.ContainsFunc(cs, func(other rulefile.InstructionCandidate) bool {
				return other.Source == c.Source && other.Text == r.Instruction
			}) {
				continue
			}
			if o.Existing != "" {
				return nil, fmt.Errorf("multiple managed rules reference %q; reconcile these before enrollment", c.Reference())
			}
			o.Existing, o.PriorText = r.Label, r.Instruction
			o.owner = r.Owner
			o.ID = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{c.ID, r.Label, r.Status, r.Hash, r.CheckKind, fmt.Sprint(r.Check)}, "\x00"))))
		}
		offers = append(offers, o)
	}
	return offers, nil
}

func (a *app) runRuleCandidates(args []string) int {
	const command = "openbox rules candidates"
	flags := a.newFlagSet(command)
	tool := flags.String("provider", "", "provider whose default project instruction chain to preview")
	repo := flags.String("repo", "", "working directory whose ancestors to inspect")
	confirm := flags.String("confirm", "", "enroll one previewed candidate after native developer confirmation")
	jsonOut := flags.Bool("json", false, "print machine-readable output")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	if flags.NArg() != 0 {
		return a.errorf("unexpected positional arguments")
	}
	dir, err := rulesDir(*repo)
	if err != nil {
		return a.errorf("%v", err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return a.errorf("%v", err)
	}
	root, home, err := rulesPlaces(dir)
	if err != nil {
		return a.errorf("%v", err)
	}
	offers, err := enrollmentOffers(root, dir, home, *tool)
	if err != nil {
		return a.errorf("%v", err)
	}
	if *confirm == "" {
		const basis = "Default repository instruction names for the selected provider. Native settings, trust and actual file delivery are not verified. Confirmed rules apply across providers and linked worktrees."
		if *jsonOut {
			return a.printJSON(struct {
				Basis      string            `json:"basis"`
				Candidates []enrollmentOffer `json:"candidates"`
			}{basis, offers})
		}
		fmt.Fprintln(a.stdout, basis)
		for _, c := range offers {
			fmt.Fprintf(a.stdout, "\n%s\n  Source %q   Scope %q (example %q)\n  %q\n", c.ID, c.Reference(), c.Scope, c.Example, c.Text)
			if c.Existing != "" {
				fmt.Fprintf(a.stdout, "  Replaces %q (%q)\n", c.Existing, c.PriorText)
			}
		}
		if len(offers) == 0 {
			fmt.Fprintln(a.stdout, "No new candidates.")
		}
		return exitOK
	}
	if code, stop := a.refuseInAgentSession(command + " --confirm"); stop {
		return code
	}
	choose := func(offers []enrollmentOffer) (enrollmentOffer, bool) {
		for _, c := range offers {
			if c.ID == *confirm {
				return c, true
			}
		}
		return enrollmentOffer{}, false
	}
	c, ok := choose(offers)
	if !ok {
		return a.errorf("candidate is stale, already managed, or unknown; preview again")
	}
	reason := fmt.Sprintf("Enroll %s as a shared clone rule from %s in %s. Scope %s. %s", c.ID[:12], approvalsig.Quote(c.Reference(), 45), approvalsig.Quote(root, 55), approvalsig.Quote(c.Scope, 35), approvalsig.Quote(c.Text, 65))
	if c.Existing != "" {
		reason = "Replace " + approvalsig.Quote(c.Existing, 40) + ". " + reason
	}
	_, note, err := guardedHome()
	if err != nil {
		return a.errorf("%v", err)
	}
	// Missing native identity cannot promote a repository suggestion.
	switch lmsGOOS {
	case "darwin":
		err = confirmOutOfBand(a.stderr, reason+note)
	case "windows":
		err = serviceConsentFn(reason + note)
	default:
		err = errNoOutOfBandConfirm
	}
	if err != nil {
		return a.errorf("candidate was not enrolled: %v", err)
	}
	recheck := func() error {
		now, err := sessionstate.CanonicalCheckout(dir)
		if err != nil || now != root {
			return fmt.Errorf("checkout changed; review again")
		}
		offers, err := enrollmentOffers(root, dir, home, *tool)
		if err != nil {
			return err
		}
		if _, ok := choose(offers); !ok {
			return fmt.Errorf("source or managed rule changed; preview again")
		}
		return nil
	}
	if err := recheck(); err != nil {
		return a.errorf("%v", err)
	}
	file, opts, err := ruleEditFile(root, home, false, true)
	if err != nil {
		return a.errorf("%v", err)
	}
	req := setRequest{ID: c.Existing, Text: c.Text, Scope: &ruleScope{Paths: []string{c.Scope}}, Owner: c.owner, Reference: c.Reference(), beforeWrite: recheck}
	view, err := a.setRule(root, home, file, opts, req, false, nil)
	if err != nil {
		return a.errorf("%v", err)
	}
	if *jsonOut {
		return a.printJSON(view)
	}
	fmt.Fprintf(a.stdout, "Enrolled %s from %q. %s\n", view.ID, c.Reference(), view.Note)
	return exitOK
}
