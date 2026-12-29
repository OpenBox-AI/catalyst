package assemble

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
)

// Only rule indices in the compiled table can affect its structural selectors.
// A raw rule string, executable, argument or path is never a replay input.
func selector(rule string) uint16 {
	var index uint16
	for _, row := range proof.Builtin().Rows {
		for _, r := range row.Rules {
			index++
			if strings.EqualFold(r, rule) {
				return index
			}
		}
	}
	return 0
}
func selectorName(index uint16) (string, bool) {
	if index == 0 {
		return "", true
	}
	for _, row := range proof.Builtin().Rows {
		for _, r := range row.Rules {
			index--
			if index == 0 {
				return r, true
			}
		}
	}
	return "", false
}

func projectFinding(f decision.Finding) (decision.Finding, error) {
	w := f.Observation
	if w == nil {
		return f, errors.New("missing proof observation")
	}
	rule, ok := selectorName(w.Selector)
	if !ok {
		return f, errors.New("unknown proof selector")
	}
	p := proof.Proof{Kind: proof.ProofKind(w.Kind), Target: proof.TargetClass(w.Target), Certainty: proof.Certainty(w.Certainty), Set: w.Set, LinkTo: w.LinkTo, Flow: proof.ReadFlow(w.Flow), Reach: f.Reach}
	class := proof.Builtin().MatchClass(proof.Finding{RuleID: rule, Severity: proof.ParseSeverity(f.Severity), Proof: p}, proof.SurfaceTool)
	switch {
	case p.Recorded():
		class = proof.RowRecord
	case p.IsUncertainEffect():
		class = proof.RowUncertainEffect
	}
	f.Class = classFor(class, w.Confirmable)
	f.Certainty = p.Certainty.String()
	return f, nil
}

// seal binds the abstract observations, including the filesystem commitment,
// to the classified finding. This is a consistency check, not authentication.
func seal(f decision.Finding) string {
	f.Evidence = nil
	b, _ := json.Marshal(f)
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

// Assign gives a finding to another check and renews its digest.
func Assign(f decision.Finding, check string) decision.Finding {
	f.Check, f.Evidence = check, slices.Clone(f.Evidence)
	f.Evidence[0] = seal(f)
	return f
}

// AuditScopeQuestion supplements a detected audit operation when the caller
// has independent evidence that its scope needs review. Keep the original
// finding in the decision. An answer about scope cannot clear that finding.
func AuditScopeQuestion(f decision.Finding) (decision.Finding, bool) {
	if f.Source != "proof" || f.Observation == nil || len(f.Evidence) != 2 ||
		(f.Class != "severity" && f.Class != "advisory") ||
		(f.RuleID != "proof.cmd/tamper-cloud_audit_control_destruction" &&
			f.RuleID != "proof.effect/tamper-cloud-audit-control-destruction") {
		return decision.Finding{}, false
	}
	w := *f.Observation
	p := proof.Proof{Kind: proof.KindExec}.UncertainEffect()
	w.Certainty, f.Reach = uint8(p.Certainty), p.Reach
	f.Observation = &w
	q, err := projectFinding(f)
	if err != nil {
		return decision.Finding{}, false
	}
	q.Evidence = []string{seal(q), w.Filesystem}
	return q, true
}

// Replay reconstructs structural selectors from the observation made during
// the live scan. It never opens the original files or stores their names.
func Replay(in decision.Input) (decision.Verdict, error) {
	for _, f := range in.Findings {
		if f.Source != "proof" {
			continue
		}
		got, err := projectFinding(f)
		if err != nil || got.Class != f.Class || got.Certainty != f.Certainty || len(f.Evidence) != 2 || seal(got) != f.Evidence[0] || f.Observation.Filesystem != f.Evidence[1] {
			return decision.Verdict{}, errors.New("proof observations do not reproduce the decision input")
		}
	}
	return decision.Evaluate(in), nil
}
