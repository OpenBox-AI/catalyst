package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A verified inspection can explain a local signature in ordinary text.
// Recompute the same basis before dispatch so a replacement file or changed
// privacy finding invalidates the acting agent's choice.
func atrInspectionBasis(ctx context.Context, in PerCallInput) string {
	return inspectionBasisFor(ctx, in, nil)
}

// A narrower local check can verify a format on the exact bytes already
// screened for secrets and personal data. No file text goes to the judge.
func inspectionBasisFor(ctx context.Context, in PerCallInput, accept func([]byte) bool) string {
	if ctx.Err() != nil || in.Activity.ContentPrivate || !filepath.IsAbs(in.Cwd) || !filepath.IsAbs(in.Scope.Checkout) {
		return ""
	}
	var value string
	shell := false
	switch {
	case in.Scope.Provider == lms.Claude && in.Tool == "Read":
		value = inspectionArgument(in, "file_path")
	case in.Scope.Provider == lms.Muse && in.Tool == "read_file":
		value = inspectionArgument(in, "path")
	default:
		value, shell = nativeShellCommand(in), true
	}
	if value == "" {
		return ""
	}
	cwd, err := filepath.EvalSymlinks(in.Cwd)
	if err != nil {
		return ""
	}
	root, err := filepath.EvalSymlinks(in.Scope.Checkout)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil || !filepath.IsLocal(rel) || rel != "." && strings.Contains("/"+filepath.ToSlash(rel), "/.") {
		return ""
	}
	if shell {
		// A structural observation has already verified the single quoted
		// cat operand. Normalize separators only for the character check.
		syntax := value
		if accept != nil && in.Tool == "exec_command" {
			syntax = filepath.ToSlash(value)
		}
		if !constraints.ShellReadsOnly(in.Tool, in.Input, in.Cwd) || !inspectionCommandText.MatchString(syntax) {
			return ""
		}
		parsed := shellcmd.Parse(value, cwd, "")
		if parsed.Unavailable || len(parsed.Calls) != 1 {
			return ""
		}
		c := parsed.Calls[0]
		if !c.Literal || c.Captured || c.InputScript || len(c.Wrappers) != 0 || len(c.Redirects) != 0 || len(c.Argv) == 0 || c.Argv[0] != c.Name {
			return ""
		}
		args := c.Argv[1:]
		switch {
		case c.Name == "echo", c.Name == "pwd" && len(args) == 0, c.Name == "ls" && len(args) == 0:
			return "local-display"
		case c.Name == "cat" && len(args) == 1, c.Name == "wc" && len(args) == 2 && args[0] == "-l",
			c.Name == "sed" && len(args) == 3 && args[0] == "-n" && inspectionLines.MatchString(args[1]):
			value = args[len(args)-1]
			if strings.HasPrefix(value, "-") {
				return ""
			}
		default:
			return ""
		}
	}
	// Cleaning a parent component before following a link can select a
	// different file from the one the native command would actually open.
	for _, component := range strings.Split(filepath.ToSlash(value), "/") {
		if component == ".." {
			return ""
		}
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(cwd, value)
	}
	rel, err = filepath.Rel(root, value)
	if err != nil || !filepath.IsLocal(rel) || strings.Contains("/"+filepath.ToSlash(rel), "/.") {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(value); err != nil || resolved != filepath.Clean(value) {
		return ""
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer dir.Close()
	data, err := devconfig.ReadRegularInRoot(dir, rel, transferScanLimit)
	if err != nil || bytes.IndexByte(data, 0) >= 0 || len(secrets.Detect(string(data))) != 0 ||
		len((&pii.Check{}).Evaluate(ctx, check.Input{Prompt: string(data)})) != 0 {
		return ""
	}
	if accept != nil && !accept(data) {
		return ""
	}
	return constraints.TextHash(rel + "\x00" + string(data))
}

// These characters have consistent literal/quoting behavior across supported
// shells. In particular, a POSIX parse alone cannot rule out a shell expansion
// interpreted differently by Windows.
var inspectionCommandText = regexp.MustCompile(`^[A-Za-z0-9[:blank:]_.,'"/:-]+$`)
var inspectionLines = regexp.MustCompile(`^[0-9]+(,[0-9]+)?p$`)

// Accept ordinary native metadata, reject alternate execution settings and
// duplicate fields (the provider and hook might select different values).
func inspectionArgument(in PerCallInput, key string) string {
	return inspectionArgumentWith(in, key, nil)
}

func inspectionArgumentWith(in PerCallInput, key string, option func(string, *json.Decoder) bool) string {
	if !json.Valid(in.Input) {
		return ""
	}
	d := json.NewDecoder(bytes.NewReader(in.Input))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return ""
	}
	var value string
	seen := map[string]bool{}
	for d.More() {
		tok, _ := d.Token()
		k, ok := tok.(string)
		if !ok || seen[k] {
			return ""
		}
		seen[k] = true
		switch k {
		case key:
			if d.Decode(&value) != nil {
				return ""
			}
		case "workdir", "cwd":
			var wd string
			if d.Decode(&wd) != nil || wd != in.Cwd {
				return ""
			}
		case "limit", "offset", "max_output_tokens", "yield_time_ms", "timeout":
			var n int
			if d.Decode(&n) != nil || n < 0 {
				return ""
			}
		case "description":
			var description string
			if d.Decode(&description) != nil {
				return ""
			}
		default:
			if option == nil || !option(k, d) {
				return ""
			}
		}
	}
	return value
}
