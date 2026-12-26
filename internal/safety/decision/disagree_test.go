package decision

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditDisagreementAndCoverage(t *testing.T) {
	in := Input{Lane: "catalyst", Findings: []Finding{{Source: "atr", Check: "threat_in_tool_call", RuleID: "ATR-2026-00403", Class: "blocking", Certainty: "known"}}}
	v := Evaluate(in)
	a, ok := AuditFor(in, v, rand.Text(), "")
	if !ok || !v.Action.Stops() {
		t.Fatalf("unexpected target %+v", v)
	}
	a.Jev = "safe"
	dir := t.TempDir()
	if err := WriteAudit(dir, a); err != nil {
		t.Fatal(err)
	}
	if Evaluate(in) != v {
		t.Fatal("disagreement changed verdict")
	}
	records, err := ReadAudits(dir)
	if err != nil || len(records) != 1 || records[0] != a {
		t.Fatalf("journal %+v %v", records, err)
	}
	b := a
	b.DecisionID, b.Jev = rand.Text(), "risk"
	c := a
	c.DecisionID, c.Jev, c.Miss = rand.Text(), "", "inconclusive"
	out := SummarizeAudits([]Audit{a, b, a, c})
	if out.TotalItems != 1 || len(out.Rows) != 1 || out.MissReasons["inconclusive"] != 1 || *out.Rows[0].AgreementRate != 0.5 {
		t.Fatalf("wrong denominator %+v", out)
	}
	if row := SummarizeAudits([]Audit{c}).Rows[0]; row.AgreementRate != nil {
		t.Fatal("no scores reported as zero agreement")
	}
	if _, err := os.Stat(filepath.Join(dir, "findings")); !os.IsNotExist(err) {
		t.Fatal("audit created a delivery path")
	}
}

func TestAuditBoundsAndUncertainInputs(t *testing.T) {
	for _, source := range []string{"checker", "advisory", "privacy", "evaluation_failed"} {
		in := Input{Findings: []Finding{{Source: source, Check: "test"}}}
		if _, ok := AuditFor(in, Evaluate(in), rand.Text(), ""); ok {
			t.Fatalf("accepted %s", source)
		}
	}
	a := Audit{At: time.Now().UTC(), DecisionID: rand.Text(), Action: Allow, RowID: "clean", Jev: "risk"}
	raw, _ := json.Marshal(a)
	if _, ok := ParseAudit(append(raw[:len(raw)-1], []byte(`,"content":"private"}`)...)); ok {
		t.Fatal("free text reached review")
	}
	var records []Audit
	for i := range MaxAuditItems + 3 {
		a.DecisionID = rand.Text()
		a.At = a.At.Add(time.Duration(i) * time.Second)
		records = append(records, a)
	}
	out := SummarizeAudits(records)
	if len(out.Items) != MaxAuditItems || out.TotalItems != len(records) || out.Rows[0].Disagreed != len(records) || out.Items[0] != a {
		t.Fatalf("page bounds %+v", out.Rows)
	}
	a.RowID = strings.Repeat("x", 129)
	if err := WriteAudit(t.TempDir(), a); err == nil {
		t.Fatal("oversize row accepted")
	}
}

func TestAuditSkipsResolvedAndUncertainFindings(t *testing.T) {
	v := Verdict{Action: Deny, RowID: "interrupted", Index: 0}
	for _, in := range []Input{
		{Jev: JevDeny, Findings: []Finding{{Source: "atr"}}},
		{Findings: []Finding{{Source: "proof", Class: "syntax"}}},
		{Findings: []Finding{{Source: "proof", Class: "uncertain-effect"}}},
		{Findings: []Finding{{Source: "proof", Certainty: "maybe"}}},
		{Findings: []Finding{{Source: "proof", Check: "rule"}}, Modes: map[string]Mode{"rule": {Mode: "off"}}},
	} {
		if _, ok := AuditFor(in, v, rand.Text(), ""); ok {
			t.Fatalf("accepted unresolved or disabled check %+v", in)
		}
	}
}

func TestAuditRecordOnlyDisagreesWithRisk(t *testing.T) {
	in := Input{Lane: "browser", Findings: []Finding{{Source: "browser", Check: "threat_in_prompt", RuleID: "ATR-2026-00403", Certainty: "known"}}}
	v := Evaluate(in)
	a, ok := AuditFor(in, v, rand.Text(), "")
	if !ok || a.Action != RecordOnly {
		t.Fatalf("record target %+v", a)
	}
	a.Jev = "risk"
	dir := t.TempDir()
	if err := WriteAudit(dir, a); err != nil {
		t.Fatal(err)
	}
	b := a
	b.DecisionID, b.Jev = rand.Text(), "safe"
	if err := WriteAudit(dir, b); err != nil {
		t.Fatal(err)
	}
	out, err := ReadAuditSummary(dir)
	if err != nil || out.TotalItems != 1 || out.Items[0] != a || len(out.Rows) != 1 || out.Rows[0].Agreed != 1 || out.Rows[0].Disagreed != 1 {
		t.Fatalf("record summary %+v %v", out, err)
	}
}
