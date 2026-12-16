package decide

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// ProjectionVersion names the canonical policy projection. A change to what
// the projection holds or how it encodes is a new version, never an edit:
// the version string is part of every hashed document.
const ProjectionVersion = "openbox-constraint-policy/v1"

// Member is one effective authored rule of a snapshot as the policy hash
// sees it: the scoped identity, its content and status revisions, and the
// enforcement semantics. Provenance (which group or repo brought it in) is
// representation, not policy, and lives in the full pack ETag instead.
type Member struct {
	RuleUID           string         `json:"rule_uid"`
	RuleRevisionUID   string         `json:"rule_revision_uid"`
	StatusRevisionUID string         `json:"status_revision_uid"`
	Status            string         `json:"status"`
	ScopeType         string         `json:"scope_type"`
	ScopeRef          string         `json:"scope_ref"`
	Label             string         `json:"label"`
	Instruction       string         `json:"instruction"`
	Trigger           map[string]any `json:"trigger"`
	Check             map[string]any `json:"check"`
	OnViolation       string         `json:"on_violation"`
	OnTimeout         string         `json:"on_timeout"`
	ReasonPolicy      string         `json:"reason_policy"`
	Owner             string         `json:"owner"`
	Reference         string         `json:"reference"`
}

// Settings are the snapshot-wide values that change enforcement.
type Settings struct {
	JudgedInterruptionCap int `json:"judged_interruption_cap"`
}

// Projection is the canonical document the policy hash is taken over:
// members sorted by rule_uid, every value normalised to the canonical types.
func Projection(members []Member, settings Settings) (map[string]any, error) {
	sorted := append([]Member(nil), members...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].RuleUID < sorted[j].RuleUID })
	out := make([]any, 0, len(sorted))
	for i, m := range sorted {
		if i > 0 && sorted[i-1].RuleUID == m.RuleUID {
			return nil, fmt.Errorf("constraintdecision: rule %s appears twice in one snapshot", m.RuleUID)
		}
		trigger, err := Normalize(orEmpty(m.Trigger))
		if err != nil {
			return nil, fmt.Errorf("rule %s trigger: %w", m.RuleUID, err)
		}
		check, err := Normalize(orEmpty(m.Check))
		if err != nil {
			return nil, fmt.Errorf("rule %s check: %w", m.RuleUID, err)
		}
		out = append(out, map[string]any{
			"rule_uid": m.RuleUID, "rule_revision_uid": m.RuleRevisionUID, "status_revision_uid": m.StatusRevisionUID,
			"status": m.Status, "scope_type": m.ScopeType, "scope_ref": m.ScopeRef, "label": m.Label,
			"instruction": m.Instruction, "trigger": trigger, "check": check,
			"on_violation": m.OnViolation, "on_timeout": m.OnTimeout, "reason_policy": m.ReasonPolicy,
			"owner": m.Owner, "reference": m.Reference,
		})
	}
	return map[string]any{
		"version":  ProjectionVersion,
		"members":  out,
		"settings": map[string]any{"judged_interruption_cap": settings.JudgedInterruptionCap},
	}, nil
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// PolicyHash is the lowercase hex SHA-256 of the canonical projection.
func PolicyHash(members []Member, settings Settings) (string, error) {
	p, err := Projection(members, settings)
	if err != nil {
		return "", err
	}
	b, err := Canonical(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Normalize converts a decoded JSON value (as encoding/json or pgx produce
// it) to the canonical value types: float64 and json.Number become int64
// when integral and are refused otherwise, nested maps and arrays recurse.
// A fractional number has no portable canonical form, so it never hashes.
func Normalize(v any) (any, error) {
	switch t := v.(type) {
	case nil, bool, string, int, int64:
		return t, nil
	case float64:
		if t != float64(int64(t)) {
			return nil, errors.New("constraintdecision: fractional numbers have no canonical form")
		}
		return int64(t), nil
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return nil, fmt.Errorf("constraintdecision: number %s is not an integer", t)
		}
		return n, nil
	case []string:
		return t, nil
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			n, err := Normalize(e)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			n, err := Normalize(e)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	}
	return nil, fmt.Errorf("constraintdecision: %T has no canonical form", v)
}

// DecodeJSONObject decodes a JSON object with integers preserved, for
// projection values read from JSONB columns.
func DecodeJSONObject(raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("constraintdecision: expected a JSON object")
	}
	n, err := Normalize(m)
	if err != nil {
		return nil, err
	}
	return n.(map[string]any), nil
}
