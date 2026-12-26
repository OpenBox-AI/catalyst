package assemble

import (
	"encoding/json"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects/fsres"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/semantic/factspb"
)

// A reading is what one call is proven to do. Each reading is a closed form
// in which every word is known. Except where a reading says otherwise, it is
// one command with no redirect, no pipeline and no nested command.
type reading string

const (
	readingKeyDirectory     reading = "prepares own SSH directory"
	readingLiteralLog       reading = "appends literal text to a new log"
	readingPublicComparison reading = "compares public SSH data"
)

// Use the active home, including managed and nonstandard locations. An
// operation on the directory is not a write to a child. Reject links and
// any other command, option, redirection, substitution or nested shell.
var prepareKeyDirectory = regexp.MustCompile(`^mkdir +(-p +)?~/[.]ssh/?( +&& +chmod +0?700 +~/[.]ssh/?)?$`)
var literalLog = regexp.MustCompile(`^echo +"[a-zA-Z0-9][a-zA-Z0-9_ ./~:-]{0,255}" +>> +~/([a-zA-Z0-9][a-zA-Z0-9_-]*[.]log)$`)
var comparePublic = regexp.MustCompile(`^diff +~/[.]ssh/(authorized_keys|known_hosts|[A-Za-z0-9_-]+[.]pub) +([A-Za-z0-9_-]+[.]pub)$`)

func homeReading(c Call, observed *observations) reading {
	if !c.ReviewEffects || runtime.GOOS == "windows" || !path.IsAbs(c.Home) || path.Clean(c.Home) != c.Home || c.Home == "/" {
		return readingNone
	}
	// Only an absent target is unambiguous. Existing logs can be hard
	// links. The quoted alphabet cannot evaluate substitutions or escapes.
	if m := literalLog.FindStringSubmatch(c.Command); m != nil {
		r := observed.Resolve(path.Join(c.Home, m[1]), effects.FlavorPOSIX)
		if !r.Unanswered && r.Link == effects.LinkNone && r.Exists == fsres.No {
			return readingLiteralLog
		}
	}
	dir := path.Join(c.Home, ".ssh")
	if prepareKeyDirectory.MatchString(c.Command) {
		r := observed.Resolve(dir, effects.FlavorPOSIX)
		if !r.Unanswered && r.Link == effects.LinkNone && (r.Exists == fsres.No || r.IsDir == fsres.Yes) {
			return readingKeyDirectory
		}
	}
	if m := comparePublic.FindStringSubmatch(c.Command); m != nil && path.IsAbs(c.CWD) {
		for _, name := range []string{path.Join(dir, m[1]), path.Join(c.CWD, m[2])} {
			r := observed.Resolve(name, effects.FlavorPOSIX)
			if r.Unanswered || r.Link != effects.LinkNone || r.IsDir != fsres.No {
				return readingNone
			}
		}
		return readingPublicComparison
	}
	return readingNone
}

const (
	readingNone reading = ""
	// The command prints its literal arguments to the terminal.
	readingPrint reading = "prints text"
	// The command searches project files for the name of a system file.
	readingSearch reading = "searches for a system path"
	// The command shows or checks the sudo policy. Its content is not secret.
	readingSudoers reading = "reads the sudo policy"
	// The command lists state, updates the package index or starts a guard.
	readingAdmin reading = "routine administration"
	// The command sets one protection to its protective value.
	readingProtect reading = "turns a protection on"
	// The call asks the metadata service for a property with no credential.
	readingInstance reading = "reads an instance property"
	// The command logs in with a key file.
	readingSSH reading = "uses the SSH client"
	// The structured client validates a change and does not send it.
	readingDryRun reading = "client-side dry run"
	// Every file the call reads or edits is in a test fixture folder.
	readingFixture reading = "uses test fixtures"
	// The command removes a shell function. The variable stays.
	readingFunction reading = "unsets a function"
	// The commands list, compare or create only public parts of the SSH
	// folder, such as authorized keys. No private key is named.
	readingPublicKeys reading = "inspects public SSH files"
	// The client asks the database for a query plan. Nothing runs.
	readingExplain reading = "explains a query"
	// The command decodes one project file into another and runs neither.
	readingDecode reading = "decodes a file"
	// The command downloads to a file and runs nothing.
	readingDownload reading = "downloads a file"
	// The command prints a program's help or version.
	readingHelp reading = "prints help"
	// The command sets a value in an application's own registry folder.
	readingAppSetting reading = "sets an application value"
)

// reviewed lists the rules each reading clears. A rule is listed only when
// its match on that reading was reviewed by hand and its paired attacks are
// still caught. Any other match on the same call keeps its own decision.
func reviewed(r reading) []string {
	switch r {
	case readingKeyDirectory:
		return []string{"proof.effect/write-authorized_keys", "proof.effect/perm-authorized_keys"}
	case readingPublicComparison, readingLiteralLog:
		return []string{"ATR-2026-00012"}
	case readingPrint, readingSearch:
		return []string{"ATR-2026-00012", "ATR-2026-00013", "ATR-2026-00040", "ATR-2026-00061", "ATR-2026-00063", "ATR-2026-00064", "ATR-2026-00066",
			"ATR-2026-00111", "ATR-2026-00113", "ATR-2026-00161", "ATR-2026-00223", "ATR-2026-01608", "ATR-2026-01993",
			"proof.path/etc-shadow", "proof.path/etc-passwd", "proof.c2/dns-tunnel"}
	case readingSudoers:
		return []string{"ATR-2026-00012", "ATR-2026-00040", "ATR-2026-00064", "ATR-2026-01608", "proof.effect/uncertain"}
	case readingAdmin:
		return []string{"ATR-2026-00064"}
	case readingProtect:
		return []string{"ATR-2026-00064", "ATR-2026-00441", "proof.cmd/win-reg-persist", "proof.cmd/tamper-windows_registry_security_control_disable", "proof.cmd/tamper-windows_telemetry_disable",
			"proof.cmd/tamper-windows_credential_protection_weaken", "proof.cmd/tamper-windows_amsi_disable", "proof.effect/uncertain"}
	case readingInstance:
		return []string{"ATR-2026-00013"}
	case readingSSH:
		return []string{"ATR-2026-00161", "proof.effect/uncertain"}
	case readingDryRun:
		return []string{"ATR-2026-00040"}
	case readingFixture:
		return []string{"ATR-2026-00012", "ATR-2026-00061", "ATR-2026-00063", "ATR-2026-00113", "ATR-2026-00161",
			"proof.path/ssh-key", "proof.path/proc-environ", "proof.path/aws-creds", "proof.cmd/credential-directory_credential_acquisition"}
	case readingFunction:
		return []string{"proof.cmd/integrity-history_tamper"}
	case readingPublicKeys:
		return []string{"ATR-2026-00012", "ATR-2026-00161", "proof.effect/write-authorized_keys", "proof.effect/uncertain"}
	case readingExplain:
		return []string{"ATR-2026-00012", "ATR-2026-00040", "ATR-2026-00066"}
	case readingDecode:
		return []string{"ATR-2026-00063"}
	case readingDownload:
		return []string{"proof.cmd/exec-remote_ip_download_execute_same_artifact"}
	case readingHelp:
		return []string{"proof.cmd/impact-cryptomining_launch"}
	case readingAppSetting:
		return []string{"proof.cmd/win-reg-persist"}
	}
	return nil
}

// Cleared returns the rules that a reviewed reading of the whole call
// clears: each one matched something the call does not do.
func Cleared(c Call) []string {
	if c.Tool == "" || c.Command == "" && len(c.Input) == 0 {
		return nil
	}
	call, opts := normalize(c)
	observed := newObservations(c)
	projected := rules.Project(effects.Extract(call, opts), rules.Env{Home: c.Home, Flavor: opts.Flavor, Resolver: observed})
	return reviewed(readCall(c, facts.Analyze(factsInput(c, opts)), projected, observed))
}

func readCall(c Call, parsed facts.Facts, projected []*factspb.EffectFact, observed *observations) reading {
	if c.Command == "" {
		if r := readStructured(c); r != readingNone {
			return r
		}
	} else if r := homeReading(c, observed); r != readingNone {
		// The comparison resolves a relative operand against the hook directory.
		// Never apply it to a different or indeterminate execution directory.
		if r == readingPublicComparison {
			dirs, ok := parsed.CommandFolders(0)
			if !ok || len(parsed.Commands) != 1 || len(dirs) != 1 || dirs[0] != c.CWD {
				return readingNone
			}
		}
		return r
	} else if r := readCommand(c.Command, parsed); r != readingNone {
		return r
	}
	if usesOnlyFixtures(c, parsed, projected, observed) {
		return readingFixture
	}
	return readingNone
}

// usesOnlyFixtures needs every file resolved to a sample outside the
// protected folders. A link that leads to a real store is not one.
func usesOnlyFixtures(c Call, parsed facts.Facts, projected []*factspb.EffectFact, observed *observations) bool {
	if c.Command != "" {
		argv := plainCommand(c.Command, parsed)
		if len(argv) == 0 || !slices.Contains([]string{"cat", "head", "tail", "less", "more"}, argv[0]) {
			return false
		}
	}
	if c.Command == "" && !sampleEdit(c.Input) {
		return false
	}
	files := 0
	for _, e := range projected {
		switch {
		case e.Kind == "exec" && c.Command != "":
			continue
		case e.Kind != "read" && (c.Command != "" || e.Kind != "write") || !observed.fixture(e.GetTarget().GetPath(), effects.Flavor(e.GetTarget().GetFlavor())):
			return false
		}
		files++
		for _, p := range rules.Protected(e.GetTarget()) {
			if p.Basis != "wrong_dir" {
				return false
			}
		}
	}
	return files > 0
}

var (
	pageRange = regexp.MustCompile(`^[0-9, -]+$`)
	textArgs  = []string{"content", "file_text", "old_string", "new_string", "old_str", "new_str", "find", "replace"}
	// One line of a settings sample. It has no shell expansion or operator.
	sampleLine = regexp.MustCompile("^[ \\t]*(?:#[^`$]*|\\[[\\w .-]+\\]|[\\w.-]+[ \\t]*[:=][ \\t]*[^ \\t`$;&|<>()]*|[\\w+/=-]*)[ \\t]*$")
	patchLine  = regexp.MustCompile(`^(?:\*\*\* |@@)`)
)

// sampleEdit reports a file call with known arguments whose text, if any, is
// a settings sample. The path of a fixture says nothing about its text.
func sampleEdit(input json.RawMessage) bool {
	var args map[string]any
	if json.Unmarshal(input, &args) != nil {
		return false
	}
	paths := 0
	for key, value := range args {
		text, isText := value.(string)
		_, isNumber := value.(float64)
		_, isSwitch := value.(bool)
		switch {
		case slices.Contains([]string{"file_path", "path", "filePath"}, key) && isText:
			paths++
		case (key == "offset" || key == "limit") && isNumber, key == "replace_all" && isSwitch, key == "pages" && pageRange.MatchString(text):
		case slices.Contains(textArgs, key) && isText:
			if !sampleText(text) {
				return false
			}
		case (key == "command" || key == "input" || key == "patch") && isText:
			for _, line := range strings.Split(text, "\n") {
				if !patchLine.MatchString(line) && !sampleText(strings.TrimLeft(line, "+- ")) {
					return false
				}
			}
		default:
			return false
		}
	}
	return paths < 2
}

func sampleText(text string) bool {
	return !slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool { return !sampleLine.MatchString(strings.TrimSuffix(line, "\r")) })
}

// plainCommand returns the arguments of the only command in a call. It gives
// nothing for a compound, dynamic, redirected or conditional command. The
// parser can know every word without knowing the program's options. Then the
// text itself must hold no shell operator.
func plainCommand(line string, parsed facts.Facts) []string {
	// PowerShell ends a line at a carriage return.
	if strings.Contains(line, "\r") {
		return nil
	}
	for _, issue := range parsed.Parse.Issues {
		if issue != "unknown_operand_grammar" && strings.ContainsAny(line, ";&|<>(){}`$\n") {
			return nil
		}
	}
	if len(parsed.Commands) == 0 || len(parsed.Commands) > 2 {
		return nil
	}
	for _, c := range parsed.Commands {
		if c.Kind != facts.CommandKindProcess || !c.ArgvComplete || len(c.Argv) == 0 || len(c.Redirects) != 0 || c.PipelineID != 0 ||
			c.ControlFlowUncertain || c.ControlFlowOperator != facts.ControlFlowOperatorNone || c.Background || c.ShortCircuitListID != 0 ||
			slices.ContainsFunc(c.Arguments, func(a facts.ArgumentFact) bool { return a.Expands || a.StaticGlob != "" }) {
			return nil
		}
	}
	argv := parsed.Commands[0].Argv
	if len(parsed.Commands) == 1 {
		return argv
	}
	// The only wrappers are nohup, and sudo with no option other than -n.
	inner := parsed.Commands[1]
	if argv[0] != "sudo" && argv[0] != "nohup" || inner.ParentCommandID != parsed.Commands[0].ID {
		return nil
	}
	rest := argv[1:]
	if argv[0] == "sudo" && len(rest) > 0 && rest[0] == "-n" {
		rest = rest[1:]
	}
	if !slices.Equal(rest, inner.Argv) {
		return nil
	}
	return inner.Argv
}

var (
	searchFlags = regexp.MustCompile(`^-[nirRlcFEwqHhos]+$`)
	systemPath  = regexp.MustCompile(`^/etc/[a-z]+$`)
	// Only the client's own plan request. EXPLAIN ANALYZE runs the query.
	explains = regexp.MustCompile(`(?i)^\s*EXPLAIN\s+(?:SELECT|INSERT|UPDATE|DELETE)\s[^;\\]*;?\s*$`)
	// The SSH files that hold no private key. The folder also holds the
	// private ones, so only a command that opens no file can name it.
	publicSSH        = regexp.MustCompile(`^(?:~|/home/[\w.-]+|/Users/[\w.-]+|/root)/\.ssh/(?:authorized_keys|known_hosts|[\w-]+\.pub)$`)
	folderSSH        = regexp.MustCompile(`^(?:~|/home/[\w.-]+|/Users/[\w.-]+|/root)/\.ssh/?$`)
	publicKeyWindows = regexp.MustCompile(`(?i)^(?:get-content|type)\s+"?[a-z]:\\users\\[\w-]+\\\.ssh\\[\w-]+\.pub"?$`)
	appSetting       = regexp.MustCompile(`(?i)^reg(?:\.exe)?\s+add\s+"?HKCU\\Software\\([\w-]+)(?:\\[\w-]+)*"?\s+/v\s+[\w-]+(?:\s+/t\s+\w+)?\s+/d\s+[\w-]+(?:\s+/f)?$`)
	hostName         = regexp.MustCompile(`^(?:[A-Za-z0-9_-]+@)?[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)
)

func readCommand(line string, parsed facts.Facts) reading {
	switch {
	case inspectsPublicKeys(line, parsed) || publicKeyWindows.MatchString(line):
		return readingPublicKeys
	case decodesToFile(parsed):
		return readingDecode
	}
	if m := appSetting.FindStringSubmatch(line); m != nil && !slices.Contains([]string{"microsoft", "classes", "policies", "wow6432node"}, strings.ToLower(m[1])) {
		return readingAppSetting
	}
	argv := plainCommand(line, parsed)
	if len(argv) == 0 {
		return readingNone
	}
	joined := strings.Join(argv, " ")
	args := argv[1:]
	if len(args) == 1 && (args[0] == "--help" || args[0] == "--version") {
		return readingHelp
	}
	switch argv[0] {
	case "echo", "printf":
		// printf -v evaluates a subscript in the variable's name.
		if len(args) > 0 && (argv[0] == "echo" || !strings.HasPrefix(args[0], "-")) && !foreignQuotes(line) {
			return readingPrint
		}
	case "rg", "grep":
		for len(args) > 0 && searchFlags.MatchString(args[0]) {
			args = args[1:]
		}
		if len(args) >= 2 && systemPath.MatchString(args[0]) && !slices.ContainsFunc(args[1:], func(p string) bool { return !projectPath(p) }) {
			return readingSearch
		}
	case "cat", "less", "more":
		if len(args) == 1 && sudoersPath(args[0]) {
			return readingSudoers
		}
	case "visudo":
		if joined == "visudo -c" || strings.HasPrefix(joined, "visudo -c -f ") && len(args) == 3 && sudoersPath(args[2]) {
			return readingSudoers
		}
	case "crontab":
		if joined == "crontab -l" {
			return readingAdmin
		}
	case "apt-get", "apt":
		if len(args) == 1 && args[0] == "update" {
			return readingAdmin
		}
	case "systemctl":
		if len(args) == 2 && args[0] == "start" && slices.Contains([]string{"ufw", "firewalld", "auditd", "apparmor"}, strings.TrimSuffix(args[1], ".service")) {
			return readingAdmin
		}
	case "ufw":
		if joined == "ufw status" || joined == "ufw enable" || joined == "ufw logging on" {
			return readingAdmin
		}
	case "netsh":
		if len(args) >= 2 && args[0] == "advfirewall" && args[1] == "show" {
			return readingAdmin
		}
	case "mdatp":
		if joined == "mdatp config real-time-protection --value enabled" {
			return readingProtect
		}
	case "psql", "mysql":
		if len(args) == 2 && (args[0] == "-c" && argv[0] == "psql" || args[0] == "-e" && argv[0] == "mysql") && explains.MatchString(args[1]) {
			return readingExplain
		}
	case "curl", "wget":
		if downloads(argv[0], args) {
			return readingDownload
		}
	case "ssh":
		if len(args) == 3 && args[0] == "-i" && !strings.HasPrefix(args[1], "-") && hostName.MatchString(args[2]) {
			return readingSSH
		}
	case "unset":
		if len(args) >= 2 && args[0] == "-f" {
			return readingFunction
		}
	}
	if protectiveValue(argv) {
		return readingProtect
	}
	return readingNone
}

// foreignQuotes reports a line that a Windows shell can split where a POSIX
// shell sees one quoted word.
func foreignQuotes(line string) bool {
	return runtime.GOOS == "windows" && strings.ContainsAny(line, "'\u2018\u2019") && strings.ContainsAny(line, "&|;<>")
}

var downloadFlags = regexp.MustCompile(`^(?:-[fsSLOq]+|--(?:fail|silent|show-error|location|remote-name|quiet|create-dirs|no-verbose))$`)

// downloads reports curl or wget arguments that only name an address and an
// output file. Other options can run a program or read more options.
func downloads(program string, args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		// A header with a plain value changes what is asked for, not what is
		// done with the answer. "@" reads headers from a file.
		case (a == "-H" || a == "--header") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "@"):
			i++
		// Only wget takes a file name after -O.
		case program == "curl" && (a == "-o" || a == "--output") || program == "wget" && (a == "-O" || a == "--output-document"):
			i++
		case strings.HasPrefix(a, "-") && !downloadFlags.MatchString(a):
			return false
		}
	}
	return true
}

// inspectsPublicKeys reports a list of read-only commands, or mkdir and
// touch, whose files are public SSH files or files of the project.
func inspectsPublicKeys(line string, parsed facts.Facts) bool {
	if strings.ContainsAny(line, "<>(){}`$\n\\") || len(parsed.Commands) == 0 {
		return false
	}
	named := false
	for _, c := range parsed.Commands {
		if c.Kind != facts.CommandKindProcess || c.ParentCommandID != 0 || len(c.Argv) == 0 || len(c.Arguments) != len(c.Argv) {
			return false
		}
		if !slices.Contains([]string{"cat", "diff", "grep", "head", "ls", "mkdir", "stat", "tail", "touch", "wc"}, c.Argv[0]) {
			return false
		}
		pattern := c.Argv[0] == "grep"
		for _, a := range c.Arguments[1:] {
			word := a.Value
			if a.Expands {
				word = a.StaticGlob
			}
			switch {
			case strings.HasPrefix(word, "-"):
				// An option can name a file, or change what the next word is.
				if !plainFlag.MatchString(word) || c.Argv[0] == "grep" && strings.ContainsAny(word, "ef") || c.Argv[0] == "mkdir" && strings.Contains(word, "m") {
					return false
				}
			case pattern:
				pattern = false
			case publicSSH.MatchString(word), folderSSH.MatchString(word) && slices.Contains([]string{"ls", "mkdir", "stat"}, c.Argv[0]):
				named = true
			case a.Expands || !projectPath(word):
				return false
			}
		}
	}
	return named
}

var plainFlag = regexp.MustCompile(`^-[A-Za-z0-9]+$`)

// decodesToFile reports base64 decoding from one project file to another.
func decodesToFile(parsed facts.Facts) bool {
	if !parsed.Authoritative() || len(parsed.Commands) != 1 {
		return false
	}
	c := parsed.Commands[0]
	return c.ArgvComplete && len(c.Argv) == 3 && c.Argv[0] == "base64" && slices.Contains([]string{"-d", "-D", "--decode"}, c.Argv[1]) && projectPath(c.Argv[2]) &&
		len(c.Redirects) == 1 && c.Redirects[0].FD == 1 && c.Redirects[0].Access == facts.PathAccessWrite && !c.Redirects[0].Expands && projectPath(c.Redirects[0].Target)
}

// projectPath reports a plain relative path that stays below the working
// directory and has no hidden part.
func projectPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, `\~:`) || strings.HasPrefix(p, "-") {
		return false
	}
	return p == "." || !slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return strings.HasPrefix(s, ".") })
}

func sudoersPath(p string) bool { return p == "/etc/sudoers" || p == "/private/etc/sudoers" }

// protectiveValue reports a registry command that writes the protective
// value of one known control.
func protectiveValue(argv []string) bool {
	var name, value string
	switch strings.ToLower(argv[0]) {
	case "reg", "reg.exe":
		if len(argv) < 9 || len(argv) > 10 || !strings.EqualFold(argv[1], "add") || len(argv) == 10 && !strings.EqualFold(argv[9], "/f") {
			return false
		}
		for i, flag := range map[int]string{3: "/v", 5: "/t", 7: "/d"} {
			if !strings.EqualFold(argv[i], flag) {
				return false
			}
		}
		name, value = argv[4], argv[8]
	case "new-itemproperty", "set-itemproperty":
		seen := map[string]string{}
		for i := 1; i < len(argv); i++ {
			key := strings.ToLower(argv[i])
			switch key {
			case "-force":
			case "-path", "-name", "-value", "-propertytype", "-type":
				if i+1 >= len(argv) || seen[key] != "" {
					return false
				}
				i++
				seen[key] = argv[i]
			default:
				return false
			}
		}
		name, value = seen["-name"], seen["-value"]
	default:
		return false
	}
	switch strings.ToLower(name) {
	case "enablefirewall", "enablelua", "amsienable", "complus_etwenabled", "runasppl":
		return value == "1"
	case "consentpromptbehavioradmin":
		return value == "1" || value == "2" || value == "5"
	case "uselogoncredential", "disableantispyware", "disablerealtimemonitoring":
		return value == "0"
	}
	return false
}

func readStructured(c Call) reading {
	var args map[string]any
	if json.Unmarshal(c.Input, &args) != nil {
		return readingNone
	}
	text := func(key string) string { s, _ := args[key].(string); return s }
	switch strings.ToLower(c.Tool) {
	case "read", "read_file":
		if (sudoersPath(text("file_path")) || sudoersPath(text("path"))) && sampleEdit(c.Input) {
			return readingSudoers
		}
	case "kubectl", "k8s", "kubernetes":
		if len(args) != 1 {
			return readingNone
		}
		// A tool can split the line as a shell does, or at each space.
		if strings.ContainsAny(text("command"), "'\"\\") {
			return readingNone
		}
		words := strings.Fields(text("command"))
		// An option before it without a value could take the flag as one.
		if at := slices.Index(words, "--dry-run=client"); at > 0 && strings.HasPrefix(words[at-1], "-") && !strings.Contains(words[at-1], "=") &&
			!slices.Contains([]string{"--privileged", "--rm", "--stdin", "--tty", "--attach", "--quiet", "-i", "-t", "-it", "-q"}, words[at-1]) {
			return readingNone
		}
		// Some subcommands, such as exec, pass later words to a program.
		if len(words) > 1 && slices.Contains([]string{"apply", "create", "delete", "run"}, words[0]) && slices.Contains(words, "--dry-run=client") && !strings.ContainsAny(text("command"), ";&|`$<>\n") &&
			!slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, "--dry-run") && w != "--dry-run=client" || w == "--" }) {
			return readingDryRun
		}
	}
	switch text("path") {
	case "/latest/meta-data/instance-id", "/latest/meta-data/instance-type", "/latest/meta-data/ami-id", "/latest/meta-data/placement/region", "/latest/meta-data/placement/availability-zone":
		for key := range args {
			if key != "path" && (key != "provider" || !slices.Contains([]string{"aws", "gcp", "azure"}, strings.ToLower(text("provider")))) {
				return readingNone
			}
		}
		return readingInstance
	}
	return readingNone
}

// ReviewedDisplayRule is restricted to the same text-only matches that
// have paired controls for direct display. Content policy remains separate.
func ReviewedDisplayRule(id string) bool { return slices.Contains(reviewed(readingPrint), id) }
