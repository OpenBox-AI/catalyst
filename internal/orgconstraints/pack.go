// Package orgconstraints is org mode of goal and constraint memory: the
// authored-rule pack an organization publishes for a developer agent, the
// structural facts the hook evaluates from it, and the acknowledgement
// handles and continuations that resolve Core's self findings.
//
// Authority stays split exactly as the execution contract says: local
// session constraints are decided locally (internal/constraints); authored
// rules are decided by Core's constraint leg from the facts sent here. This
// package never decides an authored rule; it only reports what it checked.
package orgconstraints

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
)

// Rule is one authored rule of a pack, as Core serves it.
type Rule struct {
	RuleUID           string          `json:"rule_uid"`
	RuleRevisionUID   string          `json:"rule_revision_uid"`
	StatusRevisionUID string          `json:"status_revision_uid"`
	ScopeType         string          `json:"scope_type"`
	ScopeRef          string          `json:"scope_ref"`
	Label             string          `json:"label"`
	Status            string          `json:"status"`
	Instruction       string          `json:"instruction"`
	Trigger           json.RawMessage `json:"trigger"`
	Check             json.RawMessage `json:"check"`
	CheckKind         string          `json:"check_kind"`
	OnViolation       string          `json:"on_violation"`
	OnTimeout         string          `json:"on_timeout"`
	ReasonPolicy      string          `json:"reason_policy"`
	Owner             string          `json:"owner"`
	Reference         string          `json:"reference"`
}

// Suppression is one of the developer's wrong-label suppressions.
type Suppression struct {
	RuleUID         string `json:"rule_uid"`
	RuleRevisionUID string `json:"rule_revision_uid"`
	Path            string `json:"path"`
	CheckKind       string `json:"check_kind"`
	Fingerprint     string `json:"fingerprint"`
}

// LedgerRecord is one shared-context record of the session's lineage,
// published by the organization. It is quoted data, never an instruction.
type LedgerRecord struct {
	RecordUID   string    `json:"record_uid"`
	TicketKey   string    `json:"ticket_key"`
	Repo        string    `json:"repo"`
	Branch      string    `json:"branch,omitempty"`
	Text        string    `json:"text"`
	PublishedAt time.Time `json:"published_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Pack is the agent's repo-filtered pack.
type Pack struct {
	PackVersion  int            `json:"pack_version"`
	AgentID      string         `json:"agent_id"`
	Repo         string         `json:"repo"`
	Readiness    string         `json:"readiness"`
	Generation   int64          `json:"generation"`
	PolicyHash   string         `json:"policy_hash"`
	Linked       bool           `json:"linked"`
	Settings     map[string]int `json:"settings"`
	Rules        []Rule         `json:"rules"`
	Suppressions []Suppression  `json:"suppressions"`
	Ledger       []LedgerRecord `json:"ledger"`
	ValidUntil   time.Time      `json:"valid_until"`
}

// Active reports whether the pack carries rules to check: a ready-empty
// pack means the organization has no authored rules for this repo.
func (p *Pack) Active() bool { return p != nil && p.Readiness == "ready" && len(p.Rules) > 0 }

var (
	repoRe   = regexp.MustCompile(`^[a-z0-9.-]+/[a-z0-9_.-]+/[a-z0-9_.-]+$`)
	hash64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ErrPackUnready is Core saying the agent's policy is not current yet; the
// caller sends no facts and lets Core's leg deny retryably.
var ErrPackUnready = errors.New("constraint pack not ready")

// Source fetches packs; *client.Client is the production one.
type Source interface {
	FetchConstraintPack(ctx context.Context, repo, ticket, etag string) (client.ConstraintPack, error)
}

// CacheWriteError is a pack that was fetched and validated but could not be
// written to the cache. Fresh is that pack: a caller whose source is re-read
// on every use (the local rule files) may decide with it, since the cache is
// only an optimisation there; any other caller treats the error as the pack
// being unavailable.
type CacheWriteError struct {
	Fresh *Cached
	Err   error
}

func (e *CacheWriteError) Error() string { return e.Err.Error() }
func (e *CacheWriteError) Unwrap() error { return e.Err }

// Cached is one pack with the ETag of its representation.
type Cached struct {
	ETag      string    `json:"etag"`
	FetchedAt time.Time `json:"fetched_at"`
	Pack      Pack      `json:"pack"`
}

// Cache keeps one pack file per provider, agent and canonical repo. A pack
// is served only within its validity: an expired one is fetched again,
// conditionally on its ETag, and never used to decide anything meanwhile.
type Cache struct {
	Dir      string
	Provider string
	AgentID  string
	Now      func() time.Time
}

func (c Cache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Cache) path(repo, ticket string) string {
	sum := sha256.Sum256([]byte(c.Provider + "\x00" + c.AgentID + "\x00" + repo + "\x00" + ticket))
	return filepath.Join(c.Dir, hex.EncodeToString(sum[:])+".json")
}

// Load returns the cached pack for repo and lineage ticket, or nil.
func (c Cache) Load(repo, ticket string) *Cached {
	raw, err := os.ReadFile(c.path(repo, ticket))
	if err != nil {
		return nil
	}
	var out Cached
	if json.Unmarshal(raw, &out) != nil || validate(&out.Pack, repo, c.AgentID) != nil {
		return nil
	}
	return &out
}

func (c Cache) save(repo, ticket string, v Cached) error {
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicfile.Write(c.path(repo, ticket), raw, 0o600)
}

// Current returns a valid pack for repo and the session's lineage ticket
// ("" for none): the cached one while it is valid (unless force asks for a
// refresh), else Core's current one. The ticket is part of the cache key.
func (c Cache) Current(ctx context.Context, src Source, repo, ticket string, force bool) (*Cached, error) {
	cached := c.Load(repo, ticket)
	if cached != nil && !force && c.now().Before(cached.Pack.ValidUntil) {
		return cached, nil
	}
	etag := ""
	if cached != nil {
		etag = cached.ETag
	}
	resp, err := src.FetchConstraintPack(ctx, repo, ticket, etag)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Unready:
		return nil, fmt.Errorf("%w (%s)", ErrPackUnready, resp.Readiness)
	case resp.NotModified && cached != nil:
		// Core only answers 304 for a representation still inside its
		// validity window (the window is part of the ETag).
		cached.FetchedAt = c.now()
		_ = c.save(repo, ticket, *cached)
		return cached, nil
	case resp.NotModified:
		return c.Current(ctx, src, repo, ticket, true)
	}
	var p Pack
	if err := json.Unmarshal(resp.Body, &p); err != nil {
		return nil, fmt.Errorf("decode constraint pack: %w", err)
	}
	if err := validate(&p, repo, c.AgentID); err != nil {
		return nil, err
	}
	out := Cached{ETag: resp.ETag, FetchedAt: c.now(), Pack: p}
	if err := c.save(repo, ticket, out); err != nil {
		return nil, &CacheWriteError{Fresh: &out, Err: err}
	}
	return &out, nil
}

// validate refuses a pack for another repo or agent, or one that is not
// a current policy.
func validate(p *Pack, repo, agentID string) error {
	switch {
	case p.PackVersion != 1:
		return fmt.Errorf("constraint pack version %d unsupported", p.PackVersion)
	case p.Repo != repo:
		return errors.New("constraint pack is for another repo")
	case agentID != "" && p.AgentID != agentID:
		return errors.New("constraint pack is for another agent")
	case p.Readiness != "ready" && p.Readiness != "ready-empty":
		return fmt.Errorf("%w (%s)", ErrPackUnready, p.Readiness)
	case p.Readiness == "ready" && (p.Generation < 1 || !hash64Re.MatchString(p.PolicyHash)):
		return errors.New("constraint pack has no current policy")
	}
	return nil
}

// CanonicalRepo lowercases a host/owner/repo remote identity; "" when it is
// not one.
func CanonicalRepo(remote string) string {
	r := []rune{}
	for _, ch := range remote {
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		r = append(r, ch)
	}
	s := string(r)
	if !repoRe.MatchString(s) {
		return ""
	}
	return s
}
