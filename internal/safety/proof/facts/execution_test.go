package facts

import "testing"

func TestExecutionText(t *testing.T) {
	for _, tc := range []struct{ line, view string }{
		{"# example\ngit status", "git status"},
		{"echo 'example; literal'", ""},
		{"cat <<'END'\nexample\nEND", ""},
	} {
		if got := ExecutionText(tc.line); got != tc.view {
			t.Errorf("%q yielded %q", tc.line, got)
		}
	}
	for _, line := range []string{"echo \"$(date)\"", "echo 'data' | sh", "echo 'data' > script", "sh <<'END'\nexample\nEND", "cat <<END\n$(date)\nEND", "cat <<'END' > task\nexample\nEND\nsh task", "helper <<'END'\nexample\nEND", "cat <<'END'\nexample\nEND\ndate", "cat <<'END'\nexample", "cat(){ sh; }; cat <<'END'\nexample\nEND", "echo 'data' && date", "echo 'data' # note\nexit 1"} {
		if ExecutionText(line) != line {
			t.Errorf("lost context %q", line)
		}
	}
}
