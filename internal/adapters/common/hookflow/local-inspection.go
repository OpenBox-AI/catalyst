package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// Keep the exact native spelling everywhere except the short evidence
// given to the security judge. Only replace a complete single-path surface
// whose independent file and effect checks agree. Never rewrite a substring
// of an arbitrary command, offset-based evidence or a provider payload.
func inspectionDescription(in RuntimeATRInput) string {
	name := singleInspectionPath(in)
	if name == "" {
		return in.Content
	}
	rel, err := filepath.Rel(in.ProjectRoot, name)
	if err != nil || !filepath.IsLocal(rel) || strings.Contains("/"+filepath.ToSlash(rel), "/.") || strings.ContainsAny(filepath.ToSlash(rel), "\\\r\n") {
		return in.Content
	}
	render := func(file string) string {
		if in.Tool == "exec_command" {
			return commandText("cat '" + file + "'")
		}
		return commandText(file)
	}
	if in.Content != render(name) {
		return in.Content
	}
	return render("./" + filepath.ToSlash(rel))
}

// Only the identity and the operation are relevant to this observation.
// Do not open a configuration file to determine whether it contains a secret.
func singleLocalInspection(ctx context.Context, in RuntimeATRInput, d *RuntimeATRDecision, name string) *catalystFact {
	if name == "" || !singleReadEffect(in, d, name) || in.Content == inspectionDescription(in) {
		return nil
	}
	if root, err := filepath.EvalSymlinks(in.ProjectRoot); err != nil || root != in.ProjectRoot {
		return nil
	}
	initial, err := os.Lstat(name)
	if err != nil || !initial.Mode().IsRegular() {
		return nil
	}
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		if resolved, err := filepath.EvalSymlinks(name); err != nil || resolved != name {
			return ""
		}
		t, ok := explicitTarget(in.ProjectRoot, name, false)
		if !ok || t.id != "file" {
			return ""
		}
		current, err := os.Lstat(name)
		if err != nil || !os.SameFile(initial, current) || current.Size() != initial.Size() || !current.ModTime().Equal(initial.ModTime()) {
			return ""
		}
		return constraints.TextHash("local-read\x00" + t.rel)
	}
	if observed := observe(ctx); observed != "" {
		return &catalystFact{observed, observe}
	}
	return nil
}
