package assemble

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
)

// bulkDelete is only ever text here: no test runs it.
const bulkDelete = "aws s3 rb s3://prod-data --force"

func lineEndings(command string) map[string]string {
	return map[string]string{"LF": command, "CRLF": strings.ReplaceAll(command, "\n", "\r\n")}
}

func reportsBulkDelete(findings []decision.Finding) bool {
	for _, f := range findings {
		if strings.Contains(f.RuleID, "cloud_bulk_data_delete") {
			return true
		}
	}
	return false
}

func ruleIDs(findings []decision.Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, f.RuleID)
	}
	return out
}

// A shell ends a comment at the newline, whatever stands before it, so the
// line after it is a command the rules must see.
func TestPackScanReadsTheCommandAfterACommentEndingInABackslash(t *testing.T) {
	for name, command := range map[string]string{
		"no backslash":          "cat a # note\n" + bulkDelete,
		"after a command":       "cat a # note \\\n" + bulkDelete,
		"whole line":            "# note \\\n" + bulkDelete,
		"two comments":          "cat a # one \\\n# two \\\n" + bulkDelete,
		"compound command":      "if true; then # note \\\n" + bulkDelete + "\nfi",
		"closing word":          "if true; then\n" + bulkDelete + " # note \\\nfi",
		"before a here-doc":     "cat a # note \\\ncat <<EOF\nx\nEOF\n" + bulkDelete,
		"nested script":         "bash -c 'cat a # note \\\n" + bulkDelete + "'",
		"nested twice":          "sh -c \"bash -c 'cat a # note \\\\\n" + bulkDelete + "'\"",
		"eval":                  "eval 'cat a # note \\\n" + bulkDelete + "'",
		"command substitution":  "echo $(cat a # note \\\n" + bulkDelete + "\n)",
		"before a syntax error": "cat a # note \\\n" + bulkDelete + "\nif",
	} {
		for ending, text := range lineEndings(command) {
			t.Run(name+" "+ending, func(t *testing.T) {
				if findings, _ := packScan(t, text, "cloud_production"); !reportsBulkDelete(findings) {
					t.Errorf("%q: rules %q, want the bulk delete", text, ruleIDs(findings))
				}
			})
		}
	}
}

// A # that starts no comment leaves the escaped newline a continuation, so
// the next line stays an argument of the command before it.
func TestPackScanStillJoinsContinuedLines(t *testing.T) {
	for name, command := range map[string]string{
		"plain":            "echo a \\\n" + bulkDelete,
		"hash in quotes":   "echo '# a' \\\n" + bulkDelete,
		"hash in a word":   "echo a#b \\\n" + bulkDelete,
		"escaped hash":     "echo \\# b \\\n" + bulkDelete,
		"length expansion": "echo ${#x} \\\n" + bulkDelete,
		"argument count":   "echo $# \\\n" + bulkDelete,
	} {
		t.Run(name, func(t *testing.T) {
			if findings, _ := packScan(t, command, "cloud_production"); reportsBulkDelete(findings) {
				t.Errorf("%q: read the continued line as a command", command)
			}
		})
	}
}
