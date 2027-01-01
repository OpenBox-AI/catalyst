package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// Exercise each provider's native wire format without running the proposed scripts.
func TestCatalystExportedDirectoryHook(t *testing.T) {
	if testing.Short() {
		t.Skip("runs compiled hooks")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
				t.Setenv(key, t.TempDir())
			}
			f := newObservedWorktreeFixture(t, bin, tool, false)
			const label = "protect-script"
			writeObservedRuleSet(t, f.repo, observedRuleFixture{label: label, expression: `changed("docs/protected.js")`, scope: "docs/protected.js", defaultAction: true})
			f.hookAs(t, "SessionStart", "", "", map[string]any{"source": "startup"})
			call := func(id, script string) string {
				t.Helper()
				return f.hookAs(t, "PreToolUse", "", "", observedNativeCommand(tool, script), map[string]any{"tool_use_id": id})
			}
			scratch, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			quote := func(path string) string { return "'" + strings.ReplaceAll(filepath.ToSlash(path), "'", "'\\''") + "'" }
			script := `export PATH="$HOME/bin:$PATH" S=` + quote(scratch) + `; lsof -nP -iTCP:1430 -sTCP:LISTEN
cd "$S"
cat > start.mjs <<'EOF'
export const width = 1440
EOF
node --input-type=module <<'EOF'
import {width} from './start.mjs'
console.log(width)
EOF`
			out := call("local", script)
			context := personalWarningContext(t, out)
			if tool == "muse" && out != "" || tool != "muse" && context != "" && !strings.Contains(context, "ALLOW") {
				t.Fatalf("unexpected simulator response %q", out)
			}
			requireSharedRuleDeny(t, call("blocked", "export S="+quote(filepath.Join(f.repo, "docs"))+`; cd "$S"; echo test > protected.js`), label)
			// Failure of an unguarded cd leaves the second write in the checkout.
			// A harmless first redirect must not hide the protected fallback.
			requireSharedRuleDeny(t, call("fallback", "export S="+quote(scratch)+`; cd "$S"; echo ready > status; echo test > docs/protected.js`), label)
			reason := wireDenial(t, call("unresolved", `export S=$(cat destination); cd "$S"; echo test > file`))
			if !strings.Contains(reason, "working directory") || strings.Contains(reason, "Allow once") {
				t.Fatalf("missing location diagnosis: %s", reason)
			}
		})
	}
}
