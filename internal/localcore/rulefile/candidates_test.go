package rulefile

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestInstructionCandidatesPrecedence(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "api")
	if err := os.Mkdir(d, 0700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"AGENTS.md": "- Root guidance", "AGENTS.override.md": "- Root override", "CLAUDE.md": "- Root Claude", "api/AGENTS.md": "- API guidance", "api/CLAUDE.md": "- API Claude"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for tool, want := range map[string][]string{"codex": {"Root override", "API guidance"}, "muse": {"Root guidance", "API guidance"}, "claude-code": {"Root Claude", "API Claude"}} {
		rows, err := InstructionCandidates(root, d, tool)
		if err != nil || len(rows) != 2 || !slices.Equal([]string{rows[0].Text, rows[1].Text}, want) || rows[0].Scope != "**" || rows[1].Scope != "api/**" {
			t.Errorf("%s: %+v %v", tool, rows, err)
		}
	}
}

func TestInstructionCandidatesScopeAndSource(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "AGENTS.md")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() []InstructionCandidate {
		t.Helper()
		rs, err := InstructionCandidates(root, root, "codex")
		if err != nil {
			t.Fatal(err)
		}
		return rs
	}
	write("# Workflow\n- Run tests\n  before handoff.\n\n~~~go\nExample text\n~~~\n<!-- hidden -->\n- Run tests before handoff.\n")
	a := rows()
	if len(a) != 1 || a[0].Text != "Run tests before handoff." || a[0].Reference() != "AGENTS.md#L2" {
		t.Fatal(a)
	}
	write("# Examples only\n- Run tests\n  before handoff.\n")
	if b := rows(); len(b) != 1 || b[0].ID == a[0].ID {
		t.Fatal("changed source context retained the prior preview", b)
	}
	if _, err := InstructionCandidates(root, t.TempDir(), "muse"); err == nil {
		t.Fatal("unrelated directory accepted")
	}
}

func TestInstructionCandidateLinkMustTargetInstructions(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("unrelated contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("data.txt", filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if _, err := InstructionCandidates(root, root, "claude-code"); err == nil {
		t.Fatal("read unrelated file via instruction alias")
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("- Workspace rule"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("AGENTS.md", filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	cs, err := InstructionCandidates(root, root, "claude-code")
	if err != nil || len(cs) != 1 || cs[0].Source != "CLAUDE.md" {
		t.Fatal(cs, err)
	}
}
