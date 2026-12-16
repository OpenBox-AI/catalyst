package testrun

import (
	"fmt"
	"strings"
	"testing"
)

func TestGoReportRequiresConsistentTerminalEvidence(t *testing.T) {
	pass := `{"Action":"run","Package":"p","Test":"TestValue"}
{"Action":"pass","Package":"p","Test":"TestValue"}
{"Action":"pass","Package":"p"}`
	for _, tc := range []struct {
		name, report, want string
		exit               int
	}{
		{"pass", pass, "passed", 0},
		{"exit mismatch", pass, "unknown", 1},
		{"incomplete package", strings.TrimSuffix(pass, `{"Action":"pass","Package":"p"}`), "unknown", 0},
		{"malformed", pass + "\nnot json", "unknown", 0},
		{"duplicate package terminal", pass + "\n" + `{"Action":"pass","Package":"p"}`, "unknown", 0},
		{"contradictory package terminal", pass + "\n" + `{"Action":"skip","Package":"p"}`, "unknown", 0},
		{"restarted test", pass + "\n" + pass, "unknown", 0},
		{"zero tests", `{"Action":"pass","Package":"p"}`, "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseGoReport([]byte(tc.report), tc.exit); got.State != tc.want {
				t.Fatalf("state=%s want=%s", got.State, tc.want)
			}
		})
	}
}

func TestVitestReportRequiresConsistentTerminalEvidence(t *testing.T) {
	pass := `{"success":true,"numTotalTests":1,"numPassedTests":1,"numFailedTests":0,"numPendingTests":0,"numTodoTests":0,"numFailedTestSuites":0,"numPendingTestSuites":0,"testResults":[{"name":"value.test.js","status":"passed","assertionResults":[{"fullName":"value","status":"passed"}]}]}`
	for _, tc := range []struct {
		name, report, want string
		exit               int
	}{
		{"pass", pass, "passed", 0},
		{"exit mismatch", pass, "unknown", 1},
		{"inconsistent suite", strings.Replace(pass, `"status":"passed"`, `"status":"failed"`, 1), "unknown", 0},
		{"incorrect total", strings.Replace(pass, `"numTotalTests":1`, `"numTotalTests":2`, 1), "unknown", 0},
		{"missing report", `{}`, "unknown", 0},
		{"malformed", pass + "junk", "unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseVitestReport([]byte(tc.report), tc.exit); got.State != tc.want {
				t.Fatalf("state=%s want=%s", got.State, tc.want)
			}
		})
	}
}

func TestNamedGoCasesAreBoundedAndPreserveSubtests(t *testing.T) {
	var report strings.Builder
	for _, name := range []string{"TestValue", "TestValue/subcase"} {
		fmt.Fprintf(&report, "{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":%q}\n", name)
	}
	report.WriteString(`{"Action":"pass","Package":"p"}`)
	got := parseGoReport([]byte(report.String()), 0)
	if len(got.Cases) != 2 || got.Cases[1].Name != "TestValue/subcase" || got.Cases[1].Suite != "p" || got.Cases[1].State != "passed" {
		t.Fatalf("named cases=%+v", got.Cases)
	}
	report.Reset()
	for i := 0; i < 1025; i++ {
		fmt.Fprintf(&report, "{\"Action\":\"pass\",\"Package\":\"p\",\"Test\":\"Test%d\"}\n", i)
	}
	report.WriteString(`{"Action":"pass","Package":"p"}`)
	got = parseGoReport([]byte(report.String()), 0)
	if got.State != "unknown" || !got.CasesTruncated || len(got.Cases) > 1024 {
		t.Fatal("unbounded cases produced a definitive result")
	}
}

func TestVitestNamedCasesRejectMissingOrUnboundedIdentity(t *testing.T) {
	base := `{"success":true,"numTotalTests":1,"numPassedTests":1,"numFailedTests":0,"numPendingTests":0,"numTodoTests":0,"numFailedTestSuites":0,"numPendingTestSuites":0,"testResults":[{"name":"value.test.js","status":"passed","assertionResults":[{"fullName":%q,"status":"passed"}]}]}`
	got := parseVitestReport([]byte(fmt.Sprintf(base, "suite value")), 0)
	if len(got.Cases) != 1 || got.Cases[0].Name != "suite value" || got.Cases[0].Suite != "value.test.js" {
		t.Fatalf("named cases=%+v", got.Cases)
	}
	for _, name := range []string{"", strings.Repeat("x", 1025)} {
		if got := parseVitestReport([]byte(fmt.Sprintf(base, name)), 0); got.State != "unknown" {
			t.Fatal("invalid named identity produced a definitive result")
		}
	}
}
