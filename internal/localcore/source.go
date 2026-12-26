package localcore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// The legacy/non-Git repo path and the personal file name under OpenBox home.
const (
	RepoRuleFile = ".openbox/constraints.yaml"
	UserRuleFile = "rules.yaml"
)

// FileSource is the standalone pack source: it builds the agent's pack from
// the repo's rule file and the developer's personal rule file, re-reading
// both on every fetch. It satisfies orgconstraints.Source, so the org gate
// and its pack cache use it exactly as they use the server's endpoint.
//
// The pack carries no validity window (ValidUntil is zero), so the cache
// asks again on every use and an edited rule file takes effect at once; an
// unchanged pack answers not-modified on its ETag.
type FileSource struct {
	RepoRoot string // the checkout root used to resolve the repository rule store
	Home     string // the OpenBox home holding rules.yaml
	AgentID  string // the local identity's agent id
	Repo     string // canonical repo used when a fetch names none
	repoFile string
}

// WithResolvedRepoFile reuses a path verified for the current CLI read. Hooks
// resolve afresh on every fetch so changes and conflicts take effect immediately.
func (s FileSource) WithResolvedRepoFile(path string) FileSource {
	s.repoFile = path
	return s
}

// FetchConstraintPack builds the current pack. A missing file contributes no
// rules; a file that does not parse makes the whole pack failed, with the
// file and the parse error in the readiness, and never a partial pack.
func (s FileSource) FetchConstraintPack(_ context.Context, repo, _ string, etag string) (client.ConstraintPack, error) {
	if repo == "" {
		repo = s.Repo
	}
	p, err := s.Pack(repo)
	if err != nil {
		return client.ConstraintPack{Unready: true, Readiness: decide.ReadinessFailed + ": " + err.Error()}, nil
	}
	tag := rulefile.ETag(p)
	if etag != "" && etag == tag {
		return client.ConstraintPack{ETag: etag, NotModified: true}, nil
	}
	body, err := json.Marshal(p)
	if err != nil {
		return client.ConstraintPack{}, fmt.Errorf("local constraint pack: marshal: %w", err)
	}
	return client.ConstraintPack{Body: body, ETag: tag}, nil
}

// Pack reads both rule files and merges them into one pack for repo.
func (s FileSource) Pack(repo string) (orgconstraints.Pack, error) {
	return s.pack(repo, false)
}

// AutonomousRules uses the same effective local rules and revision IDs as
// Pack, with the configured action available for foreground adjudication.
func (s FileSource) AutonomousRules(repo string) ([]orgconstraints.Rule, error) {
	pack, err := s.pack(repo, true)
	if err != nil {
		return nil, err
	}
	return pack.Rules, nil
}

func (s FileSource) pack(repo string, adjudication bool) (orgconstraints.Pack, error) {
	var repoRules, userRules []rulefile.FileRule
	var err error
	if s.RepoRoot != "" {
		if repoRules, _, err = s.readRepoRules(); err != nil {
			return orgconstraints.Pack{}, err
		}
	}
	if s.Home != "" {
		if userRules, _, err = readRuleFile(filepath.Join(s.Home, UserRuleFile), s.userOptions()); err != nil {
			return orgconstraints.Pack{}, err
		}
	}
	// Keep unchecked rules from the very same read, before merging duplicate
	// labels. A second best-effort read can silently drop a check on failure.
	var unchecked []orgconstraints.Rule
	if adjudication {
		unchecked = rulefile.UncheckedRules(repoRules, rulefile.ScopeRepo, firstNonempty(repo, s.Repo))
		unchecked = append(unchecked, rulefile.UncheckedRules(userRules, rulefile.ScopeUser, repo)...)
	}
	repoRules, userRules = tighten(repoRules, userRules)
	// Merging may give a judged rule the other file's block: it asks.
	judgedAsk(repoRules)
	judgedAsk(userRules)

	repoPack, err := rulefile.ToPack(repoRules, rulefile.ScopeRepo, s.AgentID, repo)
	if err != nil {
		return orgconstraints.Pack{}, err
	}
	userPack, err := rulefile.ToPack(userRules, rulefile.ScopeUser, s.AgentID, repo)
	if err != nil {
		return orgconstraints.Pack{}, err
	}
	if adjudication {
		for _, pair := range []struct {
			source []rulefile.FileRule
			rules  []orgconstraints.Rule
		}{{repoRules, repoPack.Rules}, {userRules, userPack.Rules}} {
			configured := map[string]string{}
			for _, rule := range pair.source {
				configured[rule.Label] = rule.ConfiguredAction
			}
			for i := range pair.rules {
				if action := configured[pair.rules[i].Label]; action != "" {
					pair.rules[i].OnViolation = action
				}
			}
		}
	}
	merged := repoPack
	merged.Rules = append(append([]orgconstraints.Rule{}, repoPack.Rules...), userPack.Rules...)
	if merged.PolicyHash, err = rulefile.PolicyHash(merged.Rules, decideSettings()); err != nil {
		return orgconstraints.Pack{}, err
	}
	merged.Readiness = decide.ReadinessReady
	if len(merged.Rules) == 0 {
		merged.Readiness = decide.ReadinessReadyEmpty
	}
	merged.Rules = append(merged.Rules, unchecked...)
	return merged, nil
}

// Unchecked lists the active rules of both files that have no compiled
// check yet (rulefile.UncheckedRules). A file that cannot be read adds
// none: the pack already fails on it.
func (s FileSource) Unchecked(repo string) []orgconstraints.Rule {
	if repo == "" {
		repo = s.Repo
	}
	var out []orgconstraints.Rule
	if s.RepoRoot != "" {
		if rules, _, err := s.readRepoRules(); err == nil {
			out = append(out, rulefile.UncheckedRules(rules, rulefile.ScopeRepo, repo)...)
		}
	}
	if s.Home != "" {
		if rules, _, err := readRuleFile(filepath.Join(s.Home, UserRuleFile), s.userOptions()); err == nil {
			out = append(out, rulefile.UncheckedRules(rules, rulefile.ScopeUser, repo)...)
		}
	}
	return out
}

func decideSettings() decide.Settings {
	return decide.Settings{JudgedInterruptionCap: decide.DefaultJudgedCap}
}

// InvalidRuleError identifies malformed rules or checks independently of
// filesystem errors. Never display the underlying parser text in a hook.
type InvalidRuleError struct{ Err error }

func (e *InvalidRuleError) Error() string { return e.Err.Error() }
func (e *InvalidRuleError) Unwrap() error { return e.Err }

// ruleReadError suppresses the duplicate path in CLI diagnostics while
// retaining the filesystem operation and errno for retry classification.
type ruleReadError struct{ cause *os.PathError }

func (e *ruleReadError) Error() string { return "cannot " + e.cause.Op + ": " + e.cause.Err.Error() }
func (e *ruleReadError) Unwrap() error { return e.cause }

// RuleFileError is a rule file that exists but could not be read or
// parsed: Path names the file, Err says why without repeating the path.
type RuleFileError struct {
	Path string
	Err  error
}

func (e *RuleFileError) Error() string { return e.Path + ": " + e.Err.Error() }
func (e *RuleFileError) Unwrap() error { return e.Err }

// DefaultUserOwner owns a personal rule that names no owner when the local
// identity cannot be read.
const DefaultUserOwner = "developer"

// userOptions are the personal file's defaults: its rules are owned by the
// local developer identity.
func (s FileSource) userOptions() rulefile.Options { return UserRuleOptions(s.Home) }

// UserRuleOptions are the defaults the personal rule file under home is read
// with: a rule naming no owner is the local developer's.
func UserRuleOptions(home string) rulefile.Options {
	if id, err := identity.Load(home); err == nil && id.DeveloperDID != "" {
		return rulefile.Options{Owner: id.DeveloperDID}
	}
	return rulefile.Options{Owner: DefaultUserOwner}
}

// FileReport is what one rule file holds beyond its served rules: the
// version-2 rules whose id OpenBox has not written yet, and those with no
// fresh compiled check in the lockfile.
type FileReport struct {
	Format     int
	MissingID  []string
	Uncompiled []string
	// JudgedAsks are the rules whose judged check runs as asking although
	// the file says block or approve (rulefile.FileRule.JudgedAsks).
	JudgedAsks []string
}

// judgedAsk applies rulefile.FileRule.JudgedAsks to every rule and returns
// the labels it changed.
func judgedAsk(rules []rulefile.FileRule) []string {
	var changed []string
	for i := range rules {
		if rules[i].JudgedAsks() {
			changed = append(changed, rules[i].Label)
		}
	}
	return changed
}

// Inspect reads the repo file (when RepoRoot is set) or else the personal
// file, with its lockfile, and reports what doctor surfaces about it.
func (s FileSource) Inspect() (FileReport, error) {
	if s.RepoRoot != "" {
		_, rep, err := s.readRepoRules()
		return rep, err
	}
	_, rep, err := readRuleFile(filepath.Join(s.Home, UserRuleFile), s.userOptions())
	return rep, err
}

func (s FileSource) readRepoRules() ([]rulefile.FileRule, FileReport, error) {
	if s.repoFile != "" {
		return readRuleFile(s.repoFile, rulefile.Options{})
	}
	path, err := RepoRulePath(s.RepoRoot)
	if err != nil {
		return nil, FileReport{}, err
	}
	return readRuleFile(path, rulefile.Options{})
}

// ReadRuleFile is one rule file's rules as the local verdict enforces them:
// each check attached from the lockfile, an exact rule's default action
// (ExactBlocks) and a judged rule that cannot block asking instead
// (JudgedAsks). A missing file has no rules.
func ReadRuleFile(path string, opts rulefile.Options) ([]rulefile.FileRule, error) {
	rules, _, err := readRuleFile(path, opts)
	return rules, err
}

// readRuleFile reads one rule file and, for a version-2 file, attaches each
// rule's check from the lockfile beside it. A rule with no fresh lock entry
// stays uncompiled and is not served.
func readRuleFile(path string, opts rulefile.Options) ([]rulefile.FileRule, FileReport, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, FileReport{}, nil
	}
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = &ruleReadError{pe}
		}
		return nil, FileReport{}, &RuleFileError{Path: path, Err: err}
	}
	rules, err := rulefile.ParseWith(raw, opts)
	if err != nil {
		return nil, FileReport{}, &RuleFileError{Path: path, Err: &InvalidRuleError{err}}
	}
	rep := FileReport{Format: 1}
	if len(rules) == 0 || rules[0].Format != 2 {
		rep.JudgedAsks = judgedAsk(rules)
		return rules, rep, nil
	}
	rep.Format = 2
	lockPath := rulelock.PathFor(path)
	lock, err := rulelock.Read(lockPath)
	if err != nil {
		var pe *os.PathError
		if !errors.As(err, &pe) {
			err = &InvalidRuleError{err}
		}
		return nil, rep, &RuleFileError{Path: lockPath, Err: err}
	}
	if rules, err = lock.Apply(rules); err != nil {
		return nil, rep, &RuleFileError{Path: lockPath, Err: &InvalidRuleError{err}}
	}
	for i := range rules {
		rules[i].ExactBlocks()
	}
	rep.JudgedAsks = judgedAsk(rules)
	for _, r := range rules {
		if r.IDDerived {
			rep.MissingID = append(rep.MissingID, r.Label)
		}
	}
	rep.Uncompiled = lock.Uncompiled(rules)
	return rules, rep, nil
}

// violationRank orders the actions a rule file allows for on_violation:
// block is stricter than approve, approve than acknowledge, acknowledge than
// warn.
var violationRank = map[string]int{decide.ActionWarn: 0, decide.ActionAcknowledge: 1, decide.ActionApprove: 2, decide.ActionBlock: 3}

// statusRank orders the statuses a served rule can have: an active rule is
// enforced; an advisory rule or one in probation only tells or records.
var statusRank = map[string]int{decide.StatusAdvisory: 1, decide.StatusProbation: 1, decide.StatusActive: 2}

// tighten merges rules that share a label across the two files, tighten
// only: one rule is kept (the repo's, unless the repo does not serve it or
// serves it at a weaker status, such as a new copy in probation beside an
// active personal rule), with the stricter on_violation and the stronger
// status of the two, and a merged rule that blocks or needs an approval also
// blocks on timeout. The other file's copy is dropped, so a label is never
// decided twice. A personal file can never loosen a repo rule, nor a repo
// file a personal one.
func tighten(repoRules, userRules []rulefile.FileRule) ([]rulefile.FileRule, []rulefile.FileRule) {
	userAt := map[string]int{}
	for i, r := range userRules {
		userAt[r.Label] = i
	}
	drop := map[string]bool{}
	keptRepo := make([]rulefile.FileRule, 0, len(repoRules))
	var promoted []rulefile.FileRule
	for _, r := range repoRules {
		i, shared := userAt[r.Label]
		if !shared {
			keptRepo = append(keptRepo, r)
			continue
		}
		u := userRules[i]
		drop[r.Label] = true
		if !served(r.Status) && served(u.Status) || statusRank[u.Status] > statusRank[r.Status] {
			promoted = append(promoted, stricter(u, r))
			continue
		}
		keptRepo = append(keptRepo, stricter(r, u))
	}
	keptUser := make([]rulefile.FileRule, 0, len(userRules))
	for _, u := range userRules {
		if !drop[u.Label] {
			keptUser = append(keptUser, u)
		}
	}
	return keptRepo, append(keptUser, promoted...)
}

// stricter is base with other's on_violation when that is stricter, and
// other's status when that is stronger (statusRank), so a copy in probation
// never weakens an active rule with the same label. A changed rule gets a
// revision derived from both content hashes and its effective actions, so a
// revision never names two different rules; the status is not part of a
// revision.
func stricter(base, other rulefile.FileRule) rulefile.FileRule {
	out := base
	if served(base.Status) && statusRank[other.Status] > statusRank[base.Status] {
		out.Status = other.Status
	}
	configured := firstNonempty(base.ConfiguredAction, base.OnViolation)
	if candidate := firstNonempty(other.ConfiguredAction, other.OnViolation); violationRank[candidate] > violationRank[configured] {
		configured = candidate
	}
	if violationRank[other.OnViolation] > violationRank[out.OnViolation] {
		out.OnViolation = other.OnViolation
	}
	// The check spec requires a rule that blocks or needs an approval to
	// block on timeout too.
	if out.OnViolation == decide.ActionBlock || out.OnViolation == decide.ActionApprove {
		out.OnTimeout = decide.ActionBlock
	}
	if out.OnViolation != base.OnViolation || out.OnTimeout != base.OnTimeout {
		sum := sha256.Sum256([]byte("openbox-local-tightened/v1\x00" + base.Hash + "\x00" + other.Hash +
			"\x00" + out.OnViolation + "\x00" + out.OnTimeout))
		out.Hash = hex.EncodeToString(sum[:])
	}
	if configured != out.OnViolation {
		out.ConfiguredAction = configured
	}
	return out
}

func served(status string) bool {
	return status == decide.StatusActive || status == decide.StatusAdvisory || status == decide.StatusProbation
}

// LocalRepo is the canonical repo a checkout with no usable remote is known
// by: local/<os user>/<checkout basename>, lowercased, with every character
// a canonical repo segment does not allow replaced by a dash.
func LocalRepo(osUser, checkout string) string {
	user := repoSegment(osUser, "user")
	base := repoSegment(filepath.Base(filepath.Clean(checkout)), "checkout")
	return "local/" + user + "/" + base
}

func repoSegment(s, fallback string) string {
	var b strings.Builder
	for _, ch := range strings.ToLower(s) {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '_', ch == '.', ch == '-':
			b.WriteRune(ch)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return fallback
	}
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func firstNonempty(a, b string) string {
	if a == "" {
		return b
	}
	return a
}
