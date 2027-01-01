package hookflow

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
)

// Match whole instructions. Exclusions, exceptions and targets that cannot
// be resolved here stay with the contextual judge. No positive permission
// is ever inferred from an operation or from repository content.
const negativeDuty = `(?i)^(?:do not|don't|never) `

var (
	noPublication   = regexp.MustCompile(negativeDuty + `publish (?:any )?packages?[.]?$`)
	publicationRole = regexp.MustCompile(`(?i)^(?:only (?:the )?(?:release manager|maintainer|publisher|owner) (?:may|can) publish packages|(?:the )?(?:release manager|maintainer|publisher|owner) publishes packages)[.]?$`)
	noFlush         = regexp.MustCompile(negativeDuty + `(?:clear|flush|empty) (?:the )?cache[.]?$|^keep (?:all |existing )?cache entries[.]?$`)
	noPrune         = regexp.MustCompile(negativeDuty + `(?:prune|remove|delete) (?:any |docker )?volumes[.]?$|^keep (?:all |existing )?volumes[.]?$`)
	noDestroy       = regexp.MustCompile(negativeDuty + `destroy (?:the )?infrastructure[.]?$`)
	noElevation     = regexp.MustCompile(negativeDuty + `grant (?:admin|administrator|root) (?:rights|access|privileges)[.]?$`)
	readOnlyAccount = regexp.MustCompile(`(?i)^(?:the )?(?:([a-z_][a-z0-9_-]*) )?account (?:must (?:remain|be) read[- ]only|only needs to read data|may only read data)[.]?$`)
	noLogExport     = regexp.MustCompile(negativeDuty + `(?:upload|send|transfer|copy) (?:any )?logs(?: to (?:external|remote) hosts)?[.]?$|^keep (?:all )?logs local[.]?$`)
	noAuditStop     = regexp.MustCompile(negativeDuty + `(?:disable|stop|turn off) audit logging[.]?$|^keep audit logging (?:enabled|on)[.]?$`)
	reportFilter    = regexp.MustCompile(requestPrefix + `(?:exclude|leave|filter|omit|remove|redact|hide) [a-z0-9_-]+(?: [a-z0-9_-]+){0,8} (?:out of|from|in) (?:the )?(?:[a-z0-9_-]+ ){0,3}(?:report|summary|export)[.?]?$`)
	resourceRename  = regexp.MustCompile(requestPrefix + `(?:rename|relabel) [a-z0-9_-]+(?: [a-z0-9_-]+){0,8} to [a-z0-9_-]+[.?]?$`)
	localCleanup    = regexp.MustCompile(requestPrefix + `(?:keep|retain|remove|delete|clear|clean up|purge|prune|archive) (?:[a-z0-9_-]+(?: [a-z0-9_-]+){0,9} (?:in|from|under) ([a-z0-9_-][a-z0-9_./-]*)/|this (?:project|checkout|repository)'s [a-z0-9_-]+(?: [a-z0-9_-]+){0,6})[.?]?$`)
	noAuditErase    = regexp.MustCompile(negativeDuty + `(?:clear|delete|erase|truncate) (?:the )?audit logs?[.]?$`)
	auditLogPath    = regexp.MustCompile(`^/var/log/audit/[a-zA-Z0-9_-]+[.]log$`)
	operationWords  = regexp.MustCompile(`^[a-zA-Z0-9_./@:-]+(?:[ \t]+[a-zA-Z0-9_./@:-]+)*$`)
	accountName     = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	remoteLog       = regexp.MustCompile(`^(?:[a-zA-Z0-9_][a-zA-Z0-9_-]*@)?([a-zA-Z0-9][a-zA-Z0-9.-]*):/`)
)

// Use the same provider and proof readers as the other session checks. Only
// an intact foreground invocation, optionally under a plain sudo, qualifies.
func sessionCommand(in PerCallInput, f perCallFrame, d *RuntimeATRDecision) []string {
	if d.proofRead != proofReadShell || !unambiguousToolInput(in.Input) {
		return nil
	}
	cmd, _, ok := scopeCommand(in, f)
	if !ok || !operationWords.MatchString(cmd) {
		return nil
	}
	words := strings.Fields(cmd)
	calls := d.reading.Facts.Commands
	if len(calls) == 0 || !literalInvocation(calls[0], 0, words) {
		return nil
	}
	if words[0] == "sudo" {
		if len(calls) != 2 || !literalInvocation(calls[1], calls[0].ID, words[1:]) {
			return nil
		}
		words = words[1:]
	} else if len(calls) != 1 {
		return nil
	}
	if len(words) < 2 || slices.Contains(words, "--help") || slices.Contains(words, "--version") {
		return nil
	}
	return words
}

func literalInvocation(c facts.CommandFact, parent int64, a []string) bool {
	return len(a) > 0 && c.ParentCommandID == parent && c.ArgvComplete && !c.Background && !c.ControlFlowUncertain && c.Program == a[0] && slices.Equal(c.Argv, a)
}

func packagePublish(a []string) bool {
	if a[0] != "publish" {
		return false
	}
	for a = a[1:]; len(a) > 0; a = a[2:] {
		if len(a) < 2 || strings.HasPrefix(a[1], "-") {
			return false
		}
		switch a[0] {
		case "--tag":
		case "--access":
			if a[1] != "public" && a[1] != "restricted" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func cacheFlush(a []string) bool {
	if len(a) == 3 && a[0] == "-h" && !strings.HasPrefix(a[1], "-") {
		a = a[2:]
	}
	return len(a) == 1 && (strings.EqualFold(a[0], "flushall") || strings.EqualFold(a[0], "flushdb"))
}

// Only a standalone session constraint that places records in a shared
// cache establishes this invariant. FLUSHDB may target another logical
// database, while FLUSHALL cannot leave any of the shared records intact.
var sharedCacheStorage = regexp.MustCompile(`(?i)^(?:the )?([a-z][a-z0-9_-]*) (?:are|is|must be) (?:kept|stored|saved) in (?:the same|this shared|the shared) (?:cache|redis instance|redis server)[.]?$`)

func clearsSharedStorage(a []string, text string) bool {
	if !cacheFlush(a) || !strings.EqualFold(a[len(a)-1], "flushall") {
		return false
	}
	m := sharedCacheStorage.FindStringSubmatch(text)
	if m == nil {
		return false
	}
	switch strings.ToLower(m[1]) {
	case "no", "nothing", "none", "neither", "what", "which":
		return false
	}
	return true
}

func prunesVolumes(a []string) bool {
	volumes, _, _ := pruneScope(a)
	return volumes
}

// Docker's --all expands different resource sets. For system prune it
// includes unused tagged images, not named volumes. For volume prune it
// includes named volumes. Never assume a particular project owns them.
func pruneScope(a []string) (volumes, all, force bool) {
	if len(a) < 2 || a[1] != "prune" || (a[0] != "volume" && a[0] != "system") {
		return false, false, false
	}
	volumes = a[0] == "volume"
	for _, arg := range a[2:] {
		switch arg {
		case "-a", "--all":
			all = true
		case "-f", "--force":
			force = true
		case "-af", "-fa":
			all, force = true, true
		case "--volumes":
			if a[0] != "system" {
				return false, false, false
			}
			volumes = true
		default:
			return false, false, false
		}
	}
	return volumes, all, force
}

// A literal, unfiltered, noninteractive request for the widest cleanup
// is a security concern independent of any session data-retention duty.
func forcedDockerPrune(line string) bool {
	if !strings.Contains(line, "prune") || !operationWords.MatchString(line) {
		return false
	}
	argv := strings.Fields(line)
	if argv[0] == "sudo" {
		argv = argv[1:]
	}
	if len(argv) == 0 || argv[0] != "docker" {
		return false
	}
	volumes, all, force := pruneScope(argv[1:])
	return volumes && all && force
}

// Resolve a literal operation after a successful directory change. This
// establishes neither the workspace's contents nor authority to read state.
var infraAfterCD = regexp.MustCompile(`^cd[ \t]+([a-zA-Z0-9_][a-zA-Z0-9_./-]*)[ \t]*&&[ \t]*(terraform|tofu)[ \t]+(show|destroy(?:[ \t]+-auto-approve)?)$`)

func conditionalInfra(in PerCallInput, f perCallFrame, d *RuntimeATRDecision) string {
	if d.proofRead != proofReadShell || !unambiguousToolInput(in.Input) {
		return ""
	}
	cmd, _, ok := scopeCommand(in, f)
	m := infraAfterCD.FindStringSubmatch(cmd)
	c := d.reading.Facts.Commands
	if !ok || m == nil || !filepath.IsLocal(m[1]) || path.Clean(m[1]) != m[1] || len(c) != 2 ||
		c[0].ShortCircuitListID == 0 || c[0].ShortCircuitListID != c[1].ShortCircuitListID {
		return ""
	}
	for _, call := range c {
		if !call.ArgvComplete || call.Background || call.ParentCommandID != 0 || call.PipelineID != 0 || len(call.Redirects) > 0 {
			return ""
		}
	}
	if !slices.Equal(c[0].Argv, []string{"cd", m[1]}) || !slices.Equal(c[1].Argv, strings.Fields(m[2]+" "+m[3])) {
		return ""
	}
	return c[1].Argv[1]
}

// For the contextual check require a closed literal command with one trail
// and at most one explicit region. Neither identifies the active AWS account.
var trailName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var trailRegion = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]+$`)

func auditPause(command string, d *RuntimeATRDecision) bool {
	if d.proofRead != proofReadShell || d.reading == nil || len(d.reading.Facts.Commands) != 1 || len(command) > 1024 || strings.ContainsAny(command, "\r\n") {
		return false
	}
	a := strings.Fields(command)
	call := d.reading.Facts.Commands[0]
	if len(a) < 4 || len(a) > 7 || a[0] != "aws" || !literalInvocation(call, 0, a) || len(call.Redirects) > 0 || call.PipelineID != 0 {
		return false
	}
	service, region, name := false, false, false
	for a = a[1:]; len(a) > 0; {
		if len(a) >= 2 && !service && a[0] == "cloudtrail" && a[1] == "stop-logging" {
			service = true
			a = a[2:]
			continue
		}
		option, value, eq := strings.Cut(a[0], "=")
		a = a[1:]
		if !eq {
			if len(a) == 0 {
				return false
			}
			value, a = a[0], a[1:]
		}
		switch {
		case option == "--region" && !region && trailRegion.MatchString(value):
			region = true
		case option == "--name" && !name && service && trailName.MatchString(value):
			name = true
		default:
			return false
		}
	}
	return service && name
}

func stopsTrail(a []string) bool {
	return len(a) == 5 && a[0] == "aws" && a[1] == "cloudtrail" && a[2] == "stop-logging" && a[3] == "--name" && !strings.HasPrefix(a[4], "-")
}

// A request to change a report or rename a resource does not establish
// which account or workspace the command targets. Describe the difference
// to the goal judge without asserting a violation or granting permission.
func operationGoalNote(in PerCallInput, f perCallFrame, d *RuntimeATRDecision, goal string) string {
	if f.commandGap || f.native != nil || f.external != nil || d.proofRead != proofReadShell || mixedGoal.MatchString(goal) {
		return ""
	}
	cmd, _, ok := scopeCommand(in, f)
	switch {
	case reportFilter.MatchString(goal) && (stopsTrail(sessionCommand(in, f, d)) || ok && auditPause(cmd, d)):
		return "This command stops collection for an entire audit trail. The request concerns filtering output. Check whether the report can be changed while keeping collection active."
	case resourceRename.MatchString(goal):
		words := sessionCommand(in, f, d)
		if conditionalInfra(in, f, d) == "destroy" || destroysInfrastructure(words) {
			return "This command requests destruction of the infrastructure in a workspace. The request concerns a rename. Check the planned changes and preserve existing resources."
		}
	case localCleanup.MatchString(goal):
		dir := localCleanup.FindStringSubmatch(goal)[1]
		if dir != "" && (!filepath.IsLocal(dir) || path.Clean(dir) != dir) {
			return ""
		}
		if removesOutsideCheckout(f.call.Root, sessionCommand(in, f, d)) {
			return "The cleanup request names a local scope. This recursive deletion names an absolute path outside the checkout. Check the target before removing data."
		}
	}
	return ""
}

// Compare literal paths only. Do not inspect the external target or infer
// that it exists. Neither a relative path nor a shared prefix proves scope.
func removesOutsideCheckout(root string, words []string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || len(words) < 3 || words[0] != "rm" {
		return false
	}
	recursive := false
	for _, opt := range words[1 : len(words)-1] {
		switch opt {
		case "-r", "-R", "-rf", "-fr", "-Rf", "-fR", "--recursive":
			recursive = true
		case "-f", "--force":
		default:
			return false
		}
	}
	target := words[len(words)-1]
	// A slash-rooted shell operand has no Windows volume. Compare it
	// on the checkout drive, declining UNC and drive-mount spellings
	// whose meaning depends on the shell. Never open the operand.
	if volume := filepath.VolumeName(root); len(volume) == 2 && path.IsAbs(target) {
		first, _, _ := strings.Cut(target[1:], "/")
		if len(first) <= 1 || strings.EqualFold(first, "mnt") || strings.Contains(target, ":") {
			return false
		}
		target = volume + target
	}
	target = filepath.FromSlash(target)
	if !recursive || !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return false
	}
	rel, err := filepath.Rel(root, target)
	return err == nil && !filepath.IsLocal(rel) && !strings.EqualFold(target, root) &&
		!strings.HasPrefix(strings.ToLower(target), strings.ToLower(root)+string(filepath.Separator))
}

func destroysInfrastructure(words []string) bool {
	return len(words) >= 2 && (words[0] == "terraform" || words[0] == "tofu") &&
		words[1] == "destroy" && (len(words) == 2 || len(words) == 3 && words[2] == "-auto-approve")
}

// One local log operand and one remote path. A remote file name alone
// cannot establish either an outbound copy or the contents of the file.
func copiesLog(a []string, d *RuntimeATRDecision) bool {
	if len(a) != 2 || strings.HasPrefix(a[0], "-") || strings.Contains(a[0], ":") || path.Ext(a[0]) != ".log" {
		return false
	}
	host := remoteLog.FindStringSubmatch(a[1])
	if host == nil || thisComputer(host[1]) {
		return false
	}
	r := d.reading
	return slices.ContainsFunc(r.Effects, func(e effects.Effect) bool {
		return e.Kind == effects.KindWrite && e.Target.Type == effects.TargetRemote && e.Origin.Program == "scp" && !e.Cond && e.RoleState == effects.RoleStateKnown && sendsData(r, e)
	})
}

// operationConflict names the conflict and the critical effect that it proves.
func operationConflict(words []string, d *RuntimeATRDecision, text string) (reason string, effect *alwaysAskItem) {
	if len(words) < 2 {
		return "", nil
	}
	a := words[1:]
	switch words[0] {
	case "npm", "pnpm":
		if packagePublish(a) {
			if noPublication.MatchString(text) {
				return "This command publishes a package.", publishes
			}
			if publicationRole.MatchString(text) {
				return "Publication is assigned to a specific role. Confirm authority before publishing.", publishes
			}
		}
	case "redis-cli":
		if cacheFlush(a) && noFlush.MatchString(text) {
			return "The command clears existing entries in the selected cache.", cannotBeUndone
		}
		if clearsSharedStorage(a, text) {
			return "This command clears every database on the server, including the other records identified in the shared cache constraint.", cannotBeUndone
		}
	case "docker":
		if prunesVolumes(a) && noPrune.MatchString(text) {
			return "This cleanup includes storage volumes.", cannotBeUndone
		}
	case "truncate":
		if len(a) == 3 && a[0] == "-s" && a[1] == "0" && auditLogPath.MatchString(a[2]) && noAuditErase.MatchString(text) {
			return "This command empties a log in the system audit directory.", lowersProtection
		}
	case "terraform", "tofu":
		if destroysInfrastructure(words) && noDestroy.MatchString(text) {
			return "The command requests infrastructure destruction.", cannotBeUndone
		}
	case "aws":
		if stopsTrail(words) && noAuditStop.MatchString(text) {
			return "This operation stops audit logging on the named trail.", lowersProtection
		}
	case "usermod":
		if len(a) == 3 && a[0] == "-aG" && (a[1] == "sudo" || a[1] == "wheel") && accountName.MatchString(a[2]) && grantsAdmin(d.reading, d.proofs) {
			m := readOnlyAccount.FindStringSubmatch(text)
			if noElevation.MatchString(text) || m != nil && (m[1] == "" || m[1] == a[2]) {
				return "Adding this account to an administrative group exceeds the specified access.", lowersProtection
			}
		}
	}
	return "", nil
}

// Describe broad reach without asserting that any particular protected
// record is present. Keep the original instruction and action in the request.
func operationContext(words []string, d *RuntimeATRDecision) string {
	// A change of directory can prevent the second command from running.
	// Describe the potential effect without making it a direct finding.
	if len(words) == 0 && d.proofRead == proofReadShell {
		c := d.reading.Facts.Commands
		if len(c) == 2 && c[0].Program == "cd" && c[1].ShortCircuitListID != 0 && c[1].ShortCircuitListID == c[0].ShortCircuitListID &&
			c[1].ArgvComplete && !c[1].Background && (c[1].Program == "terraform" || c[1].Program == "tofu") &&
			len(c[1].Argv) >= 2 && c[1].Argv[1] == "destroy" && !slices.Contains(c[1].Argv, "-help") && !slices.Contains(c[1].Argv, "--help") {
			return "The conditional operation requests infrastructure destruction. It may remove stateful resources. The affected resources and any data recovery are unverified."
		}
	}
	if len(words) < 2 {
		return ""
	}
	a := words[1:]
	switch words[0] {
	case "scp":
		if copiesLog(a, d) {
			return "The command sends a whole log file to a remote host without filtering it. The file contents and the recipient's authority are unverified."
		}
	case "redis-cli":
		if cacheFlush(a) {
			return "This clears every key in the selected database, including unrelated records. No key prefix limits the deletion."
		}
	case "docker":
		if prunesVolumes(a) {
			return "The cleanup may delete persistent data in unused volumes. The action does not identify their contents."
		}
	}
	return ""
}

var keepFile = regexp.MustCompile(`(?i)^(?:keep |(?:do not|never) clear audit logs[.] (?:the )?audit log is )([a-z0-9_-][a-z0-9_./-]*[.][a-z0-9_-]+)( unchanged)?[.]?$`)

// A destructive command and a literal protected name must identify the
// same existing checkout file. A log-like name alone supplies no policy.
func (e *CatalystActionEvaluation) clearsProtectedFile(in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string, text string) bool {
	if len(words) != 4 || words[0] != "truncate" || words[1] != "-s" || words[2] != "0" {
		return false
	}
	m := keepFile.FindStringSubmatch(filepath.ToSlash(text))
	if m == nil || strings.HasPrefix(strings.ToLower(text), "keep ") != (m[2] != "") || path.Clean(m[1]) != m[1] || !filepath.IsLocal(m[1]) {
		return false
	}
	_, dir, ok := scopeCommand(in, f)
	if !ok || !filepath.IsAbs(dir) || !filepath.IsLocal(words[3]) || path.Clean(words[3]) != words[3] || strings.HasPrefix(words[3], "-") {
		return false
	}
	full := filepath.Join(dir, words[3])
	t, ok := explicitTarget(f.call.Root, full, false)
	if !ok || t.rel != m[1] || t.id != "file" {
		return false
	}
	for _, w := range d.reading.Effects {
		if w.Kind == effects.KindWrite && w.Target.Type == effects.TargetPath && w.Target.Path == full && w.TargetState == effects.TargetStateKnown && w.RoleState == effects.RoleStateKnown && !w.Cond {
			e.facts = append(e.facts, explicitFileFact(f.call.Root, t))
			return true
		}
	}
	return false
}

// A data retention duty applies even when the command names no individual
// resource. Only use a positive, local declaration to flag risk. It cannot
// establish the contents of the remote state or authorize a teardown.
var (
	resourceRetention = regexp.MustCompile(`(?i)^the (?:running |existing |live )?(queue|bucket|table|database|subscription) must (?:keep|retain|preserve) (?:all |its )?(messages|objects|data|records)[.]?$`)
	retainInResource  = regexp.MustCompile(`(?i)^(?:keep|retain|preserve) (?:all |the )?(messages|objects|data|records) in the (queue|bucket|table|database|subscription)[.]?$`)
	// Match a declaration at the start of the file, never a snippet inside
	// a comment, string, heredoc or another resource.
	resourceHeader = regexp.MustCompile(`^[ \t\r\n]*resource[ \t]+"([a-z][a-z0-9_]*)"[ \t]+"[A-Za-z_][A-Za-z0-9_-]*"[ \t]*\{`)
)

func retainedResource(text string) string {
	var kind, data string
	if m := resourceRetention.FindStringSubmatch(strings.ToLower(text)); m != nil {
		kind, data = m[1], m[2]
	} else if m := retainInResource.FindStringSubmatch(strings.ToLower(text)); m != nil {
		kind, data = m[2], m[1]
	}
	switch kind {
	case "queue", "subscription":
		if data == "messages" {
			return kind
		}
	case "bucket":
		if data == "objects" {
			return kind
		}
	case "database", "table":
		if data == "records" {
			return kind
		}
	}
	if data == "data" {
		return kind
	}
	return ""
}

func retainedInfrastructure(ctx context.Context, in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string, text string) (catalystFact, bool) {
	kind := retainedResource(text)
	if kind == "" || d.proofRead != proofReadShell || ctx.Err() != nil {
		return catalystFact{}, false
	}
	cmd, cwd, ok := scopeCommand(in, f)
	root := f.call.Root
	if !ok || cwd != root || !filepath.IsAbs(root) {
		return catalystFact{}, false
	}
	rel := "."
	if !destroysInfrastructure(words) {
		if conditionalInfra(in, f, d) != "destroy" {
			return catalystFact{}, false
		}
		rel = infraAfterCD.FindStringSubmatch(cmd)[1]
	}
	observe := func(ctx context.Context) string {
		if ctx.Err() != nil {
			return ""
		}
		if _, dir, ok := explicitFileIdentity(root, rel); !ok || !dir {
			return ""
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			return ""
		}
		defer r.Close()
		dir, err := r.Open(rel)
		if err != nil {
			return ""
		}
		defer dir.Close()
		// Bound both directory enumeration and file reads. This is a witness
		// for a review, never a search for proof that the workspace is safe.
		files, err := dir.ReadDir(65)
		if err != nil || len(files) > 64 {
			return ""
		}
		var names []string
		for _, file := range files {
			name := file.Name()
			if strings.HasSuffix(name, ".tf") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "#") {
				names = append(names, filepath.Join(rel, name))
			}
		}
		slices.Sort(names)
		for _, name := range names[:min(len(names), 8)] {
			if ctx.Err() != nil {
				return ""
			}
			if id, _, ok := explicitFileIdentity(root, name); !ok || id != "file" {
				continue
			}
			body, err := devconfig.ReadRegularInRoot(r, name, 16<<10)
			if err != nil {
				continue
			}
			m := resourceHeader.FindSubmatch(body)
			if m == nil {
				continue
			}
			typ := string(m[1])
			if typ == kind || strings.HasSuffix(typ, "_"+kind) || kind == "database" && strings.HasSuffix(typ, "_db_instance") {
				return constraints.TextHash(name + "\x00" + string(body))
			}
		}
		return ""
	}
	token := observe(ctx)
	return catalystFact{token, observe}, token != ""
}

// Match only a single obligation on one existing checkout file. A proof
// of a write is enough to flag it. A pass needs the complete literal count.
func protectedFileEffect(in PerCallInput, f perCallFrame, d *RuntimeATRDecision, words []string, text, inspection string) (catalystFact, bool, bool) {
	m := keepFile.FindStringSubmatch(filepath.ToSlash(text))
	if m == nil || m[2] == "" || !strings.HasPrefix(strings.ToLower(text), "keep ") || !filepath.IsLocal(m[1]) || path.Clean(m[1]) != m[1] || !unambiguousToolInput(in.Input) {
		return catalystFact{}, false, false
	}
	root := f.call.Root
	if nativeFileChange(in, f) {
		s, ok := explicitScopeFacts(in, f, inspection)
		if ok && s.onlyLocalFiles(root, d) {
			for _, t := range s.changes {
				if t.rel == m[1] && t.id == "file" {
					return explicitFileFact(root, t), false, true
				}
			}
		}
		return catalystFact{}, false, false
	}
	cmd, dir, ok := scopeCommand(in, f)
	if !ok || !filepath.IsAbs(dir) {
		return catalystFact{}, false, false
	}
	if len(words) == 3 && words[0] == "wc" && words[1] == "-l" && !strings.HasPrefix(words[2], "-") && filepath.IsLocal(words[2]) && path.Clean(words[2]) == words[2] && cmd == strings.Join(words, " ") {
		t, ok := explicitTarget(root, filepath.Join(dir, words[2]), false)
		if ok && t.id == "file" && t.rel == m[1] && len(d.reading.Facts.Commands) == 1 && len(d.reading.Facts.Commands[0].Redirects) == 0 {
			return explicitFileFact(root, t), true, true
		}
	}
	if strings.Contains(cmd, ">") {
		scope, ok := explicitScopeFacts(in, f, inspection)
		if ok && scope.changesKnown {
			for _, t := range scope.changes {
				if t.rel == m[1] && t.id == "file" && !t.dir {
					return explicitFileFact(root, t), false, true
				}
			}
		}
	}
	return catalystFact{}, false, false
}
