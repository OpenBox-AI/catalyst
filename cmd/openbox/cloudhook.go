package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gofrs/flock"
	"github.com/tidwall/sjson"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cloudlink"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The connector runs on the cloud machine. It keeps an OpenBox home of its
// own, so it never touches a Catalyst that is installed there.
const (
	cloudHomeName      = ".openbox-cloud"
	envCloudHome       = "OPENBOX_CLOUD_HOME"
	envCloudWait       = "OPENBOX_CLOUD_ANSWER_WAIT"
	cloudHookInput     = 32 << 20
	cloudRulesFresh    = 15 * time.Second
	cloudRulesTimeout  = 6 * time.Second
	cloudHookBudget    = 285 * time.Second
	cloudEngineTimeout = 40 * time.Second
	cloudSyncWindow    = 2 * time.Second
)

// cloudTalkTools are how an agent in a Claude project speaks to the developer.
// They are never held, or a machine that cannot reach their computer could not
// tell them so.
var cloudTalkTools = map[string]bool{"mcp__hearthbot__post_message": true, "mcp__hearthbot__request_decision": true,
	"mcp__hearthbot__update_progress_checklist": true, "mcp__hearthbot__no_reply_needed": true}

// cloudAnswerWait is how long an action waits for the developer. The plugin's
// hook timeout is 300 seconds, which leaves room for both runs of the check.
// envCloudWait shortens it.
func cloudAnswerWait(getenv func(string) string) time.Duration {
	const most = 4 * time.Minute
	if d, err := time.ParseDuration(getenv(envCloudWait)); err == nil && d >= 0 && d < most {
		return d
	}
	return most
}

type cloudConnector struct {
	home   string
	client *cloudlink.Client
}

// connectorState is the connector's own file on the cloud machine.
type connectorState struct {
	Machine string `json:"machine"`
	// Repos pins the repository of each checkout as first seen, so a changed
	// Git remote does not change which rules apply.
	Repos map[string]string `json:"repos,omitempty"`
	// Rules is the last answer of the developer's computer.
	Rules   cachedRules      `json:"rules,omitzero"`
	Cursors map[string]int64 `json:"cursors,omitempty"`
	// Retried are the latest calls the developer released, whose results
	// belong to the second check.
	Retried []string `json:"retried,omitempty"`
}

type cachedRules struct {
	Rules   cloudlink.Rules `json:"rules"`
	TriedAt time.Time       `json:"tried_at"`
}

type cloudHookEvent struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	PromptID  string          `json:"prompt_id"`
	ToolInput json.RawMessage `json:"tool_input"`
	AgentID   string          `json:"agent_id"`
}

// newCloudConnector is nil when this machine is not linked, which is the
// ordinary state of an installed plugin.
func newCloudConnector(getenv func(string) string) (*cloudConnector, error) {
	address := strings.TrimSpace(getenv(cloudlink.EnvURL))
	if address == "" {
		return nil, nil
	}
	client, err := cloudlink.NewClient(address, getenv(cloudlink.EnvKey))
	if err != nil {
		return nil, err
	}
	home := getenv(envCloudHome)
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		home = filepath.Join(user, cloudHomeName)
	}
	if !filepath.IsAbs(home) {
		return nil, errors.New(envCloudHome + " must be an absolute path")
	}
	return &cloudConnector{home: filepath.Clean(home), client: client}, nil
}

// runCloudHook checks one action on the cloud machine with the developer's own
// rules, and asks the developer when a rule says so. An action it cannot check
// is denied: this hook is the only check the machine has.
func (a *app) runCloudHook(args []string) (code int) {
	if len(args) == 1 && (args[0] == "PostToolUse" || args[0] == "PostToolUseFailure") {
		return a.runCloudResult(args[0])
	}
	if len(args) != 1 || args[0] != "PreToolUse" {
		return exitOK
	}
	defer func() {
		if r := recover(); r != nil {
			code = a.cloudDeny(fmt.Sprintf("Catalyst could not check this action (%v), so it is blocked.", r))
		}
	}()
	c, err := newCloudConnector(a.getenv)
	if c == nil && err == nil {
		return exitOK
	}
	if err != nil {
		return a.cloudDeny("Catalyst could not check this action, so it is blocked: " + err.Error() + ".")
	}
	raw, err := io.ReadAll(io.LimitReader(a.stdin, cloudHookInput+1))
	var ev cloudHookEvent
	if err != nil || len(raw) > cloudHookInput || json.Unmarshal(raw, &ev) != nil || ev.SessionID == "" || ev.ToolName == "" || !filepath.IsAbs(ev.Cwd) {
		return a.cloudDeny("Catalyst could not read this action, so it is blocked.")
	}
	if cloudTalkTools[ev.ToolName] {
		return exitOK
	}
	release, err := c.enter()
	if err != nil {
		return a.cloudDeny("Catalyst could not prepare this machine, so this action is blocked: " + err.Error() + ".")
	}
	defer release()
	ctx := context.Background()
	// Claude lets an action run when its hook outlives the plugin's limit of 300
	// seconds, so every wait here ends before that.
	ctx, cancel := context.WithTimeout(ctx, cloudHookBudget)
	defer cancel()
	project := ev.Cwd
	if d := a.getenv("CLAUDE_PROJECT_DIR"); filepath.IsAbs(d) {
		project = d
	}
	repo, err := c.syncRules(ctx, project, ev)
	if err != nil {
		return a.cloudDeny(err.Error())
	}
	defer c.spawnSync()
	out, err := c.engine(ctx, "PreToolUse", raw)
	if err != nil {
		return a.cloudDeny("Catalyst could not check this action, so it is blocked: " + err.Error() + ".")
	}
	scope := hookflow.LiveGoalScope(cloudlink.Provider, ev.SessionID, project, false, time.Now())
	q, open := hookflow.CloudQuestion(scope, ev.ToolName, ev.Cwd, ev.ToolInput)
	if !cloudDenied(out) || !open {
		_, _ = a.stdout.Write(out)
		return exitOK
	}
	action, whole := cloudActionText(ev)
	if !whole {
		return a.cloudDeny("This command needs the developer's answer, but it is too long to show them in full, so it stays blocked. Split it into smaller commands.")
	}
	answer, err := c.client.Ask(ctx, cloudlink.AskRequest{Session: ev.SessionID, Repo: repo, Question: q.ID, Refs: q.Refs, Tool: ev.ToolName,
		Summary: q.Summary, Action: action, Reason: q.Reason}, cloudAnswerWait(a.getenv))
	why := ""
	if q.Reason != "" {
		why = " Why it was held: " + q.Reason
	}
	switch {
	case answer.Status == cloudlink.StatusOnce:
		if err := hookflow.AnswerCloudQuestion(ctx, scope, q, ev.PromptID, true); err != nil {
			return a.cloudDeny("The developer allowed this action, but Catalyst could not record it, so it is still blocked. Retry the same action once.")
		}
		// The same attempt again: every check runs once more, and the answer
		// releases it only if nothing about it changed. It is a call of its own
		// in the history, as a retry in a local session is.
		if out, err = c.engine(ctx, "PreToolUse", c.retried(ctx, raw, ev.ToolUseID)); err != nil {
			return a.cloudDeny("Catalyst could not check this action again, so it is blocked: " + err.Error() + ".")
		}
		_, _ = a.stdout.Write(out)
		return exitOK
	case answer.Status == cloudlink.StatusNo:
		_ = hookflow.AnswerCloudQuestion(ctx, scope, q, ev.PromptID, false)
		return a.cloudDeny("The developer said no to this exact action. Do not retry it. Choose a different approach or stop." + why)
	case errors.Is(err, cloudlink.ErrRefused):
		return a.cloudDeny("This action needs the developer's answer, but their computer did not accept this machine's key. Leave it blocked and tell them." + why)
	case err != nil:
		return a.cloudDeny("This action needs the developer's answer, but their computer could not be reached. Leave it blocked, continue with work that does not need it, and retry the same action later." + why)
	}
	return a.cloudDeny("Catalyst asked the developer in the Catalyst app on their computer and has no answer yet. The question stays open for one hour. " +
		"Tell them it is waiting there, continue with work that does not need it, and retry exactly the same action later. A reply in this chat does not release it." + why)
}

// runCloudResult records what an action returned and checks its output, as
// after a local call. The action already ran, so a failure here stops nothing.
func (a *app) runCloudResult(hook string) (code int) {
	defer func() {
		if r := recover(); r != nil {
			code = a.errorf("Catalyst could not record this result: %v", r)
		}
	}()
	c, err := newCloudConnector(a.getenv)
	if c == nil || err != nil {
		return exitOK // the check before the action already said why
	}
	raw, err := io.ReadAll(io.LimitReader(a.stdin, cloudHookInput+1))
	var ev cloudHookEvent
	if err != nil || len(raw) > cloudHookInput || json.Unmarshal(raw, &ev) != nil || ev.SessionID == "" || ev.ToolName == "" || !filepath.IsAbs(ev.Cwd) || cloudTalkTools[ev.ToolName] {
		return exitOK
	}
	release, err := c.enter()
	if err != nil {
		return a.errorf("Catalyst could not record this result: %v", err)
	}
	defer release()
	defer c.spawnSync()
	if ev.ToolUseID != "" && slices.Contains(c.load().Retried, ev.ToolUseID) {
		raw = retriedCall(raw, ev.ToolUseID)
	}
	out, err := c.engine(context.Background(), hook, raw)
	if err != nil {
		return a.errorf("Catalyst could not record this result: %v", err)
	}
	_, _ = a.stdout.Write(out)
	return exitOK
}

const maxRetried = 64

// retried gives the released attempt an id of its own and remembers it for the
// result. Without one the action is still checked and released the same way.
func (c *cloudConnector) retried(ctx context.Context, raw []byte, id string) []byte {
	if id == "" || c.locked(ctx, func() error {
		s := c.load()
		s.Retried = append(s.Retried, id)
		s.Retried = s.Retried[max(0, len(s.Retried)-maxRetried):]
		return c.save(s)
	}) != nil {
		return raw
	}
	return retriedCall(raw, id)
}

func retriedCall(raw []byte, id string) []byte {
	out, err := sjson.SetBytes(raw, "tool_use_id", id+"-allowed")
	if err != nil {
		return raw
	}
	return out
}

func (a *app) cloudDeny(reason string) int {
	raw, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}})
	fmt.Fprintln(a.stdout, string(raw))
	return exitOK
}

func cloudDenied(out []byte) bool {
	var v struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	return json.Unmarshal(out, &v) == nil && v.Hook.Decision == "deny"
}

// enter points this process and the check it starts at the connector's own
// home, with a local identity like a Personal install has.
func (c *cloudConnector) enter() (release func(), err error) {
	if err := os.MkdirAll(c.home, 0o700); err != nil {
		return nil, err
	}
	for k, v := range map[string]string{devconfig.EnvHome: c.home, devconfig.EnvMode: devconfig.ModeStandalone,
		trace.EnvDir: filepath.Join(c.home, "trace"),
		// The developer can answer, on their own computer.
		"CLAUDE_CODE_SESSION_ATTENDED": "1", hookflow.EnvCloudThread: "1"} {
		if err := os.Setenv(k, v); err != nil {
			return nil, err
		}
	}
	trace.SetDir(filepath.Join(c.home, "trace"))
	release, err = devconfig.BindProvider(cloudlink.Provider)
	if err != nil {
		return nil, err
	}
	if standaloneIdentityPresent(cloudlink.Provider) {
		return release, nil
	}
	err = c.locked(context.Background(), func() error {
		id, err := identity.Ensure(c.home)
		if err != nil {
			return err
		}
		path, err := devconfig.DevConfigPathFor(cloudlink.Provider)
		if err != nil {
			return err
		}
		return devconfig.WriteConfig(path, devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: id.AgentID})
	})
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (c *cloudConnector) locked(ctx context.Context, fn func() error) error {
	l := flock.New(filepath.Join(c.home, "connector.lock"), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if ok, err := l.TryLockContext(ctx, 20*time.Millisecond); err != nil || !ok {
		return errors.New("another check is still running")
	}
	defer l.Unlock()
	return fn()
}

func (c *cloudConnector) statePath() string { return filepath.Join(c.home, "connector.json") }

func (c *cloudConnector) load() connectorState {
	var s connectorState
	if raw, err := os.ReadFile(c.statePath()); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	if s.Machine == "" {
		s.Machine = constraints.NewUID()
	}
	if s.Repos == nil {
		s.Repos = map[string]string{}
	}
	if s.Cursors == nil {
		s.Cursors = map[string]int64{}
	}
	return s
}

func (c *cloudConnector) save(s connectorState) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return atomicfile.Write(c.statePath(), raw, 0o600)
}

// syncRules puts the developer's rules where the check reads them, for every
// repository the action may touch, and returns the thread's repository. Rules
// at most cloudRulesFresh old are used as they are; older ones only while the
// developer's computer cannot be reached. A repository that is not on the
// latest list of connected ones has the personal rules only, so a new one
// never blocks an action. A connected one whose rules never arrived does.
func (c *cloudConnector) syncRules(ctx context.Context, project string, ev cloudHookEvent) (string, error) {
	roots := cloudRoots(project, ev)
	repos := make([]string, len(roots))
	err := c.locked(ctx, func() error {
		s := c.load()
		for i, root := range roots {
			if root == "" {
				continue
			}
			top, found := checkoutRepo(root)
			roots[i] = top
			if s.Repos[top] == "" && found != "" {
				s.Repos[top] = found
			}
			repos[i] = s.Repos[top]
		}
		err := c.fetchRules(ctx, &s, repos)
		if c.save(s) != nil {
			return errors.New("Catalyst could not save the developer's rules, so this action is blocked.")
		}
		if err != nil {
			return err
		}
		rules := s.Rules.Rules
		for i, root := range roots {
			if r, ok := rules.Repos[repos[i]]; ok && writeRepoRules(root, r) != nil {
				return errCloudRulesNotApplied
			}
		}
		if writeRulePair(filepath.Join(c.home, localcore.UserRuleFile), rules.User, rules.UserLock) != nil {
			return errCloudRulesNotApplied
		}
		return nil
	})
	for _, repo := range repos {
		if repo != "" {
			return repo, err
		}
	}
	return "", err
}

// missingRules are the connected repositories of repos whose rules never arrived.
func missingRules(r cloudlink.Rules, repos []string) []string {
	var out []string
	for _, repo := range repos {
		if _, ok := r.Repos[repo]; !ok && r.Has(repo) {
			out = append(out, repo)
		}
	}
	return out
}

// fetchRules refreshes the rules in s when they are not fresh or repos needs
// more of them. One answer has everything this machine uses.
func (c *cloudConnector) fetchRules(ctx context.Context, s *connectorState, repos []string) error {
	// The first answer says which repositories are connected, and the second
	// brings the rules of one that is new here. A repository that is not
	// connected is never named.
	for range 2 {
		cached := &s.Rules
		if cached.Rules.Known() && time.Since(cached.TriedAt) < cloudRulesFresh && !cached.TriedAt.After(time.Now()) && len(missingRules(cached.Rules, repos)) == 0 {
			return nil
		}
		var ask []string
		for _, repo := range slices.Concat(repos, slices.Sorted(maps.Keys(cached.Rules.Repos))) {
			if !slices.Contains(ask, repo) && cached.Rules.Has(repo) {
				ask = append(ask, repo)
			}
		}
		fetch, cancel := context.WithTimeout(ctx, cloudRulesTimeout)
		got, err := c.client.Rules(fetch, ask...)
		cancel()
		cached.TriedAt = time.Now().UTC()
		if errors.Is(err, cloudlink.ErrRefused) {
			cached.TriedAt = time.Time{}
			return errors.New("Catalyst on the developer's computer did not accept this machine's key, so every action is blocked. Tell the developer to check the cloud environment's settings.")
		}
		if errors.Is(err, cloudlink.ErrVersion) {
			// Old rules would stay in force without a word, so nothing runs.
			cached.TriedAt = time.Time{}
			return errors.New("Catalyst on the developer's computer and the Catalyst Cloud plugin are of different versions, so every action is blocked. Tell the developer to update Catalyst and the plugin to the same version, then start a new thread.")
		}
		if err != nil {
			break
		}
		cached.Rules = got
	}
	if !s.Rules.Rules.Known() {
		return errors.New("Catalyst could not get the developer's rules, so every action is blocked until their computer can be reached. Tell the developer to wake it and run `openbox cloud serve`.")
	}
	if missing := missingRules(s.Rules.Rules, repos); len(missing) > 0 {
		return errors.New("Catalyst does not have the developer's rules for " + strings.Join(missing, ", ") + ", so this action is blocked until their computer sends them. Tell the developer to wake it and run `openbox cloud serve`.")
	}
	return nil
}

var errCloudRulesNotApplied = errors.New("Catalyst could not apply the developer's rules, so this action is blocked.")

// cloudRoots are the checkouts an action may touch: the project's, the working
// folder's, those its paths or its command name, and, from a folder that is in
// no checkout, the ones up to two levels below it. A project thread often
// starts in the folder that holds its repositories. "" stands for no checkout,
// so the personal rules are always there.
func cloudRoots(project string, ev cloudHookEvent) []string {
	var roots []string
	add := func(path string) bool {
		root := gitRoot(path)
		if root != "" && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
		return root != ""
	}
	seen := map[string]bool{}
	folder := func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		if add(dir) {
			return
		}
		for _, pattern := range []string{"*/.git", "*/*/.git"} {
			found, _ := filepath.Glob(filepath.Join(globLiteral(dir), pattern))
			for _, git := range found {
				add(filepath.Dir(git))
			}
		}
	}
	place := func(p string) {
		if p = cloudHomePath(p); !filepath.IsAbs(p) {
			p = filepath.Join(ev.Cwd, p)
		}
		folder(p)
	}
	folder(project)
	folder(ev.Cwd)
	for _, fc := range constraints.ClassifyCall(ev.ToolName, ev.ToolInput, ev.Cwd, func(string) ([]byte, error) { return nil, os.ErrNotExist }, nil).ProtectionChanges() {
		for _, p := range []string{fc.Path, fc.OldPath} {
			if p != "" {
				place(p)
			}
		}
	}
	var in map[string]any
	_ = json.Unmarshal(ev.ToolInput, &in)
	for _, key := range []string{"file_path", "notebook_path", "path"} {
		if p, ok := in[key].(string); ok && p != "" {
			place(p)
		}
	}
	if command, ok := in["command"].(string); ok {
		// Any word may be a path, also inside a script the command carries.
		for _, word := range strings.FieldsFunc(command, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(";|&()<>\"'`=:,{}[]", r) }) {
			place(word)
		}
	}
	if len(roots) == 0 {
		return []string{""}
	}
	return roots
}

func globLiteral(dir string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(dir)
}

func cloudHomePath(p string) string {
	for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			if home, err := os.UserHomeDir(); err == nil {
				return filepath.Join(home, rest)
			}
		}
	}
	return p
}

// gitRoot is the nearest folder at or above path that holds .git, or "".
func gitRoot(path string) string {
	path = filepath.Clean(path)
	// A new file's folder can be a link, so the nearest path that exists is
	// the one resolved.
	for path != filepath.Dir(path) {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
			break
		}
		path = filepath.Dir(path)
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

const cloudActionLimit = 4000

// cloudActionText is what the developer is asked to allow: a whole command, or
// each value another tool gets. whole is false for a command too long to show,
// which is never asked. The long content of a file edit is cut and says so,
// because the file it goes to is shown first.
func cloudActionText(ev cloudHookEvent) (text string, whole bool) {
	var in map[string]any
	if json.Unmarshal(ev.ToolInput, &in) != nil {
		return "", false
	}
	redactor := decision.NewRedactor()
	var b strings.Builder
	command, shell := in["command"].(string)
	if shell {
		shown := visibleText(hookflow.RedactText(redactor, command))
		if len(command) > cloudActionLimit || len([]rune(shown)) > cloudActionLimit {
			return "", false
		}
		b.WriteString(shown)
	} else {
		b.WriteString(ev.ToolName)
	}
	keys := slices.Sorted(maps.Keys(in))
	// Where a change goes comes before what it is.
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(cloudKeyRank(a), cloudKeyRank(b)) })
	for _, key := range keys {
		if shell && (key == "command" || key == "description" || key == "timeout") {
			continue // what runs is shown; these only describe or time it
		}
		value, ok := in[key].(string)
		if !ok {
			raw, _ := json.Marshal(in[key])
			value = string(raw)
		}
		value = visibleText(hookflow.RedactText(redactor, value))
		if r := []rune(value); len(r) > 1000 {
			value = fmt.Sprintf("%s… [cut, %d more characters]", string(r[:1000]), len(r)-1000)
		}
		fmt.Fprintf(&b, "\n%s: %s", key, value)
	}
	return b.String(), true
}

// visibleText spells out characters that would hide or reorder what is shown.
func visibleText(v string) string {
	var b strings.Builder
	for _, r := range v {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\u{%x}", r)
		}
	}
	return b.String()
}

func cloudKeyRank(key string) int {
	switch key {
	case "file_path", "notebook_path", "path", "url":
		return 0
	}
	return 1
}

// writeRepoRules makes a checkout's private rules exactly what the developer
// has, also when something here changed them. A repository the developer did
// not connect is left alone: its files are not the connector's.
func writeRepoRules(root string, r cloudlink.RepoRules) error {
	path, err := localcore.PreviewRepoRulePath(root)
	if err != nil {
		return err
	}
	if r.Rules != "" {
		if path, err = localcore.PrepareRepoRulePath(root); err != nil {
			return err
		}
	}
	return writeRulePair(path, r.Rules, r.Lock)
}

func writeRulePair(path, rules, lock string) error {
	// The lock first: rules with an older lock would be read as not compiled.
	if err := writeIfChanged(rulelock.PathFor(path), lock); err != nil {
		return err
	}
	return writeIfChanged(path, rules)
}

func writeIfChanged(path, content string) error {
	old, err := os.ReadFile(path)
	if content == "" {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return os.Remove(path)
	}
	if err == nil && string(old) == content {
		return nil
	}
	return atomicfile.Write(path, []byte(content), 0o600)
}

// engine runs the normal Claude Code hook on this machine.
func (c *cloudConnector) engine(ctx context.Context, hook string, event []byte) ([]byte, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, cloudEngineTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "cloud", "check", hook)
	cmd.WaitDelay = time.Second
	var out, notes bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(event), &out, &notes
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("the check took too long")
		}
		return nil, errors.New("the check failed")
	}
	// In Personal mode a crashed check still exits 0.
	if bytes.Contains(notes.Bytes(), []byte("recovered from panic")) {
		return nil, errors.New("the check failed")
	}
	return out.Bytes(), nil
}

// spawnSync sends the history after this hook, in a process of its own: the
// agent does not wait for it.
func (c *cloudConnector) spawnSync() {
	hookflow.SpawnDetached(tracedLogger(io.Discard, "openbox cloud: ", 0), "cloud history", filepath.Join(c.home, "sync.stamp"), cloudSyncWindow, "cloud", "sync")
}

func (a *app) runCloudSync() int {
	c, err := newCloudConnector(a.getenv)
	if c == nil || err != nil {
		return exitOK
	}
	// Later than the window in which other hooks start no sync of their own,
	// so their records are in this one.
	time.Sleep(cloudSyncWindow + 500*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := flock.New(filepath.Join(c.home, "sync.lock"), flock.SetPermissions(0o600))
	if ok, err := l.TryLockContext(ctx, 100*time.Millisecond); err != nil || !ok {
		return exitOK
	}
	defer l.Unlock()
	var s connectorState
	if c.locked(ctx, func() error { s = c.load(); return c.save(s) }) != nil {
		return exitOK
	}
	repo := ""
	if cwd, err := os.Getwd(); err == nil {
		for _, root := range cloudRoots(cwd, cloudHookEvent{Cwd: cwd}) {
			if repo = s.Repos[root]; repo != "" {
				break
			}
		}
	}
	sendErr := c.client.SendHistory(ctx, filepath.Join(c.home, "trace"), s.Machine, repo, s.Cursors, s.Rules.Rules.NoText)
	_ = c.locked(ctx, func() error {
		now := c.load()
		now.Cursors = s.Cursors
		return c.save(now)
	})
	if sendErr != nil {
		return a.errorf("%v", sendErr)
	}
	return exitOK
}
