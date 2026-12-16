package check

import "testing"

// Every agent's shell tool is a shell call, Muse's own spelling included.
func TestKindOfReadsEveryAgentsShellTool(t *testing.T) {
	for _, tool := range []string{"Bash", "bash", "shell", "exec_command", "local_shell"} {
		if got := KindOf(tool); got != KindShell {
			t.Errorf("KindOf(%q) = %q, want %q", tool, got, KindShell)
		}
	}
	if got := KindOf("bash_output"); got == KindShell {
		t.Errorf("an unrelated tool was read as a shell: %q", got)
	}
}
