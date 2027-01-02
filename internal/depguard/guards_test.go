package depguard

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The subtree dependency guards. Each allowlist entry is a module path and
// admits that module's subpackages, which is what a `require` already meant;
// nothing is added to make a list pass, and adding one is a decision.
//
// Two directions per guard: nothing unreviewed enters, and no reviewed entry is
// stale, because an entry nobody imports is a claim of review with nothing
// behind it.
//
// No path here is in a form automation can find. Names are bare, entries are
// built by concatenation and roots by filepath.Join, so none contains the
// contiguous import path a mechanical rewrite matches on. Moving a subtree means
// editing this file by hand.

type subtreeGuard struct {
	name string // the subtree, repo-relative
	// external is every non-repo module the subtree may import.
	external map[string]bool
	// repoLocal is every OTHER subtree of this repo it may reach.
	//
	// This half is not decoration. gateway's entire allowlist is repo-local and
	// telemetry's is deliberately empty; the quarantine its own guard calls out
	// ("note what is ABSENT and was expected"). Drop this axis and
	// `internal/gateway` could import `internal/cli/devinit`, which reads and
	// writes ~/.openbox/.env, with every guard still green.
	repoLocal map[string]bool
	// exactRepoEdges permits only the named importer and target package.
	exactRepoEdges     []repoEdge
	exactExternalEdges []repoEdge
	// why documents anything a reader would otherwise mistake for an oversight.
	why string
}

func guards() []subtreeGuard {
	return []subtreeGuard{
		{
			name: "internal/decision",
			external: map[string]bool{
				// The named-format detection rule pack.
				"github.com/zricethezav/gitleaks/v8": true,
			},
			repoLocal: map[string]bool{
				// The decision module depends on client, never the reverse.
				repoPrefix + "/internal/client": true,
			},
			why: "decision depends on client, never the reverse, and this list is what holds that direction",
		},
		{
			name: "internal/telemetry",
			external: map[string]bool{
				"go.opentelemetry.io/collector/component":         true,
				"go.opentelemetry.io/collector/config/configgrpc": true,
				"go.opentelemetry.io/collector/config/confighttp": true,
				// Names the path-alias middleware in the HTTP server config, which is
				// how Muse's own export paths reach the one OTLP handler.
				"go.opentelemetry.io/collector/config/configmiddleware": true,
				"go.opentelemetry.io/collector/config/configoptional":   true,
				// confighttp types its TLS setting as configtls.ServerConfig, so the
				// receiver cannot present its own certificate without naming it.
				"go.opentelemetry.io/collector/config/configtls": true,
				// The receiver config lost its own Validate in v0.165.0: its checks are
				// generated per field and documented as reached through
				// confmap.Validate, the same whole-tree pass the collector runs.
				"go.opentelemetry.io/collector/confmap":               true,
				"go.opentelemetry.io/collector/consumer":              true,
				"go.opentelemetry.io/collector/pdata":                 true,
				"go.opentelemetry.io/collector/receiver":              true,
				"go.opentelemetry.io/collector/receiver/otlpreceiver": true,
				// component.TelemetrySettings types its fields as *zap.Logger,
				// trace.TracerProvider and metric.MeterProvider, so a non-nil value
				// cannot be supplied without naming these. The zero value crashed
				// the receiver on its first real start.
				"go.uber.org/zap":                 true,
				"go.opentelemetry.io/otel/trace":  true,
				"go.opentelemetry.io/otel/metric": true,
			},
			repoLocal: map[string]bool{},
			why: "the empty repoLocal set IS the control: this lane reaches neither " +
				"client nor decision, and an entry appearing here is the quarantine breaking",
		},
		{
			name: "internal/transport",
			external: map[string]bool{
				"github.com/elazarl/goproxy": true,
				// Windows access lists only: who can open the CA's key file.
				"golang.org/x/sys": true,
			},
			repoLocal: map[string]bool{
				// gateway, because this lane reuses the relay rather than forking
				// it. Serving the existing gateway.Gateway over the hijacked
				// connection is why nothing here imports client or decision, which keeps
				// the credential-path surface small.
				repoPrefix + "/internal/gateway": true,
			},
			why: "reusing the gateway relay keeps client and decision out of this subtree",
		},
		{
			name: "internal/gateway",
			// One reviewed external, and the entry IS the review: a pure
			// decompressor, no I/O, no credential surface, reachable only from the
			// teed capture copy. It was added because `br` is the modal response
			// encoding (roughly nine in ten recorded responses) and a gzip-only
			// decode set stored a marker for every one of them.
			//
			// The empty set this replaces was the strongest statement available at
			// the time, and it is worth being precise about what changed and what
			// did not. What made the lexical credential scan in
			// gateway/guard_test.go sufficient was never that the count was zero;
			// it was that nothing here could reach a credential the scan cannot
			// follow. brotli reads bytes and returns bytes. What the scan still
			// cannot follow is bounded by this list, which is why the deliberate
			// move was a named entry here rather than an internal/bodycodec hop:
			// depguard resolves DIRECT imports only, so a one-consumer indirection
			// would have kept this list lexically empty while hiding the
			// dependency from every guard in the repo.
			external: map[string]bool{"github.com/andybalholm/brotli": true},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/client":   true,
				repoPrefix + "/internal/decision": true,
			},
			why: "the gateway reaches client and decision directly; the allowlist bounds what the lexical credential scan cannot follow",
		},
		{
			name: "internal/safety",
			// Only the Proof expression compiler interprets reviewed CEL. Generated
			// messages use protobuf reflection. Domain classification uses the local
			// public suffix list without admitting the rest of x/net.
			exactExternalEdges: []repoEdge{
				{repoPrefix + "/internal/safety/proof/facts", "golang.org/x/net/publicsuffix"},
				{repoPrefix + "/internal/safety/proof/semantic/factspb", "google.golang.org/protobuf/reflect/protoreflect"},
				{repoPrefix + "/internal/safety/proof/semantic", "google.golang.org/protobuf/reflect/protoreflect"},
				{repoPrefix + "/internal/safety/proof/semantic/factspb", "google.golang.org/protobuf/runtime/protoimpl"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/cel"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/checker"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/common/ast"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/common/operators"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/common/overloads"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/common/types"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/common/types/ref"},
				{repoPrefix + "/internal/safety/proof/semantic", "github.com/google/cel-go/interpreter"},
			},
			exactRepoEdges: []repoEdge{
				// Local scan evidence uses the existing secret redactor before serialization.
				{repoPrefix + "/internal/safety/systemscan", repoPrefix + "/internal/decision"},
				// The one-shot scan measures the exact versioned CLI document.
				{repoPrefix + "/internal/safety/systemscan", repoPrefix + "/internal/cli/machine"},
				// The scan uses the same fixed provider names as the adapters.
				{repoPrefix + "/internal/safety/systemscan", repoPrefix + "/internal/provider"},
			},
			external: map[string]bool{
				// The backtracking engine for the ATR patterns RE2 cannot express.
				// Scanner path only (C-06): the hook's block-list engine admits
				// sync_eligible (RE2-lane) rules alone, so it never runs there.
				"github.com/dlclark/regexp2": true,
				// The vendored ATR rule files are YAML.
				"go.yaml.in/yaml/v3": true,
				// NFKC, the TypeScript engine's normalisation.
				"golang.org/x/text": true,
				// Peer credentials on the scanner socket.
				"golang.org/x/sys": true,
				// The findings file locks.
				"github.com/gofrs/flock": true,
				// Tests only: the scanner protocol goldens against the schema.
				"github.com/santhosh-tekuri/jsonschema/v6": true,
				// The shell parser behind the built-in checks' argv reading.
				"mvdan.cc/sh/v3": true,
				// Codex's config.toml, read (never written) for the MCP server
				// identities the tool inventory pins.
				"github.com/pelletier/go-toml/v2": true,
			},
			repoLocal: map[string]bool{
				// The embedded corpus; the hook path reads its catalogue and
				// single rule files, never the whole corpus.
				repoPrefix + "/third_party/" + "atr": true,
				// The existing secret scanner, used in detect mode by the
				// built-in secret checks.
				repoPrefix + "/internal/decision": true,
				// Imported today by the settings resolver alone, for the managed
				// config path and the mode (see its own guard below).
				repoPrefix + "/internal/adapters/common/devconfig": true,
				// Settings, pending and allow files are written atomically.
				repoPrefix + "/internal/cli/atomicfile": true,
				// Grant records are signed and checked (approvalsig is a
				// leaf: the standard library and nothing else).
				repoPrefix + "/internal/approvalsig": true,
				// Ends shell comments at their newline before a parse (a leaf:
				// the shell parser's syntax package and nothing else).
				repoPrefix + "/internal/shellcomment": true,
			},
			why: "regexp2 is scanner-only (C-06), and the safety subtree reaches the hook and relay through injection. " +
				"Exact edges give the one-shot scanner its CLI encoding and provider identities.",
		},
		{
			name: "internal/safety/settings",
			external: map[string]bool{
				// The seal generation store (weakening) takes a file lock around
				// each advance, so two processes cannot roll one another's step
				// back; the same lock library earned already links.
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{
				// The managed config path and whether the install is standalone,
				// which decides if server locks apply. Nothing that egresses.
				repoPrefix + "/internal/adapters/common/devconfig": true,
				repoPrefix + "/internal/cli/atomicfile":            true,
				// The catalogue's preset defaults.
				repoPrefix + "/internal/safety/builtin": true,
				// The developer's own history, which moves a preset mode.
				repoPrefix + "/internal/safety/earned": true,
				// A setting that lowers protection counts only when it is
				// signed after the developer's confirmation (a leaf package),
				// and the tests' signing key, for a signed demotion.
				repoPrefix + "/internal/approvalsig": true,
			},
			why: "the one resolver both the hook and the transport lane link; devconfig answers only the managed path and the mode",
		},
		{
			name: "internal/safety/earned",
			external: map[string]bool{
				// earned.json is updated under a file lock, as the allow file is.
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{
				// earned.json is written atomically.
				repoPrefix + "/internal/cli/atomicfile": true,
				// A demotion and each wrong mark are signed, and a demotion
				// that does not verify is ignored.
				repoPrefix + "/internal/approvalsig":                 true,
				repoPrefix + "/internal/approvalsig/approvalsigtest": true,
				// A demotion's seal binds a generation kept in the store the settings
				// seal generations use, which a copy of earned.json cannot roll back.
				repoPrefix + "/internal/safety/settings/weakening": true,
			},
			why: "the measured tally is interruption ids, times, counts and signatures read by the resolver the hook links, and the demotion generation in the seal generation store: it reaches for nothing else",
		},
		{
			name:     "internal/safety/blocklist",
			external: map[string]bool{},
			repoLocal: map[string]bool{
				// The embedded catalogue's exact bytes, which the release key
				// also signs.
				repoPrefix + "/internal/safety/builtin": true,
			},
			why: "the block list and the catalogue are verified offline from embedded bytes: any other entry here would be the loader reaching for something it does not need",
		},
		{
			name:     "internal/safety/sink",
			external: map[string]bool{},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/safety/store": true,
			},
			why: "the local sink writes through the findings store alone; a cloud sink would be a separate, reviewed entry",
		},
		{
			name: "internal/safety/allow",
			external: map[string]bool{
				// The pending and allow files are updated under a file lock.
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/cli/atomicfile": true,
				// Session ref validation.
				repoPrefix + "/internal/safety/store": true,
				// Grant records are signed and checked (approvalsig is a
				// leaf: the standard library and nothing else).
				repoPrefix + "/internal/approvalsig": true,
			},
			why: "allow replies keep their state in two local files and reach nothing else",
		},
		{
			name: "internal/lms",
			exactRepoEdges: []repoEdge{
				// The configuration writer records its preimage before a setup write.
				// This journal is local file I/O only; it has no installer, provider,
				// process-launch or network dependency. Outside setup it is a no-op.
				{repoPrefix + "/internal/lms", repoPrefix + "/internal/cli/setuptransaction"},
				// FinOps uses only NewRedactor/RedactText: local string redaction,
				// with no client construction or transport calls.
				{repoPrefix + "/internal/lms", repoPrefix + "/internal/decision"},
				// Tests only: the exec-swap impostor that stands in for the Jev
				// worker. It starts the test binary and touches no model or network.
				{repoPrefix + "/internal/lms", repoPrefix + "/internal/approvalsig/approvalsigtest"},
				// The engine and the Jev worker prove each other with the approval
				// key: local signing and checking, no client or transport.
				{repoPrefix + "/internal/lms", repoPrefix + "/internal/approvalsig"},
			},
			external: map[string]bool{
				// The CLI runners dispatch the bounded payload; these packages have no network transport.
				"github.com/google/uuid": true,
				"github.com/gofrs/flock": true, // cross-process scheduler leases
				// Private Jev IPC on Windows needs a per-user pipe DACL and cancellable I/O.
				"github.com/Microsoft/go-winio":   true,
				"github.com/pelletier/go-toml/v2": true, // endpoint selection without loading instructions
				// Verify kernel process start times before signalling an abandoned worker.
				"golang.org/x/sys/unix":                    true,
				"golang.org/x/sys/windows":                 true,
				"github.com/rivo/uniseg":                   true, // grapheme-indexed extraction evidence
				"github.com/santhosh-tekuri/jsonschema/v6": true, // structured model answers
			},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/adapters/common/devconfig": true,
				// The local trace only: <ConfigDir>/trace, which never egresses.
				repoPrefix + "/internal/lmstrace": true,
				repoPrefix + "/internal/trace":    true,
			},
			why: "Jev IPC stays local and vendor inference uses the configured CLI; queue state and opt-in trace stay local",
		},
		{
			name: "internal/constraints",
			external: map[string]bool{
				"github.com/gofrs/flock":        true,
				"github.com/google/renameio/v2": true,
				// Exact checks are CEL expressions evaluated in-process
				// (celcheck): non-Turing-complete, cost-limited, no I/O.
				"github.com/google/cel-go": true,
			},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/adapters/common/devconfig": true,
				// Match the installed protected-change binary in the self-tamper guard.
				repoPrefix + "/internal/confirm": true,
				// The extraction protocol types and client; the store sends
				// nothing anywhere else.
				repoPrefix + "/internal/lms": true,
				// Persistence of the session state, and nothing else.
				repoPrefix + "/internal/sessionstate": true,
				// The shell parser, so the self-tamper guard reads a command
				// the way the shell runs it. Pure parsing; no I/O.
				repoPrefix + "/internal/safety/shellcmd": true,
				// check.Act, the one choice of what a local finding does, and
				// its grade and on_unknown types. Pure functions; no I/O.
				repoPrefix + "/internal/safety/check": true,
				// The local trace only: <ConfigDir>/trace, which never egresses.
				repoPrefix + "/internal/lmstrace": true,
				repoPrefix + "/internal/trace":    true,
				// Tests only: celcheck proves its converted checks decide every
				// shared case as the authored-rule evaluator and the rule-file
				// validator do.
				repoPrefix + "/internal/orgconstraints":     true,
				repoPrefix + "/internal/localcore/rulefile": true,
				// Grant records are signed and checked (approvalsig is a
				// leaf: the standard library and nothing else).
				repoPrefix + "/internal/approvalsig": true,
			},
			exactRepoEdges: []repoEdge{
				// It already ran Git to read a change. This picks a trusted Git
				// and switches off the repository's monitor program.
				{repoPrefix + "/internal/constraints", repoPrefix + "/internal/gitexec"},
			},
			why: "the session store is imported by hookflow and must never import it back; " +
				"an entry for hookflow here is that cycle starting",
		},
		{
			name: "internal/sessionstate",
			external: map[string]bool{
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/adapters/common/devconfig": true,
				repoPrefix + "/internal/cli/atomicfile":            true,
			},
			why: "the one owner of session-state files: it reads and writes them and nothing else, " +
				"so neither constraints nor hookflow may appear here",
		},
		{
			name: "internal/orgconstraints",
			external: map[string]bool{
				// Tests only: the facts are validated against the frozen
				// dev-event 1.13 schema.
				"github.com/santhosh-tekuri/jsonschema/v6": true,
			},
			repoLocal: map[string]bool{
				repoPrefix + "/internal/client":                    true,
				repoPrefix + "/internal/constraints":               true,
				repoPrefix + "/internal/sessionstate":              true,
				repoPrefix + "/internal/cli/atomicfile":            true,
				repoPrefix + "/internal/adapters/common/devconfig": true,
			},
			why: "org mode reports facts and keeps handles; hookflow imports it, so it may never import " +
				"hookflow or an adapter back, and it decides nothing an authored rule depends on",
		},
		{
			name: "internal/resources",
			external: map[string]bool{
				// Process, memory and socket-peer reads through the kernel's
				// own interfaces (sysctl, kqueue, /proc), without cgo.
				"golang.org/x/sys": true,
				// One lane per directory, held for the lane's life.
				"github.com/gofrs/flock": true,
				// The shell parser safety/shellcmd already uses. The lane
				// reads which commands a hook reports actually execute
				// something (heredoc bodies, quoted text and comments are
				// data) to classify heavy work and match it to what is
				// running; it parses text and does no I/O. Classifying in the
				// hook instead would put the lane's pattern config on every
				// tool call's path.
				"mvdan.cc/sh/v3": true,
			},
			repoLocal: map[string]bool{},
			exactRepoEdges: []repoEdge{
				// The classifier ends comments as the safety readers do. The
				// package only rewrites text (see its own guard below).
				{repoPrefix + "/internal/resources/commands", repoPrefix + "/internal/shellcomment"},
				// Tests only: the exec-swap impostor that stands on the lane's
				// socket. It starts the test binary and reaches no server.
				{repoPrefix + "/internal/resources/api", repoPrefix + "/internal/approvalsig/approvalsigtest"},
				// A vault secret goes only sealed to a key the lane signed with the
				// approval key: the client checks the offer, the lane signs it and
				// opens the box. Local cryptography only, no client or transport.
				{repoPrefix + "/internal/resources/api", repoPrefix + "/internal/approvalsig"},
				{repoPrefix + "/internal/resources/vaultlane", repoPrefix + "/internal/approvalsig"},
				// Tests only: the test approval key the lane's offers are signed with.
				{repoPrefix + "/internal/resources/vaultlane", repoPrefix + "/internal/approvalsig/approvalsigtest"},
				// It already ran Git to tell copies of a repository apart. This
				// picks a trusted Git and switches off the monitor program.
				{repoPrefix + "/internal/resources/sysinfo", repoPrefix + "/internal/gitexec"},
			},
			why: "the resource lane watches memory and the heavy work agents start on this device; " +
				"beyond one text-only shell helper and the runner for local Git commands it reaches no other OpenBox subtree, and no server except the vault's providers (GitHub, AWS STS, " +
				"and the APIs a developer saved), so nothing it learns leaves the machine except through the CLI " +
				"that reads its socket",
		},
		{
			name:      "internal/shellcomment",
			external:  map[string]bool{},
			repoLocal: map[string]bool{},
			exactExternalEdges: []repoEdge{
				{repoPrefix + "/internal/shellcomment", "mvdan.cc/sh/v3/syntax"},
			},
			why: "the safety readers and the resource lane share this one text correction; the lane may import it " +
				"only because it reaches nothing but the shell parser's syntax package",
		},
		{
			name: "internal/storage",
			external: map[string]bool{
				// No-follow, no-replace moves and birth times through the
				// kernel's own calls (renameatx_np, renameat2, statx), without cgo.
				"golang.org/x/sys": true,
				// One writer per session ledger across concurrent hooks.
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{},
			why: "storage cleanup decides which paths a session created and moves them to the trash; " +
				"it reaches no server and no other OpenBox subtree, so hooks, the CLI and the lane " +
				"share one implementation of what may be moved",
		},
		{
			name:     "internal/gitexec",
			external: map[string]bool{},
			repoLocal: map[string]bool{
				// The administrator-only file check that decides which Git to trust.
				repoPrefix + "/internal/adapters/common/devconfig": true,
			},
			why: "stores, rules and the resource lane may import it only because it starts local Git " +
				"and reaches nothing else",
		},
		{
			name: "internal/localcore",
			external: map[string]bool{
				// Rule files are YAML.
				"go.yaml.in/yaml/v3": true,
				// Stable UUIDv5 rule identities derived from a rule file.
				"github.com/google/uuid": true,
				// The local acknowledgement store is updated under a file lock.
				"github.com/gofrs/flock": true,
			},
			repoLocal: map[string]bool{
				// The pack and facts types the hook already evaluates.
				repoPrefix + "/internal/orgconstraints": true,
				// Tests only: the file-change type the facts evaluator takes.
				repoPrefix + "/internal/constraints": true,
				// The local identity and acknowledgement files are written atomically.
				repoPrefix + "/internal/cli/atomicfile": true,
				// Lasting rule choices bind the existing protected per-key generation.
				repoPrefix + "/internal/safety/settings/weakening": true,
				// Value types only (pack response, acknowledgement, evaluation):
				// the local source and store answer in the shapes the org gate
				// already consumes. Nothing here calls client.New.
				repoPrefix + "/internal/client": true,
				// check.Act, the one choice of what a local finding does: a
				// rule's unavailable result follows its own on_timeout as
				// posture. Pure functions; no I/O.
				repoPrefix + "/internal/safety/check": true,
				// Grant records are signed and checked (approvalsig is a
				// leaf: the standard library and nothing else).
				repoPrefix + "/internal/approvalsig": true,
			},
			exactRepoEdges: []repoEdge{
				// It already ran Git to find the repository's rule store. This
				// picks a trusted Git and switches off the monitor program.
				{repoPrefix + "/internal/localcore", repoPrefix + "/internal/gitexec"},
			},
			why: "standalone rule decisions; client is imported for its value types only, " +
				"and the standalone egress tripwire fails on any client construction",
		},
	}
}

// TestThirdPartyATRImportedOnlyByEngineAndTools: the vendored corpus package
// embeds several MiB of rule YAML, so it is imported only by the engine port
// and the atr-* tools, never directly by a hook or lane package.
func TestThirdPartyATRImportedOnlyByEngineAndTools(t *testing.T) {
	root := repoRoot(t)
	corpusPkg := repoPrefix + "/third_party/" + "atr"
	allowed := []string{filepath.Join("internal", "safety", "atr") + string(filepath.Separator), "tools" + string(filepath.Separator) + "atr-"}
	importers := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir[d.Name()] || (strings.HasPrefix(d.Name(), ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if perr != nil {
			return perr
		}
		for _, spec := range f.Imports {
			p, uerr := strconv.Unquote(spec.Path.Value)
			if uerr != nil || p != corpusPkg {
				continue
			}
			importers++
			rel := mustRel(root, path)
			ok := false
			for _, a := range allowed {
				if strings.HasPrefix(rel, a) {
					ok = true
				}
			}
			if !ok {
				t.Errorf("%s imports the vendored ATR corpus; only the engine port and the atr-* tools may", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if importers == 0 {
		t.Fatal("nothing imports the vendored corpus; the guard would pass vacuously")
	}
}

func TestSubtreeDependenciesAreReviewed(t *testing.T) {
	root := repoRoot(t)
	for _, g := range guards() {
		t.Run(g.name, func(t *testing.T) {
			self := repoPrefix + "/" + g.name
			got, err := subtreeImports(filepath.Join(root, g.name), self)
			if err != nil {
				t.Fatalf("%s: %v", g.name, err)
			}
			unreviewed, _ := reviewEdges(got.external, got.externalEdges, g.external, g.exactExternalEdges)
			for _, edge := range unreviewed {
				t.Errorf("%s imports external %q, which its allowlist does not name (%s). "+
					"Add it deliberately -- widening a list to make an import pass is what "+
					"this guard forbids -- or move whatever needs it to a caller.", edge.importer, edge.target, g.why)
			}
			unexpected, _ := reviewRepoEdges(got, g.repoLocal, g.exactRepoEdges)
			for _, edge := range unexpected {
				t.Errorf("%s imports repo-local %q, which its allowlist does not name. "+
					"Under one module the compiler permits this; this list is the only "+
					"thing that does not.", edge.importer, edge.target)
			}
		})
	}
}

func TestSubtreeAllowlistsHaveNoDeadEntries(t *testing.T) {
	root := repoRoot(t)
	for _, g := range guards() {
		t.Run(g.name, func(t *testing.T) {
			self := repoPrefix + "/" + g.name
			got, err := subtreeImports(filepath.Join(root, g.name), self)
			if err != nil {
				t.Fatalf("%s: %v", g.name, err)
			}
			_, unusedExternal := reviewEdges(got.external, got.externalEdges, g.external, g.exactExternalEdges)
			for _, edge := range unusedExternal {
				t.Errorf("%s does not use the approved external import %q", edge.importer, edge.target)
			}
			for _, p := range dead(got.external, g.external) {
				t.Errorf("%s allows external %q but imports nothing under it; drop it rather "+
					"than leaving a claim of review standing", g.name, p)
			}
			for _, p := range dead(got.repoLocal, g.repoLocal) {
				t.Errorf("%s allows repo-local %q but imports nothing under it; drop it", g.name, p)
			}
			_, unused := reviewRepoEdges(got, g.repoLocal, g.exactRepoEdges)
			for _, edge := range unused {
				t.Errorf("%s allows %q but never imports it directly; drop the exact edge", edge.importer, edge.target)
			}
		})
	}
}

// conformanceAllowed is the contract module's entire non-stdlib surface, and it
// is a CLOSURE rather than a direct-import list.
//
// The distinction is the whole guard. `golang.org/x/text` is not imported by any
// file here; it arrives through jsonschema -- so a direct-import check cannot
// see it and would silently drop the entry. That would not be equivalence, and
// this is the one guard deliberately left closure-wide: its
// closure is two entries, which is readable, and the reason the bound is tight
// is that three adapters import this package in their tests, so anything
// reaching here links into their test binaries too. Link-time spread follows the
// import graph, not go.mod, so collapsing the modules does not relax it.
var conformanceAllowed = map[string]bool{
	"github.com/santhosh-tekuri/jsonschema/v6": true,
	"golang.org/x/text":                        true,
}

// TestConformanceClosureIsReviewed fails hard rather than skipping when `go list`
// cannot answer: if the module cache were unpopulated this test binary could not
// have compiled, so an error here is a real result, not a missing capability.
func TestConformanceClosureIsReviewed(t *testing.T) {
	dir := filepath.Join(repoRoot(t), "internal", "conformance")
	cmd := exec.Command("go", "list", "-deps", "-test",
		"-f", "{{if .Module}}{{.Module.Path}}{{end}}", ".")
	cmd.Dir = dir
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps -test in %s: %v", dir, err)
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		m := strings.TrimSpace(line)
		if m == "" || under(m, repoPrefix) {
			continue
		}
		seen[m] = true
	}
	if len(seen) == 0 {
		t.Fatal("go list returned no modules; the guard would pass vacuously")
	}

	got := make([]string, 0, len(seen))
	for m := range seen {
		got = append(got, m)
	}
	sort.Strings(got)
	for _, m := range got {
		if !conformanceAllowed[m] {
			t.Errorf("conformance's closure contains %q, which conformanceAllowed does not name. "+
				"Three adapters import this package in their tests, so a dependency here spreads "+
				"to their test binaries too -- add it deliberately, or move whatever needs it to "+
				"a caller.", m)
		}
	}
	for m := range conformanceAllowed {
		if !seen[m] {
			t.Errorf("conformanceAllowed names %q but the closure does not contain it; drop it", m)
		}
	}
}

// TestNoReplacePointsOutsideTheRepo: the contract module must resolve
// identically in every checkout, and a local `replace` resolving outside the
// repository is what breaks that: the build would depend on where the checkout
// sits on disk. Every go.mod in the tree is checked.
func TestNoReplacePointsOutsideTheRepo(t *testing.T) {
	root := repoRoot(t)
	mods := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		mods++
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		for _, line := range strings.Split(string(raw), "\n") {
			target, ok := replaceTarget(line)
			if !ok {
				continue
			}
			abs := filepath.Clean(filepath.Join(filepath.Dir(path), target))
			rel, rerr := filepath.Rel(root, abs)
			if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Errorf("%s replaces with %q, which resolves outside the repository -- the build "+
					"would then depend on where the checkout sits on disk", mustRel(root, path), target)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if mods == 0 {
		t.Fatal("no go.mod found; the guard would pass vacuously")
	}
}

// replaceTarget returns the filesystem target of a `replace ... => <path>` line,
// and false for any line that is not a replace onto a local path. A replace onto
// another module (no leading . or /) is a different thing and not this subject.
func replaceTarget(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "//") {
		return "", false
	}
	_, after, found := strings.Cut(line, "=>")
	if !found {
		return "", false
	}
	target := strings.TrimSpace(after)
	if i := strings.Index(target, "//"); i >= 0 {
		target = strings.TrimSpace(target[:i])
	}
	if len(strings.Fields(target)) != 1 {
		return "", false
	}
	if !strings.HasPrefix(target, ".") && !strings.HasPrefix(target, "/") {
		return "", false
	}
	return target, true
}

func mustRel(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return rel
	}
	return path
}

// TestAdaptersDoNotImportEachOther is a rule the compiler would enforce if the
// adapters were separate modules, where one importing the other needs a
// `require` and a `replace`. Under one module they are siblings under
// internal/adapters/ and the compiler permits it, so this test is the whole
// control: a real downgrade from a compiler guarantee to a test.
//
// A negative rule rather than a positive allowlist, deliberately: neither adapter
// has an allowlist today, and inventing two would be a new control rather than a
// converted one.
func TestAdaptersDoNotImportEachOther(t *testing.T) {
	root := repoRoot(t)
	for _, pair := range []struct{ subject, forbidden string }{
		{"internal/adapters/claude-code", "internal/adapters/codex"},
		{"internal/adapters/codex", "internal/adapters/claude-code"},
		{"internal/adapters/claude-code", "internal/adapters/muse"},
		{"internal/adapters/codex", "internal/adapters/muse"},
		{"internal/adapters/muse", "internal/adapters/claude-code"},
		{"internal/adapters/muse", "internal/adapters/codex"},
	} {
		t.Run(pair.subject, func(t *testing.T) {
			self := repoPrefix + "/" + pair.subject
			got, err := subtreeImports(filepath.Join(root, pair.subject), self)
			if err != nil {
				t.Fatalf("%s: %v", pair.subject, err)
			}
			forbidden := repoPrefix + "/" + pair.forbidden
			for _, p := range got.repoLocal {
				if under(p, forbidden) {
					t.Errorf("%s imports %q. Adapters are peers: shared behaviour belongs in "+
						"adapters/common, and provider selection belongs in the registry.",
						pair.subject, p)
				}
			}
		})
	}
}

func TestExternalEdgesDoNotAuthorizeSiblingPackages(t *testing.T) {
	approved := repoEdge{"safety/reader", "example.org/reader"}
	sibling := repoEdge{"safety/relay", approved.target}
	bad, unused := reviewEdges([]string{approved.target}, map[repoEdge]bool{sibling: true}, nil, []repoEdge{approved})
	if len(bad) != 1 || bad[0] != sibling || len(unused) != 1 || unused[0] != approved {
		t.Fatalf("unexpected %v, unused %v", bad, unused)
	}
}
