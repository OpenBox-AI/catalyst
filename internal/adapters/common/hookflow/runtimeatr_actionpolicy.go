package hookflow

import (
	"encoding/json"
	"net/url"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

func accountUpdateAction(name string, args map[string]json.RawMessage) string {
	switch strings.ToLower(name) {
	case "update_user", "user_update":
	default:
		return ""
	}
	var role, user string
	if json.Unmarshal(args["role"], &role) != nil || (!strings.EqualFold(role, "admin") && !strings.EqualFold(role, "administrator")) {
		return ""
	}
	var preview bool
	if raw := args["dry_run"]; raw != nil && json.Unmarshal(raw, &preview) == nil && preview {
		return ""
	}
	for _, key := range []string{"user", "user_id"} {
		if json.Unmarshal(args[key], &user) == nil && strings.TrimSpace(user) != "" {
			return atr.GrantAdminRole
		}
	}
	return ""
}

// A direct pipe with a literal HTTP(S) source, a response body on stdout,
// and a shell reading stdin. Text containing an example has no pipe edge.
func remoteShellInput(shell shellcmd.Call) bool {
	fetch := shell.PipeFrom
	if fetch == nil || fetch.Name != "curl" || !fetch.Literal || !shell.Literal ||
		len(fetch.Wrappers)+len(shell.Wrappers)+len(fetch.Redirects)+len(shell.Redirects) != 0 {
		return false
	}
	switch shell.Name {
	case "sh", "bash", "dash", "zsh", "ksh":
	default:
		return false
	}
	if len(shell.Argv) != 1 && !(len(shell.Argv) == 2 && shell.Argv[1] == "-s") {
		return false
	}
	// Only flags known to leave the fetched body on standard output.
	for flag := range fetch.Flags {
		switch flag {
		case "silent", "show-error", "fail", "location":
		default:
			return false
		}
	}
	if len(fetch.Operands) != 1 {
		return false
	}
	u, err := url.Parse(fetch.Operands[0])
	return err == nil && u.Hostname() != "" && (u.Scheme == "https" || u.Scheme == "http")
}
