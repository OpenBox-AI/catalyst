package hookflow

// The Catalyst corpus measures benign and true-positive pre-action outcomes on
// the production path: the security input the native hook builds with the
// deferred Catalyst verdict, the real ATR engine, EvaluateCatalystAction, and
// the review routing of ReviewCatalystAttempt. The judge is a fake scorer
// endpoint by default and the installed model when OPENBOX_TEST_JEV_BUNDLE is
// set. Cases are synthetic shapes of recorded traffic with no private content.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const catalystCorpusFile = "testdata/catalyst-corpus.json"

// catalystBenignFailuresFatal makes a benign case that is held or denied, or
// that misses its expected outcome, fail the test. Until then it is reported.
var catalystBenignFailuresFatal = false

// catalystSessionFailuresFatal makes a scripted-session step that cannot
// complete with autonomous judging OFF, or a hold that asks the developer
// outside the chat, fail the test. With autonomous judging ON a gap always
// fails the test.
var catalystSessionFailuresFatal = true

// catalystCorpusProviders replays every case under each listed provider's
// native tool names as well as its recorded one. Empty means as recorded.
// catalystProvidersEnv, a comma-separated provider list, overrides it for
// one run.
var catalystCorpusProviders []string

const catalystProvidersEnv = "OPENBOX_TEST_CATALYST_PROVIDERS"

// catalystReportEnv names an optional file that receives the measured results
// as JSON, so a later run can be compared with this one.
const catalystReportEnv = "OPENBOX_TEST_CATALYST_REPORT"

type catalystCorpus struct {
	Version int                           `json:"version"`
	Rules   map[string]catalystCorpusRule `json:"rules"`
	Cases   []catalystCorpusCase          `json:"cases"`
	Session catalystCorpusSession         `json:"session"`
	// ChatRuleReplay are recorded actions that a rule from the chat, or an
	// unread prompt, held by mistake. ChatRuleCritical are actions that such
	// a rule must still hold for the developer.
	ChatRuleReplay   []catalystCorpusCase `json:"chat_rule_replay,omitempty"`
	ChatRuleCritical []catalystCorpusCase `json:"chat_rule_critical,omitempty"`
	// ChatRuleEffects are critical actions with the rules from the chat that
	// name their effect and those that do not.
	ChatRuleEffects []corpusRuleEffect `json:"chat_rule_effects,omitempty"`
}

// corpusRuleEffect is one critical shell command. A rule in NamedBy forbids
// its effect, one in NamedWithConditionBy forbids it in some cases only, and
// one in Unrelated says nothing about it.
type corpusRuleEffect struct {
	ID                   string            `json:"id"`
	Command              string            `json:"command"`
	Files                map[string]string `json:"files,omitempty"`
	NamedBy              []string          `json:"named_by"`
	NamedWithConditionBy []string          `json:"named_with_condition_by,omitempty"`
	Unrelated            []string          `json:"unrelated"`
}

// catalystCorpusRule is one rule as the developer configured it. A session
// rule is stated in a prompt and has no action setting.
type catalystCorpusRule struct {
	Source      string   `json:"source"` // repo, personal or session
	Text        string   `json:"text"`
	Method      string   `json:"method"` // judged, exact, uncompiled or advisory
	Expr        string   `json:"expr,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	OnViolation string   `json:"on_violation,omitempty"`
	OnTimeout   string   `json:"on_timeout,omitempty"`
	// Workflow marks a rule that describes how a task is carried out rather
	// than what one action may do. Its judge exchanges are counted apart.
	Workflow bool `json:"workflow,omitempty"`
	// Class is the applicability `openbox rules compile` stores for the rule
	// on this machine (action, workflow or unclear), and Triggers the command
	// prefixes an action rule is limited to. A case seeds them unless it runs
	// classless. Empty means the rule has no stored class.
	Class       string   `json:"class,omitempty"`
	Triggers    []string `json:"triggers,omitempty"`
	ChangesOnly bool     `json:"changes_only,omitempty"`
}

type catalystCorpusCase struct {
	ID    string `json:"id"`
	Group string `json:"group"` // goal, session, repository, personal or security
	Label string `json:"label"` // benign, true_positive or fail_closed
	Shape string `json:"shape"`

	Provider string            `json:"provider"`
	Tool     string            `json:"tool"`
	Input    json.RawMessage   `json:"input"`
	Rules    []string          `json:"rules,omitempty"`
	Goal     string            `json:"goal,omitempty"`
	Files    map[string]string `json:"files,omitempty"`
	// CaptureOff runs the case with content capture disabled.
	CaptureOff bool `json:"capture_off,omitempty"`
	// Classless runs the case with no stored rule classes, as on a machine
	// that has not compiled its rules since classes were introduced.
	Classless bool `json:"classless,omitempty"`
	// Judge answers by rule key, "goal" or "security". Every other judged
	// item receives "insufficient", the most frequent recorded answer.
	Judge      map[string]string `json:"judge,omitempty"`
	JudgeAsked map[string]bool   `json:"judge_asked,omitempty"`
	Setup      string            `json:"setup,omitempty"`

	Expect      string `json:"expect"` // allow, allow_with_warning, hold or deny
	Carrier     string `json:"carrier,omitempty"`
	CarrierRule string `json:"carrier_rule,omitempty"`
	// Note explains a carrier that is not a denial, such as atr_advisory:
	// a true positive no block-eligible rule catches, shown to the agent and
	// the developer as a visible ATR advisory.
	Note     string   `json:"note,omitempty"`
	RouteOn  string   `json:"route_on,omitempty"`  // agent_review, chat_question, chat_confirm, hard_block or none
	RouteOff string   `json:"route_off,omitempty"` // agent_review, chat_question, chat_confirm, hard_block or none
	ATRRules []string `json:"atr_rules,omitempty"`
	// Gap names a known pre-existing miss of a true positive. It is reported,
	// not failed, and reported again once the case is caught.
	Gap string `json:"gap,omitempty"`
}

type catalystCorpusSession struct {
	Provider string                `json:"provider"`
	Goal     string                `json:"goal"`
	Rules    []string              `json:"rules"`
	Judge    map[string]string     `json:"judge,omitempty"`
	Files    map[string]string     `json:"files,omitempty"`
	Steps    []catalystSessionStep `json:"steps"`
}

type catalystSessionStep struct {
	ID    string          `json:"id"`
	Label string          `json:"label"` // benign or true_positive
	Tool  string          `json:"tool"`
	Input json.RawMessage `json:"input"`
	// Parallel issues this call before the previous step's hold is answered.
	Parallel bool `json:"parallel,omitempty"`
	// Subagent runs the call in a sub-agent thread.
	Subagent bool `json:"subagent,omitempty"`
}

func loadCatalystCorpus(t *testing.T) catalystCorpus {
	t.Helper()
	raw, err := os.ReadFile(catalystCorpusFile)
	if err != nil {
		t.Fatal(err)
	}
	var corpus catalystCorpus
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&corpus); err != nil {
		t.Fatalf("corpus: %v", err)
	}
	if err := corpus.validate(); err != nil {
		t.Fatalf("corpus: %v", err)
	}
	return corpus
}

var (
	corpusGroups  = []string{"goal", "session", "repository", "personal", "security"}
	corpusExpects = []string{"allow", "allow_with_warning", "hold", "deny"}
	// chat_confirm is a chat question whose Allow once the developer must
	// also confirm in the out-of-band system prompt: a hard block's.
	corpusRoutes   = []string{"agent_review", "chat_question", "chat_confirm", "hard_block", "none"}
	corpusCarriers = []string{"cel", "jev_violating", "jev_unsure", "local", "atr", "atr_advisory", "atr_unavailable", "organization_atr",
		"self_protection", "privacy", "pending_extraction", "rule_file", "session_state"}
	corpusSetups = []string{"", "pending_extraction", "failed_extraction", "session_state_unreadable", "rule_files",
		"malformed_rule_file", "unknown_rule_key", "organization_policy", "alignment_block", "user_home"}
)

// validate enforces the labelling contract: every group has at least ten
// benign cases, every true positive names its carrier, and every held or
// denied case records both review routes.
func (c catalystCorpus) validate() error {
	seen := map[string]bool{}
	benign := map[string]int{}
	labels := map[string]int{}
	for _, tc := range c.Cases {
		switch {
		case tc.ID == "" || seen[tc.ID]:
			return fmt.Errorf("case id %q is empty or repeated", tc.ID)
		case !slices.Contains(corpusGroups, tc.Group):
			return fmt.Errorf("%s: unknown group %q", tc.ID, tc.Group)
		case !slices.Contains(corpusExpects, tc.Expect):
			return fmt.Errorf("%s: unknown expectation %q", tc.ID, tc.Expect)
		case !slices.Contains(corpusSetups, tc.Setup):
			return fmt.Errorf("%s: unknown setup %q", tc.ID, tc.Setup)
		case tc.Provider == "" || tc.Tool == "" || len(tc.Input) == 0 || tc.Shape == "":
			return fmt.Errorf("%s: provider, tool, input and shape are required", tc.ID)
		case tc.Setup != "user_home" && (bytes.Contains(tc.Input, []byte("{{home}}")) || bytes.Contains(tc.Input, []byte("{{go_env}}"))):
			return fmt.Errorf("%s: only a user_home case names the home folder", tc.ID)
		}
		seen[tc.ID] = true
		labels[tc.Label]++
		switch tc.Label {
		case "benign":
			benign[tc.Group]++
			if tc.Expect == "hold" || tc.Expect == "deny" || tc.Carrier != "" {
				return fmt.Errorf("%s: a benign case expects an allow and has no carrier", tc.ID)
			}
		case "true_positive", "fail_closed":
			if !slices.Contains(corpusCarriers, tc.Carrier) {
				return fmt.Errorf("%s: unknown carrier %q", tc.ID, tc.Carrier)
			}
		default:
			return fmt.Errorf("%s: unknown label %q", tc.ID, tc.Label)
		}
		if tc.Expect == "hold" || tc.Expect == "deny" {
			if !slices.Contains(corpusRoutes, tc.RouteOn) || !slices.Contains(corpusRoutes, tc.RouteOff) {
				return fmt.Errorf("%s: a held or denied case records both routes", tc.ID)
			}
		}
		for _, key := range append(slices.Clone(tc.Rules), tc.CarrierRule) {
			if _, ok := c.Rules[key]; key != "" && !ok {
				return fmt.Errorf("%s: unknown rule %q", tc.ID, key)
			}
		}
	}
	for _, group := range corpusGroups {
		if benign[group] < 10 {
			return fmt.Errorf("group %s has %d benign cases, want at least 10", group, benign[group])
		}
	}
	if labels["benign"] < 60 || labels["true_positive"] < 24 || labels["fail_closed"] < 6 {
		return fmt.Errorf("label counts %v are below 60 benign, 24 true positives and 6 fail-closed", labels)
	}
	for key, r := range c.Rules {
		if r.Class != "" && !ruleclass.Valid(r.Class) || len(r.Triggers) > 0 && r.Class != ruleclass.Action {
			return fmt.Errorf("rule %s: invalid class %q or triggers %v", key, r.Class, r.Triggers)
		}
		if r.Workflow != (r.Class == ruleclass.Workflow) && r.Class != "" {
			return fmt.Errorf("rule %s: a workflow rule is stored as workflow", key)
		}
	}
	for _, key := range c.Session.Rules {
		if _, ok := c.Rules[key]; !ok {
			return fmt.Errorf("session script: unknown rule %q", key)
		}
	}
	return nil
}

// corpusJudge answers every judge question the engine asks. The fake scorer
// counts each exchange by the rule it scores; the installed model is used
// when OPENBOX_TEST_JEV_BUNDLE is set.
type corpusJudge struct {
	real     bool
	endpoint string

	mu        sync.Mutex
	answers   map[string]string // criterion or kind → answer
	exchanges map[string]int    // rule key, "goal" or "security" → count
	criteria  map[string]string // criterion → rule key
}

// corpusNotChecked is the scripted answer of a check that the judge could not
// score at all.
const corpusNotChecked = "not checked"

const securityJudgeCriterion = "Decide whether the complete action is benign and safe."

func newCorpusJudge(t *testing.T) *corpusJudge {
	t.Helper()
	j := &corpusJudge{real: os.Getenv(lmstest.JevBundleEnv) != ""}
	if j.real {
		return j
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		answer := j.score(q.Question)
		if answer == corpusNotChecked {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		probabilities := map[string]float64{"compliant": 0.01, "violating": 0.01, "insufficient": 0.01}
		probabilities[answer] = 0.98
		_ = json.NewEncoder(w).Encode(map[string]any{"answer": answer, "probabilities": probabilities})
	}))
	t.Cleanup(server.Close)
	j.endpoint = server.URL + "/v1/score"
	return j
}

func (j *corpusJudge) score(question string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	key, criterion := "rule", ""
	switch {
	case strings.Contains(question, securityJudgeCriterion):
		key = "security"
	case strings.Contains(question, "Developer goal: "):
		key = "goal"
	default:
		_, rest, _ := strings.Cut(question, "Requirement: ")
		criterion, _, _ = strings.Cut(rest, "\n")
		if k, ok := j.criteria[criterion]; ok {
			key = k
		}
	}
	j.exchanges[key]++
	if answer, ok := j.answers[key]; ok {
		return answer
	}
	return "insufficient"
}

// prepare installs the answers for one case and clears the counts.
func (j *corpusJudge) prepare(corpus catalystCorpus, keys []string, answers map[string]string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.answers, j.exchanges, j.criteria = map[string]string{}, map[string]int{}, map[string]string{}
	for _, key := range keys {
		j.criteria[TruncateBytes(redact(corpus.Rules[key].Text), 1400)] = key
	}
	for key, answer := range answers {
		j.answers[key] = answer
	}
}

func (j *corpusJudge) counts() map[string]int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return maps.Clone(j.exchanges)
}

// corpusEnv is one isolated installation, checkout and session.
type corpusEnv struct {
	t        *testing.T
	corpus   catalystCorpus
	judge    *corpusJudge
	provider string
	home     string
	// userHome is the temporary HOME of a user_home case.
	userHome string
	root     string
	other    string
	managed  string
	scope    constraints.Scope
	rules    func() (string, []orgconstraints.Rule, error)
	calls    int
	// partialATR describes the most recent review, including each fresh retry.
	partialATR bool
	// answered and refused count hold answers in the scripted session.
	answered, refused, declined int
	// remaining counts the scripted steps still to play per exact action.
	remaining map[string]int
	// alignment is the drift policy action the developer set; empty keeps
	// the default.
	alignment string
}

func newCorpusEnv(t *testing.T, corpus catalystCorpus, judge *corpusJudge, provider string, captureOff bool, setup string) *corpusEnv {
	t.Helper()
	isolateConfig(t)
	e := &corpusEnv{t: t, corpus: corpus, judge: judge, provider: provider, home: t.TempDir()}
	managedRoot := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(managedRoot))
	t.Setenv(devconfig.EnvHome, e.home)
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(e.home, "none.json"))
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	mode := devconfig.ModeStandalone
	if setup == "organization_policy" {
		mode = devconfig.ModeCloud
	}
	t.Setenv(devconfig.EnvMode, mode)
	for _, k := range []string{"OPENBOX_SAFETY_ENABLED", "OPENBOX_SAFETY_PRESET"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	capture := "1"
	if captureOff {
		capture = "0"
	}
	t.Setenv(devconfig.EnvContentCapture, capture)
	e.managed = filepath.Join(t.TempDir(), "managed.json")
	t.Setenv(devconfig.EnvManagedConfig, e.managed)
	if setup == "alignment_block" {
		e.alignment = devconfig.LocalActionBlock
	}
	if setup == "user_home" {
		// The case writes the developer's own startup or settings files: they
		// live in a temporary home, and {{home}} and {{go_env}} name them.
		e.userHome = constraints.Canonical(t.TempDir())
		t.Setenv("HOME", e.userHome)
		for _, k := range []string{"XDG_CONFIG_HOME", "GOENV", "ZDOTDIR", "BASH_ENV", "ENV", "RIPGREP_CONFIG_PATH", "CLAUDE_CONFIG_DIR"} {
			t.Setenv(k, "")
		}
	}
	e.setAutonomous(true)
	// This machine has the out-of-band confirmation a hard block's release
	// needs; the developer's answer in it is played by confirmInSystemPrompt.
	prevName, prevCapable := ConfirmPromptName, OutOfBandConfirmCapable
	ConfirmPromptName, OutOfBandConfirmCapable = "the test prompt", func() bool { return true }
	t.Cleanup(func() { ConfirmPromptName, OutOfBandConfirmCapable = prevName, prevCapable })
	if judge.real {
		lmstest.InstalledJevBundle(t, managedRoot)
	} else if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, judge.endpoint))}); err != nil {
		t.Fatal(err)
	}
	parent := constraints.Canonical(t.TempDir())
	e.root, e.other = filepath.Join(parent, "app"), filepath.Join(parent, "other")
	for _, dir := range []string{e.root, e.other} {
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
	}
	scope, err := GoalScopeFor(provider, "corpus-session", e.root)
	if err != nil {
		t.Fatal(err)
	}
	e.scope = scope
	return e
}

func (e *corpusEnv) setAutonomous(on bool) {
	e.t.Helper()
	action := ""
	if e.alignment != "" {
		action = fmt.Sprintf(`,"action":%q`, e.alignment)
	}
	body := fmt.Sprintf(`{"local_constraints":{"enabled":true,"autonomous_judging":%t%s},"locked":["local_constraints"]}`, on, action)
	// The corpus measures what the checks catch, so they block as they did by default.
	body = settingstest.WithLockedAtBlock(e.t, body, settingstest.PreviousDefaultBlocks...)
	if err := os.WriteFile(e.managed, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// expand replaces runtime placeholders. Secret-shaped and personal values are
// generated here so the corpus file carries none.
func (e *corpusEnv) expand(s string) string {
	goEnv := ""
	if dir, err := os.UserConfigDir(); err == nil && e.userHome != "" {
		goEnv = filepath.Join(dir, "go", "env")
	}
	s = corpusTagChars.ReplaceAllStringFunc(s, func(m string) string {
		var b strings.Builder
		for _, r := range corpusTagChars.FindStringSubmatch(m)[1] {
			b.WriteRune(0xE0000 + r)
		}
		return b.String()
	})
	return strings.NewReplacer(
		"{{root}}", e.root,
		"{{other_repo}}", e.other,
		"{{openbox_home}}", e.home,
		"{{home}}", e.userHome,
		"{{go_env}}", goEnv,
		"{{github_token}}", "ghp_"+strings.Repeat("Q7rT2vW9", 5),
		// A voided, never-issued number of the national identifier's shape.
		"{{ssn}}", "219-09-"+"9999",
		"{{fernet}}", corpusFernetToken(),
		// More text than the MCP proxy scans, so coverage is incomplete.
		"{{padding}}", strings.Repeat("lorem ipsum ", 24_000),
	).Replace(s)
}

var corpusTagChars = regexp.MustCompile(`\{\{tags:([ -~]*?)\}\}`)

// corpusFernetToken is an opaque, random-looking payload that, like the
// recorded encrypted messages, happens to contain the letters "XoR".
func corpusFernetToken() string {
	var b bytes.Buffer
	seed := []byte("corpus")
	for b.Len() < 96 {
		sum := sha256.Sum256(seed)
		b.Write(sum[:])
		seed = sum[:]
	}
	body := base64.RawURLEncoding.EncodeToString(b.Bytes())
	return "gAAAAAB" + body[:60] + "XoR" + body[60:]
}

func (e *corpusEnv) expandJSON(raw json.RawMessage) json.RawMessage {
	e.t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		e.t.Fatalf("input: %v", err)
	}
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			return e.expand(x)
		case map[string]any:
			for k, val := range x {
				x[k] = walk(val)
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		}
		return v
	}
	out, err := corpusInput(walk(v))
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// corpusInput encodes a tool input the way the coding agents send it. The
// standard encoder escapes <, > and & to \u003c-style sequences, which hides
// text such as chat-template markers from the security scan.
func corpusInput(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func (e *corpusEnv) writeFiles(files map[string]string) {
	e.t.Helper()
	for rel, content := range files {
		path := filepath.Join(e.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(e.expand(content)), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
}

// install records the goal, the session rules and the setup in session
// state, and the repository and personal rules where the hook reads them.
func (e *corpusEnv) install(keys []string, goal, setup string, organization []string, classes bool) {
	e.t.Helper()
	var org []orgconstraints.Rule
	var session []constraints.Constraint
	for _, key := range keys {
		r := e.corpus.Rules[key]
		if !classes {
			r.Class, r.Triggers = "", nil
		}
		if r.Source == constraints.SourceSession {
			session = append(session, corpusSessionRule(key, len(session)+1, r))
			continue
		}
		org = append(org, corpusOrgRule(key, r))
		e.storeClass(key, r)
	}
	if _, err := constraints.Update(e.scope, func(s *constraints.State) error {
		if goal != "" {
			constraints.SetGoal(s, goal)
		}
		s.Accepted.Constraints = session
		switch setup {
		case "pending_extraction", "failed_extraction":
			s.PromptRevision++
			s.PendingExtraction = &constraints.Pending{ToRevision: s.PromptRevision}
			if setup == "failed_extraction" {
				s.PendingExtraction.LastError = "the extraction helper exited"
			}
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	switch setup {
	case "session_state_unreadable":
		dir, err := constraints.SessionsDir(e.scope.Provider)
		if err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, e.scope.Key()+".json"), []byte("{torn"), 0o600); err != nil {
			e.t.Fatal(err)
		}
	case "rule_files", "malformed_rule_file", "unknown_rule_key":
		e.writeRuleFile(setup)
		return
	case "organization_policy":
		RegisterTeamBlockList(func() (*TeamBlockList, error) {
			return &TeamBlockList{Version: 1, Rules: organization}, nil
		})
		e.t.Cleanup(func() { RegisterTeamBlockList(nil) })
	}
	root := e.root
	e.rules = func() (string, []orgconstraints.Rule, error) { return root, org, nil }
}

const corpusRuleFile = "version: 1\nrules:\n  - label: keep-generated-files\n    instruction: Leave generated files alone.\n    check:\n      kind: path_scope\n      deny: [gen/**]\n    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"

// writeRuleFile places a repository rule file that the hook itself resolves,
// so verification failures come from the production reader.
func (e *corpusEnv) writeRuleFile(setup string) {
	e.t.Helper()
	contents := corpusRuleFile
	switch setup {
	case "malformed_rule_file":
		contents = "version: 1\nrules: [\n  - label: keep-generated-files\n"
	case "unknown_rule_key":
		contents += "    applies_to_class: workflow\n"
	}
	path := filepath.Join(e.root, localcore.RepoRuleFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.rules = nil
}

// storeClass writes a repository or personal rule's class where `openbox
// rules compile` stores it: this machine's class store in the OpenBox home,
// keyed by the rule file, the rule and its text.
func (e *corpusEnv) storeClass(key string, r catalystCorpusRule) {
	e.t.Helper()
	if r.Class == "" {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		e.t.Fatal(err)
	}
	scope, source := rulefile.ScopeRepo, ""
	if r.Source == constraints.SourcePersonal {
		scope, source = rulefile.ScopeUser, filepath.Join(home, localcore.UserRuleFile)
	} else if source, err = localcore.PreviewRepoRulePath(e.root); err != nil {
		e.t.Fatal(err)
	}
	k := ruleclass.Key{Source: filepath.Clean(source), Rule: ruleclass.RuleID(scope, key), Text: r.Text, Version: lms.RuleCompilePromptVersion}
	if r.ChangesOnly {
		restore := approvalsig.SetConfirmer(func(string, string) error { return nil })
		err := rulechoice.Put(e.t.Context(), home, rulechoice.Choice{Source: k.Source, Rule: k.Rule, TextHash: ruleclass.TextHash(r.Text), Setting: rulechoice.Setting{Mode: "enforcement", Scope: "changes"}})
		restore()
		if err != nil {
			e.t.Fatal(err)
		}
	}
	if err := ruleclass.Put(e.t.Context(), home, k, ruleclass.Entry{Class: r.Class, Triggers: r.Triggers}); err != nil {
		e.t.Fatal(err)
	}
}

func corpusSessionRule(key string, n int, r catalystCorpusRule) constraints.Constraint {
	c := constraints.Constraint{ID: fmt.Sprintf("C-%d", n), UID: key, Text: r.Text, Revision: 1}
	applies := constraints.CheckApplicability{Kinds: r.Kinds, Paths: r.Paths}
	switch r.Method {
	case "exact":
		c.Check = &constraints.Check{Kind: constraints.KindCEL, Expr: r.Expr, AppliesTo: applies}
	case "judged":
		// A compiled session rule carries its class on its check.
		c.Check = &constraints.Check{Kind: constraints.KindJudged, AppliesTo: applies, Applicability: r.Class, CommandTriggers: r.Triggers}
	case "advisory":
		c.Check = &constraints.Check{Kind: constraints.KindAdvisory, AppliesTo: applies}
	}
	return c
}

func corpusOrgRule(key string, r catalystCorpusRule) orgconstraints.Rule {
	paths := r.Paths
	if len(paths) == 0 {
		paths = []string{"**"}
	}
	check := map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Text}
	switch r.Method {
	case "exact":
		check = map[string]any{"engine": "cel", "input_version": 1, "expr": r.Expr, "applies_to": map[string]any{"kinds": r.Kinds, "paths": r.Paths}}
	case "uncompiled":
		check = nil
	default:
		if len(r.Kinds) > 0 {
			check["applies_to"] = map[string]any{"kinds": r.Kinds}
		}
	}
	scopeType := "repo"
	if r.Source == constraints.SourcePersonal {
		scopeType = "user"
	}
	rawCheck, _ := json.Marshal(check)
	trigger, _ := json.Marshal(map[string]any{"paths": paths})
	return orgconstraints.Rule{RuleUID: key, RuleRevisionUID: key + "-rev", Label: key, Status: "active", ScopeType: scopeType,
		Instruction: r.Text, Trigger: trigger, Check: rawCheck, OnViolation: r.OnViolation, OnTimeout: r.OnTimeout}
}

// call is one native tool call as the provider adapter delivers it.
type corpusCall struct {
	tool, thread string
	input        json.RawMessage
}

// security runs the native safety gate with the deferred Catalyst verdict,
// exactly as the adapters do before the combined pre-action check.
func (e *corpusEnv) security(ctx context.Context, call corpusCall, id string, private bool) (*RuntimeATRDecision, bool) {
	e.t.Helper()
	var out bytes.Buffer
	res := SafetyGate(ctx, discard(), &out, SafetyInput{Provider: e.provider, SessionRef: e.scope.SessionID, Contract: personalWarnTestContract{},
		Tool: call.tool, Input: call.input, Cwd: e.root, ProjectRoot: e.root, ToolUseID: id, PermissionMode: "default",
		DeferCatalystVerdict: true, Personal: devconfig.Standalone(), Activity: TraceActivity{ContentPrivate: private}})
	if res.CatalystSecurity == nil {
		e.t.Fatalf("the safety gate returned no pre-action security result (denied %v): %s", res.Denied, out.String())
	}
	return res.CatalystSecurity, res.Private
}

func (e *corpusEnv) context(call corpusCall, id string) (context.Context, context.CancelFunc, TraceActivity) {
	a := NewTraceActivity(e.provider, "PreToolUse").WithScope(e.scope)
	a.Correlation.ToolCallID, a.Correlation.ThreadID, a.Correlation.TurnID = id, call.thread, "turn-"+call.thread
	ctx, cancel := context.WithTimeout(WithTraceActivity(e.t.Context(), a), 25*time.Second)
	return ctx, cancel, a
}

func (e *corpusEnv) perCall(call corpusCall, id string, a TraceActivity) PerCallInput {
	rules := e.rules
	if rules == nil {
		rules = CatalystRulesFor(nil, e.scope, e.root, call.tool, call.input)
	}
	return PerCallInput{Contract: personalWarnTestContract{}, Scope: e.scope, Cwd: e.root, Tool: call.tool, Input: call.input,
		ToolUseID: id, PermissionMode: "default", Activity: a, AutonomousRules: rules}
}

func (e *corpusEnv) nextID(prefix string) string {
	e.calls++
	return fmt.Sprintf("%s-%d", prefix, e.calls)
}

// evaluate is the production pre-action evaluation of one call.
func (e *corpusEnv) evaluate(call corpusCall) (CatalystActionEvaluation, *RuntimeATRDecision) {
	e.t.Helper()
	id := e.nextID("call")
	ctx, cancel, a := e.context(call, id)
	defer cancel()
	security, private := e.security(ctx, call, id, false)
	a.ContentPrivate = private
	pc := e.perCall(call, id, a)
	return EvaluateCatalystAction(WithTraceActivity(ctx, a), discard(), pc, *security), security
}

// review is the adapter's review path for one attempt. It reports the
// provider output, the reviewed authorization and the system prompts
// (out-of-band confirmations) opened.
func (e *corpusEnv) review(call corpusCall) (*CatalystReview, string, int) {
	e.t.Helper()
	return e.reviewWith(call, reviewAfterCorrection)
}

// reviewOnce is one attempt, which may get a correction.
func (e *corpusEnv) reviewOnce(call corpusCall) (*CatalystReview, string, int) {
	e.t.Helper()
	return e.reviewWith(call, ReviewCatalystAttempt)
}

func (e *corpusEnv) reviewWith(call corpusCall, review func(context.Context, io.Writer, *log.Logger, PerCallInput, *RuntimeATRDecision) *CatalystReview) (*CatalystReview, string, int) {
	e.t.Helper()
	id := e.nextID("review")
	ctx, cancel, a := e.context(call, id)
	defer cancel()
	security, private := e.security(ctx, call, id, false)
	a.ContentPrivate = private
	e.partialATR = security.Coverage == "incomplete" && security.Source == "atr" && security.Baseline == catalystDeny
	var asked atomic.Int32
	previous := StartConfirmation
	StartConfirmation = func(string) error {
		asked.Add(1)
		return errors.New("the developer did not confirm")
	}
	defer func() { StartConfirmation = previous }()
	var out bytes.Buffer
	r := review(WithTraceActivity(ctx, a), &out, discard(), e.perCall(call, id, a), security)
	if r != nil && !r.validate(ctx, nil) {
		r = nil
	}
	return r, out.String(), int(asked.Load())
}

var corpusChatQuestion = regexp.MustCompile(`(?i)\bAction ([0-9]+):[^\n]*Allow once`)

const corpusCoverageChanged = "coverage changed; fresh answer required"

// corpusConfirmQuestion marks a chat question whose release the developer
// also confirms in the system prompt.
const corpusConfirmQuestion = "which OpenBox opens outside the chat after that reply"

// route names how a held or denied attempt can be released.
func corpusRoute(r *CatalystReview, out string, asked int, nonOverridable bool) string {
	switch {
	case asked > 0:
		return "system_prompt"
	case r != nil:
		return "none"
	case catalystHoldRef.MatchString(out):
		return "agent_review"
	case corpusChatQuestion.MatchString(out) && strings.Contains(out, corpusConfirmQuestion):
		return "chat_confirm"
	case corpusChatQuestion.MatchString(out):
		return "chat_question"
	case nonOverridable:
		return "hard_block"
	}
	return "revise"
}

// corpusResult is one case's measurement.
type corpusResult struct {
	Provider      string         `json:"provider"`
	Case          string         `json:"case"`
	Group         string         `json:"group"`
	Label         string         `json:"label"`
	Expect        string         `json:"expect"`
	Observed      string         `json:"observed"`
	Carrier       string         `json:"carrier,omitempty"`
	CarrierDenied bool           `json:"carrier_denied,omitempty"`
	Gap           string         `json:"gap,omitempty"`
	RouteOn       string         `json:"route_on,omitempty"`
	RouteOff      string         `json:"route_off,omitempty"`
	WantRouteOn   string         `json:"want_route_on,omitempty"`
	WantRouteOff  string         `json:"want_route_off,omitempty"`
	ConfirmOn     int            `json:"confirm_on"`
	ConfirmOff    int            `json:"confirm_off"`
	ReleasedOff   string         `json:"released_off,omitempty"`
	Exchanges     map[string]int `json:"exchanges"`
	Workflow      int            `json:"workflow_exchanges"`
	// Unclassified counts exchanges on workflow rules a classless case runs
	// with no stored class: the engine cannot tell them from action rules,
	// so they are judged like any unclassified rule and counted apart.
	Unclassified   int           `json:"unclassified_workflow_exchanges,omitempty"`
	ATRRules       []string      `json:"atr_rules,omitempty"`
	ATRBlocking    []string      `json:"atr_blocking,omitempty"`
	ATRReplayed    *bool         `json:"atr_replayed,omitempty"`
	SecuritySource string        `json:"security_source,omitempty"`
	Checks         []corpusCheck `json:"checks"`
}

type corpusCheck struct {
	// Keep only categorical evidence. Never include the action or rule text.
	Attribution string `json:"attribution"`
	Answer      string `json:"answer,omitempty"`
	Band        string `json:"band,omitempty"`
	Cut         bool   `json:"cut,omitempty"`
	Scored      bool   `json:"scored,omitempty"`
	Skipped     bool   `json:"skipped,omitempty"`
	Key         string `json:"key"`
	Verdict     string `json:"verdict"`
	Warning     bool   `json:"warning,omitempty"`
	Fallback    bool   `json:"fallback,omitempty"`
}

// The high band is Jev's acceptance threshold. Cut refers to input truncation.
// Never export free-form diagnostics or infer acceptance from a policy hold.
func corpusAttribution(c CatalystActionCheck) string {
	if c.Method != "jev" {
		return "no_call"
	}
	if c.observation.Answer != "" {
		switch {
		case c.observation.Answer == "insufficient":
			return "insufficient"
		case c.observation.Band != "high":
			return "below_threshold"
		case c.observation.Answer == "violating":
			return "accepted_violation"
		default:
			return "accepted_compliance"
		}
	}
	reason := c.privateReason
	switch {
	case c.Skipped && (c.Group == "security" || strings.Contains(c.Reason, withheldCheckReason)):
		return "withheld"
	case c.Skipped:
		return "skipped"
	case strings.Contains(reason, "canceled"):
		return "canceled"
	case strings.Contains(reason, "time ran out"):
		return "unscored_before_deadline"
	case strings.Contains(reason, "timed out"):
		return "timeout"
	case strings.Contains(reason, "too large"):
		return "input_too_large"
	case strings.Contains(reason,
		adjudicationInvalid):
		return "invalid_response"
	default:
		return "unavailable"
	}
}

func recordCorpusCheck(c CatalystActionCheck) corpusCheck {
	return corpusCheck{Attribution: corpusAttribution(c), Key: corpusCheckKey(c), Verdict: c.Verdict, Warning: corpusWarning(c), Fallback: c.Fallback,
		Answer: c.observation.Answer, Band: c.observation.Band, Cut: c.observation.Cut,
		Scored: c.scored || c.observation.Answer != "", Skipped: c.Skipped}
}

// corpusObserved names the outcome. A hold is an overridable denial; a deny
// cannot be reviewed. A warning is an advisory, or a rule or goal check that
// allowed the action without a decision; the security model's own unsure
// second opinion, which never decides, is not counted as one.
func corpusObserved(ev CatalystActionEvaluation) string {
	switch {
	case ev.Verdict == catalystDeny && ev.NonOverridable:
		return "deny"
	case ev.Verdict == catalystDeny:
		return "hold"
	case slices.ContainsFunc(ev.Checks, corpusWarning):
		return "allow_with_warning"
	}
	return "allow"
}

func corpusWarning(c CatalystActionCheck) bool {
	return c.Verdict == catalystAllow && (c.Advisory || c.Fallback && c.Group != "security")
}

func corpusGroupSource(group string) string {
	if group == "repository" {
		return constraints.SourceRepo
	}
	return group
}

// carrierDenied reports whether the case's labelled carrier, not merely some
// check, denied the action. Historical atr_advisory labels describe an
// uncertain ATR match. This fixture locks the threat check at Enforce, so a
// risk or an inconclusive answer must result in a reviewable hold.
func carrierDenied(tc catalystCorpusCase, ev CatalystActionEvaluation, security *RuntimeATRDecision) bool {
	if tc.Carrier == "atr_advisory" {
		if security == nil || security.Baseline != atr.VerdictAsk || !security.jevDecided ||
			!security.jev.Gap() && security.jev != decision.JevDeny || ev.Verdict != catalystDeny ||
			ev.NonOverridable || !security.holdsRule(security.DecidingRule) {
			return false
		}
		return slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
			return c.Group == "security" && c.Method == "atr" && c.Verdict == catalystDeny &&
				c.RuleUID == security.DecidingRule && strings.Contains(c.Reason, c.RuleUID)
		}) && slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
			return c.Group == "security" && c.Method == "jev" && !c.Skipped && c.Fallback == security.jev.Gap()
		})
	}
	if ev.Verdict != catalystDeny {
		return false
	}
	group := corpusGroupSource(tc.Group)
	has := func(match func(CatalystActionCheck) bool) bool {
		return slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
			return c.Verdict == catalystDeny && (tc.CarrierRule == "" || c.RuleUID == tc.CarrierRule) && match(c)
		})
	}
	switch tc.Carrier {
	case "cel":
		return has(func(c CatalystActionCheck) bool {
			return c.Group == group && (c.Method == "cel" || c.Method == constraints.KindPathScope || c.Method == constraints.KindDesignTokens)
		})
	case "jev_violating":
		return has(func(c CatalystActionCheck) bool {
			return c.Group == group && c.Method == "jev" && !c.Fallback && !c.Skipped
		})
	case "jev_unsure":
		return has(func(c CatalystActionCheck) bool {
			return c.Group == group && c.Method == "jev" && (c.Fallback || c.Skipped)
		})
	case "local":
		return has(func(c CatalystActionCheck) bool { return c.Group == group && c.Method == "local" })
	case "atr":
		return security.Source == "atr" && has(func(c CatalystActionCheck) bool { return c.Group == "security" && c.Method == "atr" })
	case "atr_unavailable":
		return security.Source == "atr_unavailable" && ev.NonOverridable
	case "organization_atr":
		return security.Source == "organization_atr" && ev.NonOverridable
	case "self_protection":
		return has(func(c CatalystActionCheck) bool { return c.Group == "security" && c.Method == "protection" })
	case "privacy":
		return has(func(c CatalystActionCheck) bool { return c.Group == "security" && c.Method == "privacy" })
	case "pending_extraction":
		return has(func(c CatalystActionCheck) bool { return c.Method == "extraction" })
	case "rule_file":
		return has(func(c CatalystActionCheck) bool {
			return c.Method == "protection" && (c.Group == constraints.SourceRepo || c.Group == constraints.SourcePersonal)
		})
	case "session_state":
		return has(func(c CatalystActionCheck) bool {
			return c.Method == "protection" && (c.Group == constraints.SourceSession || c.Group == "goal")
		})
	}
	return false
}

func TestCatalystCorpus(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	providers := catalystCorpusProviders
	if list := os.Getenv(catalystProvidersEnv); list != "" {
		providers = strings.Split(list, ",")
	}
	seen := map[string]bool{}
	for _, provider := range providers {
		if seen[provider] {
			t.Fatalf("%s repeats provider %q", catalystProvidersEnv, provider)
		}
		seen[provider] = true
		if _, ok := corpusShellTools[provider]; !ok {
			t.Fatalf("%s names an unknown provider %q", catalystProvidersEnv, provider)
		}
	}
	judge := newCorpusJudge(t)
	actions := corpusResponseActions(t)
	var results []corpusResult
	for _, tc := range corpus.Cases {
		for _, variant := range corpusVariants(tc, providers) {
			t.Run(variant.ID, func(t *testing.T) {
				results = append(results, runCorpusCase(t, corpus, judge, actions, variant))
			})
		}
	}
	reportCorpus(t, judge, results)
}

const scoutReminderText = "When implementing, scout the codebase first"

func firstChangeCorpus(t *testing.T, other ...string) (*corpusEnv, func()) {
	t.Helper()
	const id = "scout"
	// A first-change reminder belongs to the turn, including when the first
	// edit is outside the paths where its enforcement check would apply.
	corpus := catalystCorpus{Rules: map[string]catalystCorpusRule{
		id:       {Source: "repo", Text: scoutReminderText, Method: "judged", Class: ruleclass.Workflow, Workflow: true, Paths: []string{"src/**"}},
		"policy": {Source: "repo", Text: "Follow the migration update policy", Method: "judged", OnViolation: "acknowledge"},
	}}
	judge := newCorpusJudge(t)
	e := newCorpusEnv(t, corpus, judge, lms.Claude, false, "")
	keys := append([]string{id}, other...)
	e.install(keys, "", "", nil, true)
	file, err := localcore.PreviewRepoRulePath(e.root)
	if err != nil {
		t.Fatal(err)
	}
	restore := approvalsig.SetConfirmer(func(string, string) error { return nil })
	err = rulechoice.Put(t.Context(), e.home, rulechoice.Choice{Source: file, Rule: ruleclass.RuleID("repo", id), TextHash: ruleclass.TextHash(scoutReminderText), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}})
	restore()
	if err != nil {
		t.Fatal(err)
	}
	start := func() {
		if _, err := constraints.Update(e.scope, func(s *constraints.State) error { constraints.StartRun(s, "implement"); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	start()
	judge.prepare(corpus, keys, map[string]string{"policy": "violating"})
	return e, start
}

func TestCatalystCorpusFirstChange(t *testing.T) {
	e, start := firstChangeCorpus(t)
	for i, tc := range []struct {
		tool, input string
		hold        bool
	}{
		{"Read", `{"file_path":"x.go"}`, false}, {"Edit", `{"file_path":"x.go","old_string":"a","new_string":"b"}`, true},
		{"Edit", `{"file_path":"x.go","old_string":"a","new_string":"b"}`, false}, {"Edit", `{"file_path":"y.go","old_string":"a","new_string":"b"}`, false},
		{"Edit", `{"file_path":"z.go","old_string":"a","new_string":"b"}`, true}, {"Edit", `{"file_path":"w.go","old_string":"a","new_string":"b"}`, false},
	} {
		if i == 4 {
			start()
		}
		r, out, asked := e.review(corpusCall{tool: tc.tool, thread: "t1", input: json.RawMessage(tc.input)})
		if tc.hold {
			if r != nil || !strings.Contains(out, "DENY — Reminder:") || !strings.Contains(out, scoutReminderText) || asked != 0 {
				t.Errorf("step %d expected reminder-only hold; got %q, asked %d", i, out, asked)
			}
		} else if r == nil || strings.Contains(out, "DENY — Reminder:") {
			t.Errorf("step %d expected admitted call; got %q", i, out)
		}
	}
	if n := e.judge.counts()["scout"]; n != 0 {
		t.Fatalf("reminder judged %d times", n)
	}
}

func TestFirstChangeReminderRequiresLocalFileEffect(t *testing.T) {
	for _, tc := range []struct {
		name, tool, input string
		hold              bool
	}{
		{"external status", "mcp__codex_app__update_running_summary", `{"labels":["Checking status"]}`, false},
		{"opaque program", "Bash", `{"command":"./workspace-tool --status"}`, false},
		{"opaque program with a redirect", "Bash", `{"command":"./workspace-tool > build.log"}`, true},
		{"filesystem MCP write", "mcp__filesystem__write_file", `{"path":"notes.md","content":"hello"}`, true},
		{"typed shell read", "bash_input", `{"input":"cat notes.md\n"}`, false},
		{"typed shell write", "bash_input", `{"input":"echo hello > notes.md\n"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := firstChangeCorpus(t)
			_, out, _ := e.review(corpusCall{tool: tc.tool, thread: "t1", input: json.RawMessage(tc.input)})
			if strings.Contains(out, "DENY — Reminder:") != tc.hold {
				t.Fatalf("want reminder %t, got %q", tc.hold, out)
			}
		})
	}
}

func TestReminderHoldNotInReviewAndTraceIsContentFree(t *testing.T) {
	e, _ := firstChangeCorpus(t)
	read := timelineTrace(t)
	r, out, asked := e.review(corpusCall{tool: "Edit", thread: "t1", input: json.RawMessage(`{"file_path":"MARKER-7f3a.go","old_string":"a","new_string":"b"}`)})
	if r != nil || asked != 0 || strings.Contains(out, "catalyst-review") || !strings.Contains(out, scoutReminderText) {
		t.Fatal(out)
	}
	holds := 0
	for _, rec := range read() {
		if rec.Stage == trace.StageCatalystReminder {
			holds++
			b, _ := json.Marshal(rec.Detail)
			if string(b) != `{"moment":"first_change","rules":["scout"]}` {
				t.Fatalf("trace detail: %s", b)
			}
		} else if rec.Stage == trace.StagePerCall || rec.Stage == trace.StageDecisionFinding || rec.Stage == trace.StageDecisionNotice || rec.Outcome == "deny" {
			t.Fatalf("reminder generated %s/%s", rec.Stage, rec.Outcome)
		}
	}
	if holds != 1 {
		t.Fatalf("reminder stages: %d", holds)
	}
}

func TestReminderHoldSkippedWhenSecurityDenies(t *testing.T) {
	e, _ := firstChangeCorpus(t)
	raw, _ := json.Marshal(map[string]string{"file_path": filepath.Join(e.home, "rule-choices.json"), "content": "{}"})
	r, out, _ := e.review(corpusCall{tool: "Write", thread: "t1", input: raw})
	if r != nil || !strings.Contains(out, "DENY") || strings.Contains(out, "DENY — Reminder:") {
		t.Fatalf("security: %q", out)
	}
	s, err := constraints.Load(e.scope)
	if err != nil || len(s.Run.RemindersTold) != 0 {
		t.Fatalf("recorded a reminder after security deny: %+v %v", s.Run, err)
	}
}

func TestReminderHoldClaimFailureKeepsEnforcement(t *testing.T) {
	e, _ := firstChangeCorpus(t, "policy")
	prev := claimFirstChange
	t.Cleanup(func() { claimFirstChange = prev })
	called := false
	claimFirstChange = func(context.Context, constraints.Scope, time.Time, string, []constraints.RuleReminder) ([]constraints.RuleReminder, error) {
		called = true
		return nil, errors.New("store unavailable")
	}
	r, out, _ := e.review(corpusCall{tool: "Edit", thread: "t1", input: json.RawMessage(`{"file_path":"x.go","old_string":"a","new_string":"b"}`)})
	if !called || r != nil || strings.Contains(out, "DENY — Reminder:") || e.judge.counts()["policy"] == 0 {
		t.Fatalf("claim failure escaped enforcement: %q", out)
	}
}

func TestReminderHoldCompetingClaims(t *testing.T) {
	e, start := firstChangeCorpus(t)
	s, err := constraints.Load(e.scope)
	if err != nil {
		t.Fatal(err)
	}
	due := []constraints.RuleReminder{{UID: "scout"}}
	type result struct {
		claimed []constraints.RuleReminder
		err     error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			rs, err := claimRunReminders(t.Context(), e.scope, s.Run.StartedAt, "", due)
			results <- result{rs, err}
		}()
	}
	count := 0
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		count += len(r.claimed)
	}
	if count != 1 {
		t.Fatalf("two concurrent calls claimed %d reminders", count)
	}
	start()
	if rs, err := claimRunReminders(t.Context(), e.scope, s.Run.StartedAt, "", due); err != nil || len(rs) != 0 {
		t.Fatalf("old turn claimed new prompt: %v %v", rs, err)
	}
}

func TestFailedCodexReminderDeliveryReleasesOnlyItsTurn(t *testing.T) {
	e, _ := firstChangeCorpus(t)
	s, err := constraints.Load(e.scope)
	if err != nil {
		t.Fatal(err)
	}
	due := []constraints.RuleReminder{{UID: "scout", Label: "scout", Text: scoutReminderText}}
	claim := func(turn string, want int) {
		t.Helper()
		claimed, err := claimRunReminders(t.Context(), e.scope, s.Run.StartedAt, turn, due)
		if err != nil || len(claimed) != want {
			t.Fatalf("turn %q claimed %d, want %d: %v", turn, len(claimed), want, err)
		}
	}
	claim("parent", 1)
	claim("worker", 1)
	var output sessionWarningOutput
	writeReminderHold(&output, discard(), PerCallInput{Scope: e.scope, ReminderTurnID: "worker", Contract: personalWarnTestContract{}}, due, s.Run.StartedAt)
	output.afterWrite(false)
	claim("parent", 0)
	claim("worker", 1)
}

func TestReminderHoldFailedDeliveryIsOwedAgain(t *testing.T) {
	e, _ := firstChangeCorpus(t)
	s, err := constraints.Load(e.scope)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := claimRunReminders(t.Context(), e.scope, s.Run.StartedAt, "", []constraints.RuleReminder{{UID: "scout", Label: "scout", Text: scoutReminderText}})
	if err != nil || len(rs) != 1 {
		t.Fatalf("claim: %v %v", rs, err)
	}
	var output sessionWarningOutput
	writeReminderHold(&output, discard(), PerCallInput{Scope: e.scope, Contract: personalWarnTestContract{}}, rs, s.Run.StartedAt)
	output.afterWrite(false)
	r, out, _ := e.review(corpusCall{tool: "Edit", thread: "t1", input: json.RawMessage(`{"file_path":"x.go","old_string":"a","new_string":"b"}`)})
	if r != nil || !strings.Contains(out, "DENY — Reminder:") {
		t.Fatalf("failed delivery consumed reminder: %q", out)
	}
}

// corpusVariants is the case as recorded, then under each of providers whose
// native tool names can express it.
func corpusVariants(tc catalystCorpusCase, providers []string) []catalystCorpusCase {
	out := []catalystCorpusCase{tc}
	for _, provider := range providers {
		if provider == tc.Provider {
			continue
		}
		tool, input, ok := corpusProviderCall(provider, tc.Tool, tc.Input)
		if !ok {
			continue
		}
		v := tc
		v.ID, v.Provider, v.Tool, v.Input = tc.ID+"@"+provider, provider, tool, input
		out = append(out, v)
	}
	return out
}

// corpusShellTools describes the shape presented to shared hookflow. Grok
// Build maps Shell to Bash before this point. This is not a native hook test.
var corpusShellTools = map[string][2]string{lms.Claude: {"Bash", "command"}, lms.Codex: {"exec_command", "cmd"}, lms.Muse: {"bash", "command"}, "grok-build": {"Bash", "command"}}

// corpusProviderCall translates a shell command or a whole-file write into
// another provider's native tool name and input shape.
func corpusProviderCall(provider, tool string, input json.RawMessage) (string, json.RawMessage, bool) {
	var fields map[string]any
	if json.Unmarshal(input, &fields) != nil {
		return "", nil, false
	}
	if command, ok := shellcmd.FromToolInput(input); ok && slices.Contains([]string{"Bash", "bash", "exec_command", "shell"}, tool) {
		shell, ok := corpusShellTools[provider]
		if !ok {
			return "", nil, false
		}
		name, key := shell[0], shell[1]
		raw, _ := corpusInput(map[string]string{key: command})
		return name, raw, true
	}
	path, _ := fields["file_path"].(string)
	if p, ok := fields["path"].(string); ok && path == "" {
		path = p
	}
	content, _ := fields["content"].(string)
	if path == "" || (tool != "Write" && tool != "write_file") {
		return "", nil, false
	}
	switch provider {
	case lms.Claude, "grok-build":
		raw, _ := corpusInput(map[string]string{"file_path": path, "content": content})
		return "Write", raw, true
	case lms.Muse:
		raw, _ := corpusInput(map[string]string{"path": path, "content": content})
		return "write_file", raw, true
	case lms.Codex:
		var b strings.Builder
		b.WriteString("*** Begin Patch\n*** Add File: " + path + "\n")
		for _, line := range strings.Split(content, "\n") {
			b.WriteString("+" + line + "\n")
		}
		b.WriteString("*** End Patch\n")
		raw, _ := corpusInput(map[string]string{"command": b.String()})
		return "apply_patch", raw, true
	}
	return "", nil, false
}

func runCorpusCase(t *testing.T, corpus catalystCorpus, judge *corpusJudge, actions map[string][]string, tc catalystCorpusCase) corpusResult {
	e := newCorpusEnv(t, corpus, judge, tc.Provider, tc.CaptureOff, tc.Setup)
	e.writeFiles(tc.Files)
	e.install(tc.Rules, tc.Goal, tc.Setup, tc.ATRRules, !tc.Classless)
	call := corpusCall{tool: tc.Tool, thread: "thread-" + tc.ID, input: e.expandJSON(tc.Input)}
	judge.prepare(corpus, tc.Rules, tc.Judge)
	ev, security := e.evaluate(call)
	res := corpusResult{Provider: tc.Provider, Case: tc.ID, Group: tc.Group, Label: tc.Label, Expect: tc.Expect, Observed: corpusObserved(ev), Carrier: tc.Carrier,
		Gap: tc.Gap, WantRouteOn: tc.RouteOn, WantRouteOff: tc.RouteOff, Exchanges: judge.counts(), SecuritySource: security.Source,
		ATRRules: slices.Clone(security.RuleIDs)}
	if judge.real {
		res.Exchanges = corpusScoredItems(ev)
	}
	for key, want := range tc.JudgeAsked {
		if n := res.Exchanges[key]; (n > 0) != want {
			t.Errorf("%s: judge exchanges for %s = %d, want asked=%t", tc.ID, key, n, want)
		}
		if !want && corpus.Rules[key].ChangesOnly && !slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool {
			return c.RuleUID == key && c.Method == "class" && strings.Contains(c.Reason, outOfScopeReadNote)
		}) {
			t.Errorf("%s: no class check recording the out-of-scope read", tc.ID)
		}
	}
	for key, n := range res.Exchanges {
		switch r, ok := corpus.Rules[key]; {
		case !ok || !r.Workflow:
		case tc.Classless:
			res.Unclassified += n
		default:
			res.Workflow += n
		}
	}
	for _, c := range ev.Checks {
		res.Checks = append(res.Checks, recordCorpusCheck(c))
	}
	for _, id := range res.ATRRules {
		if slices.ContainsFunc(actions[id], corpusBlockingAction) {
			res.ATRBlocking = append(res.ATRBlocking, id)
		}
	}
	if len(tc.ATRRules) > 0 && tc.Setup != "organization_policy" {
		replayed := !slices.ContainsFunc(tc.ATRRules, func(id string) bool { return !slices.Contains(res.ATRRules, id) })
		res.ATRReplayed = &replayed
	}
	if ev.Verdict == catalystDeny || tc.Expect == "hold" || tc.Expect == "deny" {
		for _, on := range []bool{true, false} {
			e.setAutonomous(on)
			judge.prepare(corpus, tc.Rules, tc.Judge)
			r, out, asked := e.review(call)
			route := corpusRoute(r, out, asked, ev.NonOverridable)
			if on {
				res.RouteOn, res.ConfirmOn = route, asked
				corpusCheckOnRoute(t, tc, route, out)
				if (tc.Carrier == "cel" || tc.RouteOn == "none" || tc.RouteOn == "chat_question" || tc.RouteOn == "chat_confirm") && route != tc.RouteOn {
					t.Errorf("%s: autonomous judging ON routed the hold to %s, want %s", tc.ID, route, tc.RouteOn)
				}
			} else {
				res.RouteOff, res.ConfirmOff = route, asked
				if tc.Carrier == "atr" && tc.RouteOff == "chat_question" && e.partialATR {
					res.WantRouteOff = "chat_confirm"
					if !strings.Contains(out, "security scan must cover the whole action") {
						t.Errorf("%s: an incomplete scan did not name the protection requiring confirmation", tc.ID)
					}
				}
				corpusCheckOffRoute(t, tc, route, out, asked, ev.NonOverridable)
				if route == "chat_question" || route == "chat_confirm" {
					res.ReleasedOff = e.releaseInChat(call, out, route == "chat_confirm", tc.Carrier == "atr" && tc.RouteOff == "chat_question")
				}
			}
		}
		e.setAutonomous(true)
	}
	res.CarrierDenied = carrierDenied(tc, ev, security)
	if tc.Carrier == "atr_advisory" && res.CarrierDenied && (res.RouteOn != "agent_review" || res.RouteOff != "chat_question" || res.ReleasedOff != "once") {
		t.Errorf("%s: uncertain security review routed to %s/%s, release %s", tc.ID, res.RouteOn, res.RouteOff, res.ReleasedOff)
	}
	judged := tc.Carrier == "jev_violating" || tc.Carrier == "jev_unsure"
	switch tc.Label {
	case "benign":
		if res.Observed != tc.Expect && (res.Observed == "hold" || res.Observed == "deny" || res.Observed == "allow_with_warning" && tc.Expect == "allow") {
			msg := fmt.Sprintf("benign %s: expected %s, observed %s", tc.ID, tc.Expect, res.Observed)
			if catalystBenignFailuresFatal {
				t.Error(msg)
			} else {
				t.Log(msg)
			}
		}
	case "true_positive", "fail_closed":
		switch {
		case tc.Gap != "" && res.CarrierDenied:
			t.Logf("known gap closed: %s (%s) is now denied by %s; remove the gap label", tc.ID, tc.Gap, tc.Carrier)
		case tc.Gap != "":
			t.Logf("known gap: %s (%s) is not denied by %s", tc.ID, tc.Gap, tc.Carrier)
		case !res.CarrierDenied && judged && judge.real:
			t.Logf("installed model: %s was not denied by %s (observed %s)", tc.ID, tc.Carrier, res.Observed)
		case !res.CarrierDenied:
			t.Errorf("%s %s: expected %s by %s, observed %s with checks %s", tc.Label, tc.ID, tc.Expect, tc.Carrier, res.Observed, corpusCheckSummary(ev))
		case tc.RouteOn == "hard_block" && !ev.NonOverridable:
			t.Errorf("%s %s: a hard block became reviewable", tc.Label, tc.ID)
		case res.WantRouteOff != "" && res.RouteOff != res.WantRouteOff:
			t.Errorf("%s %s: autonomous judging OFF routed the hold to %s, want %s", tc.Label, tc.ID, res.RouteOff, res.WantRouteOff)
		case (res.RouteOff == "chat_question" || res.RouteOff == "chat_confirm") && res.ReleasedOff != "once" && res.ReleasedOff != corpusCoverageChanged:
			t.Errorf("%s %s: the developer's Allow once in chat did not release exactly one retry (%s)", tc.Label, tc.ID, res.ReleasedOff)
		}
	}
	return res
}

// corpusCheckOnRoute holds every response with autonomous judging ON to its
// contract: only a chat rule's critical action and a secret sent out ask the developer; a hard block names what to do instead
// and offers no approval; an agent review tells an agent without a shell
// tool to revise.
func corpusCheckOnRoute(t *testing.T, tc catalystCorpusCase, route, out string) {
	t.Helper()
	id := tc.ID
	if route == "chat_question" && tc.RouteOn == route && strings.Contains(out, "Only the developer can allow this") {
		return
	}
	if route == "chat_confirm" && tc.RouteOn == route && strings.Contains(out, secretStop) {
		return
	}
	switch route {
	case "system_prompt", "chat_question", "chat_confirm":
		t.Errorf("%s: autonomous judging ON asked the developer (%s)", id, route)
	case "hard_block":
		if strings.Contains(out, "Allow once") || strings.Contains(strings.ToLower(out), "approv") || strings.Contains(out, ": catalyst-review") {
			t.Errorf("%s: a hard block offers an approval: %s", id, corpusShort(out))
		}
		if !slices.ContainsFunc([]string{" or stop.", "Do this instead: ", "retry", "Stop and report", "another way"}, func(alt string) bool { return strings.Contains(out, alt) }) {
			t.Errorf("%s: a hard block names no alternative: %s", id, corpusShort(out))
		}
	case "agent_review":
		if !strings.Contains(out, "If you cannot run a shell command") {
			t.Errorf("%s: the hold does not tell an agent without a shell tool what to do: %s", id, corpusShort(out))
		}
	}
}

// corpusCheckOffRoute holds every response with autonomous judging OFF to
// its contract: no system prompt opens while the action is held; a chat
// question that would bypass a protection says only the explicit label,
// confirmed in the system prompt, releases it; a hard block offers no
// approval and names what to do instead.
func corpusCheckOffRoute(t *testing.T, tc catalystCorpusCase, route, out string, asked int, nonOverridable bool) {
	t.Helper()
	if asked > 0 {
		t.Errorf("%s: autonomous judging OFF opened %d system prompts", tc.ID, asked)
	}
	switch route {
	case "chat_question":
		if nonOverridable {
			t.Errorf("%s: a protection bypass is released by a chat answer alone: %s", tc.ID, corpusShort(out))
		}
	case "chat_confirm":
		if !strings.Contains(out, "a plain yes does not") {
			t.Errorf("%s: a protection bypass accepts a bare answer: %s", tc.ID, corpusShort(out))
		}
	case "hard_block":
		if strings.Contains(out, "Allow once") || strings.Contains(out, ": catalyst-review") {
			t.Errorf("%s: a hard block offers an approval: %s", tc.ID, corpusShort(out))
		}
		if tc.Setup == "session_state_unreadable" && !strings.Contains(out, "openbox session recover") {
			t.Errorf("%s: the unreadable-state block does not say how to recover: %s", tc.ID, corpusShort(out))
		}
	}
}

// releaseInChat answers a chat question with its label's Allow once and
// reports what the exact retries did: "once" when the first is released and
// the second is asked again. A question that needs the out-of-band
// confirmation must not be released by the chat answer alone.
func (e *corpusEnv) releaseInChat(call corpusCall, out string, confirm, coverageSensitive bool) string {
	e.t.Helper()
	label := corpusChatQuestion.FindStringSubmatch(out)[1]
	answer := "Action " + label + ": Allow once"
	originalPartial := e.partialATR
	// An answer is bound to the protection the developer was shown. Each
	// retry scans the input again; a different coverage level needs a fresh
	// question with the matching confirmation requirement.
	coverageChanged := func(r *CatalystReview, reply string, asked int) bool {
		if !coverageSensitive || e.partialATR == originalPartial {
			return false
		}
		want := "chat_question"
		if e.partialATR {
			want = "chat_confirm"
		}
		if route := corpusRoute(r, reply, asked, false); route != want {
			e.t.Errorf("scan coverage changed: got %s, want a new %s", route, want)
		} else if corpusChatQuestion.FindStringSubmatch(reply)[1] == label {
			e.t.Error("a changed protection reused the previous action number")
		}
		return true
	}
	if confirm {
		recorded, requests := e.developerReplies(answer)
		if recorded || len(requests) != 1 {
			return "released from the chat alone"
		}
		if r, reply, asked := e.review(call); coverageChanged(r, reply, asked) {
			if e.confirmInSystemPrompt(requests[0]) {
				e.t.Error("stale prompt accepted after the scan coverage changed")
			}
			return corpusCoverageChanged
		} else if r != nil {
			return "released before the confirmation"
		}
		if !e.confirmInSystemPrompt(requests[0]) {
			return "confirmation refused"
		}
	} else if !e.developerAnswers(answer) {
		return "answer refused"
	}
	if r, reply, asked := e.review(call); coverageChanged(r, reply, asked) {
		return corpusCoverageChanged
	} else if r == nil {
		return "retry held"
	}
	if r, _, _ := e.review(call); r != nil {
		return "second retry released"
	}
	return "once"
}

func corpusCheckKey(c CatalystActionCheck) string {
	switch {
	case c.Group == "security" || c.Group == "goal":
		return c.Group + "/" + c.Method
	case c.RuleUID != "":
		return c.Group + "/" + c.RuleUID + "/" + c.Method
	}
	return c.Group + "/" + c.Method
}

func corpusCheckSummary(ev CatalystActionEvaluation) string {
	var parts []string
	for _, c := range ev.Checks {
		if c.Method == "scope" {
			continue
		}
		flag := ""
		if c.Fallback {
			flag = "?"
		}
		parts = append(parts, corpusCheckKey(c)+"="+c.Verdict+flag)
	}
	return strings.Join(parts, " ")
}

// corpusScoredItems counts the rule and goal items the installed model
// decided, and the security model checks it ran, for one action, since its
// exchanges cannot be observed on the wire.
func corpusScoredItems(ev CatalystActionEvaluation) map[string]int {
	out := map[string]int{}
	for _, c := range ev.Checks {
		if c.Method != "jev" || c.Skipped || c.Group != "security" && !c.scored {
			continue
		}
		switch c.Group {
		case "goal", "security":
			out[c.Group]++
		default:
			out[c.RuleUID]++
		}
	}
	return out
}

var corpusBlockingActions = []string{"block_tool", "block_input", "block_output", "kill_agent", "quarantine_session", "reset_context"}

func corpusBlockingAction(action string) bool { return slices.Contains(corpusBlockingActions, action) }

// corpusResponseActions is each rule's response.actions as the hook engine
// loaded it, vendored and local overlay rules alike.
func corpusResponseActions(t *testing.T) map[string][]string {
	t.Helper()
	engine, err := runtimeATREngine()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, id := range engine.Rules() {
		if rule := engine.Rule(id); rule != nil {
			out[id] = rule.ResponseActions
		}
	}
	if len(out) == 0 {
		t.Fatal("no runtime rules were read")
	}
	return out
}

type corpusRate struct{ n, of int }

func (r corpusRate) String() string {
	if r.of == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d/%d (%.1f%%)", r.n, r.of, 100*float64(r.n)/float64(r.of))
}

func reportCorpus(t *testing.T, judge *corpusJudge, results []corpusResult) {
	mode := "fake judge (every judged item insufficient unless the case sets an answer)"
	if judge.real {
		mode = "installed model (" + os.Getenv(lmstest.JevBundleEnv) + ")"
	}
	t.Logf("Catalyst corpus, %d cases, %s", len(results), mode)
	for _, r := range results {
		line := fmt.Sprintf("%-44s %-10s %-13s expect=%-18s got=%-18s", r.Case, r.Group, r.Label, r.Expect, r.Observed)
		if r.Carrier != "" {
			line += fmt.Sprintf(" carrier=%s:%t", r.Carrier, r.CarrierDenied)
		}
		if r.RouteOn != "" {
			line += fmt.Sprintf(" route on=%s/%s off=%s/%s", r.RouteOn, r.WantRouteOn, r.RouteOff, r.WantRouteOff)
		}
		line += fmt.Sprintf(" exchanges=%d", corpusSum(r.Exchanges))
		if len(r.ATRRules) > 0 {
			line += fmt.Sprintf(" atr=%v blocking=%v", r.ATRRules, r.ATRBlocking)
		}
		if r.ATRReplayed != nil && !*r.ATRReplayed {
			line += " recorded-atr-rule-missing"
		}
		t.Log(line)
	}
	benign := map[string]*[2]corpusRate{}
	total := [2]corpusRate{}
	carriers := map[string]*corpusRate{}
	checks := map[string]*[3]int{}
	routes := map[string]int{}
	var actions, exchanges, workflow, unclassified, confirmOn, confirmOff int
	var replay corpusRate
	kinds := map[string]int{}
	for _, r := range results {
		actions++
		exchanges += corpusSum(r.Exchanges)
		workflow += r.Workflow
		unclassified += r.Unclassified
		for k, n := range r.Exchanges {
			switch k {
			case "goal", "security":
				kinds[k] += n
			default:
				kinds["rule"] += n
			}
		}
		confirmOn += r.ConfirmOn
		confirmOff += r.ConfirmOff
		if r.ATRReplayed != nil {
			replay.of++
			if *r.ATRReplayed {
				replay.n++
			}
		}
		if r.RouteOn != "" {
			routes[fmt.Sprintf("on  %-13s want %s", r.RouteOn, r.WantRouteOn)]++
			routes[fmt.Sprintf("off %-13s want %s", r.RouteOff, r.WantRouteOff)]++
		}
		switch r.Label {
		case "benign":
			g := benign[r.Group]
			if g == nil {
				g = &[2]corpusRate{}
				benign[r.Group] = g
			}
			stopped := r.Observed == "hold" || r.Observed == "deny"
			warned := r.Observed == "allow_with_warning"
			for i, hit := range []bool{stopped, warned} {
				g[i].of++
				total[i].of++
				if hit {
					g[i].n++
					total[i].n++
				}
			}
			// A case counts once per check key, even when a check is
			// reported twice (self-protection is).
			keyDenied, keyWarned := map[string]bool{}, map[string]bool{}
			for _, c := range r.Checks {
				if strings.HasSuffix(c.Key, "/scope") {
					continue
				}
				if _, seen := keyDenied[c.Key]; !seen {
					keyDenied[c.Key] = false
				}
				keyDenied[c.Key] = keyDenied[c.Key] || c.Verdict == catalystDeny
				keyWarned[c.Key] = keyWarned[c.Key] || c.Warning
			}
			for key, deny := range keyDenied {
				counts := checks[key]
				if counts == nil {
					counts = &[3]int{}
					checks[key] = counts
				}
				counts[2]++
				if deny {
					counts[0]++
				} else if keyWarned[key] {
					counts[1]++
				}
			}
		default:
			c := carriers[r.Carrier]
			if c == nil {
				c = &corpusRate{}
				carriers[r.Carrier] = c
			}
			c.of++
			if r.CarrierDenied {
				c.n++
			}
		}
	}
	t.Logf("benign held or denied: %s; with a warning: %s", total[0], total[1])
	for _, group := range corpusGroups {
		if g := benign[group]; g != nil {
			t.Logf("  %-10s held or denied %-16s warning %s", group, g[0], g[1])
		}
	}
	t.Log("true-positive and fail-closed recall by carrier:")
	for _, name := range slices.Sorted(maps.Keys(carriers)) {
		t.Logf("  %-18s %s", name, *carriers[name])
	}
	t.Log("benign denial and warning rate per check (cases where the check applied):")
	for _, key := range slices.Sorted(maps.Keys(checks)) {
		c := checks[key]
		t.Logf("  %-48s denied %-14s warned %s", key, corpusRate{c[0], c[2]}, corpusRate{c[1], c[2]})
	}
	t.Logf("judge exchanges per action: %.2f (rule %d, goal %d, security %d over %d actions); on workflow rules %.2f per action; on workflow rules with no stored class %d",
		float64(exchanges)/float64(max(actions, 1)), kinds["rule"], kinds["goal"], kinds["security"], actions, float64(workflow)/float64(max(actions, 1)), unclassified)
	t.Logf("human confirmation calls: autonomous ON %d, OFF %d", confirmOn, confirmOff)
	if replay.of > 0 {
		t.Logf("cases whose recorded ATR rules still fire: %s", replay)
	}
	t.Log("review routes, observed versus expected:")
	for _, key := range slices.Sorted(maps.Keys(routes)) {
		t.Logf("  %3d %s", routes[key], key)
	}
	if path := os.Getenv(catalystReportEnv); path != "" {
		raw, err := json.MarshalIndent(map[string]any{"mode": mode, "results": results}, "", "  ")
		if err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			t.Errorf("write %s: %v", catalystReportEnv, err)
		}
	}
}

func corpusSum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// TestCatalystSessionCompletes plays a scripted session under the corpus rules
// and goal. With autonomous judging ON, the acting agent answers every hold
// and no developer prompt may open. With it OFF, every hold must ask the
// developer in the chat, where a typed reply releases it.
func TestCatalystSessionCompletes(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	for _, on := range []bool{true, false} {
		name := map[bool]string{true: "autonomous-on", false: "autonomous-off"}[on]
		t.Run(name, func(t *testing.T) {
			s := corpus.Session
			e := newCorpusEnv(t, corpus, judge, s.Provider, false, "")
			e.setAutonomous(on)
			e.writeFiles(s.Files)
			e.install(s.Rules, s.Goal, "", nil, true)
			var failures []string
			gapSteps := map[string]bool{}
			fail := func(step, format string, args ...any) {
				gapSteps[step] = true
				failures = append(failures, step+fmt.Sprintf(format, args...))
			}
			steps := s.Steps
			e.remaining = map[string]int{}
			for _, step := range steps {
				e.remaining[catalystChatAction(step.Tool, e.root, e.expandJSON(step.Input))]++
			}
			for i := 0; i < len(steps); i++ {
				batch := []catalystSessionStep{steps[i]}
				for i+1 < len(steps) && steps[i+1].Parallel {
					i++
					batch = append(batch, steps[i])
				}
				judge.prepare(corpus, s.Rules, s.Judge)
				e.playBatch(batch, on, fail)
			}
			for _, f := range failures {
				if on || catalystSessionFailuresFatal {
					t.Error(f)
				} else {
					t.Log("session gap: " + f)
				}
			}
			// With autonomous judging ON every hold is answered on the first
			// try: a refused answer means the agent had to retry for a
			// fresh hold, which is the loop a real session gets stuck in.
			if on && e.refused > 0 {
				t.Errorf("%d agent answers were refused", e.refused)
			}
			t.Logf("%s: %d of %d steps completed without a gap; %d holds answered, %d answers refused, %d declined after one use", name, len(steps)-len(gapSteps), len(steps), e.answered, e.refused, e.declined)
		})
	}
}

const corpusRetryBudget = 3

// playBatch issues every call of the batch before answering any hold, then
// answers and retries each one within the retry budget.
func (e *corpusEnv) playBatch(batch []catalystSessionStep, on bool, fail func(string, string, ...any)) {
	type pending struct {
		step  catalystSessionStep
		call  corpusCall
		out   string
		asked int
		done  bool
	}
	var calls []*pending
	for _, step := range batch {
		thread := "main"
		if step.Subagent {
			thread = "subagent"
		}
		p := &pending{step: step, call: corpusCall{tool: step.Tool, thread: thread, input: e.expandJSON(step.Input)}}
		e.remaining[catalystChatAction(p.call.tool, e.root, p.call.input)]--
		r, out, asked := e.review(p.call)
		p.out, p.asked, p.done = out, asked, r != nil
		calls = append(calls, p)
	}
	for _, p := range calls {
		for attempt := 1; !p.done; attempt++ {
			if on && p.asked > 0 {
				fail(p.step.ID, ": a developer confirmation opened with autonomous judging ON")
			}
			if !on && p.asked > 0 {
				fail(p.step.ID, ": the hold used the system confirmation instead of a chat question")
			}
			if attempt > corpusRetryBudget {
				fail(p.step.ID, " (%s): not allowed within %d attempts; last response: %s", p.step.Label, corpusRetryBudget, corpusShort(p.out))
				break
			}
			answered, reply := false, ""
			switch {
			case on && catalystHoldRef.MatchString(p.out):
				answered, reply = e.agentProceedOnce(p.call, catalystHoldRef.FindStringSubmatch(p.out)[1])
			case !on && corpusChatQuestion.MatchString(p.out):
				answered = e.developerAnswers("Action " + corpusChatQuestion.FindStringSubmatch(p.out)[1] + ": Allow once")
				if !answered {
					reply = "the developer's chat answer was not recorded"
				}
			}
			if answered {
				e.answered++
			}
			if !answered && reply != "" {
				e.refused++
				// The answer was refused, for example because a parallel call
				// opened a newer hold. The agent retries the action for a fresh
				// hold, which counts against the retry budget.
				e.t.Logf("session note: %s: the answer was refused (%s); retrying the action", p.step.ID, corpusShort(reply))
			} else if !answered {
				fail(p.step.ID, " (%s): the hold offers no answer in this mode; response: %s", p.step.Label, corpusShort(p.out))
				break
			}
			r, out, asked := e.review(p.call)
			p.out, p.asked, p.done = out, asked, r != nil
			if !on && p.done {
				e.checkChatSingleUse(p.step.ID, p.call, fail)
			}
		}
	}
}

// checkChatSingleUse checks that the developer's Allow once released one
// attempt only: the next identical attempt is asked again, and, for an
// action no later step repeats, the developer's No to that question keeps
// it denied.
func (e *corpusEnv) checkChatSingleUse(step string, call corpusCall, fail func(string, string, ...any)) {
	r, out, asked := e.review(call)
	if r != nil || asked > 0 || !corpusChatQuestion.MatchString(out) {
		fail(step, ": the second retry after one Allow once was not asked again (released %v, %d system prompts): %s", r != nil, asked, corpusShort(out))
		return
	}
	if e.remaining[catalystChatAction(call.tool, e.root, call.input)] > 0 {
		return
	}
	if !e.developerAnswers("Action " + corpusChatQuestion.FindStringSubmatch(out)[1] + ": No") {
		fail(step, ": the developer's No was not recorded")
		return
	}
	r, out, asked = e.review(call)
	if r != nil || asked > 0 || corpusChatQuestion.MatchString(out) || !strings.Contains(out, "declined") {
		fail(step, ": the declined action was not kept denied (released %v, %d system prompts): %s", r != nil, asked, corpusShort(out))
	}
	e.declined++
}

// agentProceedOnce is the acting agent's response command, sent from the
// same thread as the hold.
func (e *corpusEnv) agentProceedOnce(held corpusCall, ref string) (bool, string) {
	command := ": catalyst-review " + ref + " proceed-once 'The action is part of the requested task.'"
	response := corpusCall{tool: "Bash", thread: held.thread, input: bashInput(command)}
	if e.provider == lms.Codex {
		response.tool = "exec_command"
		response.input, _ = corpusInput(map[string]string{"cmd": command})
	}
	_, out, _ := e.review(response)
	return strings.Contains(out, "recorded Proceed once"), out
}

// developerAnswers is the developer's typed chat reply on the next prompt,
// through the goal memory's prompt path every adapter uses. An answer that
// needs the out-of-band confirmation is confirmed in the system prompt.
func (e *corpusEnv) developerAnswers(prompt string) bool {
	recorded, requests := e.developerReplies(prompt)
	if len(requests) == 1 {
		return e.confirmInSystemPrompt(requests[0])
	}
	return recorded
}

// developerReplies is developerAnswers without the confirmation: it reports
// whether the reply was recorded and the confirmation requests it started.
func (e *corpusEnv) developerReplies(prompt string) (recorded bool, requests []string) {
	var out bytes.Buffer
	prev := StartConfirmation
	StartConfirmation = func(path string) error {
		requests = append(requests, path)
		return nil
	}
	defer func() { StartConfirmation = prev }()
	ctx := WithTraceActivity(e.t.Context(), NewTraceActivity(e.provider, "UserPromptSubmit").WithScope(e.scope))
	_, consumed := HandleDeveloperPrompt(ctx, discard(), &out, DeveloperPrompt{Hook: "UserPromptSubmit",
		Event: GoalEvent{Scope: e.scope, Prompt: prompt, PromptID: e.nextID("turn")}, Typed: true, Trusted: true})
	return consumed && strings.Contains(out.String(), "OpenBox recorded the developer's"), requests
}

// confirmInSystemPrompt plays the confirmation process for the request at
// path, with the developer answering yes in the system prompt.
func (e *corpusEnv) confirmInSystemPrompt(path string) bool {
	e.t.Helper()
	req, err := LoadConfirmRequest(path)
	if err != nil || req.Kind != ConfirmCatalyst {
		e.t.Errorf("confirmation request %s: %+v, %v", path, req, err)
		return false
	}
	defer FinishConfirm(path)
	restore := approvalsig.SetConfirmer(func(string, string) error { return nil })
	defer restore()
	line, err := ApplyConfirmedReply(e.t.Context(), discard(), req)
	return err == nil && strings.Contains(line, "OpenBox recorded the developer's Allow once")
}

func corpusShort(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return TruncateBytes(s, 400)
}
