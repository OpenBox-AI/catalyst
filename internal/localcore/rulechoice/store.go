// Package rulechoice keeps a developer's authenticated choices of how local
// rules apply. A protected generation remembers that a choice existed even
// when its signed record disappears from the developer's home.
package rulechoice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

const FileName = "rule-choices.json"
const storeVersion = 1
const maxBytes = 1 << 20
const kind = "localcore.rule_choice"

// The shared generation backend accepts 256 keys in a scope. Keep that
// original scope authoritative for its lifetime, then distribute new keys
// across a bounded number of additional scopes belonging to the same home.
// Readers predating overflow cannot enforce choices in the additional scopes.
const primaryKeys = 256
const overflowBuckets = 4

func overflowIndex(primary weakening.Generations, k string) (int, bool) {
	if len(primary.Gens) < primaryKeys || primary.Gens[k] != 0 {
		return 0, false
	}
	prefix, _ := strconv.ParseUint(k[:2], 16, 8) // k is the hex digest of the source and rule.
	return int(prefix) % overflowBuckets, true
}

func overflowScope(path string, index int) string {
	return fmt.Sprintf("rule-choice-overflow:%x:%d", sha256.Sum256([]byte(path)), index)
}

type Setting struct {
	Mode     string   `json:"mode"`
	Moment   string   `json:"moment,omitempty"`
	Scope    string   `json:"scope,omitempty"`
	Commands []string `json:"commands,omitempty"`
	// Subject narrows an enforced rule to what the developer confirmed it is
	// about. An engine that does not know the field cannot verify the record,
	// so it keeps every check.
	Subject *Subject `json:"subject,omitempty"`
}
type Choice struct {
	Source   string    `json:"source"`
	Rule     string    `json:"rule"`
	TextHash string    `json:"text_hash"`
	Setting  Setting   `json:"setting"`
	ChosenAt time.Time `json:"chosen_at"`
}
type Effective struct {
	Setting
	From      string
	Reconfirm bool
}

// ProposalFromClass derives the suggestion without changing the compiler or
// the stored classification.
func ProposalFromClass(class string, triggers []string) Setting {
	switch class {
	case ruleclass.Workflow:
		return Setting{Mode: "reminder", Moment: "every_prompt"}
	case ruleclass.Action, ruleclass.Unclear:
		return Setting{Mode: "enforcement", Scope: "all", Commands: triggers}
	default:
		return Setting{}
	}
}

func Valid(s Setting) bool {
	switch s.Mode {
	case "reminder":
		return (s.Moment == "every_prompt" || s.Moment == "first_change") && s.Scope == "" && len(s.Commands) == 0 && s.Subject == nil
	case "enforcement":
		// A subject says all of what the rule is about, commands included.
		if s.Subject != nil && (!validSubject(s.Subject) || s.Scope != "all" || len(s.Commands) > 0) {
			return false
		}
		normal, ok := ruleclass.NormalTriggers(s.Commands)
		return (s.Scope == "all" || s.Scope == "changes") && s.Moment == "" && ok && slices.Equal(normal, s.Commands)
	}
	return false
}

func proposalSetting(s Setting) Effective {
	s.Subject = nil // never from a suggestion
	if Valid(s) {
		return Effective{Setting: s, From: "proposal"}
	}
	return Effective{From: "none"}
}

func conservative() Effective {
	return Effective{Setting: Setting{Mode: "enforcement", Scope: "all"}, From: "conservative", Reconfirm: true}
}

// Resolve accepts a choice already verified by the snapshot. A changed
// instruction can invalidate the basis for excluding any particular call.
func Resolve(choice *Choice, textHash string, proposal Setting) Effective {
	if choice == nil || !Valid(choice.Setting) {
		return proposalSetting(proposal)
	}
	if choice.TextHash == textHash {
		return Effective{Setting: choice.Setting, From: "choice"}
	}
	return fallback(*choice, proposal)
}

// SameSetting reports whether two settings cover the same actions.
func SameSetting(a, b Setting) bool { return sameSetting(a, b) }

func sameSetting(a, b Setting) bool {
	return a.Mode == b.Mode && a.Scope == b.Scope && a.Moment == b.Moment && slices.Equal(a.Commands, b.Commands) && sameSubject(a.Subject, b.Subject)
}

func covers(proposal, previous Setting) bool {
	// No classification uses the existing unrestricted rule checks.
	if sameSetting(previous, Setting{}) {
		previous = Setting{Mode: "enforcement", Scope: "all"}
	}
	if previous.Mode == "reminder" {
		return true
	}
	if !Valid(proposal) || proposal.Mode != "enforcement" || (previous.Scope == "all" && proposal.Scope != "all") {
		return false
	}
	if len(proposal.Commands) == 0 {
		return true
	}
	if len(previous.Commands) == 0 {
		return false
	}
	for _, cmd := range previous.Commands {
		if !slices.Contains(proposal.Commands, cmd) {
			return false
		}
	}
	return true
}

func fallback(choice Choice, proposal Setting) Effective {
	if !covers(proposal, choice.Setting) {
		return conservative()
	}
	e := proposalSetting(proposal)
	e.Reconfirm = true
	return e
}

type fields struct {
	Choice
	Path       string `json:"path"`
	Suggested  bool   `json:"suggested,omitempty"`
	Epoch      string `json:"epoch"`
	Generation uint64 `json:"generation"`
	Nonce      string `json:"nonce,omitempty" approval:"fresh"`
}
type entry struct {
	Fields fields `json:"fields"`
	Seal   string `json:"seal"`
}
type document struct {
	Version int              `json:"version"`
	Choices map[string]entry `json:"choices"`
}
type Snapshot struct {
	path      string
	entries   map[string]entry
	gen       weakening.Generations
	uncertain bool
	witnesses func() (Witnesses, error)
	overflow  [overflowBuckets]func() (weakening.Generations, error)
}

func init() {
	approvalsig.DeclareLasting(kind)
	approvalsig.RegisterKind(kind, nil, describe)
}

func describe(raw []byte) (string, error) {
	var f fields
	if err := approvalsig.DecodeBody(raw, &f); err != nil {
		return "", err
	}
	if !validChoice(f.Choice, f.Suggested) {
		return "", errors.New("invalid rule choice")
	}
	mode := f.Setting.Mode + " " + f.Setting.Scope + f.Setting.Moment
	if f.Suggested && f.Setting.Mode == "" {
		mode = "no classification; apply the usual rule checks"
	}
	if len(f.Setting.Commands) > 0 {
		mode += " for commands " + approvalsig.Quote(strings.Join(f.Setting.Commands, ", "), 0)
	}
	if f.Setting.Subject != nil {
		mode += " only for actions that may: " + approvalsig.Quote(strings.Join(f.Setting.Subject.Lines(), "; "), 0)
	}
	if f.Suggested {
		mode = "use the suggestion (" + mode + ")"
	}
	return fmt.Sprintf("Change rule %s to %s\n  Rule file: %s\n  Rule text hash: %s\n  Choices file: %s", approvalsig.Quote(f.Rule, 0), mode, approvalsig.Quote(f.Source, 0), f.TextHash, approvalsig.Quote(f.Path, 0)), nil
}

func validChoice(c Choice, suggested bool) bool {
	hash, err := hex.DecodeString(c.TextHash)
	validSetting := Valid(c.Setting) || (suggested && sameSetting(c.Setting, Setting{}))
	// A suggestion never narrows by subject: only a confirmation does.
	if suggested && c.Setting.Subject != nil {
		return false
	}
	return c.Rule != "" && c.Source != "" && !strings.ContainsRune(c.Source+c.Rule, 0) && err == nil && len(hash) == sha256.Size && validSetting
}
func key(source, rule string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source+"\x00"+rule)))
}

func read(path string) (document, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return document{storeVersion, map[string]entry{}}, nil
	}
	if err != nil {
		return document{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return document{}, errors.New("invalid rule choices file")
	}
	file, err := os.Open(path)
	if err != nil {
		return document{}, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return document{}, err
	}
	var d document
	if len(raw) > maxBytes || json.Unmarshal(raw, &d) != nil || d.Version != storeVersion || d.Choices == nil {
		return document{}, errors.New("invalid rule choices file or version")
	}
	return d, nil
}

func Load(home string) Snapshot {
	path, err := filepath.Abs(filepath.Join(home, FileName))
	if err != nil || home == "" {
		return Snapshot{uncertain: true}
	}
	g, err := weakening.ReadScope(path)
	// The protected store tells us which rules ever had a choice. Damage to
	// the file cannot change an unrelated, never-chosen rule's behavior.
	d, _ := read(path)
	snap := Snapshot{path: path, gen: g, entries: d.Choices, uncertain: err != nil}
	if recoveryStore != nil {
		snap.witnesses = sync.OnceValues(recoveryStore.ReadWitnesses)
	}
	if len(g.Gens) >= primaryKeys {
		for i := range snap.overflow {
			snap.overflow[i] = sync.OnceValues(func() (weakening.Generations, error) { return weakening.ReadScope(overflowScope(path, i)) })
		}
	}
	return snap
}

func (s Snapshot) generation(k string) (weakening.Generations, bool) {
	if i, overflow := overflowIndex(s.gen, k); overflow && !s.uncertain {
		gen, err := s.overflow[i]()
		return gen, err == nil
	}
	return s.gen, !s.uncertain
}

func (s Snapshot) verified(source, rule, k string, gen weakening.Generations) (fields, bool) {
	e, ok := s.entries[k]
	f := e.Fields
	if !ok || f.Source != source || f.Rule != rule || f.Path != s.path || !validChoice(f.Choice, f.Suggested) || f.Generation == 0 || f.Epoch == "" {
		return fields{}, false
	}
	if f.Epoch == gen.Epoch && f.Generation == gen.Gens[k] && f.Nonce == gen.Nonces[k] {
		return f, approvalsig.Valid(kind, f, e.Seal)
	}
	if s.witnesses != nil {
		w, err := s.witnesses()
		return f, err == nil && w[witnessKey(homeID(s.path), k)].verifies(e, k, gen)
	}
	return fields{}, false
}
func (s Snapshot) Lookup(source, rule string) (Choice, bool) {
	k := key(source, rule)
	gen, readable := s.generation(k)
	if !readable {
		return Choice{}, false
	}
	f, ok := s.verified(source, rule, k, gen)
	if !ok || f.Suggested {
		return Choice{}, false
	}
	return f.Choice, true
}

// Resolve consults the protected generation independently of the JSON file.
// With a missing or unverifiable generation, a weaker suggestion must wait
// for the developer to confirm it again.
func (s Snapshot) Resolve(source, rule, textHash string, proposal Setting) Effective {
	k := key(source, rule)
	gen, readable := s.generation(k)
	if !readable {
		return conservative()
	}
	if f, ok := s.verified(source, rule, k, gen); ok {
		if f.Suggested {
			if f.TextHash != textHash || !sameSetting(f.Setting, proposal) {
				return fallback(f.Choice, proposal)
			}
			return proposalSetting(proposal)
		}
		return Resolve(&f.Choice, textHash, proposal)
	}
	if gen.Gens[k] != 0 {
		return conservative()
	}
	if s.witnesses != nil {
		// An intact older record can identify a rule that needs attention.
		// Its unverified settings never authorize an exception.
		if e, ok := s.entries[k]; ok && e.Seal != "" && e.Fields.Path == s.path && e.Fields.Source == source && e.Fields.Rule == rule && e.Fields.Generation != 0 && e.Fields.Epoch != "" && validChoice(e.Fields.Choice, e.Fields.Suggested) {
			return conservative()
		}
		w, err := s.witnesses()
		if _, found := w[witnessKey(homeID(s.path), k)]; found || err != nil {
			return conservative()
		}
	}
	return proposalSetting(proposal)
}

func Put(ctx context.Context, home string, c Choice) error { return write(ctx, home, c, false) }

// Reset binds the return to the compiler's suggestion to this instruction.
// The signed marker distinguishes an authorized reset from a deleted choice.
func Reset(ctx context.Context, home, source, rule, textHash string, proposal Setting) error {
	return write(ctx, home, Choice{Source: source, Rule: rule, TextHash: textHash, Setting: proposal}, true)
}

func write(ctx context.Context, home string, c Choice, suggested bool) error {
	if !validChoice(c, suggested) || home == "" {
		return errors.New("invalid rule choice")
	}
	path, err := filepath.Abs(filepath.Join(home, FileName))
	if err != nil {
		return err
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		return err
	}
	lock := flock.New(path+".lock", flock.SetPermissions(0600))
	lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ok, err := lock.TryLockContext(lockCtx, 25*time.Millisecond)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("rule choices are busy")
	}
	defer lock.Unlock()
	if recoveryStore != nil {
		unlock, err := recoveryStore.LockChoiceWrite()
		if err != nil {
			return err
		}
		defer unlock()
	}
	d, err := read(path)
	if err != nil {
		return err
	}
	g, err := weakening.ReadScope(path)
	if err != nil {
		return err
	}
	k := key(c.Source, c.Rule)
	scope := path
	if i, overflow := overflowIndex(g, k); overflow {
		scope = overflowScope(path, i)
		if g, err = weakening.ReadScope(scope); err != nil {
			return err
		}
	}
	if g.Epoch == "" {
		if g, err = weakening.AdvanceScope(scope, nil); err != nil {
			return err
		}
	}
	if c.ChosenAt.IsZero() {
		c.ChosenAt = time.Now().UTC()
	}
	f := fields{Choice: c, Path: path, Suggested: suggested, Epoch: g.Epoch, Generation: g.Gens[k] + 1, Nonce: weakening.FreshNonce()}
	if f.Generation == 0 {
		return errors.New("rule choice generation exhausted")
	}
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	summary, err := describe(body)
	if err != nil {
		return err
	}
	seal, err := approvalsig.SealConfirmed(kind, f, summary)
	if err != nil {
		return err
	}
	d.Choices[k] = entry{f, seal}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > maxBytes {
		return errors.New("rule choices file is full")
	}
	next, err := weakening.AdvanceScopeSteps(scope, []weakening.Step{{Key: k, Nonce: f.Nonce}})
	if err != nil {
		return err
	}
	if next.Epoch != f.Epoch || next.Gens[k] != f.Generation || next.Nonces[k] != f.Nonce {
		return errors.New("a concurrent rule choice changed its generation; retry the change")
	}
	return atomicfile.Write(path, raw, 0600)
}
