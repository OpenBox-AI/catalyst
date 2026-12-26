package constraints

import "strings"

// CommandEffect classifies how an operation affects protected state.
type CommandEffect uint8

const (
	CommandUnknown CommandEffect = iota
	CommandUsage
	CommandRead
	CommandWrite
)

// ProtectedCommandRoute is the shared operation and protection classification.
type ProtectedCommandRoute struct {
	Operation string
	Effect    CommandEffect
	// HookRead preserves the hook's narrower visibility for reads.
	HookRead bool
}

// SessionCommandRoute resolves an operation before the CLI dispatches it.
func SessionCommandRoute(args []string) ProtectedCommandRoute {
	if commandUsageOnly(args) {
		return ProtectedCommandRoute{Effect: CommandUsage}
	}
	if len(args) == 0 {
		return ProtectedCommandRoute{}
	}
	switch args[0] {
	case "ack-rule":
		ok := len(args) == 3 && opaqueSessionArg(args[1], "sref1_", 64) && opaqueSessionArg(args[2], "R-", 32)
		return ProtectedCommandRoute{"ack-rule", CommandWrite, ok}
	case "review-handoff":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandWrite, HookRead: len(args) == 2 && opaqueSessionArg(args[1], "sref1_", 64)}
	case "recheck-handoff", "dismiss-handoff", "return-handoff", "authorize-handoff":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandWrite}
	case "show":
		return ProtectedCommandRoute{"show", CommandRead, commandShowArgs(args[1:], true)}
	case "list":
		return ProtectedCommandRoute{"list", CommandRead, false}
	case "peers":
		return ProtectedCommandRoute{"peers", CommandRead, false}
	case "protection":
		if len(args) == 3 && args[1] == "compatibility" && args[2] == "--json" {
			return ProtectedCommandRoute{"protection", CommandRead, true}
		}
		return ProtectedCommandRoute{"protection", CommandWrite, false}
	case "goal", "constraint", "drift":
		if len(args) == 1 {
			return ProtectedCommandRoute{}
		}
		switch args[0] + " " + args[1] {
		case "goal set", "goal release", "constraint add", "constraint check", "constraint remove", "drift allow-once":
			return ProtectedCommandRoute{Operation: args[0] + " " + args[1], Effect: CommandWrite}
		}
	case "publish", "propose", "retract", "ack", "answer", "recover", "handoff", "workspace-interaction":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandWrite}
	}
	return ProtectedCommandRoute{}
}

// SafetyCommandRoute resolves the subcommand and the safety-settings write boundary.
// Package index maintenance has its own CLI enforcement and the hook
// continues to review it as a protected operation.
func SafetyCommandRoute(args []string) ProtectedCommandRoute {
	if commandUsageOnly(args) {
		return ProtectedCommandRoute{Effect: CommandUsage}
	}
	if len(args) == 0 {
		return ProtectedCommandRoute{}
	}
	switch args[0] {
	case "show":
		return ProtectedCommandRoute{"show", CommandRead, commandShowArgs(args[1:], false)}
	case "inventory":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandRead}
	case "set", "preset", "report":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandWrite}
	default:
		return ProtectedCommandRoute{Operation: args[0]}
	}
}

// ChecksCommandRoute resolves the `checks` subcommand: the report only reads,
// and `wrong` records the developer's answer, which can step a check back, so
// only the developer's own terminal or the app runs it.
func ChecksCommandRoute(args []string) ProtectedCommandRoute {
	if commandUsageOnly(args) {
		return ProtectedCommandRoute{Effect: CommandUsage}
	}
	if len(args) == 0 {
		return ProtectedCommandRoute{}
	}
	switch args[0] {
	case "report":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandRead, HookRead: true}
	case "wrong":
		return ProtectedCommandRoute{Operation: args[0], Effect: CommandWrite}
	}
	return ProtectedCommandRoute{Operation: args[0]}
}

// RestoreCommandRoute resolves the `restore` arguments. Listing the saved
// snapshots (`--list`) and a dry run of one (`<id> --dry-run`) only read, with
// `--json` as their only other word. Anything else may apply a snapshot, which
// puts files back on disk (a lasting change the developer decides, with or
// without --overwrite-changed), so it is a write. A dry run that carries any
// other flag is not read either: a Go boolean flag takes `--dry-run=false`, and
// the last occurrence wins.
func RestoreCommandRoute(args []string) ProtectedCommandRoute {
	if commandUsageOnly(args) {
		return ProtectedCommandRoute{Effect: CommandUsage}
	}
	if len(args) == 0 {
		return ProtectedCommandRoute{}
	}
	list, dry, operands := false, false, 0
	for _, a := range args {
		switch a {
		case "--list", "-list":
			list = true
		case "--dry-run", "-dry-run":
			dry = true
		case "--json", "-json":
		default:
			if strings.HasPrefix(a, "-") {
				return ProtectedCommandRoute{Operation: "restore", Effect: CommandWrite}
			}
			operands++
		}
	}
	if list && !dry && operands == 0 {
		return ProtectedCommandRoute{Operation: "list", Effect: CommandRead, HookRead: true}
	}
	if dry && !list && operands == 1 {
		return ProtectedCommandRoute{Operation: "dry-run", Effect: CommandRead, HookRead: true}
	}
	return ProtectedCommandRoute{Operation: "restore", Effect: CommandWrite}
}

// protectedCommandRoute resolves argv after the executable. Callers prove the words
// they are relying on before using a route to clear the hook.
func protectedCommandRoute(args []string) ProtectedCommandRoute {
	if len(args) == 0 {
		return ProtectedCommandRoute{}
	}
	switch args[0] {
	case "storage":
		if len(args) > 1 && (args[1] == "status" || args[1] == "help" || args[1] == "--help" || args[1] == "-h") {
			return ProtectedCommandRoute{Operation: args[1], Effect: CommandRead, HookRead: true}
		}
		return ProtectedCommandRoute{Operation: "storage", Effect: CommandWrite}
	case "session":
		return SessionCommandRoute(args[1:])
	case "safety":
		return SafetyCommandRoute(args[1:])
	case "checks":
		return ChecksCommandRoute(args[1:])
	case "restore":
		return RestoreCommandRoute(args[1:])
	}
	return ProtectedCommandRoute{}
}

func commandUsageOnly(args []string) bool { return UsageOnly(args) }

// UsageOnly reports arguments that ask for usage: -h or --help anywhere
// before a "--". The CLI answers any such command with its usage and runs
// nothing else (cmd/openbox dispatch), so the hook reads it as a read,
// whatever the verb and its other words.
func UsageOnly(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "--help":
			return true
		}
	}
	return false
}

func commandShowArgs(args []string, session bool) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json" || a == "-json":
		case session && (a == "--session" || a == "-session") && i+1 < len(args):
			i++
		case session && (strings.HasPrefix(a, "--session=") || strings.HasPrefix(a, "-session=")):
		default:
			return false
		}
	}
	return true
}

func opaqueSessionArg(arg, prefix string, digits int) bool {
	s, ok := strings.CutPrefix(arg, prefix)
	if !ok || len(s) != digits {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}
