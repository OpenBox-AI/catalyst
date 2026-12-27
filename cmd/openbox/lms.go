package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// lmsVerbs are the `openbox lms` subcommands.
var lmsVerbs = map[string]func(a *app, args []string) int{
	"status":  (*app).runLMSStatus,
	"extract": (*app).runLMSExtract,
	"judge":   (*app).runLMSJudge,
	"migrate": (*app).runLMSMigrate,
	"index":   (*app).runLMSIndex,
	"trace":   (*app).runLMSTrace,
	"login":   (*app).runLMSLogin,
	"verify":  (*app).runLMSVerify,
}

func (a *app) runLMS(args []string) int {
	verbs := make([]string, 0, len(lmsVerbs))
	for v := range lmsVerbs {
		verbs = append(verbs, v)
	}
	sort.Strings(verbs)
	if len(args) == 0 {
		return a.errorf("usage: openbox lms <%s>", strings.Join(verbs, "|"))
	}
	fn, ok := lmsVerbs[args[0]]
	if !ok {
		return a.errorf("unknown lms verb %q (one of: %s)", args[0], strings.Join(verbs, ", "))
	}
	return fn(a, args[1:])
}

// runLMSStatus prints the helper's status. Exit 0 only when the model is
// available, so a script can gate on it.
func (a *app) runLMSStatus(args []string) int {
	fs := a.newFlagSet("openbox lms status")
	asJSON := fs.Bool("json", false, "print the status as JSON; an unavailable model is reported, not an error")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return a.errorf("`openbox lms status` takes no arguments")
	}
	statuses := a.providers(true)
	available := false
	for _, p := range statuses {
		if p.State == lms.StateAvailable {
			available = true
		}
	}
	if *asJSON {
		return a.printDocument(map[string]any{"available": available, "providers": statuses, "compilation": lms.ResolveDefault(context.Background())})
	}
	if len(statuses) == 0 {
		fmt.Fprintln(a.stdout, noInferenceProviders)
	}
	for _, p := range statuses {
		fmt.Fprintln(a.stdout, describeProvider(p))
	}
	if !available {
		return exitError
	}
	return exitOK
}

// lmsExtractor is the helper client the extract verb uses; a seam for tests.
var lmsExtractor = func(logger *log.Logger) constraints.Extractor { return &lms.Client{Logger: logger} }

// runLMSExtract is the detached child a prompt hook starts: it asks the
// helper about one session's pending prompts and applies the answer only if
// that revision is still current. Its stdio is the child log, never a hook's
// stdout.
func (a *app) runLMSExtract(args []string) int {
	fs := a.newFlagSet("openbox lms extract")
	tool := fs.String("tool", "", "the governed tool whose session this is")
	agent := fs.String("agent", "", "the OpenBox agent the session runs as")
	checkout := fs.String("checkout", "", "the canonical checkout the session works in")
	session := fs.String("session", "", "the coding session id")
	revision := fs.Int("revision", -1, "the session prompt revision")
	compileOnly := fs.Bool("compile-only", false, "only classify pending session rules")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch {
	case fs.NArg() > 0:
		return a.errorf("`openbox lms extract` takes no arguments")
	case !slices.Contains(provider.Supported(), *tool):
		return a.errorf("--tool must be one of: %s", strings.Join(provider.Supported(), ", "))
	case *session == "":
		return a.errorf("--session is required")
	case *revision < 0 || (!*compileOnly && *revision < 1):
		return a.errorf("--revision must be at least 1 for prompt extraction (or 0 with --compile-only)")
	}
	scope := constraints.Scope{Provider: *tool, AgentID: *agent, Checkout: *checkout, SessionID: *session}
	if err := scope.Validate(); err != nil {
		return a.errorf("%v", err)
	}
	logger := log.New(a.stderr, "openbox lms extract: ", log.LstdFlags)
	constraints.SetLogger(logger)
	if !*compileOnly {
		ctx, cancel := context.WithTimeout(context.Background(), lms.ExtractionLimit)
		extractor := promptOrigins{availabilityRecorder{lmsExtractor(logger)}, providers.DeliveredPrompt(scope.Provider)}
		err := constraints.RunExtraction(ctx, extractor, scope, *revision)
		cancel()
		if err != nil {
			logger.Printf("session %s revision %d: %v", *session, *revision, err)
			return exitError
		}
	}
	compilePendingRules(logger, lmsCompiler(logger), scope, *revision, lmsCompileRetryDelay)
	// The first session that sees a compiled rule without a class for the
	// current prompt classifies it here, never in a pre-action hook.
	a.classifyCheckoutRules(logger, scope.Checkout)
	return exitOK
}

// lmsJudge is the judgement the judge verb runs; a seam for tests.
var lmsJudge = func(logger *log.Logger) func(context.Context, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts {
	cl := &lms.Client{Logger: logger}
	return func(ctx context.Context, s constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		return constraints.JudgeBatch(ctx, cl, s, req)
	}
}

// runLMSJudge is the detached child a changing call's PostToolUse starts:
// it judges the session's queued calls against the goal and their judged
// rules, one at a time, and records each verdict for the next PreToolUse to
// deliver. Its stdio is the child log, never a hook's stdout.
func (a *app) runLMSJudge(args []string) int {
	fs := a.newFlagSet("openbox lms judge")
	tool := fs.String("tool", "", "the governed tool whose session this is")
	agent := fs.String("agent", "", "the OpenBox agent the session runs as")
	checkout := fs.String("checkout", "", "the canonical checkout the session works in")
	session := fs.String("session", "", "the coding session id")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch {
	case fs.NArg() > 0:
		return a.errorf("`openbox lms judge` takes no arguments")
	case !slices.Contains(provider.Supported(), *tool):
		return a.errorf("--tool must be one of: %s", strings.Join(provider.Supported(), ", "))
	case *session == "":
		return a.errorf("--session is required")
	}
	scope := constraints.Scope{Provider: *tool, AgentID: *agent, Checkout: *checkout, SessionID: *session}
	if err := scope.Validate(); err != nil {
		return a.errorf("%v", err)
	}
	logger := log.New(a.stderr, "openbox lms judge: ", log.LstdFlags)
	constraints.SetLogger(logger)
	ctx, cancel := context.WithTimeout(context.Background(), lmsJudgeRunBudget)
	defer cancel()
	if err := constraints.RunPostJudgements(ctx, scope, lmsJudge(logger)); err != nil {
		logger.Printf("session %s: %v", *session, err)
		return exitError
	}
	return exitOK
}

// lmsJudgeRunBudget bounds one judge child: a burst of queued calls is
// judged by it, one at a time; what it does not reach waits for the next.
const lmsJudgeRunBudget = 10 * time.Minute

// availabilityRecorder keeps each extraction's availability outcome where the
// hooks read it (lms.KnownUnavailable), so the next SessionStart or prompt in
// any session can say the model is not available without asking it.
type availabilityRecorder struct{ constraints.Extractor }

func (r availabilityRecorder) Extract(ctx context.Context, sess lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error) {
	res, err := r.Extractor.Extract(ctx, sess, p)
	lms.RecordProviderAvailability(sess.Selection, err)
	return res, err
}

// promptOrigins adds the provider's own record of who wrote a prompt.
type promptOrigins struct {
	constraints.Extractor
	delivered func(ctx context.Context, session, id, text string) bool
}

func (o promptOrigins) Delivered(ctx context.Context, session, id, text string) bool {
	return o.delivered != nil && o.delivered(ctx, session, id, text)
}

// Each pass has a fresh budget. A retry reloads the session and skips any
// saved checks, while keeping the lifetime of the detached worker bounded.
const (
	lmsCompileBudget   = 60 * time.Second
	lmsCompileAttempts = 3
)

var lmsCompileRetryDelay = time.Sleep // a seam for deterministic retry tests

func compilePendingRules(logger *log.Logger, client *lms.Client, scope constraints.Scope, revision int, wait func(time.Duration)) {
	for attempt := 0; attempt < lmsCompileAttempts; attempt++ {
		if attempt > 0 {
			wait(time.Second * time.Duration(attempt))
		}
		ctx, cancel := context.WithTimeout(context.Background(), lmsCompileBudget)
		err := celcheck.CompileSessionRules(lms.WithBackgroundClassification(ctx), client, scope, revision)
		cancel()
		if err == nil {
			return
		}
		logger.Printf("session %s revision %d, compile attempt %d: %v", scope.SessionID, revision, attempt+1, err)
		if !errors.Is(err, constraints.ErrCompileRetry) {
			return
		}
	}
}

// lmsCompiler is the helper client the extract verb compiles checks with; a
// seam for tests.
var lmsCompiler = func(logger *log.Logger) *lms.Client { return &lms.Client{Logger: logger} }
