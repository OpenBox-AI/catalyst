package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
)

// verifyLegacyRow is one migrated org or group rule as exported from the
// backend: its old typed check and the check the migration stored.
type verifyLegacyRow struct {
	RuleUID         string         `json:"rule_uid"`
	RuleRevisionUID string         `json:"rule_revision_uid"`
	LegacyCheck     map[string]any `json:"legacy_check_spec"`
	Check           map[string]any `json:"check_spec"`
}

// runRulesVerifyLegacy proves a migration export: every migrated rule's
// stored CEL check is exactly FromLegacy of its old typed check (a typed
// judged check must be kept as it was). It exits non-zero on any mismatch.
func (a *app) runRulesVerifyLegacy(args []string) int {
	fs := a.newFlagSet("openbox rules verify-legacy")
	input := fs.String("input", "", "JSON array of {rule_uid, rule_revision_uid, legacy_check_spec, check_spec}")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *input == "" || fs.NArg() != 0 {
		return a.errorf("usage: openbox rules verify-legacy --input <file>")
	}
	raw, err := os.ReadFile(*input)
	if err != nil {
		return a.errorf("read %s: %v", *input, err)
	}
	var rows []verifyLegacyRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return a.errorf("%s is not a JSON array of migrated rules: %v", *input, err)
	}
	bad := 0
	for _, r := range rows {
		want, err := celcheck.FromLegacy(r.LegacyCheck)
		switch {
		case err != nil && r.LegacyCheck["kind"] == "judged":
			if fmt.Sprint(r.Check) != fmt.Sprint(r.LegacyCheck) {
				fmt.Fprintf(a.stdout, "MISMATCH %s: a typed judged check must be kept as it was\n", r.RuleUID)
				bad++
			}
		case err != nil:
			fmt.Fprintf(a.stdout, "MISMATCH %s: %v\n", r.RuleUID, err)
			bad++
		case r.Check["engine"] != celcheck.EngineCEL || r.Check["expr"] != want:
			fmt.Fprintf(a.stdout, "MISMATCH %s: stored %v, FromLegacy gives %q\n", r.RuleUID, r.Check["expr"], want)
			bad++
		default:
			if _, err := celcheck.Compile(want); err != nil {
				fmt.Fprintf(a.stdout, "MISMATCH %s: %v\n", r.RuleUID, err)
				bad++
			}
		}
	}
	fmt.Fprintf(a.stdout, "%d rule(s) checked, %d mismatch(es)\n", len(rows), bad)
	if bad > 0 {
		return exitError
	}
	return exitOK
}
