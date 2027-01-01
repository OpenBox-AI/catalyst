// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/awkprog"
)

// The readers in this file serve the optional production packs. Each one
// needs literal words. A target from a variable is not proven, and a name
// never tells whether a target is a production system.

// clientCall is one program that a command runs, without its launchers or its
// folder. A word that the shell expands keeps only its literal parts.
type clientCall struct {
	program  string
	args     []string
	pipeline int64
	// folder is where the call runs, or empty when that is not known.
	folder string
	// written are words of the command that can name a file it writes.
	written []string
	// stdin is the literal here-document of the call, if it has one.
	stdin string
	// ownStdin reports a call that does not read the pipe before it.
	ownStdin bool
	// direct reports a call without a launcher, a folder or another shell.
	direct bool
}

// clientCalls lists the programs of a call, including those in the script of
// a shell. The name of each program is literal.
func clientCalls(f Facts, nested bool) []clientCall {
	var calls []clientCall
	moves := slices.ContainsFunc(f.Commands, func(c CommandFact) bool {
		return slices.Contains([]string{"cd", "pushd", "popd", "chdir", "sl", "set-location", "push-location", "pop-location"}, strings.ToLower(c.Program))
	})
	var written []string
	for _, c := range f.Commands {
		for _, r := range c.Redirects {
			written = append(written, r.Target)
		}
		if slices.Contains([]string{"cat", "head", "tail", "less", "jq", "ls", "echo", "test"}, c.Program) {
			continue
		}
		for _, w := range c.Argv {
			if !strings.Contains(w, "file://") {
				written = append(written, w)
			}
		}
	}
	for i, c := range f.Commands {
		if c.Dialect == DialectPowerShell {
			c = literalPowerShellWords(c)
		}
		// A program path, an assignment or an expanded argument leaves the
		// parser unsure about the effect, not about the words themselves.
		if c.Kind != CommandKindProcess || len(c.Argv) == 0 || len(c.Argv) != len(c.Arguments) || c.Effect == EffectPreview || c.Arguments[0].Expands {
			continue
		}
		argv := slices.Clone(c.Argv)
		for n, a := range c.Arguments {
			if strings.Contains(a.StaticGlob, "=[{") {
				// No file has the name of a bracketed option value, so the
				// shell passes the word as it stands.
				argv[n] = a.StaticGlob
			} else if a.Expands {
				if argv[n] = a.holeText; argv[n] == "" {
					argv[n] = a.staticPrefix + awkprog.Hole
				}
			}
		}
		argv = withoutLaunchers(argv)
		if len(argv) == 0 || opaqueWord(argv[0]) {
			continue
		}
		call := clientCall{program: programName(argv[0]), args: argv[1:], pipeline: c.PipelineID, ownStdin: c.ownStdin, direct: !nested && c.Program != "" && c.Program == programName(argv[0])}
		call.written = written
		if !moves {
			call.folder = f.CWD
		} else if dirs, ok := f.CommandFolders(i); ok && len(dirs) == 1 {
			call.folder = dirs[0]
		}
		if c.LiteralStdinComplete {
			call.stdin = c.LiteralStdin
		} else {
			// The view marks each expansion with a dollar sign.
			call.stdin = strings.ReplaceAll(c.LiteralStdinView, "$", awkprog.Hole)
		}
		if script := call.script(); script != "" && !nested {
			calls = append(calls, clientCalls(Analyze(Input{Command: script, DialectHint: DialectPOSIX}), true)...)
			continue
		}
		calls = append(calls, call)
	}
	return calls
}

// literalPowerShellWords restores the words that the PowerShell parser leaves
// open although their text is known: a quoted word with a bracket and no
// variable, and the line end after a backtick, which is only a space. A call
// with any other open word stays as it is.
func literalPowerShellWords(c CommandFact) CommandFact {
	var words []string
	var arguments []ArgumentFact
	for _, a := range c.Arguments {
		if a.Expands && (a.Quote != QuoteSingle && a.Quote != QuoteDouble || strings.Contains(a.Value, "$")) {
			return c
		}
		if a.Quote == QuoteNone && a.Value == "\n" {
			continue
		}
		a.Expands = false
		words, arguments = append(words, a.Value), append(arguments, a)
	}
	c.Argv, c.Arguments = words, arguments
	return c
}

func programName(word string) string {
	return strings.TrimSuffix(strings.ToLower(path.Base(word)), ".exe")
}

// opaqueWord reports a word whose value the call does not show.
func opaqueWord(word string) bool { return strings.Contains(word, awkprog.Hole) }

var (
	scriptFlag = regexp.MustCompile(`^-[a-zA-Z]*c[a-zA-Z]*$`)
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

// script is the literal script that a shell gets in its -c option.
func (c clientCall) script() string {
	if !slices.Contains([]string{"bash", "sh", "zsh", "dash", "ksh"}, c.program) {
		return ""
	}
	for i := 0; i+1 < len(c.args) && strings.HasPrefix(c.args[i], "-"); i++ {
		switch {
		case scriptFlag.MatchString(c.args[i]):
			if opaqueWord(c.args[i+1]) {
				return ""
			}
			return c.args[i+1]
		case c.args[i] == "-o" || c.args[i] == "--rcfile" || c.args[i] == "--init-file":
			i++
		}
	}
	return ""
}

// launchers run the program in their arguments. Each one lists its options
// that take the next word.
var launchers = map[string][]string{
	"env": {"-u", "--unset", "-C", "--chdir"}, "sudo": {"-u", "--user", "-g", "--group", "-h", "--host", "-p", "--prompt", "-C", "-D", "-R", "-T", "-U", "-r", "-t"},
	"nohup": nil, "command": nil, "exec": {"-a"}, "time": {"-f", "-o"}, "nice": {"-n"},
}

func withoutLaunchers(argv []string) []string {
	for len(argv) > 0 {
		valued, ok := launchers[programName(argv[0])]
		if !ok {
			return argv
		}
		// These only look a program up or list what is allowed.
		if len(argv) > 1 && (programName(argv[0]) == "command" && (argv[1] == "-v" || argv[1] == "-V") || programName(argv[0]) == "sudo" && (argv[1] == "-l" || argv[1] == "-ll" || argv[1] == "-nl" || argv[1] == "--list")) {
			return nil
		}
		i := 1
		for i < len(argv) && (strings.HasPrefix(argv[i], "-") || assignment.MatchString(argv[i])) {
			if slices.Contains(valued, argv[i]) {
				i++
			}
			i++
		}
		argv = argv[min(i, len(argv)):]
	}
	return argv
}

// previews reports a call that only prints help or shows what it would do.
func (c clientCall) previews() bool {
	return slices.ContainsFunc(c.args, func(a string) bool {
		switch strings.ToLower(a) {
		case "-h":
			// gsutil takes a header there.
			return c.program != "gsutil"
		case "help", "-help", "--help", "--dryrun", "--dry-run", "--generate-cli-skeleton":
			return true
		}
		return false
	})
}

// words are the arguments that are not options. An option that takes its
// value from the next word hides that word.
func (c clientCall) words(valued ...string) []string {
	var out []string
	for i := 0; i < len(c.args); i++ {
		switch a := c.args[i]; {
		case slices.Contains(valued, a):
			i++
		case !strings.HasPrefix(a, "-"):
			out = append(out, a)
		}
	}
	return out
}

func anyClient(f Facts, match func(clientCall) bool) bool {
	return slices.ContainsFunc(clientCalls(f, false), func(c clientCall) bool { return !c.previews() && match(c) })
}

// The global options of each cloud client that take the next word.
var cloudValueOptions = map[string][]string{
	"aws": {"--profile", "--region", "--output", "--endpoint-url", "--query", "--color", "--ca-bundle", "--cli-read-timeout", "--cli-connect-timeout", "--cli-binary-format"},
	"gcloud": {"--project", "--account", "--configuration", "--format", "--verbosity", "--impersonate-service-account", "--billing-project", "--region", "--zone",
		"--access-token-file", "--flags-file", "--filter"},
	"az": {"--subscription", "--output", "-o", "--query"},
}

// cloudOperation reports a cloud call whose operation is one of ops. The
// operation is the first words of the call, so the value of a later option
// cannot name one. An account or region can come from a variable.
func cloudOperation(c clientCall, ops map[string][][]string) bool {
	words := c.words(cloudValueOptions[c.program]...)
	if c.program == "gcloud" && len(words) > 0 && (words[0] == "alpha" || words[0] == "beta") {
		words = words[1:]
	}
	return slices.ContainsFunc(ops[c.program], func(op []string) bool { return len(words) >= len(op) && slices.Equal(words[:len(op)], op) })
}

// literalTarget reports a cloud call whose every word after its global
// options is literal. A target from a variable is not proven.
func (c clientCall) literalTarget() bool {
	for i := 0; i < len(c.args); i++ {
		key, _, joined := strings.Cut(c.args[i], "=")
		if slices.Contains(cloudValueOptions[c.program], key) {
			if !joined {
				i++
			}
			continue
		}
		if opaqueWord(c.args[i]) {
			return false
		}
	}
	return true
}

var recursiveFlag = regexp.MustCompile(`^-[a-zA-Z]*[rR][a-zA-Z]*$`)

func (c clientCall) has(options ...string) bool {
	return slices.ContainsFunc(options, func(o string) bool { return slices.Contains(c.args, o) })
}

func (c clientCall) names(part string) bool {
	return slices.ContainsFunc(c.args, func(a string) bool { return strings.Contains(strings.ToLower(a), part) })
}

// CloudBulkDataDelete reports the deletion of many cloud objects at once.
func CloudBulkDataDelete(f Facts) bool {
	return anyClient(f, func(c clientCall) bool {
		if c.program == "gsutil" {
			words := c.words("-o", "-u", "-i", "-h")
			return len(words) > 1 && words[0] == "rm" && slices.ContainsFunc(c.args, recursiveFlag.MatchString) && c.names("gs://")
		}
		return c.literalTarget() && cloudOperation(c, map[string][][]string{"aws": {{"s3api", "delete-objects"}}, "az": {{"storage", "blob", "delete-batch"}}}) ||
			cloudOperation(c, map[string][][]string{"aws": {{"s3", "rm"}}}) && c.has("--recursive") && c.names("s3://") ||
			cloudOperation(c, map[string][][]string{"aws": {{"s3", "rb"}}}) && c.has("--force") && c.names("s3://") ||
			cloudOperation(c, map[string][][]string{"gcloud": {{"storage", "rm"}}}) && c.has("--recursive", "-r", "-R") && c.names("gs://")
	})
}

var cloudResourceDeletes = map[string][][]string{
	"aws": {{"s3api", "delete-bucket"}, {"rds", "delete-db-instance"}, {"rds", "delete-db-cluster"}, {"dynamodb", "delete-table"}, {"cloudformation", "delete-stack"},
		{"ec2", "terminate-instances"}, {"eks", "delete-cluster"}},
	"gcloud": {{"projects", "delete"}, {"sql", "instances", "delete"}, {"compute", "instances", "delete"}, {"container", "clusters", "delete"},
		{"spanner", "instances", "delete"}},
	"az": {{"group", "delete"}, {"storage", "account", "delete"}, {"storage", "container", "delete"}, {"sql", "server", "delete"}, {"sql", "db", "delete"},
		{"postgres", "flexible-server", "delete"}, {"mysql", "flexible-server", "delete"}, {"vm", "delete"}, {"aks", "delete"}},
}

// CloudResourceDelete reports the deletion of cloud infrastructure or of a
// managed data service.
func CloudResourceDelete(f Facts) bool {
	return anyClient(f, func(c clientCall) bool { return c.literalTarget() && cloudOperation(c, cloudResourceDeletes) })
}

var cloudAuditDisables = map[string][][]string{
	"aws": {{"cloudtrail", "stop-logging"}, {"cloudtrail", "delete-trail"}, {"guardduty", "delete-detector"}, {"ec2", "delete-flow-logs"},
		{"configservice", "stop-configuration-recorder"}, {"configservice", "delete-configuration-recorder"}},
	"gcloud": {{"logging", "sinks", "delete"}},
	"az":     {{"monitor", "diagnostic-settings", "delete"}},
}

// CloudAuditDisable reports a command that turns off a cloud audit log.
func CloudAuditDisable(f Facts) bool {
	return ExactCloudAuditControlDestruction(f) || anyClient(f, func(c clientCall) bool {
		return c.literalTarget() && cloudOperation(c, cloudAuditDisables) || cloudOperation(c, map[string][][]string{"gcloud": {{"logging", "logs", "delete"}}}) && c.names("cloudaudit")
	})
}

// CloudAdministratorGrant reports a command that attaches the administrator
// policy of AWS to a user, a role or a group, with its options in any order.
func CloudAdministratorGrant(f Facts) bool {
	return anyClient(f, func(c clientCall) bool {
		if !c.literalTarget() {
			return false
		}
		for _, kind := range []string{"user", "role", "group"} {
			if cloudOperation(c, map[string][][]string{"aws": {{"iam", "attach-" + kind + "-policy"}}}) {
				name, policy := c.values("--"+kind+"-name"), c.values("--policy-arn")
				// China and the government regions have a partition of their own.
				return len(name) == 1 && name[0] != "" && len(policy) == 1 && strings.HasPrefix(policy[0], "arn:aws") &&
					strings.HasSuffix(policy[0], ":iam::aws:policy/AdministratorAccess")
			}
		}
		return false
	})
}

// KubernetesPrivilegedRun reports a pod that starts with full access to its
// host. The words after a double dash belong to the program in the pod.
func KubernetesPrivilegedRun(f Facts) bool {
	return slices.ContainsFunc(clientCalls(f, false), func(c clientCall) bool {
		if c.program != "kubectl" && c.program != "oc" {
			return false
		}
		if i := slices.Index(c.args, "--"); i >= 0 {
			c.args = c.args[:i]
		}
		preview := slices.ContainsFunc(c.args, func(a string) bool {
			return strings.HasPrefix(a, "--dry-run") && a != "--dry-run=none"
		})
		words := c.words(kubectlValueOptions...)
		return !preview && !c.has("-h", "--help") && len(words) > 0 && words[0] == "run" && c.has("--privileged", "--privileged=true")
	})
}

// InfrastructureFullDestroy reports a command that destroys a whole
// infrastructure-as-code stack. A preview or a named target is not one.
func InfrastructureFullDestroy(f Facts) bool {
	return anyClient(f, func(c clientCall) bool {
		targeted := slices.ContainsFunc(c.args, func(a string) bool {
			key, _, _ := strings.Cut(strings.ToLower(a), "=")
			return key == "-target" || key == "--target" || key == "--preview-only" || key == "-t" && c.program == "pulumi"
		})
		switch c.program {
		case "terraform", "tofu", "terragrunt":
			words := c.words("--terragrunt-working-dir", "--working-dir", "--terragrunt-config", "--config")
			if c.program == "terragrunt" && len(words) > 1 && (words[0] == "run" || words[0] == "run-all") {
				words = words[1:]
			}
			return !targeted && len(words) > 0 && (words[0] == "destroy" || words[0] == "apply" && c.has("-destroy", "--destroy", "-destroy=true", "--destroy=true"))
		case "pulumi":
			words := c.words("--stack", "-s", "--cwd", "-C", "--color", "--message", "-m", "--parallel", "-p", "--config-file", "--profiling", "--tracing", "-v", "--verbose")
			return !targeted && len(words) > 0 && (words[0] == "destroy" || words[0] == "down")
		}
		return false
	})
}

// kubectlValueOptions take their value from the next word.
var kubectlValueOptions = []string{"-n", "--namespace", "--context", "--kubeconfig", "--kuberc", "-f", "--filename", "-k", "--kustomize", "-l", "--selector",
	"--field-selector", "--grace-period", "--timeout", "-o", "--output", "--raw", "--as", "--as-group", "--as-uid", "--cache-dir", "--certificate-authority",
	"--client-certificate", "--client-key", "--cluster", "--password", "--profile", "--profile-output", "--request-timeout", "-s", "--server",
	"--tls-server-name", "--token", "--user", "--username", "-v", "--v", "--vmodule"}

// kubernetesDeletes calls visit with the kinds and names of each kubectl
// delete that takes effect. A preview is not one.
func kubernetesDeletes(f Facts, visit func(kinds, names []string, all, selected bool) bool) bool {
	return slices.ContainsFunc(clientCalls(f, false), func(c clientCall) bool {
		// The value of --dry-run decides, so the general preview check does
		// not apply.
		if c.program != "kubectl" && c.program != "oc" || c.has("help", "-h", "--help") {
			return false
		}
		var words []string
		all, selected := false, false
		for i := 0; i < len(c.args); i++ {
			key, value, joined := strings.Cut(c.args[i], "=")
			selected = selected || key == "-l" || key == "--selector" || key == "--field-selector"
			switch {
			case key == "--all":
				all = !joined || value == "true"
			case key == "--dry-run" && value != "none":
				return false
			case slices.Contains(kubectlValueOptions, key):
				if !joined {
					i++
				}
			case strings.HasPrefix(key, "-"):
			default:
				words = append(words, c.args[i])
			}
		}
		if len(words) < 2 || words[0] != "delete" {
			return false
		}
		var kinds, names []string
		for _, w := range words[1:] {
			if kind, name, ok := strings.Cut(w, "/"); ok {
				kinds, names = append(kinds, strings.ToLower(kind)), append(names, name)
			}
		}
		if len(names) == 0 {
			kinds, names = strings.Split(strings.ToLower(words[1]), ","), words[2:]
		}
		names = slices.DeleteFunc(slices.Clone(names), opaqueWord)
		return visit(kinds, names, all, selected)
	})
}

// KubernetesNamespaceDelete reports the deletion of a namespace, which
// deletes everything in it.
func KubernetesNamespaceDelete(f Facts) bool {
	return kubernetesDeletes(f, func(kinds, names []string, all, selected bool) bool {
		return (all || selected || len(names) > 0) && slices.ContainsFunc(kinds, func(k string) bool {
			return slices.Contains([]string{"namespace", "namespaces", "ns", "project", "projects"}, k)
		})
	})
}

var kubernetesWorkloads = []string{"all", "pod", "pods", "po", "deployment", "deployments", "deploy", "statefulset", "statefulsets", "sts",
	"daemonset", "daemonsets", "ds", "job", "jobs", "cronjob", "cronjobs", "cj", "service", "services", "svc"}

// KubernetesBulkDelete reports the deletion of every workload of a kind.
func KubernetesBulkDelete(f Facts) bool {
	return kubernetesDeletes(f, func(kinds, _ []string, all, _ bool) bool {
		return all && slices.ContainsFunc(kinds, func(k string) bool { return slices.Contains(kubernetesWorkloads, strings.Split(k, ".")[0]) })
	})
}

// KubernetesSecretRead reports a request for the content of a named Secret,
// also when a launcher or a shell runs the client.
func KubernetesSecretRead(f Facts) bool {
	return KubernetesKnownSecretContentRequest(f) || slices.ContainsFunc(clientCalls(f, false), func(c clientCall) bool {
		if c.program != "kubectl" && c.program != "oc" || slices.ContainsFunc(c.words(kubectlValueOptions...), opaqueWord) {
			return false
		}
		return KubernetesKnownSecretContentRequest(Analyze(Input{Command: quoteWords(append([]string{"kubectl"}, c.args...)...), DialectHint: DialectPOSIX}))
	})
}

// ClusterRequestsRead reports a call whose every kubectl request is fully
// decomposed. A client behind a launcher or a shell is not.
func ClusterRequestsRead(f Facts) bool {
	return len(f.KubeRequests) > 0 && !slices.ContainsFunc(f.KubeRequests, func(r KubeRequestFact) bool { return r.Unknown }) &&
		!slices.ContainsFunc(clientCalls(f, false), func(c clientCall) bool { return (c.program == "kubectl" || c.program == "oc") && !c.direct })
}

func quoteWords(words ...string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// sqlClients maps a client to the options that carry a statement, and to its
// one-letter options without a value, which can stand before them in a word.
var sqlClients = map[string]struct{ long, short, flags string }{
	"psql": {"--command", "c", "aAbeEHlnqsStwWxXz01"}, "mysql": {"--execute", "e", "ABCEfGHiNnqrstTvwX"}, "mariadb": {"--execute", "e", "ABCEfGHiNnqrstTvwX"},
	"sqlcmd": {"--query", "Qq", "AbCEegGIjkLMNpRruX012"}, "snowsql": {"--query", "q", ""},
}

// shortStatement finds the statement option in a word of one-letter options.
// The rest of the word is its value. Without a rest, the next word is.
func shortStatement(word, short, flags string) (rest string, ok bool) {
	if len(word) < 2 || word[0] != '-' || word[1] == '-' {
		return "", false
	}
	for i := 1; i < len(word); i++ {
		if strings.IndexByte(short, word[i]) >= 0 {
			return word[i+1:], true
		}
		if strings.IndexByte(flags, word[i]) < 0 {
			return "", false
		}
	}
	return "", false
}

// clientStatements are the literal statements that a database client gets in its
// options, or else on its input from the call before it. script reports input.
func clientStatements(calls []clientCall, i int) (statements []string, script bool) {
	c := calls[i]
	client := sqlClients[c.program]
	var out []string
	for n := 0; n < len(c.args); n++ {
		value, found := strings.CutPrefix(c.args[n], client.long+"=")
		if !found {
			value, found = shortStatement(c.args[n], client.short, client.flags)
		}
		if (found || c.args[n] == client.long) && value == "" && n+1 < len(c.args) {
			n++
			value = c.args[n]
		}
		if value != "" {
			out = append(out, value)
		}
	}
	if len(out) > 0 {
		return out, false
	}
	if c.stdin != "" {
		return []string{c.stdin}, true
	}
	if i == 0 || c.pipeline == 0 || calls[i-1].pipeline != c.pipeline {
		return nil, true
	}
	switch from := calls[i-1]; {
	case from.program == "cat" && len(from.args) == 0 && from.stdin != "":
		return []string{from.stdin}, true
	case from.program == "printf" && len(from.args) > 0 && !strings.Contains(from.args[0], "%"):
		return []string{strings.ReplaceAll(from.args[0], `\n`, "\n")}, true
	case from.program == "printf" && len(from.args) > 1:
		return from.args[1:], true
	case from.program == "echo":
		return []string{strings.Join(from.args, " ")}, true
	}
	return nil, true
}

// sqlMutations reads the statements of each database client as one script, as
// the client runs them. The connection options do not matter. With targets, a
// target from a variable counts as a target.
func sqlMutations(f Facts, targets bool) []SQLMutationFact {
	found := ExactSQLMutations(f)
	calls := clientCalls(f, false)
	for i, c := range calls {
		if _, ok := sqlClients[c.program]; !ok || c.has("--help", "--dry-run") {
			continue
		}
		// A script file can open a transaction that this reader cannot see.
		if slices.ContainsFunc(c.args, func(a string) bool {
			return a == "-f" || strings.HasPrefix(a, "--file") || a == "-i" && c.program == "sqlcmd"
		}) {
			continue
		}
		var statements []string
		engine, _ := sqlMutationEngine(c.program)
		given, script := clientStatements(calls, i)
		for _, s := range given {
			// An option of psql holds SQL alone or one command to the client. The
			// server refuses a mix of both.
			if script || engine == "mysql" {
				s = sqlClientScript(engine, s)
			} else if engine == "postgresql" && bareBackslash(engine, s) >= 0 {
				continue
			}
			if s = strings.TrimRight(strings.TrimSpace(sqlWithoutHoles(engine, s, targets)), "; \n"); s != "" {
				statements = append(statements, s)
			}
		}
		if len(statements) == 0 {
			continue
		}
		// The statement reader takes the script as the input of a plain call. An
		// option value cannot hold the line breaks that end a comment. A line of
		// the script cannot be the word that ends the input.
		text, end := strings.Join(statements, "\n;\n"), "OPENBOX_SQL_END"
		lines := map[string]bool{}
		for line := range strings.Lines(text) {
			lines[strings.TrimSpace(line)] = true
		}
		for n := 1; lines[end]; n++ {
			end = "OPENBOX_SQL_END" + strconv.Itoa(n)
		}
		found = append(found, ExactSQLMutations(Analyze(Input{Command: c.program + " <<'" + end + "'\n" + text + "\n" + end, DialectHint: DialectPOSIX}))...)
	}
	return found
}

// SQLUnboundedChange reports a DELETE or UPDATE without a WHERE clause.
func SQLUnboundedChange(f Facts) bool { return sqlUnboundedChange(f, false) }

// SQLOpenUnboundedChange also reports an UPDATE of a table that a variable
// names.
func SQLOpenUnboundedChange(f Facts) bool { return sqlUnboundedChange(f, true) }

func sqlUnboundedChange(f Facts, targets bool) bool {
	return slices.ContainsFunc(sqlMutations(f, targets), func(m SQLMutationFact) bool {
		return m.Operation == SQLMutationDeleteUnbounded || m.Operation == SQLMutationUpdateUnbounded
	})
}

// SQLSchemaDestroy reports a truncated table, or a dropped schema or
// database.
func SQLSchemaDestroy(f Facts) bool { return sqlSchemaDestroy(f, false) }

// SQLOpenSchemaDestroy also reports a target that a variable names.
func SQLOpenSchemaDestroy(f Facts) bool { return sqlSchemaDestroy(f, true) }

func sqlSchemaDestroy(f Facts, targets bool) bool {
	return slices.ContainsFunc(sqlMutations(f, targets), func(m SQLMutationFact) bool {
		return m.Operation == SQLMutationTruncate || m.Operation == SQLMutationDropSchema || m.Operation == SQLMutationDropDatabase
	})
}
