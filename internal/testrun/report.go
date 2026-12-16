package testrun

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

func parseGoReport(raw []byte, exit int) Tests {
	out := Tests{State: "unknown"}
	tests := map[string]string{}
	packages := map[string]string{}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 4096), MaxInputFileBytes)
	for scan.Scan() {
		var event struct{ Action, Package, Test string }
		if json.Unmarshal(scan.Bytes(), &event) != nil {
			return out
		}
		if event.Package == "" {
			continue
		}
		if !validCaseIdentity(event.Package) || event.Test != "" && !validCaseIdentity(event.Test) {
			return out
		}
		if _, ok := packages[event.Package]; !ok {
			packages[event.Package] = ""
		}
		if event.Action == "pass" || event.Action == "fail" || event.Action == "skip" {
			if event.Test == "" {
				if packages[event.Package] != "" {
					return Tests{State: "unknown"}
				}
				packages[event.Package] = event.Action
				continue
			}
			key := event.Package + "\x00" + event.Test
			if tests[key] != "" && tests[key] != "run" {
				return Tests{State: "unknown"}
			}
			tests[key] = event.Action
			if len(tests) > MaxCases {
				return Tests{State: "unknown", CasesTruncated: true}
			}
		} else if event.Action == "run" && event.Test != "" {
			if tests[event.Package+"\x00"+event.Test] != "" {
				return Tests{State: "unknown"}
			}
			tests[event.Package+"\x00"+event.Test] = "run"
		}
	}
	if scan.Err() != nil {
		return out
	}
	failedPackages := 0
	for _, state := range packages {
		if state == "" {
			return out
		}
		if state == "fail" {
			failedPackages++
		}
	}
	for key, state := range tests {
		parts := strings.SplitN(key, "\x00", 2)
		item := TestCase{Suite: parts[0], Name: parts[1]}
		switch state {
		case "pass":
			out.Passed++
			item.State = "passed"
		case "fail":
			out.Failed++
			item.State = "failed"
		case "skip":
			out.Skipped++
			item.State = "skipped"
		default:
			return Tests{State: "unknown"}
		}
		out.Cases = append(out.Cases, item)
	}
	sortCases(out.Cases)
	out.Total = out.Passed + out.Failed + out.Skipped
	if out.Total == 0 || len(packages) == 0 {
		return out
	}
	if exit == 0 && failedPackages == 0 && out.Failed == 0 && out.Passed > 0 {
		out.State = "passed"
	}
	if exit != 0 && failedPackages > 0 && out.Failed > 0 {
		out.State = "failed"
	}
	return out
}

func parseVitestReport(raw []byte, exit int, roots ...string) Tests {
	out := Tests{State: "unknown"}
	var doc struct {
		Success       *bool `json:"success"`
		Total         *int  `json:"numTotalTests"`
		Passed        *int  `json:"numPassedTests"`
		Failed        *int  `json:"numFailedTests"`
		Pending       *int  `json:"numPendingTests"`
		Todo          *int  `json:"numTodoTests"`
		FailedSuites  *int  `json:"numFailedTestSuites"`
		PendingSuites *int  `json:"numPendingTestSuites"`
		Results       []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Assertions []struct {
				FullName string `json:"fullName"`
				Status   string `json:"status"`
			} `json:"assertionResults"`
		} `json:"testResults"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Success == nil || doc.Total == nil || doc.Passed == nil || doc.Failed == nil || doc.Pending == nil || doc.Todo == nil || doc.FailedSuites == nil || doc.PendingSuites == nil {
		return out
	}
	if *doc.Total <= 0 || *doc.Passed < 0 || *doc.Failed < 0 || *doc.Pending < 0 || *doc.Todo < 0 || *doc.FailedSuites < 0 || *doc.PendingSuites != 0 {
		return out
	}
	failedFiles := 0
	seen := map[string]bool{}
	for _, file := range doc.Results {
		suite := file.Name
		if len(roots) > 0 && filepath.IsAbs(suite) {
			var err error
			suite, err = filepath.Rel(roots[0], suite)
			if err != nil {
				return out
			}
		}
		if !filepath.IsLocal(suite) || !validCaseIdentity(suite) {
			return out
		}
		suite = filepath.ToSlash(suite)
		if file.Status != "passed" && file.Status != "failed" {
			return out
		}
		if file.Status == "failed" {
			failedFiles++
		}
		for _, test := range file.Assertions {
			key := suite + "\x00" + test.FullName
			if !validCaseIdentity(test.FullName) || seen[key] {
				return Tests{State: "unknown"}
			}
			seen[key] = true
			if len(seen) > MaxCases {
				return Tests{State: "unknown", CasesTruncated: true}
			}
			item := TestCase{Suite: suite, Name: test.FullName, State: test.Status}
			switch test.Status {
			case "passed":
				out.Passed++
			case "failed":
				out.Failed++
			case "skipped", "todo":
				out.Skipped++
				item.State = "skipped"
			default:
				return Tests{State: "unknown"}
			}
			out.Cases = append(out.Cases, item)
		}
	}
	sortCases(out.Cases)
	out.Total = out.Passed + out.Failed + out.Skipped
	if out.Total != *doc.Total || out.Passed != *doc.Passed || out.Failed != *doc.Failed || out.Skipped != *doc.Pending+*doc.Todo {
		return Tests{State: "unknown"}
	}
	if failedFiles > *doc.FailedSuites || failedFiles == 0 && *doc.FailedSuites > 0 {
		return Tests{State: "unknown"}
	}
	if exit == 0 && *doc.Success && out.Failed == 0 && *doc.FailedSuites == 0 && out.Passed > 0 {
		out.State = "passed"
	}
	if exit != 0 && !*doc.Success && out.Failed > 0 && *doc.FailedSuites > 0 {
		out.State = "failed"
	}
	return out
}

func validCaseIdentity(value string) bool {
	return value != "" && len(value) <= 1024 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func sortCases(cases []TestCase) {
	slices.SortFunc(cases, func(a, b TestCase) int {
		if n := cmp.Compare(a.Suite, b.Suite); n != 0 {
			return n
		}
		return cmp.Compare(a.Name, b.Name)
	})
}
