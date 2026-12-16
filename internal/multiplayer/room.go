package multiplayer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
)

// The room: before
// a session changes a file, every other live session in its repository
// answers "who is on this path?" from its own work card (goal, to-do list,
// claims and edits), deterministically and without a model. Sessions also
// claim parts of the repository and ask and reply to each other through it.
// Like the registry it lives under the OpenBox home and never leaves the
// machine; teammates take part through the backend room.

// Result is one session's answer to "who is on this path?".
type Result string

const (
	// ResultNone: the session does not work there.
	ResultNone Result = "none"
	// ResultNearby: it works in the same area, not on this file.
	ResultNearby Result = "nearby"
	// ResultOverlap: it changed this file recently, claimed it, or its goal
	// or to-do names it.
	ResultOverlap Result = "overlap"
)

const (
	// IdleAfter is how long after a session's last edit of a file the file
	// is free for another session to change.
	IdleAfter = 30 * time.Minute
	// MessageKeep is how long a room message is kept.
	MessageKeep = 2 * time.Hour
	// MaxClaimReason, MaxMessageText and MaxClaims bound what the room keeps.
	MaxClaimReason = 200
	MaxMessageText = 500
	MaxClaims      = 20
	maxPathLen     = 300
	maxReleases    = 20
)

// Message kinds.
const (
	KindAsk   = "ask"
	KindReply = "reply"
	// KindNotice is OpenBox telling a session about another one, e.g. that it
	// started working next to it.
	KindNotice = "notice"
)

// Claim is a part of the repository a session says it is working on.
type Claim struct {
	Path   string    `json:"path"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type claimFile struct {
	SchemaVersion int     `json:"schema_version"`
	Repo          string  `json:"repo"`
	Claims        []Claim `json:"claims"`
}

// Ref names a session in the room.
type Ref struct {
	Key       string `json:"key"`
	Provider  string `json:"provider"`
	SessionID string `json:"session_id"`
	Branch    string `json:"branch,omitempty"`
}

// RefOf is r's room name.
func RefOf(r Record) Ref {
	return Ref{Key: r.Key(), Provider: r.Scope.Provider, SessionID: r.Scope.SessionID, Branch: r.Branch}
}

// Label is how a session is named to an agent or the developer.
func (r Ref) Label() string { return ToolName(r.Provider) + " session " + ShortID(r.SessionID) }

// Message is one ask, reply or notice between two sessions in a repository.
type Message struct {
	SchemaVersion int       `json:"schema_version"`
	ID            string    `json:"id"`
	Repo          string    `json:"repo"`
	Kind          string    `json:"kind"`
	From          Ref       `json:"from"`
	To            string    `json:"to"`
	InReplyTo     string    `json:"in_reply_to,omitempty"`
	Text          string    `json:"text"`
	Release       []string  `json:"release,omitempty"`
	At            time.Time `json:"at"`
}

func (s *Store) roomDir() string     { return filepath.Join(filepath.Dir(s.Dir), "room") }
func (s *Store) claimsDir() string   { return filepath.Join(s.roomDir(), "claims") }
func (s *Store) messagesDir() string { return filepath.Join(s.roomDir(), "messages") }

var messageID = regexp.MustCompile(`^M-[0-9a-f]{8}$`)

// AreaOf is the area a repository-relative path belongs to: its first two
// folders ("api/auth" for api/auth/login.go, "api" for api/main.go, "." at
// the root).
func AreaOf(p string) string {
	dir := path.Dir(p)
	if dir == "." || dir == "/" {
		return "."
	}
	parts := strings.Split(dir, "/")
	if len(parts) > 2 {
		parts = parts[:2]
	}
	return strings.Join(parts, "/")
}

// Covers reports whether a claimed or released path covers p: the same
// file, or a folder holding it.
func Covers(claim, p string) bool {
	claim = strings.TrimSuffix(claim, "/")
	return claim == "." || claim == p || strings.HasPrefix(p, claim+"/")
}

// CleanRoomPath checks and normalizes a repository-relative path given to
// the room.
func CleanRoomPath(p string) (string, error) {
	p = strings.TrimSpace(filepath.ToSlash(p))
	if p == "" || len(p) > maxPathLen || strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		return "", errors.New("give a path inside the repository, relative to its root")
	}
	c := path.Clean(p)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", errors.New("give a path inside the repository, relative to its root")
	}
	return c, nil
}

// ---- claims ----

// Claims is a session's live claims.
func (s *Store) Claims(key string) []Claim {
	b, err := os.ReadFile(filepath.Join(s.claimsDir(), key+".json"))
	if err != nil {
		return nil
	}
	var f claimFile
	if json.Unmarshal(b, &f) != nil || f.SchemaVersion != SchemaVersion {
		return nil
	}
	return f.Claims
}

func (s *Store) saveClaims(r Record, claims []Claim) error {
	path := filepath.Join(s.claimsDir(), r.Key()+".json")
	if len(claims) == 0 {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return writeWhole(s.claimsDir(), path, claimFile{SchemaVersion: SchemaVersion, Repo: r.Repo, Claims: claims})
}

// ErrClaimTaken is a claim on a path another live session is on.
var ErrClaimTaken = errors.New("another live session is on that path")

// Claim records that self works on p (repository-relative), for reason.
// It is refused while another live session is on p (an overlap answer):
// a session claims free parts of the repository, never another's work.
func (s *Store) Claim(self Record, p, reason string, intent IntentFunc) ([]Answer, error) {
	p, err := CleanRoomPath(p)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, errors.New("say what you are doing there")
	}
	if p == "." {
		return nil, errors.New("claim a folder or a file, not the whole repository")
	}
	reason = truncateRunes(reason, MaxClaimReason)
	answers := s.Who(self, []string{p}, intent)
	if inside := s.workInside(self, p, intent); len(inside) > 0 {
		return append(answers, inside...), ErrClaimTaken
	}
	for _, a := range answers {
		if a.Result == ResultOverlap {
			return answers, ErrClaimTaken
		}
	}
	claims := slices.DeleteFunc(s.Claims(self.Key()), func(c Claim) bool { return c.Path == p })
	if len(claims) >= MaxClaims {
		return nil, errors.New("this session already holds the most claims it can; drop one first (openbox room unclaim PATH)")
	}
	claims = append(claims, Claim{Path: p, Reason: reason, At: s.now()})
	return answers, s.saveClaims(self, claims)
}

// workInside is the other live sessions working inside folder p, which a
// claim on p would take from them: a recent edit of a file under it (one not
// released to self), a claim under it, or a goal area under it. Who answers
// for p itself; this answers for what p holds.
func (s *Store) workInside(self Record, p string, intent IntentFunc) []Answer {
	now := s.now()
	msgs := s.messages(self.Repo)
	var out []Answer
	files := fileCache{}
	for _, peer := range s.Peers(self) {
		shared := func(rel string) bool { return files.shared(self.Scope.Checkout, peer.Scope.Checkout, rel) }
		in := Intent{}
		if intent != nil {
			in = intent(peer.Scope)
		}
		var why []string
		var latest *Edit
		for i, e := range peer.Edits {
			if e.Path == p || !Covers(p, e.Path) || now.Sub(e.At) >= IdleAfter || released(msgs, peer.Key(), self.Key(), e.Path) || !shared(e.Path) {
				continue
			}
			if latest == nil || e.At.After(latest.At) {
				latest = &peer.Edits[i]
			}
		}
		if latest != nil {
			why = append(why, "edited "+latest.Path+" "+Ago(now, latest.At))
		}
		for _, c := range peer.Claims {
			if c.Path != p && Covers(p, c.Path) && shared(c.Path) {
				why = append(why, "claimed "+c.Path+" "+Ago(now, c.At)+": "+c.Reason)
			}
		}
		for _, ar := range in.Areas {
			if ar != p && Covers(p, ar) && shared(ar) {
				why = append(why, "its goal covers "+ar)
			}
		}
		if len(why) > 0 {
			out = append(out, Answer{Peer: peer, Path: p, Result: ResultOverlap, Area: p, Goal: in.Goal, Why: strings.Join(why, "; ")})
		}
	}
	return out
}

// Unclaim drops self's claim on p. It reports whether there was one.
func (s *Store) Unclaim(self Record, p string) (bool, error) {
	p, err := CleanRoomPath(p)
	if err != nil {
		return false, err
	}
	claims := s.Claims(self.Key())
	n := len(claims)
	claims = slices.DeleteFunc(claims, func(c Claim) bool { return c.Path == p })
	if len(claims) == n {
		return false, nil
	}
	return true, s.saveClaims(self, claims)
}

// ---- messages ----

func newMessageID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "M-" + hex.EncodeToString(b[:])
}

// Send records a message from from to the session keyed to.
func (s *Store) Send(from Record, to, kind, inReplyTo, text string, release []string) (Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, errors.New("the message is empty")
	}
	m := Message{SchemaVersion: SchemaVersion, ID: newMessageID(), Repo: from.Repo, Kind: kind, From: RefOf(from),
		To: to, InReplyTo: inReplyTo, Text: truncateRunes(text, MaxMessageText), At: s.now()}
	if len(release) > maxReleases {
		return Message{}, errors.New("release at most 20 paths at once")
	}
	for _, r := range release {
		c, err := CleanRoomPath(r)
		if err != nil {
			return Message{}, err
		}
		m.Release = append(m.Release, c)
	}
	return m, writeWhole(s.messagesDir(), filepath.Join(s.messagesDir(), m.ID+".json"), m)
}

// LoadMessage reads one message.
func (s *Store) LoadMessage(id string) (Message, error) {
	if !messageID.MatchString(id) {
		return Message{}, errors.New("not a message id (M- and 8 hex digits)")
	}
	b, err := os.ReadFile(filepath.Join(s.messagesDir(), id+".json"))
	if err != nil {
		return Message{}, err
	}
	var m Message
	if err := json.Unmarshal(b, &m); err != nil || m.SchemaVersion != SchemaVersion || m.ID != id {
		return Message{}, errors.New("the message is unreadable")
	}
	if s.now().Sub(m.At) > MessageKeep {
		return Message{}, errors.New("the message has expired")
	}
	return m, nil
}

// messages is every unexpired message in repo, oldest first.
func (s *Store) messages(repo string) []Message {
	entries, err := os.ReadDir(s.messagesDir())
	if err != nil {
		return nil
	}
	now := s.now()
	var out []Message
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !messageID.MatchString(id) {
			continue
		}
		m, err := s.LoadMessage(id)
		if err != nil || m.Repo != repo || now.Sub(m.At) > MessageKeep {
			continue
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Message) int { return a.At.Compare(b.At) })
	return out
}

// Pending is the messages to key in repo it has not been told yet, oldest
// first. Nothing is marked: the caller marks what it actually tells
// (MarkTold), so a message that does not fit waits for the next step.
func (s *Store) Pending(repo, key string) []Message {
	var out []Message
	for _, m := range s.messages(repo) {
		if m.To != key {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.messagesDir(), m.ID+".told")); err == nil {
			continue
		}
		out = append(out, m)
	}
	return out
}

// MarkTold records that message id was told to its recipient. It reports
// false when another hook told it first, or the mark could not be written:
// the caller leaves the message out, and a failed mark only repeats it later.
func (s *Store) MarkTold(id string) bool {
	if !messageID.MatchString(id) {
		return false
	}
	f, err := os.OpenFile(filepath.Join(s.messagesDir(), id+".told"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// OpenQuestions is the asks to key in repo with no reply from key yet.
func (s *Store) OpenQuestions(repo, key string) []Message {
	all := s.messages(repo)
	var out []Message
	for _, m := range all {
		if m.Kind != KindAsk || m.To != key {
			continue
		}
		if !slices.ContainsFunc(all, func(r Message) bool { return r.Kind == KindReply && r.InReplyTo == m.ID && r.From.Key == key }) {
			out = append(out, m)
		}
	}
	return out
}

// RoomMessages is every unexpired message in repo, for the room view.
func (s *Store) RoomMessages(repo string) []Message { return s.messages(repo) }

// released reports whether owner released p to key in a reply.
func released(msgs []Message, owner, key, p string) bool {
	return slices.ContainsFunc(msgs, func(m Message) bool {
		return m.Kind == KindReply && m.From.Key == owner && m.To == key &&
			slices.ContainsFunc(m.Release, func(r string) bool { return Covers(r, p) })
	})
}

// noticed reports whether from already told to about area.
func noticed(msgs []Message, from, to, text string) bool {
	return slices.ContainsFunc(msgs, func(m Message) bool {
		return m.Kind == KindNotice && m.From.Key == from && m.To == to && m.Text == text
	})
}

// Notice tells the session keyed to something about from, once per text
// within MessageKeep.
func (s *Store) Notice(from Record, to, text string) error {
	if noticed(s.messages(from.Repo), from.Key(), to, text) {
		return nil
	}
	_, err := s.Send(from, to, KindNotice, "", text, nil)
	return err
}

// ---- who's on it ----

// Answer is one other live session's answer about one path.
type Answer struct {
	Peer   Peer
	Path   string
	Result Result
	// PhysicalEdit is a recent edit of this physical file that still
	// takes priority after releases. Only this evidence can stop an edit.
	PhysicalEdit bool
	// Area is the area the answer is about (the path's, or the claim's).
	Area string
	// Tenure is how long the session has worked in Area, and LastActive its
	// latest edit or claim there.
	Tenure     time.Duration
	LastActive time.Time
	// Why is the evidence, in words ("edited it 4 min ago").
	Why  string
	Goal string
	// Todo is the matching to-do items (local sessions only).
	Todo []string
}

type standing struct {
	claim *Claim
	// Relative matches still inform merge advice when targets differ.
	pathClaim *Claim
	pathEdit  time.Time
	editPath  string
	// editedFile and editedFirst are the session's latest and first edit of
	// the file itself.
	editedFile, editedFirst time.Time
}

// workIn is how long and how recently a session worked in area: its edits
// there (first and latest) and its claims.
func workIn(edits []Edit, claims []Claim, area string) (first, last time.Time) {
	for _, e := range edits {
		if AreaOf(e.Path) != area {
			continue
		}
		if first.IsZero() || e.First.Before(first) {
			first = e.First
		}
		if e.At.After(last) {
			last = e.At
		}
	}
	for _, c := range claims {
		if !Covers(c.Path, area) && AreaOf(c.Path) != area && !Covers(area, c.Path) {
			continue
		}
		if first.IsZero() || c.At.Before(first) {
			first = c.At
		}
		if c.At.After(last) {
			last = c.At
		}
	}
	return first, last
}

var (
	wordSplit = regexp.MustCompile(`[^a-z0-9_.-]+`)
	pathSplit = regexp.MustCompile(`[^a-z0-9_./-]+`)
)

// namesFile reports whether a to-do item names the file p: its full path, a
// path ending in it ("server/main.go" names cmd/server/main.go), or its bare
// file name. A path to another folder's file of the same name does not
// ("cmd/server/main.go" never names cmd/worker/main.go).
func namesFile(lt, p string) bool {
	lp := strings.ToLower(p)
	if strings.Contains(lt, lp) {
		return true
	}
	base := path.Base(lp)
	if len(base) < 4 || !strings.Contains(base, ".") {
		return false
	}
	for _, w := range pathSplit.Split(lt, -1) {
		w = strings.Trim(w, ".-/")
		if w == base || strings.Contains(w, "/") && strings.HasSuffix("/"+lp, "/"+w) {
			return true
		}
	}
	return false
}

// todoMatches is the to-do items that name p (overlap) and those that
// name only its area (nearby).
func todoMatches(todo []string, p string) (file, area []string) {
	areaWords := map[string]bool{}
	for _, w := range strings.Split(AreaOf(p), "/") {
		if len(w) >= 3 && w != "." {
			areaWords[strings.ToLower(w)] = true
		}
	}
	for _, t := range todo {
		lt := strings.ToLower(t)
		if namesFile(lt, p) {
			file = append(file, t)
			continue
		}
		for _, w := range wordSplit.Split(lt, -1) {
			if areaWords[strings.Trim(w, ".-")] {
				area = append(area, t)
				break
			}
		}
	}
	return file, area
}

// Who answers, for each of paths (relative to self's checkout), whether
// each other live session in self's repository is on it. Separate copies and
// lower-priority peers answer nearby. Claims and intent can reserve paths,
// but only PhysicalEdit is sufficient to stop a change. A path the other
// session released to self in a reply answers none.
func (s *Store) Who(self Record, paths []string, intent IntentFunc) []Answer {
	now := s.now()
	peers := s.Peers(self)
	if len(peers) == 0 || len(paths) == 0 {
		return nil
	}
	msgs := s.messages(self.Repo)
	selfEdits := s.Edits(self.Key())
	selfClaims := s.Claims(self.Key())
	files := fileCache{}
	root := self.Scope.Checkout
	intents := make([]Intent, len(peers))
	if intent != nil {
		for i, peer := range peers {
			intents[i] = intent(peer.Scope)
		}
	}
	var out []Answer
	for _, p := range paths {
		area := AreaOf(p)
		mine := files.standingIn(root, p, root, selfClaims, selfEdits, now)
		for i, peer := range peers {
			in, claims := intents[i], peer.Claims
			other := peer.Scope.Checkout
			first, last := workIn(peer.Edits, claims, area)
			a := Answer{Peer: peer, Path: p, Result: ResultNone, Area: area, Goal: in.Goal, LastActive: last}
			if !first.IsZero() {
				a.Tenure = last.Sub(first)
			}
			theirs := files.standingIn(root, p, other, claims, peer.Edits, now)
			if released(msgs, peer.Key(), self.Key(), p) ||
				theirs.editPath != "" && released(msgs, peer.Key(), self.Key(), theirs.editPath) {
				out = append(out, a)
				continue
			}
			shared := files.shared(root, other, p)
			fileTodo, areaTodo := todoMatches(in.Todo, p)
			var why []string
			overlap := false
			claim := theirs.claim
			if claim == nil {
				claim = theirs.pathClaim
			}
			if claim != nil {
				overlap = true
				why = append(why, "claimed "+claim.Path+" "+Ago(now, claim.At)+": "+claim.Reason)
			}
			if theirs.editPath != "" {
				overlap = true
				name := "it"
				if theirs.editPath != p {
					name = theirs.editPath + " (same file)"
				}
				why = append(why, "edited "+name+" "+Ago(now, theirs.editedFile))
			} else if !theirs.pathEdit.IsZero() {
				overlap = true
				why = append(why, "edited this path "+Ago(now, theirs.pathEdit))
			}
			if slices.ContainsFunc(in.Areas, func(ar string) bool { return Covers(ar, p) }) {
				overlap = true
				why = append(why, "its goal covers it")
			}
			if len(fileTodo) > 0 {
				overlap = true
				why = append(why, "its to-do names it")
				a.Todo = fileTodo
			}
			if overlap {
				a.Result = ResultOverlap
				if !shared && theirs.editPath == "" && theirs.claim == nil {
					a.Result = ResultNearby
					why = append([]string{"same path in another worktree (possible merge conflict)"}, why...)
				} else if outranks(mine, theirs, self.Key(), peer.Key()) {
					a.Result = ResultNearby
					why = append(why, "but this session holds it")
				} else {
					a.PhysicalEdit = theirs.editPath != ""
				}
			} else if !last.IsZero() && now.Sub(last) < LiveFor || len(areaTodo) > 0 ||
				slices.ContainsFunc(claims, func(c Claim) bool { return AreaOf(c.Path) == area || Covers(c.Path, area) }) {
				a.Result = ResultNearby
				if !last.IsZero() {
					why = append(why, "works in "+area+" (last "+Ago(now, last)+")")
				}
				if len(areaTodo) > 0 {
					why = append(why, "its to-do mentions "+area)
					a.Todo = areaTodo
				}
			}
			a.Why = strings.Join(why, "; ")
			out = append(out, a)
		}
	}
	return out
}

// outranks resolves edit priority independently of claim arbitration.
// A reservation cannot override a recent physical edit. The latest editor
// keeps the file after a release or override. Ties go to the earlier first
// edit and then the lower session key.
func outranks(mine, theirs standing, selfKey, peerKey string) bool {
	if theirs.editedFile.IsZero() {
		if mine.claim != nil || theirs.claim != nil {
			return mine.claim != nil && (theirs.claim == nil || mine.claim.At.Before(theirs.claim.At))
		}
		return !mine.editedFile.IsZero()
	}
	if !mine.editedFile.Equal(theirs.editedFile) {
		return mine.editedFile.After(theirs.editedFile)
	}
	if !mine.editedFirst.Equal(theirs.editedFirst) {
		return mine.editedFirst.Before(theirs.editedFirst)
	}
	return selfKey < peerKey
}

// ResolvePeer finds the live session in self's repository whose session id
// starts with prefix (at least 4 characters), for an ask by short id.
func (s *Store) ResolvePeer(self Record, prefix string) (Peer, error) {
	prefix = strings.TrimSpace(prefix)
	if utf8.RuneCountInString(prefix) < 4 {
		return Peer{}, errors.New("name the session by at least the first 4 characters of its id")
	}
	var found []Peer
	for _, p := range s.Peers(self) {
		if strings.HasPrefix(p.Scope.SessionID, prefix) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return Peer{}, errors.New("no other live session in this repository has an id starting " + prefix)
	case 1:
		return found[0], nil
	}
	return Peer{}, errors.New("more than one live session has an id starting " + prefix + "; give more of it")
}

// GCRoom removes expired messages and the claims of sessions that are no
// longer live.
func (s *Store) GCRoom() {
	now := s.now()
	if entries, err := os.ReadDir(s.messagesDir()); err == nil {
		for _, e := range entries {
			name := e.Name()
			id := strings.TrimSuffix(strings.TrimSuffix(name, ".json"), ".told")
			if !messageID.MatchString(id) {
				continue
			}
			if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > MessageKeep {
				_ = os.Remove(filepath.Join(s.messagesDir(), name))
			}
		}
	}
	if entries, err := os.ReadDir(s.claimsDir()); err == nil {
		for _, e := range entries {
			key, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok || !keyName.MatchString(key) {
				continue
			}
			if r, err := s.Load(key); err != nil || !r.Live(now) {
				_ = os.Remove(filepath.Join(s.claimsDir(), e.Name()))
			}
		}
	}
}

func writeWhole(dir, dest string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".room-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return durablefs.Rename(tmp.Name(), dest)
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
