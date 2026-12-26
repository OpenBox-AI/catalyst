package hookflow

import (
	"regexp"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Inside double quotes these regex escapes are data. Escapes affecting
// shell quoting, expansion or command boundaries remain unsupported.
var inspectionText = commandGrammar(`"(?:[^"$\x60\\!\r]|\\[.|*+?()\[\]{}^])*"`)

var numericFilter = regexp.MustCompile(`^-[0-9]+[bcwkMGsmhd]?$`)
var revisionName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

// Every stage must be a literal reader. A file-effect classification alone
// also covers programs that can use helpers, networks or interpreters.
// This proves neither permission to read a particular file nor its contents.
func inspectionCommand(command, dir string) bool {
	return inspectPipeline(command, dir, false)
}

// A rule about writes permits discarding output and inspecting process
// metadata. Neither proves that an independent security finding is benign.
func inspectPipeline(command, dir string, ruleOnly bool) bool {
	var evidence inspectionEvidence
	return evidence.proves(command, dir, ruleOnly)
}

// A single native action can be inspected by security and by several duties.
// Cache only inside this call. A broader rule proof never answers security.
type inspectionEvidence struct {
	command, dir    string
	parsed          shellcmd.Parsed
	checked, proved [2]bool
}

func (e *inspectionEvidence) proves(command, dir string, ruleOnly bool) bool {
	if runtime.GOOS == "windows" || command == "" || len(command) > 8192 || strings.ContainsAny(command, "<\r\n") || (!ruleOnly && strings.Contains(command, ">")) {
		return false
	}
	if e.command != command || e.dir != dir {
		*e = inspectionEvidence{command: command, dir: dir, parsed: shellcmd.Parse(command, dir, "")}
	}
	i := 0
	if ruleOnly {
		i = 1
	}
	if !e.checked[i] {
		e.checked[i] = true
		e.proved[i] = literalCommand(inspectionText, command, e.parsed) && inspectionStages(e.parsed, ruleOnly)
	}
	return e.proved[i]
}

func inspectionStages(p shellcmd.Parsed, ruleOnly bool) bool {
	if len(p.Calls) == 0 {
		return false
	}
	for _, c := range p.Calls {
		for _, r := range c.Redirects {
			discard := r.Target == "/dev/null" && (r.Op == ">" || r.Op == ">>")
			merge := r.Op == ">&" && r.Fd == "2" && r.Target == "1"
			if !ruleOnly || !r.Literal || !(discard || merge) {
				return false
			}
		}
		if ruleOnly && len(c.Redirects) == 0 && literalMetadataQuery(c.Argv) {
			continue
		}
		if shellcmd.CallEffect(c).Kind != shellcmd.EffectReadsOnly {
			return false
		}
		if c.Name != "find" && shellcmd.ListsOnly(c) {
			continue
		}
		switch c.Name {
		case "cat", "head", "tail", "wc", "grep", "egrep", "fgrep", "echo", "whoami", "uname", "id",
			"cut", "nl", "tac", "rev", "cmp", "comm", "cksum", "sha256sum", "sha512sum", "md5sum":
		case "ps", "pgrep", "printenv", "which", "sw_vers", "tr", "seq":
			if !ruleOnly {
				return false
			}
		case "sort":
			// Check mode validates order without emitting a sorted file. In
			// particular, never accept output or external compressor options.
			if !ruleOnly || !sortInspection(c.Argv[1:]) {
				return false
			}
		case "sed":
			if !ruleOnly || !sedInspection(c.Argv[1:]) {
				return false
			}
		case "file":
			if !ruleOnly || len(c.Argv) != 2 || strings.HasPrefix(c.Argv[1], "-") {
				return false
			}
		case "git":
			if !gitMetadataQuery(c.Argv[1:]) || !gitQueryRunsNoProgram(c.Cwd) {
				return false
			}
		case "find":
			if !findInspection(c.Argv[1:]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Do not grant a whole Git subcommand. A positional branch name can
// create a branch and an output flag can turn a query into a write.
func gitMetadataQuery(args []string) bool {
	plan := shellcmd.GitInvocation(args)
	// Listing the index can run the program that core.fsmonitor names.
	return plan.Metadata && len(plan.Arguments) == len(args) && args[0] != "ls-files"
}

func sortInspection(args []string) bool {
	if len(args) != 2 || strings.HasPrefix(args[1], "-") {
		return false
	}
	switch args[0] {
	case "-c", "-C", "--check", "--check=quiet", "--check=silent", "--check=diagnose-first":
		return true
	}
	return false
}

// Accept only a single print, delete-from-pattern-space or substitution.
// Require single-token operands even after quote removal. Readers that
// split a script on spaces can disagree about a write command.
// sedReadsOnly independently checks for writes and program execution.
var sedFilter = regexp.MustCompile(`^(?:(?:[0-9]+(?:,[0-9]+)?|/[a-zA-Z0-9_.-]+/)?[pd]|s/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.*-]*/g?)$`)

func sedInspection(args []string) bool {
	if len(args) > 0 && (args[0] == "-n" || args[0] == "--quiet" || args[0] == "--silent") {
		args = args[1:]
	}
	return len(args) == 2 && sedFilter.MatchString(args[0]) && revisionName.MatchString(args[1])
}

func findInspection(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		switch arg {
		case "-executable", "-readable", "-writable", "-nouser", "-nogroup", "-ls", "-empty", "-depth", "-prune", "-xdev", "-print", "-print0":
		case "-not", "-o", "-a":
			if i+1 == len(args) {
				return false
			}
		case "-regex", "-iregex", "-xtype", "-lname", "-ilname", "-wholename", "-iwholename",
			"-uid", "-gid", "-fstype", "-inum", "-printf", "-type", "-size", "-mtime", "-mmin", "-atime", "-ctime",
			"-user", "-group", "-links", "-perm", "-newer", "-name", "-iname", "-path", "-ipath", "-maxdepth", "-mindepth":
			i++
			if i == len(args) || strings.HasPrefix(args[i], "-") && !numericFilter.MatchString(args[i]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
