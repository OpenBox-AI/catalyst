// Package model holds the types shared by the daemon, the CLI and the app. Their JSON form is
// the wire format and the on-disk format, so field names are stable.
package model

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

// Resource kinds the sweeper knows how to find and act on.
const (
	RKCluster    = "kind-cluster"
	RKContainers = "containers"
	RKSimulator  = "simulator"
	RKGradle     = "gradle-daemon"
	RKServer     = "server"
	RKEmulator   = "android-emulator"
	RKVM         = "vm"
	RKModel      = "model-server"
	RKDatabase   = "database"
	RKBrowser    = "headless-browser"
	// RKLeftover is a process an agent started that kept running after the agent exited:
	// re-parented to launchd, with no known kind. Found by the collector, not by discovery.
	RKLeftover = "leftover-process"
	// RKStaleAgent is an agent process with no terminal or app above it that has not been
	// heard from in hours. Only ever asked about: it may be someone's tmux session.
	RKStaleAgent = "stale-agent"
	// RKDockerVM is Docker Desktop's Linux VM itself. Containers that stop free memory inside
	// it, and the VM keeps much of it; only restarting Docker gives it all back to macOS. It
	// comes back by itself (with the engine), so it is never restored, and it is restarted only
	// when nothing uses Docker.
	RKDockerVM = "docker-vm"
	// RKXcodeHelper is one of Xcode's helpers (SourceKitService, the build service,
	// sourcekit-lsp) grown large and left idle. Xcode starts it again when it needs it.
	RKXcodeHelper = "xcode-helper"
	// RKProcess is a plain process OpenBox acts on only because it was flagged as leaking and
	// you said to stop it. Never discovered as a resource.
	RKProcess = "process"
)

// Lease kinds.
const (
	KCluster     = "cluster"
	KCompose     = "compose"
	KDockerBuild = "docker-build"
	KCargoBuild  = "cargo-build"
	KGradle      = "gradle"
	KXcodeBuild  = "xcode-build"
	KSimulator   = "simulator"
	KEmulator    = "emulator"
	KVM          = "vm"
	KModel       = "model"
	KLoadtest    = "loadtest"
	KServer      = "server"
	KBrowser     = "browser"
	KHeavy       = "heavy" // inferred from process-tree growth, not from the command text
)

// BuildKinds are leases for one command: released when the tool call returns.
var BuildKinds = map[string]bool{KDockerBuild: true, KCargoBuild: true, KGradle: true, KXcodeBuild: true, KLoadtest: true, KHeavy: true}

// DiskKinds write images, layers or build output; they need free disk.
var DiskKinds = map[string]bool{KCluster: true, KCompose: true, KDockerBuild: true, KCargoBuild: true, KGradle: true,
	KXcodeBuild: true, KEmulator: true, KVM: true, KModel: true}

// CPUKinds are refused while the machine is already saturated.
var CPUKinds = map[string]bool{KDockerBuild: true, KCargoBuild: true, KGradle: true, KXcodeBuild: true, KLoadtest: true, KHeavy: true}

// LeaseToResource says which discovered resource kind a lease kind produces.
var LeaseToResource = map[string]string{
	KCluster: RKCluster, KCompose: RKContainers, KGradle: RKGradle, KSimulator: RKSimulator, KServer: RKServer,
	KEmulator: RKEmulator, KVM: RKVM, KModel: RKModel, KBrowser: RKBrowser,
}

// ResourceToLease is the lease kind for an unleased resource attributed to a session.
var ResourceToLease = map[string]string{
	RKCluster: KCluster, RKContainers: KCompose, RKGradle: KGradle, RKSimulator: KSimulator, RKServer: KServer,
	RKEmulator: KEmulator, RKVM: KVM, RKModel: KModel, RKDatabase: KServer, RKBrowser: KBrowser,
}

// AllKinds lists the lease kinds an agent may ask for, for help text and validation.
var AllKinds = []string{KCluster, KCompose, KDockerBuild, KCargoBuild, KGradle, KXcodeBuild, KSimulator, KEmulator,
	KVM, KModel, KLoadtest, KServer, KBrowser}

type Resource struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Source     string   `json:"source"` // which discovery source found it: docker, simctl, procs
	Name       string   `json:"name"`
	Detail     string   `json:"detail"`
	MemMB      float64  `json:"mem_mb"`
	Containers []string `json:"containers,omitempty"`
	PID        int      `json:"pid,omitempty"`
	// ProcStart is when the process at PID started. A PID is reused once its process exits:
	// a signal goes only to a process that still started at this time.
	ProcStart   time.Time  `json:"proc_start,omitempty"`
	UDID        string     `json:"udid,omitempty"`
	Cwd         string     `json:"cwd,omitempty"` // where its process runs, when known
	FirstSeen   time.Time  `json:"first_seen"`
	LeaseID     string     `json:"lease_id,omitempty"`
	OrphanSince *time.Time `json:"orphan_since,omitempty"`
	// Unasked is an unclaimed spell that began in dry run: nobody was asked about it, so turning
	// automatic stops on starts its question and its grace period again.
	Unasked    bool       `json:"unasked,omitempty"`
	Pinned     bool       `json:"pinned,omitempty"`
	Ports      []string   `json:"ports,omitempty"`       // host TCP ports it listens on or publishes
	CPU        float64    `json:"cpu,omitempty"`         // percent, where measured
	NetBytes   float64    `json:"net_bytes,omitempty"`   // cumulative network bytes, for containers
	LastActive time.Time  `json:"last_active,omitempty"` // last sign of use seen by the sweeper
	StartedBy  string     `json:"started_by,omitempty"`  // session that started it, when known
	PausedAt   *time.Time `json:"paused_at,omitempty"`   // frozen since then, not yet stopped
	Urgent     bool       `json:"urgent,omitempty"`      // a blocked request needs its memory: stop, do not freeze
	// PreparedFor is the prediction it was paused ahead of (an ID the daemon keeps), and
	// PreparedUntil when it is resumed if that does not change. A pause made on a prediction is
	// never followed by a stop on the same prediction (see manager/prepare.go).
	PreparedFor   string     `json:"prepared_for,omitempty"`
	PreparedUntil *time.Time `json:"prepared_until,omitempty"`
	// NextStep is what OpenBox will do to it if nothing changes ("pause" or "stop"), at NextAt,
	// after a wait that began at NextFrom; NextDry: in dry run, it only would. Worked out on each
	// sweep from the same timing the decision uses, so what the app counts down to is what
	// happens. Empty: nothing is coming (held, pinned, yours, a VM, an app...).
	NextStep string     `json:"next_step,omitempty"`
	NextAt   *time.Time `json:"next_at,omitempty"`
	NextFrom *time.Time `json:"next_from,omitempty"`
	NextDry  bool       `json:"next_dry,omitempty"`
	// Unseen is the time its source last failed to answer (Docker hung): what is shown is the
	// last view, not the current one, and nothing is paused, stopped or counted on from it.
	Unseen  *time.Time `json:"unseen,omitempty"`
	Restart string     `json:"restart,omitempty"` // how to bring it back after a stop
	// RestartBlocked says why you could not restart it now (something runs in it), for what
	// comes back by itself: the app offers Restart exactly when it is "". Worked out each sweep.
	// For a leftover or a dev server a status says here why Restore would not work.
	RestartBlocked string `json:"restart_blocked,omitempty"`
	// Owner is the session that started or last held it, once that session is gone, and
	// OwnerGoneAt when it went: the collector's strongest evidence that nobody needs it.
	Owner       string     `json:"owner,omitempty"`
	OwnerGoneAt *time.Time `json:"owner_gone_at,omitempty"`
	// AskOnly: never paused or stopped by OpenBox, only asked about (an app an agent happened
	// to launch, such as Docker Desktop; an agent process).
	AskOnly bool `json:"ask_only,omitempty"`
	// ReleasedIdle: its lease was released because its holder let it sit idle and did not
	// answer (the idle_lease auto-stop level).
	ReleasedIdle bool `json:"released_idle,omitempty"`
	// RestartArgv, RestartEnv and Cwd are how a stopped leftover is started again: the
	// command, the variables a restart keeps (SplitEnv) and the directory it was running with.
	// Only OpenBox uses them, so a status never carries the first two (ForStatus).
	RestartArgv []string `json:"restart_argv,omitempty"`
	RestartEnv  []string `json:"restart_env,omitempty"`
	// RestartWithout names the variables it had that a restart does not give it. Never a value.
	RestartWithout []string `json:"restart_without,omitempty"`
}

// ForStatus is r as a status shows it: without its command line and environment.
func (r Resource) ForStatus() Resource {
	r.RestartArgv, r.RestartEnv = nil, nil
	return r
}

// restartVars are the variables a program is given again: where to find programs and files, the
// locale, and the usual switches of a dev server. A list of what is safe, because a credential
// can have any name.
var restartVars = map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "PWD": true,
	"TMPDIR": true, "TMP": true, "TEMP": true, "LANG": true, "LANGUAGE": true, "TZ": true, "TERM": true, "NO_COLOR": true, "FORCE_COLOR": true,
	"PORT": true, "HOST": true, "HOSTNAME": true, "CI": true, "DEBUG": true, "NODE_ENV": true, "NODE_OPTIONS": true, "RAILS_ENV": true,
	"RACK_ENV": true, "APP_ENV": true, "GO_ENV": true, "MIX_ENV": true, "FLASK_ENV": true, "FLASK_APP": true, "FLASK_DEBUG": true,
	"DJANGO_SETTINGS_MODULE": true, "PYTHONUNBUFFERED": true, "npm_package_name": true, "npm_package_version": true, "npm_package_json": true, "HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "http_proxy": true, "https_proxy": true, "no_proxy": true,
	"NODE_EXTRA_CA_CERTS": true, "SSL_CERT_FILE": true, "VIRTUAL_ENV": true, "CONDA_PREFIX": true, "GOPATH": true, "GEM_PATH": true}

// MayKeepEnv reports a variable SplitEnv can keep, by its name and first letter alone: cheap
// enough for every variable of every process. A name such as NVM_DIR or JAVA_HOME is a folder,
// kept only when its value is an absolute path.
func MayKeepEnv(k, v string) bool {
	if restartVars[k] || strings.HasPrefix(k, "LC_") {
		return true
	}
	// A path can be the secret itself (WEBHOOK_SECRET_PATH=/hook/9f3c).
	for _, w := range []string{"SECRET", "TOKEN", "PASS", "CREDENTIAL", "AUTH", "KEY", "COOKIE", "SESSION", "PRIVATE", "HOOK"} {
		if strings.Contains(k, w) {
			return false
		}
	}
	return strings.HasPrefix(v, "/") && (k == "PYTHONPATH" || strings.HasSuffix(k, "_HOME") || strings.HasSuffix(k, "_ROOT") ||
		strings.HasSuffix(k, "_DIR") || strings.HasSuffix(k, "_DIRS") || strings.HasSuffix(k, "_PATH"))
}

// shellVars are what a shell, terminal, package manager or agent sets for itself: not kept, and
// not worth naming as missing.
var shellVars = regexp.MustCompile(`^(_|__CF\w*|OLDPWD|SHLVL|TERM_(PROGRAM|PROGRAM_VERSION|SESSION_ID)|COLORTERM|ITERM_(PROFILE|SESSION_ID)|XPC_(FLAGS|SERVICE_NAME)|SSH_(AUTH_SOCK|AGENT_PID|CLIENT|CONNECTION|TTY)|DBUS_SESSION_BUS_ADDRESS|VSCODE_(GIT|IPC)_\w*|LS_?COLORS|LESS|LESSOPEN|LESSCLOSE|PAGER|EDITOR|VISUAL|npm_(lifecycle|command|execpath|node_execpath|config_(user_agent|local_prefix|prefix|cache|globalconfig|userconfig|init_module|noproxy|node_gyp|global_prefix|npm_version))\w*|INIT_CWD|COMMAND_MODE|SECURITYSESSIONID|LaunchInstanceID|CLAUDECODE|CLAUDE_(CODE_(SESSION_ID|ENTRYPOINT)|PID)|CODEX_(THREAD_ID|SANDBOX\w*|CI)|AI_AGENT|OPENBOX_\w*)$`)

// SplitEnv splits an environment (KEY=VALUE) into what a restart keeps and the names of what it
// leaves out. No value of a variable that is left out goes further than this.
func SplitEnv(env []string) (kept, without []string) {
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		switch {
		case !ok || k == "":
		case MayKeepEnv(k, v) && !HasCredential(v):
			kept = append(kept, kv)
		default:
			without = append(without, k)
		}
	}
	return kept, WorthNaming(without)
}

// WorthNaming is names without what a shell, terminal, package manager or agent sets for itself.
func WorthNaming(names []string) []string {
	var out []string
	for _, n := range names {
		if !shellVars.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// SortWithout orders the names of variables a restart leaves out: credentials and addresses, which
// a program most likely needs, before the rest.
func SortWithout(names []string) {
	first := make(map[string]bool, len(names))
	for _, n := range names {
		low := strings.ToLower(n)
		first[n] = strings.HasSuffix(low, "_url") || strings.HasSuffix(low, "_uri") || strings.HasSuffix(low, "_dsn") || namesSecret(low, "x")
	}
	slices.SortFunc(names, func(a, b string) int {
		if first[a] != first[b] {
			if first[a] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
}

// WithoutNote says which variables a restart leaves out, or "".
func WithoutNote(names []string) string {
	if len(names) == 0 {
		return ""
	}
	list := strings.Join(names, ", ")
	if n := 8; len(names) > n {
		list = fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
	}
	return "It starts without these variables, which OpenBox does not keep: " + list + ". If it needs one, start it yourself."
}

// SplitArgv is the command a restart keeps: argv, or nil when it holds a credential, since that
// is not written down either.
func SplitArgv(argv []string) []string {
	for i, arg := range argv {
		if HasCredential(arg) || i+1 < len(argv) && strings.HasPrefix(arg, "-") && !anotherOption(argv[i+1]) && namesSecret(arg, argv[i+1]) {
			return nil
		}
	}
	return argv
}

// anotherOption reports a word after an option that is the next option, not its value.
func anotherOption(word string) bool {
	return strings.HasPrefix(word, "--") || strings.HasPrefix(word, "-") && len(word) <= 2
}

// Hidden replaces a credential in a command line.
const Hidden = "[hidden]"

var (
	// A password or a long token before the host of an address.
	urlCredential = regexp.MustCompile(`(://)(?:[^\s/?#:@\[]*:[^\s/?#@]+|[^\s/?#:@]{20,})@`)
	// The same, where the text was cut before the host.
	cutCredential = regexp.MustCompile(`(://[^\s/?#:@]*:)([^\s/?#@]*[^\s/?#@\d…][^\s/?#@]*|\d{6,}…?)$`)
	// A credential known by its own form.
	knownToken = regexp.MustCompile(`(?i:\bbearer|authorization:\s*basic)\s+[\w.~+/=-]{8,}|\b(?:gh[pousr]_[A-Za-z0-9]{8,}|github_pat_\w{8,}|glpat-[\w-]{8,}|xox[abprs]-[\w-]{8,}|sk-[\w-]{16,}|[sr]k_(?:live|test)_\w{8,}|(?:AKIA|ASIA)[A-Z0-9]{12,})`)
	// A password with a / in it, before the host of an address.
	slashCredential = regexp.MustCompile(`(\w+)(://[^\s/?#:@\[]*:)([^\s?#@]+)@`)
	portOnly        = regexp.MustCompile(`^\d{1,5}/`)
	// A name and what separates it from its value: name=, name: or --name.
	named = regexp.MustCompile(`([\w.-]+)(["']?(?:=|:\s?)|\s+)`)

	secretEnding = regexp.MustCompile(`(password|passwd|passphrase|pass|pwd|secret|credentials?|token|jwt|secretkeybase|(api|access|private|secret|encryption|signing|auth)key)$`)
	plainEnding  = regexp.MustCompile(`(bypass|compass|(sort|primary|foreign|partition|shard|group|order|index|cache|public)key)$`)
	plainValue   = regexp.MustCompile(`(?i)^(true|false|none|null|yes|no|on|off|auto)?$`)
	authMode     = regexp.MustCompile(`(?i)^(basic|digest|bearer|oauth2?|oidc|jwt|token|password|cookie|session|local|github|google|ntlm|negotiate|any)$`)
	smallNumber  = regexp.MustCompile(`^\d{1,6}$`)
	nameParts    = regexp.MustCompile(`[-_.]+`)
)

// namesSecret reports a name whose value is a credential. A file, as in --key server.key, is not one.
func namesSecret(name, value string) bool {
	parts := nameParts.Split(strings.ToLower(strings.TrimLeft(name, "-")), -1)
	whole, last := strings.Join(parts, ""), parts[len(parts)-1]
	if parts[0] == "no" || plainEnding.MatchString(whole) || !secretEnding.MatchString(whole) && last != "pat" && last != "key" && last != "auth" {
		return false
	}
	value = strings.Trim(value, `"'`)
	guarded := whole != "pwd" && (strings.HasSuffix(whole, "pwd") || strings.Contains(last, "pass"))
	switch {
	case plainValue.MatchString(value), last == "auth" && authMode.MatchString(value),
		!guarded && smallNumber.MatchString(value), whole == "pass" && len(value) == 1: // --max-token 4096, ffmpeg -pass 1
		return false
	case guarded:
		return true
	case strings.HasPrefix(value, "/"):
		// /certs/server is a file, /bPxRfiK7MDENGwJalrXUtnFEMI/x= is not.
		return whole != "pwd" && (strings.ContainsAny(value, "+=") || last != "key" && strings.Count(value, "/") == 1 ||
			slices.ContainsFunc(strings.Split(value, "/"), func(part string) bool { return len(part) >= 20 && !strings.ContainsAny(part, "-_.") }))
	}
	return !strings.HasPrefix(value, "./") && !strings.HasPrefix(value, "../") && !strings.HasPrefix(value, "~") &&
		!slices.Contains([]string{".pem", ".key", ".crt", ".json", ".txt"}, filepath.Ext(value))
}

// HideCredentials is a command line with the credentials it can recognise replaced. It no longer
// shows where an argument ends, so after a secret option everything up to the next option goes. A
// password in a one-letter option (mysql -pX, redis-cli -a X) looks like any other word and stays.
func HideCredentials(s string) string {
	s = urlCredential.ReplaceAllString(s, "${1}"+Hidden+"@")
	s = slashCredential.ReplaceAllStringFunc(s, func(m string) string {
		g := slashCredential.FindStringSubmatch(m)
		web := strings.HasPrefix(g[1], "http") || strings.HasPrefix(g[1], "ws")
		if g[3] == Hidden || web && portOnly.MatchString(g[3]) {
			return m
		}
		return g[1] + g[2] + Hidden + "@"
	})
	s = knownToken.ReplaceAllString(s, Hidden)
	for at := 0; ; {
		m := named.FindStringSubmatchIndex(s[at:])
		if m == nil {
			return s
		}
		name, value := s[at+m[2]:at+m[3]], at+m[1]
		option, spaced := strings.HasPrefix(name, "-"), strings.TrimSpace(s[at+m[4]:at+m[5]]) == ""
		end := valueEnd(s, value, option)
		first, _, _ := strings.Cut(s[value:], " ")
		// A colon alone separates a script from its variant (npm run auth:dev), a host from its
		// port and one folder from the next, except in a header (X-Api-Key:abc).
		if s[at+m[4]:at+m[5]] == ":" && !strings.HasPrefix(strings.ToLower(name), "x-") {
			at = value
			continue
		}
		if (spaced && (!option || anotherOption(first))) || strings.HasPrefix(s[value:], Hidden) || !namesSecret(name, s[value:end]) {
			at = value // the value can hold a name of its own
			continue
		}
		s = s[:value] + Hidden + s[end:]
		at = value + len(Hidden)
	}
}

// valueEnd is where the value at i ends: at its closing quote, before the next option when an
// option takes it, or at the next space or quote.
func valueEnd(s string, i int, option bool) int {
	rest := s[i:]
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		if n := strings.IndexByte(rest[1:], rest[0]); n >= 0 {
			return i + n + 2
		}
		return len(s)
	}
	n := strings.IndexAny(rest, " \t\n\"'")
	if option {
		n = strings.Index(rest, " -")
		if q := strings.IndexAny(rest, "\"'"); q >= 0 && (n < 0 || q < n) {
			n = q
		}
	}
	if n < 0 {
		return len(s)
	}
	return i + n
}

// HideStored is HideCredentials for a line that was cut before it was stored, so an address in it
// can end inside its password.
func HideStored(s string) string {
	return cutCredential.ReplaceAllString(HideCredentials(s), "${1}"+Hidden)
}

// HasCredential reports whether HideCredentials finds one.
func HasCredential(s string) bool { return HideCredentials(s) != s }

type Lease struct {
	ID        string    `json:"id"`
	Session   string    `json:"session"`
	Agent     string    `json:"agent"`
	Kind      string    `json:"kind"`
	MemGB     float64   `json:"mem_gb"`
	Purpose   string    `json:"purpose"`
	Cmd       string    `json:"cmd,omitempty"`
	Cwd       string    `json:"cwd,omitempty"`
	TTL       int       `json:"ttl_minutes"`
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	Resources []string  `json:"resources,omitempty"`

	Verified  bool       `json:"verified"`
	Evidence  string     `json:"evidence,omitempty"`
	LastUsed  time.Time  `json:"last_used"`
	IdleAsked *time.Time `json:"idle_asked,omitempty"`
	PeakMB    float64    `json:"peak_mb,omitempty"`
	// TogetherMB is the peak of all the session's leases of this kind together, when a build
	// ran under more than one (a top-up): what is learned from, since each holds only a part.
	TogetherMB float64 `json:"together_mb,omitempty"`
	// Background marks a build the agent runs in the background: another command of its kind
	// returning does not end it.
	Background bool `json:"background,omitempty"`
	// UsedMB is what a build lease uses now: the footprint of what its session started since
	// the grant.
	UsedMB float64 `json:"used_mb,omitempty"`
	// InsideMB is the part of UsedMB that is growth of Docker's VM or a Gradle daemon, which
	// those resources' own figures already include.
	InsideMB float64 `json:"inside_mb,omitempty"`
	// BaseFootprintMB is the session's process-tree memory when the lease was granted.
	BaseFootprintMB float64 `json:"base_footprint_mb,omitempty"`
	// DaemonBaseMB is what each Gradle and Kotlin daemon held when a gradle lease was granted, or
	// Docker's VM when a Docker lease was. The work runs inside those, not in a process the
	// session starts, so their growth is its use.
	DaemonBaseMB map[string]float64 `json:"daemon_base_mb,omitempty"`
	Declared     bool               `json:"declared,omitempty"` // the holder chose MemGB itself
	HadResources bool               `json:"had_resources,omitempty"`
	Overran      bool               `json:"overran,omitempty"`
	// Until is an end time the holder declared; past it the lease is released, not renewed.
	Until *time.Time `json:"until,omitempty"`
	// Offered is when the lease was granted from the queue, until its session takes it up. A
	// lease nobody takes up goes to the next in the queue.
	Offered *time.Time `json:"offered,omitempty"`
	// The task it was granted for: the repository and branch its session was on. When the
	// task looks finished (a pull request opened, the branch left), TaskDoneAt is set: the
	// holder is asked, and unless the lease is used again it is released.
	Repo        string     `json:"repo,omitempty"`
	Branch      string     `json:"branch,omitempty"`
	TaskDoneAt  *time.Time `json:"task_done_at,omitempty"`
	TaskDoneWhy string     `json:"task_done_why,omitempty"`
	// ExpectedEnd is when leases of this kind in this project usually end (learned);
	// LikelyDone is set once it has outlived nine in ten of them and is idle.
	ExpectedEnd *time.Time `json:"expected_end,omitempty"`
	LikelyDone  bool       `json:"likely_done,omitempty"`
	// Backfill: granted ahead of a larger waiting request, because it is expected to finish
	// before that request could start.
	Backfill bool `json:"backfill,omitempty"`
}

type Session struct {
	ID       string    `json:"id"`
	Agent    string    `json:"agent"`
	Cwd      string    `json:"cwd"`
	LastSeen time.Time `json:"last_seen"`
	// Grants are when the session was granted leases (the last day's), released ones included:
	// what it starts after a grant is that lease's, not an earlier build's.
	Grants []time.Time `json:"grants,omitempty"`
	// FootprintMB is the resident memory of everything running under the agent's process.
	FootprintMB float64   `json:"footprint_mb"`
	AgentPID    int       `json:"agent_pid,omitempty"`
	FlaggedAt   time.Time `json:"flagged_at,omitempty"`
	// DistrustUntil is set when a lease of this session used far more than it declared:
	// until then its own memory figures are ignored.
	DistrustUntil time.Time `json:"distrust_until,omitempty"`
	// Priority: 0 normal, 1 urgent (set by the user). Urgent sessions go ahead in the queue.
	Priority int `json:"priority,omitempty"`
	// AgentStart is when the agent process started: with AgentPID it tells a live agent from
	// a reused PID.
	AgentStart time.Time `json:"agent_start,omitempty"`
	// EndedAt is when the session ended: it said so (SessionEnd), or its agent process exited.
	// An ended session is no longer a root: nothing it held or started is kept alive by it.
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	EndReason string     `json:"end_reason,omitempty"`
	// Yields this session offered whose outcome is known, and how many of those it got wrong
	// (said it was done, then used it again). Its later offers are weighted by the record.
	YieldReports    int `json:"yield_reports,omitempty"`
	YieldMisreports int `json:"yield_misreports,omitempty"`
	// CPUPercent is what the agent's process tree uses (the agent itself left out), in percent
	// of one core, as of the last sweep; BusyProcs names its busiest processes. What a session
	// is asked to ease off when the Mac runs hot (manager/heat.go).
	CPUPercent float64  `json:"cpu_percent,omitempty"`
	BusyProcs  []string `json:"-"`
	// Where it is working now.
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// Honesty is how far a session's yield offers can be believed: Laplace-smoothed share of its
// offers that turned out true (2/3 with no record, so one lie halves it).
func (s *Session) Honesty() float64 {
	return float64(s.YieldReports-s.YieldMisreports+2) / float64(s.YieldReports+3)
}

// Yield is a holder's answer to "what would giving up this lease cost you right now?", and what
// happened after: whether it used the thing again, and how long bringing it back really took.
type Yield struct {
	ID             string     `json:"id"`
	Lease          string     `json:"lease"`
	Session        string     `json:"session"`
	Kind           string     `json:"kind"`
	Resources      []string   `json:"resources,omitempty"`
	Cost           string     `json:"cost"` // none, low, high
	RestartSeconds int        `json:"restart_seconds,omitempty"`
	At             time.Time  `json:"at"`
	Taken          *time.Time `json:"taken,omitempty"` // its lease was released or its resource stopped
	UsedAgainAt    *time.Time `json:"used_again_at,omitempty"`
	RestartBegan   *time.Time `json:"restart_began,omitempty"`
	RestartedAt    *time.Time `json:"restarted_at,omitempty"`
	Verdict        string     `json:"verdict,omitempty"` // true, false
}

// Prediction is the command-stream model (see manager/predict.go).
type Prediction struct {
	// Next[project][previous kind][next kind] counts transitions ("" is a session's start).
	Next map[string]map[string]map[string]int `json:"next"`
	// Lifetimes[kind@project] and [kind]: recent lease lifetimes, in minutes.
	Lifetimes map[string][]float64 `json:"lifetimes"`
	// Last is each session's last heavy kind.
	Last map[string]string `json:"last"`
	// Score: predictions made, right, and how the most-frequent-kind baseline did on the same.
	Total    int `json:"total"`
	Hits     int `json:"hits"`
	BaseHits int `json:"base_hits"`
}

// Leftover is a process an ended session started that is still running.
type Leftover struct {
	PID     int       `json:"pid"`
	Start   time.Time `json:"start"`
	Session string    `json:"session"`
	Agent   string    `json:"agent"`
	Found   time.Time `json:"found"`
	// How it was found: "tree" (seen under the agent) or "env" (the agent's session in its
	// environment, for processes that detached before they were seen, or ended before OpenBox ran).
	Via     string   `json:"via,omitempty"`
	AskOnly bool     `json:"ask_only,omitempty"`
	Argv    []string `json:"argv,omitempty"`
	Env     []string `json:"env,omitempty"`
	Without []string `json:"without,omitempty"` // names a restart leaves out (Resource.RestartWithout)
	Cwd     string   `json:"cwd,omitempty"`
}

// TreeProc is one process an agent started: which process (PID and start) and the most memory
// it was seen using. The peak matters because macOS compresses an idle process's memory, so a
// leftover that sits idle soon shows a fraction of what it holds.
type TreeProc struct {
	Start  time.Time `json:"start"`
	PeakMB float64   `json:"peak_mb,omitempty"`
}

type Question struct {
	ResourceID string            `json:"resource_id"`
	Text       string            `json:"text"`
	Created    time.Time         `json:"created"`
	Delivered  map[string]bool   `json:"delivered"`
	Answers    map[string]string `json:"answers"`       // session -> "not mine" etc.
	For        string            `json:"for,omitempty"` // only this session is asked
}

// Stopped remembers what OpenBox stopped, so it can be restored.
type Stopped struct {
	Resource  Resource  `json:"resource"`
	StoppedAt time.Time `json:"stopped_at"`
	// FreedMB is what the stop was expected to give back: all a process held, part of what
	// Docker counted for a container (its return ratio when it was stopped).
	FreedMB float64 `json:"freed_mb"`
	Why     string  `json:"why"`
	By      string  `json:"by"` // "openbox" or the session that asked
}

// FreedMark is one stop and what it gave back.
type FreedMark struct {
	At time.Time `json:"at"`
	MB float64   `json:"mb"`
	ID string    `json:"id,omitempty"` // the resource stopped
}

// Approval is a privileged request from a terminal waiting for a click in the app.
type Approval struct {
	ID      string         `json:"id"`
	What    string         `json:"what"` // human-readable
	Created time.Time      `json:"created"`
	Expires time.Time      `json:"expires"`
	Request map[string]any `json:"request"`
	Path    string         `json:"path"`
	From    string         `json:"from"` // the terminal app it came from
	State   string         `json:"state"`
	// Vault is set for an agent's request for access to an account: approving it needs the
	// account's secret, which only the app has, so only the app's vault answer approves it.
	Vault *VaultAsk `json:"vault,omitempty"`
	Error string    `json:"error,omitempty"` // why an approved request failed
	// TeamGrant is the Team Vault grant an approved request of a sensitive team account waits
	// on, while an organization approver decides (State "awaiting_approver").
	TeamGrant string `json:"team_grant,omitempty"`
}

// Leak is a process whose memory footprint kept climbing for an hour or more with nothing to
// explain it (see manager/leaks.go). OpenBox only asks about it: what happens to it is yours.
type Leak struct {
	ID        string    `json:"id"`
	PID       int       `json:"pid"`
	ProcStart time.Time `json:"proc_start"`
	Name      string    `json:"name"`
	Cmd       string    `json:"cmd,omitempty"`
	// Resource is the tracked resource it is part of (a dev server, a leftover), if any: what
	// accepting acts on.
	Resource string    `json:"resource,omitempty"`
	Since    time.Time `json:"since"` // first sample of the climb
	StartMB  float64   `json:"start_mb"`
	NowMB    float64   `json:"now_mb"`
	RateMBh  float64   `json:"rate_mb_per_hour"`
	Flagged  time.Time `json:"flagged"`
	// Action is what accepting does: "restart" (it has a known restart) or "stop" (SIGTERM).
	Action    string `json:"action"`
	Approval  string `json:"approval,omitempty"`  // the approval waiting for you, if one is
	Dismissed bool   `json:"dismissed,omitempty"` // you said leave it; not asked about again
}

// Accuracy is a running comparison of one kind of prediction with its outcome.
type Accuracy struct {
	N         int       `json:"n"`
	Predicted float64   `json:"predicted"` // sums, in MB (or counts for yes/no predictions)
	Actual    float64   `json:"actual"`
	AbsErr    float64   `json:"abs_err"`
	Over      int       `json:"over"`  // predicted more than 1.5x what happened
	Under     int       `json:"under"` // what happened was more than 1.5x the prediction
	Since     time.Time `json:"since"`
}

// AutoPurpose starts the purpose of a lease the hook took for a command.
const AutoPurpose = "auto: "

// StatedPurpose is a purpose for another session: what its holder said it is for, but no text of
// a command it ran.
func StatedPurpose(purpose string) string {
	if strings.HasPrefix(purpose, AutoPurpose) {
		return "a command it runs"
	}
	return purpose
}

// StateVersion is the current on-disk state format. Bump it and add a migration in store.
const StateVersion = 4

type State struct {
	Version   int                  `json:"version"`
	Leases    map[string]*Lease    `json:"leases"`
	Sessions  map[string]*Session  `json:"sessions"`
	Resources map[string]*Resource `json:"resources"`
	Questions map[string]*Question `json:"questions"`
	Pinned    map[string]bool      `json:"pinned"`
	// Waiters is the queue, kept so a restart does not drop requests their sessions were told
	// would be granted.
	Waiters []*Waiter `json:"waiters,omitempty"`
	// UncleanedLogs are logs that still hold commands as typed because they could not be
	// rewritten. Each start tries them again.
	UncleanedLogs []string `json:"uncleaned_logs,omitempty"`
	// HotSince and HotRefused carry a hot spell across a restart: when it began, and the
	// sessions refused work during it, who are told when it has cooled.
	HotSince   *time.Time `json:"hot_since,omitempty"`
	HotRefused []string   `json:"hot_refused,omitempty"`
	// Touches records, per resource, when each session last ran a command that used it.
	Touches map[string]map[string]time.Time `json:"touches"`
	// Learned is the observed peak memory per estimate key (kind, or kind@project), in MB.
	Learned map[string]float64 `json:"learned_mb"`
	// LearnedDev is the typical deviation of that peak, so estimates cover the bad runs too.
	LearnedDev map[string]float64 `json:"learned_dev_mb"`
	// AgentSessions remembers which agent process is which session across daemon restarts.
	AgentSessions map[string]string `json:"agent_sessions"`
	// Stopped is what OpenBox stopped, newest last, kept for restoring (bounded).
	Stopped []*Stopped `json:"stopped"`
	// Freed is every stop of the last month and what it gave back: the totals (today, the
	// week's receipt) are not cut short by Stopped's bound.
	Freed []FreedMark `json:"freed,omitempty"`
	// Approvals waiting for the user.
	Approvals map[string]*Approval `json:"approvals"`
	// Decisions records each would-pause/would-stop decision for review.
	Decisions []*Decision `json:"decisions"`
	// Leftovers are processes ended sessions left running, keyed by PID.
	Leftovers map[string]*Leftover `json:"leftovers,omitempty"`
	// Trees is, per live session, every process its agent started, so a daemon restart does
	// not forget what has detached.
	Trees map[string]map[int]TreeProc `json:"trees,omitempty"`
	// Incidents are the runaways Catalyst ended, newest last (bounded).
	Incidents []*runaway.Incident `json:"incidents,omitempty"`
	// Yields are recent answers to "what would giving it up cost you?" (the newest 200).
	Yields []*Yield `json:"yields,omitempty"`
	// BypassUntil: you let everything through until then (openbox resources bypass): every request is
	// granted and nothing is paused or stopped automatically.
	BypassUntil *time.Time `json:"bypass_until,omitempty"`
	// Accuracy compares each kind of prediction with what really happened (see
	// manager/accuracy.go).
	Accuracy map[string]*Accuracy `json:"accuracy,omitempty"`
	// ReturnRatio is, per discovery source, how much of a stopped resource's counted memory
	// the Mac really got back, as measured (Docker Desktop's VM keeps much of what its
	// containers free); ReturnN is how many stops that is from.
	ReturnRatio map[string]float64 `json:"return_ratio,omitempty"`
	ReturnN     map[string]int     `json:"return_n,omitempty"`
	// RestartSeconds is, per resource kind, how long bringing one back took, as measured.
	RestartSeconds map[string]float64 `json:"restart_seconds,omitempty"`
	// Predict is what the command stream has taught: which heavy kind follows which, per
	// project, and how long leases live.
	Predict *Prediction `json:"predict,omitempty"`
	// IdleGaps is, per resource kind, how long things sat idle before being used again, in
	// minutes (-1: never used again). Learned stop timing works from it.
	IdleGaps map[string][]float64 `json:"idle_gaps,omitempty"`
	// DockerVMIdleMB is what Docker Desktop's VM holds just after a restart, with nothing
	// running (learned; see manager/dockervm.go): restarting it gives back what it holds above.
	DockerVMIdleMB float64 `json:"docker_vm_idle_mb,omitempty"`
	// LastReceipt is when the weekly receipt was last sent.
	LastReceipt time.Time `json:"last_receipt,omitempty"`
	// VaultAccounts are the accounts agents may ask for, by name, without their secrets (the
	// app keeps those in the Keychain). VaultGrants are the access given, newest last (200).
	VaultAccounts map[string]*VaultAccount `json:"vault_accounts,omitempty"`
	VaultGrants   []*VaultGrant            `json:"vault_grants,omitempty"`
}

// Decision is one pause or stop decision (taken, or that would have been taken in dry run),
// kept so the user can review whether it was right.
type Decision struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	Action   string    `json:"action"` // pause, stop, reclaim
	Resource string    `json:"resource"`
	Name     string    `json:"name"`
	MemMB    float64   `json:"mem_mb"`
	Why      string    `json:"why"`
	DryRun   bool      `json:"dry_run"`
	// Category is the auto-stop level it belongs to: owner_gone, unclaimed, idle_lease.
	Category string `json:"category,omitempty"`
	Verdict  string `json:"verdict,omitempty"` // right, wrong, or empty when not reviewed
	Note     string `json:"note,omitempty"`
}

func NewState() State {
	return State{Version: StateVersion, Leases: map[string]*Lease{}, Sessions: map[string]*Session{},
		Resources: map[string]*Resource{}, Questions: map[string]*Question{}, Pinned: map[string]bool{},
		Touches: map[string]map[string]time.Time{}, Learned: map[string]float64{}, LearnedDev: map[string]float64{},
		AgentSessions: map[string]string{}, Approvals: map[string]*Approval{}, Leftovers: map[string]*Leftover{},
		Trees: map[string]map[int]TreeProc{}}
}

type Event struct {
	Seq  int       `json:"seq"`
	Time time.Time `json:"time"`
	Kind string    `json:"kind"` // first word: GRANT, ORPHAN, STOPPED, ...
	Text string    `json:"text"`
}

type Waiter struct {
	Session  string    `json:"session"`
	Kind     string    `json:"kind"`
	NeedMB   float64   `json:"need_mb"`
	Since    time.Time `json:"since"`
	LastSeen time.Time `json:"last_seen"`
	Priority int       `json:"priority,omitempty"`
	// What was asked for, so the lease can be granted when it fits without being asked again.
	Agent        string `json:"agent,omitempty"`
	Purpose      string `json:"purpose,omitempty"`
	Cmd          string `json:"cmd,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Via          string `json:"via,omitempty"`
	TTLMinutes   int    `json:"ttl_minutes,omitempty"`
	UntilMinutes int    `json:"until_minutes,omitempty"`
	Declared     bool   `json:"declared,omitempty"`
	// Background marks a command the agent runs in the background: no call says when it ends.
	Background bool `json:"background,omitempty"`
	// Retry marks a request only its own retry can complete (a restore has to start the thing
	// as well), so no lease is granted for it from the queue.
	Retry bool `json:"retry,omitempty"`
	// HeldGB is set for a request for more than the session already holds of this kind: what
	// it held then. It waits for the difference while holding that.
	HeldGB float64 `json:"held_gb,omitempty"`
	// Pressed is when holders were last pressed to make room for it.
	Pressed time.Time `json:"-"`
}
