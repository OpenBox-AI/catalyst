package cloudlink

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gofrs/flock"
	"github.com/google/uuid"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// Store is the developer's side of the link, under <OpenBox home>/cloudlink.
type Store struct {
	Home string
	Now  func() time.Time
}

// Ask is one question from a cloud thread. Session is the derived local
// session id, never the thread's own.
type Ask struct {
	ID         string    `json:"id"`
	Key        string    `json:"key"`
	Session    string    `json:"session"`
	Repo       string    `json:"repo,omitempty"`
	Refs       []string  `json:"refs,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Summary    string    `json:"summary"`
	Action     string    `json:"action"`
	Reason     string    `json:"reason,omitempty"`
	AskedAt    time.Time `json:"asked_at"`
	Answer     string    `json:"answer,omitempty"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
}

// Status is where the question stands at now. A No never lapses.
func (a Ask) Status(now time.Time) string {
	switch {
	case a.Answer == StatusNo:
		return StatusNo
	case a.Answer == StatusOnce && now.Before(a.AnsweredAt.Add(AskLife)):
		return StatusOnce
	case a.Answer == "" && now.Before(a.AskedAt.Add(AskLife)):
		return StatusWaiting
	}
	return StatusExpired
}

type document struct {
	Version int               `json:"version"`
	KeyHash string            `json:"key_hash,omitempty"`
	Repos   map[string]string `json:"repos,omitempty"`
	Asks    []Ask             `json:"asks,omitempty"`
	Cursors map[string]cursor `json:"cursors,omitempty"`
	// Threads is the repository each cloud session was first recorded under.
	// It is part of the session's scope, so it never changes.
	Threads map[string]threadHome `json:"threads,omitempty"`
	LastUse time.Time             `json:"last_use,omitzero"`
}

type threadHome struct {
	Repo string    `json:"repo,omitempty"`
	At   time.Time `json:"at"`
}

type cursor struct {
	Next int64     `json:"next"`
	At   time.Time `json:"at"`
}

// Errors a caller tells apart.
var (
	ErrNotConnected = errors.New("no cloud machine can connect yet; run `openbox cloud connect`")
	ErrNoAsk        = errors.New("that question is no longer waiting")
	ErrTooMany      = errors.New("too many questions are waiting")
	errInvalid      = errors.New("invalid request")
)

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	repoPattern = regexp.MustCompile(`^[a-z0-9.-]+(/[a-z0-9._-]+){2,6}$`)
	filePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,120}\.jsonl$`)
)

// validRepo reports whether name is a repository such as github.com/acme/shop.
// Its parts become folders, so none may be "." or "..".
func validRepo(name string) bool {
	if !repoPattern.MatchString(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s Store) dir() string  { return filepath.Join(s.Home, "cloudlink") }
func (s Store) path() string { return filepath.Join(s.dir(), "link.json") }

func (s Store) read() (document, error) {
	var d document
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return document{Version: 1}, nil
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return d, fmt.Errorf("cloud link: %s cannot be read: %w", s.path(), err)
	}
	if d.Version != 1 {
		return d, fmt.Errorf("cloud link: %s was written by a newer Catalyst", s.path())
	}
	return d, nil
}

func (s Store) update(ctx context.Context, fn func(*document) error) error {
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	lock := flock.New(s.path()+".lock", flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if ok, err := lock.TryLockContext(ctx, 10*time.Millisecond); err != nil {
		return err
	} else if !ok {
		return errors.New("the cloud link is busy")
	}
	defer lock.Unlock()
	d, err := s.read()
	if err != nil {
		return err
	}
	if err := fn(&d); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path(), append(raw, '\n'), 0o600)
}

// NewKey replaces the key cloud machines use and returns it. Only its hash is
// kept, so it is shown once, and the previous key stops working.
func (s Store) NewKey(ctx context.Context) (string, error) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	key := "obcl_" + base64.RawURLEncoding.EncodeToString(b[:])
	return key, s.update(ctx, func(d *document) error { d.KeyHash = hash(key); return nil })
}

// ConnectRepo lets cloud threads of repo read the private rules of checkout.
func (s Store) ConnectRepo(ctx context.Context, repo, checkout string) error {
	if !validRepo(repo) || !filepath.IsAbs(checkout) {
		return errInvalid
	}
	return s.update(ctx, func(d *document) error {
		if d.Repos == nil {
			d.Repos = map[string]string{}
		}
		d.Repos[repo] = filepath.Clean(checkout)
		return nil
	})
}

// Disconnect revokes the key and forgets the repositories. History and
// answered questions stay.
func (s Store) Disconnect(ctx context.Context) error {
	return s.update(ctx, func(d *document) error { d.KeyHash, d.Repos = "", nil; return nil })
}

// Overview is what `openbox cloud status` prints. It never holds the key.
type Overview struct {
	Connected bool              `json:"connected"`
	Repos     map[string]string `json:"repos"`
	Waiting   int               `json:"waiting"`
	LastUse   time.Time         `json:"last_use,omitzero"`
}

func (s Store) Overview() (Overview, error) {
	d, err := s.read()
	if err != nil {
		return Overview{}, err
	}
	o := Overview{Connected: d.KeyHash != "", Repos: d.Repos, LastUse: d.LastUse}
	if o.Repos == nil {
		o.Repos = map[string]string{}
	}
	for _, a := range d.Asks {
		if a.Status(s.now()) == StatusWaiting {
			o.Waiting++
		}
	}
	return o, nil
}

func (s Store) authorize(key string) (bool, error) {
	d, err := s.read()
	if err != nil {
		return false, err
	}
	if d.KeyHash == "" {
		return false, nil
	}
	return subtle.ConstantTimeCompare([]byte(hash(key)), []byte(d.KeyHash)) == 1, nil
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sessionNamespace makes the derived ids differ from every id a provider
// mints, so a cloud machine that names a local session does not reach it.
var sessionNamespace = uuid.MustParse("6f1c2f6e-5c1b-4f0e-9a53-8d7b6b0f4c21")

// LocalSession is the session a cloud thread is recorded as here.
func LocalSession(remote string) string {
	return uuid.NewSHA1(sessionNamespace, []byte(remote)).String()
}

// scope is the local scope of a cloud thread: its own agent and a folder of
// its own, never the developer's checkout, so nothing done to the session can
// act on local files.
func (s Store) scope(session, repo string) (constraints.Scope, error) {
	if repo == "" {
		repo = "other"
	}
	name := filepath.FromSlash(repo)
	// A name recorded by an earlier version may still lead elsewhere.
	if !filepath.IsLocal(name) || filepath.Clean(name) != name {
		return constraints.Scope{}, errInvalid
	}
	dir := filepath.Join(s.dir(), "threads", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return constraints.Scope{}, err
	}
	checkout, err := sessionstate.CanonicalCheckout(dir)
	if err != nil {
		return constraints.Scope{}, err
	}
	scope := constraints.Scope{Provider: Provider, AgentID: AgentID, Checkout: checkout, SessionID: session}
	return scope, scope.Validate()
}

// pin is the repository session is recorded under: the one it was first seen
// with. The oldest is forgotten past the bound.
func (d *document) pin(session, repo string, now time.Time) string {
	if t, ok := d.Threads[session]; ok {
		return t.Repo
	}
	if d.Threads == nil {
		d.Threads = map[string]threadHome{}
	}
	d.Threads[session] = threadHome{Repo: repo, At: now}
	for len(d.Threads) > maxThreads {
		oldest := session
		for k, t := range d.Threads {
			if t.At.Before(d.Threads[oldest].At) {
				oldest = k
			}
		}
		delete(d.Threads, oldest)
	}
	return repo
}

// touch records the session so the app lists it, at most once a minute.
func (s Store) touch(ctx context.Context, session, repo string) (constraints.Scope, error) {
	scope, err := s.scope(session, repo)
	if err != nil {
		return scope, err
	}
	now := s.now()
	_, err = constraints.UpdateCtx(ctx, scope, func(st *constraints.State) error {
		if st.CloudThread == nil || now.Sub(st.CloudThread.At) >= time.Minute {
			st.CloudThread = &constraints.CloudThread{Repo: repo, At: now}
		}
		return nil
	})
	return scope, err
}

// rules reads the developer's saved rules, and repo's when it is connected.
func (s Store) rules(repos []string) (out Rules, err error) {
	d, err := s.read()
	if err != nil {
		return Rules{}, err
	}
	user := filepath.Join(s.Home, localcore.UserRuleFile)
	if out.User, out.UserLock, err = rulePair(user); err != nil {
		return Rules{}, err
	}
	// One salt for each key keeps an unchanged answer the same.
	out.Salt = hash("cloudlink repository tags\n" + d.KeyHash)
	for repo := range d.Repos {
		out.Connected = append(out.Connected, repoTag(out.Salt, repo))
	}
	slices.Sort(out.Connected)
	out.Repos = map[string]RepoRules{}
	for _, repo := range repos {
		if checkout := d.Repos[repo]; checkout != "" {
			// One repository that cannot be read holds only its own actions.
			if path, err := localcore.PreviewRepoRulePath(checkout); err == nil {
				if rules, lock, err := rulePair(path); err == nil {
					out.Repos[repo] = RepoRules{Rules: rules, Lock: lock}
				}
			}
		}
	}
	raw, _ := json.Marshal(out)
	out.Version = hash(string(raw))
	return out, nil
}

func rulePair(path string) (rules, lock string, err error) {
	if rules, err = readBounded(path); err != nil || rules == "" {
		return "", "", err
	}
	lock, err = readBounded(rulelock.PathFor(path))
	return rules, lock, err
}

func readBounded(path string) (string, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRuleFile {
		return "", fmt.Errorf("%s is not a rule file that can be sent", path)
	}
	raw, err := os.ReadFile(path)
	return string(raw), err
}

// ask records a question once and returns it as it stands. An expired one is
// asked again as a new question.
func (s Store) ask(ctx context.Context, r AskRequest) (Ask, error) {
	if !idPattern.MatchString(r.Session) || !idPattern.MatchString(r.Question) || (r.Repo != "" && !validRepo(r.Repo)) ||
		len(r.Refs) > maxRefs || slices.ContainsFunc(r.Refs, func(ref string) bool { return !idPattern.MatchString(ref) }) {
		return Ask{}, errInvalid
	}
	summary, action := clean(r.Summary, maxSummary, false), clean(r.Action, maxAction, true)
	if summary == "" || action == "" {
		return Ask{}, errInvalid
	}
	session, key, now := LocalSession(r.Session), hash(r.Session+"\x00"+r.Question), s.now()
	if a, ok, err := s.find(key, now); err != nil || ok {
		return a, err
	}
	repo := r.Repo
	if err := s.update(ctx, func(d *document) error { repo = d.pin(session, r.Repo, now); return nil }); err != nil {
		return Ask{}, err
	}
	if _, err := s.touch(ctx, session, repo); err != nil {
		return Ask{}, err
	}
	var out Ask
	err := s.update(ctx, func(d *document) error {
		open, last := 0, 0
		for _, a := range d.Asks {
			if a.Key == key && a.Status(now) != StatusExpired {
				out = a
				return nil
			}
			if a.Status(now) == StatusWaiting {
				open++
			}
			if n, err := strconv.Atoi(strings.TrimPrefix(a.ID, "Q-")); a.Session == session && err == nil {
				last = max(last, n)
			}
		}
		if open >= maxOpenAsks {
			return ErrTooMany
		}
		out = Ask{ID: "Q-" + strconv.Itoa(last+1), Key: key, Session: session, Repo: r.Repo, Refs: r.Refs, Tool: clean(r.Tool, 80, false),
			Summary: summary, Action: action, Reason: clean(r.Reason, maxSummary, false), AskedAt: now}
		d.Asks = prune(append(d.Asks, out), now)
		return nil
	})
	return out, err
}

func (s Store) find(key string, now time.Time) (Ask, bool, error) {
	d, err := s.read()
	if err != nil {
		return Ask{}, false, err
	}
	for _, a := range d.Asks {
		if a.Key == key && a.Status(now) != StatusExpired {
			return a, true, nil
		}
	}
	return Ask{}, false, nil
}

// prune drops old closed questions. A waiting one is never dropped.
func prune(asks []Ask, now time.Time) []Ask {
	asks = slices.DeleteFunc(asks, func(a Ask) bool {
		return a.Status(now) != StatusWaiting && now.Sub(a.AskedAt) > askRetention
	})
	for i := 0; len(asks) > maxAsks && i < len(asks); {
		if asks[i].Status(now) == StatusWaiting {
			i++
			continue
		}
		asks = slices.Delete(asks, i, i+1)
	}
	return asks
}

// SessionAsks is every question of one derived session, oldest first.
func (s Store) SessionAsks(session string) ([]Ask, error) {
	d, err := s.read()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(d.Asks, func(a Ask) bool { return a.Session != session }), nil
}

// Answer records the developer's answer to a waiting question. With ErrNoAsk
// it returns the question as it stands, if there is one. The server
// never calls it: an answer is given on this computer only.
func (s Store) Answer(ctx context.Context, session, id string, once bool) (Ask, error) {
	var out Ask
	now := s.now()
	err := s.update(ctx, func(d *document) error {
		i := slices.IndexFunc(d.Asks, func(a Ask) bool { return a.Session == session && strings.EqualFold(a.ID, id) })
		if i < 0 {
			return ErrNoAsk
		}
		if out = d.Asks[i]; out.Status(now) != StatusWaiting {
			return ErrNoAsk
		}
		a := &d.Asks[i]
		a.Answer, a.AnsweredAt = StatusNo, now
		if once {
			a.Answer = StatusOnce
		}
		out = *a
		return nil
	})
	return out, err
}

func (s Store) used(ctx context.Context) {
	d, err := s.read()
	if now := s.now(); err == nil && now.Sub(d.LastUse) >= time.Minute {
		_ = s.update(ctx, func(d *document) error { d.LastUse = now; return nil })
	}
}

// clean is visible text, at most n runes and one line unless lines is set.
// Text from a cloud machine is shown beside an approval, so it may not hide or
// reorder itself, and a cut is said.
func clean(v string, n int, lines bool) string {
	v = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, v)
	r := []rune(strings.TrimSpace(v))
	if len(r) > n {
		const mark = "… [cut]"
		return string(r[:n-len([]rune(mark))]) + mark
	}
	return string(r)
}
